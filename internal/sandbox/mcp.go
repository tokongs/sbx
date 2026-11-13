package sandbox

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/unixpeer"
)

const (
	// mcpRequestTimeout bounds how long a guest may take to name the server it wants, and the MCP service to answer.
	mcpRequestTimeout = 10 * time.Second

	// maxMCPConns bounds a sandbox's open MCP connections, each of which runs a server on the host.
	maxMCPConns = 16
)

// validateMCP checks the MCP servers a launch asks for, and returns them without duplicates.
func validateMCP(names []string, owner int) ([]string, error) {
	if len(names) == 0 {
		return nil, nil
	}

	if owner < 0 {
		return nil, api.Invalidf("sbxd can't tell which user is launching the sandbox, which MCP servers need")
	}

	var out []string

	for _, n := range names {
		if !api.ValidMCPName(n) {
			return nil, api.Invalidf("invalid MCP server name %q: use lowercase letters, digits, '_' and '-'", n)
		}

		if !slices.Contains(out, n) {
			out = append(out, n)
		}
	}

	return out, nil
}

// mcpRelay forwards a running sandbox's MCP connections from its guest to its owner's MCP service.
type mcpRelay struct {
	ln    net.Listener
	conns chan struct{}

	mu   sync.Mutex
	open map[net.Conn]bool
}

// startMCP starts relaying a running sandbox's MCP connections, if it was offered any servers. Firecracker forwards
// a guest's connection to host vsock port P to the unix socket at its vsock path with "_P" appended, in the jail.
func (s *Manager) startMCP(sb api.Sandbox) error {
	if len(sb.MCP) == 0 {
		return nil
	}

	path := filepath.Join(chrootDir(sb.ID), vsockPath+"_"+strconv.Itoa(api.MCPPort))

	// One may be left from before sbxd restarted.
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove old MCP socket: %w", err)
	}

	ln, err := net.Listen("unix", path)
	if err != nil {
		return fmt.Errorf("listen for MCP connections: %w", err)
	}

	// Firecracker runs as the jail's user, and needs to write to the socket to connect.
	if err := os.Chown(path, JailerUID, JailerGID); err != nil {
		ln.Close()
		return fmt.Errorf("chown MCP socket: %w", err)
	}

	r := &mcpRelay{ln: ln, conns: make(chan struct{}, maxMCPConns), open: map[net.Conn]bool{}}

	s.mu.Lock()
	if old := s.mcp[sb.ID]; old != nil {
		old.close()
	}

	s.mcp[sb.ID] = r
	s.mu.Unlock()

	go r.serve(sb, func() (net.Conn, error) { return dialMCPService(sb.OwnerUID) })

	return nil
}

// stopMCP stops relaying a sandbox's MCP connections and closes the open ones.
func (s *Manager) stopMCP(id string) {
	s.mu.Lock()
	r := s.mcp[id]
	delete(s.mcp, id)
	s.mu.Unlock()

	if r != nil {
		r.close()
	}
}

func (r *mcpRelay) close() {
	r.ln.Close()

	r.mu.Lock()
	defer r.mu.Unlock()

	for c := range r.open {
		c.Close()
	}
}

func (r *mcpRelay) track(c net.Conn, open bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if open {
		r.open[c] = true
	} else {
		delete(r.open, c)
	}
}

func (r *mcpRelay) serve(sb api.Sandbox, dial func() (net.Conn, error)) {
	for {
		guest, err := r.ln.Accept()
		if err != nil {
			return
		}

		select {
		case r.conns <- struct{}{}:
		default:
			fmt.Fprintf(guest, "error too many MCP connections; at most %d may be open\n", maxMCPConns)
			guest.Close()

			continue
		}

		go func() {
			defer func() { <-r.conns }()

			r.track(guest, true)
			defer r.track(guest, false)

			relayMCP(guest, sb, dial)
		}()
	}
}

// relayMCP serves one MCP connection from a guest: it reads the server the guest asks for, checks the sandbox may
// use it, and connects the guest to the owner's MCP service, which runs the server and answers the guest.
func relayMCP(guest net.Conn, sb api.Sandbox, dial func() (net.Conn, error)) {
	defer guest.Close()

	fail := func(format string, args ...any) {
		msg := fmt.Sprintf(format, args...)
		log.Printf("sandbox %s: MCP: %s", sb.ID, msg)
		fmt.Fprintf(guest, "error %s\n", msg)
	}

	guest.SetDeadline(time.Now().Add(mcpRequestTimeout))

	name, err := readMCPLine(guest)
	if err != nil {
		log.Printf("sandbox %s: MCP: read request: %v", sb.ID, err)
		return
	}

	if !slices.Contains(sb.MCP, name) {
		fail("this sandbox wasn't offered an MCP server named %q", name)
		return
	}

	service, err := dial()
	if err != nil {
		fail("server %s: %v", name, err)
		return
	}
	defer service.Close()

	header, err := json.Marshal(api.MCPHeader{SandboxID: sb.ID, SandboxName: sb.Name, Server: name})
	if err != nil {
		fail("server %s: %v", name, err)
		return
	}

	if _, err := fmt.Fprintf(service, "%s\n", header); err != nil {
		fail("server %s: send request to the MCP service: %v", name, err)
		return
	}

	guest.SetDeadline(time.Time{})

	// The service answers the guest itself, then the server's stdio follows.
	done := make(chan struct{})

	go func() {
		io.Copy(guest, service)
		closeWrite(guest)
		close(done)
	}()

	io.Copy(service, guest)
	closeWrite(service)
	<-done
}

// dialMCPService connects to the MCP service of the user with the given UID, and checks that it runs as that user,
// so no other user can stand in for it.
func dialMCPService(uid int) (net.Conn, error) {
	path := api.MCPSocket(uid)

	c, err := net.DialTimeout("unix", path, mcpRequestTimeout)
	if err != nil {
		return nil, fmt.Errorf("the MCP service of the user who launched the sandbox isn't running (%w); "+
			"start it with: systemctl --user enable --now sbx-mcp", err)
	}

	if got, ok := unixpeer.UID(c); !ok || got != uid {
		c.Close()
		return nil, fmt.Errorf("%s isn't served by user %d", path, uid)
	}

	return c, nil
}

// readMCPLine reads a server name terminated by a newline, one byte at a time so nothing after it is consumed.
func readMCPLine(r io.Reader) (string, error) {
	var buf []byte

	b := make([]byte, 1)

	for len(buf) <= 64 {
		if _, err := io.ReadFull(r, b); err != nil {
			return "", err
		}

		if b[0] == '\n' {
			return string(buf), nil
		}

		buf = append(buf, b[0])
	}

	return "", errors.New("request too long")
}

func closeWrite(c net.Conn) {
	if cw, ok := c.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}
}
