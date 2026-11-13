// Package daemon exposes the registry and sandbox manager over sbxd's HTTP API.
package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/registry"
	"github.com/tokongs/sbx/internal/sandbox"
)

// maxUpload bounds image uploads so a client can't fill the disk with a single request by accident.
const maxUpload = 64 << 30

// Server serves the sbxd API.
type Server struct {
	registry  *registry.Registry
	sandboxes *sandbox.Manager
	events    *Broker
	mux       *http.ServeMux
}

// NewServer returns the API handler.
func NewServer(reg *registry.Registry, mgr *sandbox.Manager, events *Broker) *Server {
	s := &Server{registry: reg, sandboxes: mgr, events: events, mux: http.NewServeMux()}

	s.mux.HandleFunc("GET /v1/images", s.listImages)
	s.mux.HandleFunc("POST /v1/images", s.uploadImage)
	s.mux.HandleFunc("POST /v1/images/download", s.downloadImage)
	s.mux.HandleFunc("POST /v1/images/container", s.importContainer)
	s.mux.HandleFunc("GET /v1/images/{id}", s.getImage)
	s.mux.HandleFunc("DELETE /v1/images/{id}", s.removeImage)
	s.mux.HandleFunc("GET /v1/catalog", s.catalog)
	s.mux.HandleFunc("POST /v1/catalog/install", s.installFromCatalog)
	s.mux.HandleFunc("GET /v1/sandboxes", s.listSandboxes)
	s.mux.HandleFunc("POST /v1/sandboxes", s.launch)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/stop", s.stop)
	s.mux.HandleFunc("POST /v1/sandboxes/{id}/start", s.start)
	s.mux.HandleFunc("DELETE /v1/sandboxes/{id}", s.destroy)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/shell", s.shell)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/exec", s.exec)
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/console", s.logHandler(s.sandboxes.Console))
	s.mux.HandleFunc("GET /v1/sandboxes/{id}/network", s.logHandler(s.sandboxes.NetworkLog))
	s.mux.HandleFunc("PUT /v1/sandboxes/{id}/network", s.setNetwork)
	s.mux.HandleFunc("GET /v1/storage", s.storage)
	s.mux.HandleFunc("GET /v1/events", s.streamEvents)

	return s
}

func (s *Server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.mux.ServeHTTP(w, r)
}

func (s *Server) listImages(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.registry.ListImages(api.ImageKind(r.URL.Query().Get("kind"))))
}

func (s *Server) getImage(w http.ResponseWriter, r *http.Request) {
	img, err := s.registry.GetImage(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, img)
}

// uploadImage takes the image bytes as the request body, with kind, name and source as query parameters.
func (s *Server) uploadImage(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	body := http.MaxBytesReader(w, r.Body, maxUpload)

	img, err := s.registry.Add(api.ImageKind(q.Get("kind")), q.Get("name"), q.Get("source"), body)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, img)
}

// importContainer builds a rootfs from a container filesystem tar stream in the request body. The name, source and
// image configuration (api.ContainerConfig as JSON) are query parameters.
func (s *Server) importContainer(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()

	var cfg api.ContainerConfig
	if c := q.Get("config"); c != "" {
		if err := json.Unmarshal([]byte(c), &cfg); err != nil {
			writeError(w, api.Invalidf("decode image config: %v", err))
			return
		}
	}

	body := http.MaxBytesReader(w, r.Body, maxUpload)

	img, err := s.registry.AddContainer(r.Context(), q.Get("name"), q.Get("source"), cfg, body)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, img)
}

func (s *Server) downloadImage(w http.ResponseWriter, r *http.Request) {
	var req api.DownloadRequest
	if !readJSON(w, r, &req) {
		return
	}

	u, err := url.Parse(req.URL)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") {
		writeError(w, api.Invalidf("image URL must be http or https"))
		return
	}

	img, err := s.registry.DownloadImage(r.Context(), req.Kind, req.Name, req.URL)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, img)
}

func (s *Server) removeImage(w http.ResponseWriter, r *http.Request) {
	if err := s.registry.RemoveImage(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	cat, err := s.registry.ListCatalog(r.Context())
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, cat)
}

func (s *Server) installFromCatalog(w http.ResponseWriter, r *http.Request) {
	var entry api.CatalogEntry
	if !readJSON(w, r, &entry) {
		return
	}

	img, err := s.registry.InstallFromCatalog(r.Context(), entry)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, img)
}

func (s *Server) storage(w http.ResponseWriter, r *http.Request) {
	st, err := s.sandboxes.Storage()
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, st)
}

func (s *Server) listSandboxes(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, http.StatusOK, s.sandboxes.List())
}

func (s *Server) launch(w http.ResponseWriter, r *http.Request) {
	var req api.LaunchRequest
	if !readJSON(w, r, &req) {
		return
	}

	// Sandboxes' MCP connections go to the service of the user who launched them, so that has to be known for
	// sandboxes that use MCP.
	owner, ok := peerUID(r)
	if !ok {
		owner = -1
	}

	sb, err := s.sandboxes.Launch(req, owner)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusCreated, sb)
}

func (s *Server) stop(w http.ResponseWriter, r *http.Request) {
	if err := s.sandboxes.Stop(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) start(w http.ResponseWriter, r *http.Request) {
	sb, err := s.sandboxes.Start(r.PathValue("id"))
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, sb)
}

// setNetwork replaces a sandbox's network allowlist with the api.Network in the request body.
func (s *Server) setNetwork(w http.ResponseWriter, r *http.Request) {
	var n api.Network
	if !readJSON(w, r, &n) {
		return
	}

	sb, err := s.sandboxes.SetNetwork(r.PathValue("id"), n)
	if err != nil {
		writeError(w, err)
		return
	}

	writeJSON(w, http.StatusOK, sb)
}

func (s *Server) destroy(w http.ResponseWriter, r *http.Request) {
	if err := s.sandboxes.Destroy(r.PathValue("id")); err != nil {
		writeError(w, err)
		return
	}

	w.WriteHeader(http.StatusNoContent)
}

// logHandler serves the end of one of a sandbox's logs as plain text. The tail query parameter sets how many bytes,
// up to 1 MiB.
func (s *Server) logHandler(read func(id string, limit int64) ([]byte, error)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		serveLog(w, r, read)
	}
}

func serveLog(w http.ResponseWriter, r *http.Request, read func(id string, limit int64) ([]byte, error)) {
	tail := int64(64 << 10)

	if t := r.URL.Query().Get("tail"); t != "" {
		n, err := strconv.ParseInt(t, 10, 64)
		if err != nil || n <= 0 {
			writeError(w, api.Invalidf("tail must be a positive number of bytes"))
			return
		}

		tail = min(n, 1<<20)
	}

	data, err := read(r.PathValue("id"), tail)
	if err != nil {
		writeError(w, err)
		return
	}

	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(data)
}

// shellPattern limits the shell a client may ask the guest for to plausible program names and paths.
var shellPattern = regexp.MustCompile(`^[A-Za-z0-9/._+-]{1,128}$`)

// termPattern limits the TERM a client may pass to the guest to plausible terminal names.
var termPattern = regexp.MustCompile(`^[A-Za-z0-9._+-]{1,64}$`)

// shell upgrades the connection to a stream to the shell the sbx rootfs serves on vsock. The terminal size, TERM and
// protocol version are query parameters and are sent to the guest before any input.
func (s *Server) shell(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.ShellProtocol) {
		writeError(w, api.Invalidf("shell requires an Upgrade: %s request", api.ShellProtocol))
		return
	}

	q := r.URL.Query()

	rows, rowsErr := strconv.ParseUint(q.Get("rows"), 10, 16)
	cols, colsErr := strconv.ParseUint(q.Get("cols"), 10, 16)
	if rowsErr != nil || colsErr != nil {
		writeError(w, api.Invalidf("rows and cols must be terminal dimensions"))
		return
	}

	term := q.Get("term")
	if !termPattern.MatchString(term) {
		term = "xterm-256color"
	}

	header := fmt.Sprintf("%d %d %s", rows, cols, term)

	// Framed input arrived with exec support, so guests that serve exec understand it. Older images keep raw input,
	// and the client learns which it got from the response.
	proto := 1
	if p, err := strconv.Atoi(q.Get("proto")); err == nil && p >= api.ShellFramed && s.guestServesExec(r) {
		proto = api.ShellFramed
		header += " " + strconv.Itoa(proto)

		// The shell the user prefers, which the guest uses if it has it. It follows the protocol version, which
		// older guests don't read past.
		if shell := q.Get("shell"); shellPattern.MatchString(shell) {
			header += " " + shell
		}
	}

	w.Header().Set(api.ShellProtoHeader, strconv.Itoa(proto))

	s.relay(w, r, api.ShellPort, api.ShellProtocol, header+"\n")
}

// guestServesExec reports whether a sandbox's init listens on the exec port, which tells sbx-init versions apart.
func (s *Server) guestServesExec(r *http.Request) bool {
	conn, err := s.sandboxes.DialGuest(r.Context(), r.PathValue("id"), api.ExecPort)
	if err != nil {
		return false
	}

	conn.Close()

	return true
}

// exec upgrades the connection to a stream to the command runner the sbx rootfs serves on vsock. The client sends
// the command itself after the upgrade.
func (s *Server) exec(w http.ResponseWriter, r *http.Request) {
	if !strings.EqualFold(r.Header.Get("Upgrade"), api.ExecProtocol) {
		writeError(w, api.Invalidf("exec requires an Upgrade: %s request", api.ExecProtocol))
		return
	}

	s.relay(w, r, api.ExecPort, api.ExecProtocol, "")
}

// relay connects to a guest vsock port, sends it header, upgrades the client's connection to protocol and copies
// bytes both ways until the guest ends the stream.
func (s *Server) relay(w http.ResponseWriter, r *http.Request, port uint32, protocol, header string) {
	guest, err := s.sandboxes.DialGuest(r.Context(), r.PathValue("id"), port)
	if err != nil {
		writeError(w, err)
		return
	}
	defer guest.Close()

	if header != "" {
		if _, err := io.WriteString(guest, header); err != nil {
			writeError(w, fmt.Errorf("connect to guest: %w", err))
			return
		}
	}

	client, buf, err := http.NewResponseController(w).Hijack()
	if err != nil {
		writeError(w, err)
		return
	}
	defer client.Close()

	// The server's timeouts don't apply to these streams, which stay open as long as the client wants.
	if err := client.SetDeadline(time.Time{}); err != nil {
		log.Printf("%s: clear deadline: %v", protocol, err)
		return
	}

	fmt.Fprintf(buf, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: %s\r\nConnection: Upgrade\r\n", protocol)

	for name, values := range w.Header() {
		for _, v := range values {
			fmt.Fprintf(buf, "%s: %s\r\n", name, v)
		}
	}

	fmt.Fprint(buf, "\r\n")

	if err := buf.Flush(); err != nil {
		return
	}

	// When the client's side ends, half-close the guest so it sees end of input. The guest ending its stream closes
	// both connections when this handler returns.
	go func() {
		io.Copy(guest, buf)

		if cw, ok := guest.(interface{ CloseWrite() error }); ok {
			cw.CloseWrite()
		}
	}()

	io.Copy(client, guest)
}

// streamEvents sends download progress as server-sent events until the client disconnects.
func (s *Server) streamEvents(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeError(w, errors.New("streaming not supported"))
		return
	}

	events, unsubscribe := s.events.Subscribe()
	defer unsubscribe()

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.WriteHeader(http.StatusOK)
	flusher.Flush()

	// Comments keep idle connections alive and let us notice clients that went away.
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			fmt.Fprint(w, ": ping\n\n")
		case p := <-events:
			data, err := json.Marshal(p)
			if err != nil {
				continue
			}

			fmt.Fprintf(w, "event: progress\ndata: %s\n\n", data)
		}

		flusher.Flush()
	}
}

func readJSON(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20))
	dec.DisallowUnknownFields()

	if err := dec.Decode(v); err != nil {
		writeError(w, api.Invalidf("decode request: %v", err))
		return false
	}

	return true
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)

	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Printf("write response: %v", err)
	}
}

func writeError(w http.ResponseWriter, err error) {
	status := http.StatusInternalServerError

	var maxBytes *http.MaxBytesError

	switch {
	case errors.Is(err, api.ErrNotFound):
		status = http.StatusNotFound
	case errors.Is(err, api.ErrInvalid):
		status = http.StatusBadRequest
	case errors.As(err, &maxBytes):
		status = http.StatusRequestEntityTooLarge
	default:
		log.Printf("request failed: %v", err)
	}

	writeJSON(w, status, api.Error{Error: strings.TrimSpace(err.Error())})
}
