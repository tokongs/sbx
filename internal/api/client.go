package api

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"syscall"
)

// Client talks to sbxd.
type Client struct {
	base   string
	socket string
	hc     *http.Client
}

// NewClient returns a client for the sbxd listening on the given unix socket.
func NewClient(socket string) *Client {
	dialer := &net.Dialer{}
	transport := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return dialer.DialContext(ctx, "unix", socket)
		},
	}

	// No overall timeout: installing a rootfs can take minutes. Callers bound requests with their context.
	return &Client{base: "http://sbxd", socket: socket, hc: &http.Client{Transport: transport}}
}

// NewHTTPClient returns a client for an sbxd API served at base, for tests.
func NewHTTPClient(base string, hc *http.Client) *Client {
	return &Client{base: strings.TrimSuffix(base, "/"), hc: hc}
}

// ListImages lists images of the given kind, or all images if kind is empty.
func (c *Client) ListImages(ctx context.Context, kind ImageKind) ([]Image, error) {
	var out []Image
	err := c.do(ctx, http.MethodGet, "/v1/images", url.Values{"kind": {string(kind)}}, nil, &out)

	return out, err
}

// GetImage returns one image.
func (c *Client) GetImage(ctx context.Context, id string) (Image, error) {
	var out Image
	err := c.do(ctx, http.MethodGet, "/v1/images/"+url.PathEscape(id), nil, nil, &out)

	return out, err
}

// UploadImage streams an image's contents to the daemon.
func (c *Client) UploadImage(ctx context.Context, kind ImageKind, name, source string, r io.Reader) (Image, error) {
	q := url.Values{"kind": {string(kind)}, "name": {name}, "source": {source}}

	var out Image
	err := c.do(ctx, http.MethodPost, "/v1/images", q, r, &out)

	return out, err
}

// ImportContainer streams a container's filesystem, as written by "docker export", to the daemon, which builds a
// rootfs from it that boots with sbx-init and applies cfg to shells.
func (c *Client) ImportContainer(
	ctx context.Context, name, source string, cfg ContainerConfig, r io.Reader,
) (Image, error) {
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return Image{}, err
	}

	q := url.Values{"name": {name}, "source": {source}, "config": {string(cfgJSON)}}

	var out Image
	err = c.do(ctx, http.MethodPost, "/v1/images/container", q, r, &out)

	return out, err
}

// DownloadImage asks the daemon to download an image.
func (c *Client) DownloadImage(ctx context.Context, req DownloadRequest) (Image, error) {
	var out Image
	err := c.doJSON(ctx, http.MethodPost, "/v1/images/download", req, &out)

	return out, err
}

// RemoveImage deletes an image.
func (c *Client) RemoveImage(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/images/"+url.PathEscape(id), nil, nil, nil)
}

// Catalog lists the Firecracker CI images available to the daemon.
func (c *Client) Catalog(ctx context.Context) (Catalog, error) {
	var out Catalog
	err := c.do(ctx, http.MethodGet, "/v1/catalog", nil, nil, &out)

	return out, err
}

// InstallFromCatalog installs a Firecracker CI image.
func (c *Client) InstallFromCatalog(ctx context.Context, entry CatalogEntry) (Image, error) {
	var out Image
	err := c.doJSON(ctx, http.MethodPost, "/v1/catalog/install", entry, &out)

	return out, err
}

// ListSandboxes lists all sandboxes.
func (c *Client) ListSandboxes(ctx context.Context) ([]Sandbox, error) {
	var out []Sandbox
	err := c.do(ctx, http.MethodGet, "/v1/sandboxes", nil, nil, &out)

	return out, err
}

// Storage reports the free space where sbxd keeps images and sandboxes.
func (c *Client) Storage(ctx context.Context) (Storage, error) {
	var out Storage
	err := c.do(ctx, http.MethodGet, "/v1/storage", nil, nil, &out)

	return out, err
}

// Launch boots a sandbox.
func (c *Client) Launch(ctx context.Context, req LaunchRequest) (Sandbox, error) {
	var out Sandbox
	err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes", req, &out)

	return out, err
}

// Stop shuts a sandbox down and returns once it has stopped. Its disk is kept, so it can be started again.
func (c *Client) Stop(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/stop", nil, nil, nil)
}

// Start boots a stopped sandbox again from its disk.
func (c *Client) Start(ctx context.Context, id string) (Sandbox, error) {
	var out Sandbox
	err := c.do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/start", nil, nil, &out)

	return out, err
}

// SetNetwork replaces a sandbox's network allowlist. A running sandbox gets it at once, without restarting; a stopped
// one when it starts. A sandbox started without network access has no network device, so it must be stopped to give
// it some.
func (c *Client) SetNetwork(ctx context.Context, id string, n Network) (Sandbox, error) {
	var out Sandbox
	err := c.doJSON(ctx, http.MethodPut, "/v1/sandboxes/"+url.PathEscape(id)+"/network", n, &out)

	return out, err
}

// Destroy stops a sandbox if it is running and deletes it with its disk.
func (c *Client) Destroy(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodDelete, "/v1/sandboxes/"+url.PathEscape(id), nil, nil, nil)
}

// Console returns up to the last tail bytes of a sandbox's console log.
func (c *Client) Console(ctx context.Context, id string, tail int) (string, error) {
	return c.sandboxLog(ctx, id, "console", tail)
}

// NetworkLog returns up to the last tail bytes of the log of names a sandbox's DNS resolver allowed or refused.
func (c *Client) NetworkLog(ctx context.Context, id string, tail int) (string, error) {
	return c.sandboxLog(ctx, id, "network", tail)
}

func (c *Client) sandboxLog(ctx context.Context, id, name string, tail int) (string, error) {
	u := c.base + "/v1/sandboxes/" + url.PathEscape(id) + "/" + name + "?tail=" + strconv.Itoa(tail)

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return "", err
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return "", c.wrapDialError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", decodeError(resp)
	}

	data, err := io.ReadAll(resp.Body)

	return string(data), err
}

// ShellConn is a connection to a sandbox shell. Reads return the terminal's raw output until the shell exits.
type ShellConn struct {
	io.ReadWriteCloser

	// Framed reports whether the guest takes input as frames (see WriteFrame): FrameStdin for input and FrameResize
	// to resize the terminal. Shells in images built before framing take raw input and can't be resized.
	Framed bool
}

// Shell opens an interactive shell in a sandbox, sized rows by cols. shell names the shell to run, such as "zsh";
// the guest falls back to the user's login shell if it doesn't have it, and empty means the login shell.
func (c *Client) Shell(ctx context.Context, id string, rows, cols uint16, term, shell string) (*ShellConn, error) {
	q := url.Values{
		"rows":  {strconv.Itoa(int(rows))},
		"cols":  {strconv.Itoa(int(cols))},
		"term":  {term},
		"proto": {strconv.Itoa(ShellFramed)},
	}

	if shell != "" {
		q.Set("shell", shell)
	}

	conn, hdr, err := c.upgrade(ctx, "/v1/sandboxes/"+url.PathEscape(id)+"/shell", q, ShellProtocol)
	if err != nil {
		return nil, err
	}

	return &ShellConn{ReadWriteCloser: conn, Framed: hdr.Get(ShellProtoHeader) == strconv.Itoa(ShellFramed)}, nil
}

// Exec starts a command in a sandbox. The returned connection carries frames (see WriteFrame): FrameStdin from the
// caller, FrameStdout, FrameStderr and finally FrameExit from the guest. Use RunExec for the common case.
func (c *Client) Exec(ctx context.Context, id string, req ExecRequest) (io.ReadWriteCloser, error) {
	if len(req.Args) == 0 {
		return nil, errors.New("exec needs a command")
	}

	conn, _, err := c.upgrade(ctx, "/v1/sandboxes/"+url.PathEscape(id)+"/exec", nil, ExecProtocol)
	if err != nil {
		return nil, err
	}

	line, err := json.Marshal(req)
	if err != nil {
		conn.Close()
		return nil, err
	}

	if _, err := conn.Write(append(line, '\n')); err != nil {
		conn.Close()
		return nil, err
	}

	return conn, nil
}

// RunExec runs a command in a sandbox with the given standard streams and returns its exit status. A nil stdin
// gives the command an empty one.
func (c *Client) RunExec(
	ctx context.Context, id string, req ExecRequest, stdin io.Reader, stdout, stderr io.Writer,
) (int, error) {
	conn, err := c.Exec(ctx, id, req)
	if err != nil {
		return -1, err
	}
	defer conn.Close()

	go func() {
		if stdin != nil {
			io.Copy(FrameWriter{W: conn, Type: FrameStdin}, stdin)
		}

		WriteFrame(conn, FrameStdin, nil)
	}()

	// Closing the connection when ctx ends unblocks the read below.
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	for {
		typ, payload, err := ReadFrame(conn)
		if err != nil {
			if ctx.Err() != nil {
				return -1, ctx.Err()
			}

			return -1, fmt.Errorf("exec: %w", err)
		}

		switch typ {
		case FrameStdout:
			if _, err := stdout.Write(payload); err != nil {
				return -1, err
			}
		case FrameStderr:
			if _, err := stderr.Write(payload); err != nil {
				return -1, err
			}
		case FrameExit:
			return ParseExit(payload)
		}
	}
}

// upgrade sends an HTTP upgrade request to protocol and returns the raw connection and the response's headers once
// sbxd switched to it.
func (c *Client) upgrade(
	ctx context.Context, path string, q url.Values, protocol string,
) (io.ReadWriteCloser, http.Header, error) {
	if c.socket == "" {
		return nil, nil, errors.New("this needs a client connected to the sbxd socket")
	}

	var d net.Dialer

	conn, err := d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, nil, c.wrapDialError(err)
	}

	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}

	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", protocol)

	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, nil, err
	}

	br := bufio.NewReader(conn)

	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, nil, err
	}

	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		defer resp.Body.Close()

		return nil, nil, decodeError(resp)
	}

	return &upgradedConn{Conn: conn, r: br}, resp.Header, nil
}

// upgradedConn reads through the buffered reader the HTTP response was parsed with, which may already hold the
// first bytes of the stream.
type upgradedConn struct {
	net.Conn
	r *bufio.Reader
}

func (c *upgradedConn) Read(p []byte) (int, error) {
	return c.r.Read(p)
}

// WatchProgress calls fn for every download progress event until ctx is done or the stream breaks.
func (c *Client) WatchProgress(ctx context.Context, fn func(DownloadProgress)) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, c.base+"/v1/events", nil)
	if err != nil {
		return err
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return c.wrapDialError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return decodeError(resp)
	}

	var event, data string

	sc := bufio.NewScanner(resp.Body)
	for sc.Scan() {
		line := sc.Text()

		switch {
		case line == "":
			if event == "progress" && data != "" {
				var p DownloadProgress
				if err := json.Unmarshal([]byte(data), &p); err == nil {
					fn(p)
				}
			}

			event, data = "", ""
		case strings.HasPrefix(line, "event: "):
			event = strings.TrimPrefix(line, "event: ")
		case strings.HasPrefix(line, "data: "):
			data += strings.TrimPrefix(line, "data: ")
		}
	}

	if err := ctx.Err(); err != nil {
		return err
	}

	if err := sc.Err(); err != nil {
		return err
	}

	return io.ErrUnexpectedEOF
}

func (c *Client) doJSON(ctx context.Context, method, path string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}

	return c.do(ctx, method, path, nil, bytes.NewReader(body), out)
}

func (c *Client) do(ctx context.Context, method, path string, q url.Values, body io.Reader, out any) error {
	u := c.base + path
	if len(q) > 0 {
		u += "?" + q.Encode()
	}

	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}

	resp, err := c.hc.Do(req)
	if err != nil {
		return c.wrapDialError(err)
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 300 {
		return decodeError(resp)
	}

	if out == nil {
		return nil
	}

	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("decode %s %s response: %w", method, path, err)
	}

	return nil
}

// wrapDialError explains the common reasons the socket can't be reached.
func (c *Client) wrapDialError(err error) error {
	switch {
	case c.socket == "":
		return err
	case errors.Is(err, syscall.ENOENT), errors.Is(err, syscall.ECONNREFUSED):
		return fmt.Errorf("sbxd is not running (no daemon at %s)", c.socket)
	case errors.Is(err, syscall.EACCES):
		return fmt.Errorf("permission denied on %s: add your user to the sbx group and log in again", c.socket)
	}

	return err
}

func decodeError(resp *http.Response) error {
	var e Error
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&e); err != nil || e.Error == "" {
		e.Error = resp.Status
	}

	return &RemoteError{Status: resp.StatusCode, Message: e.Error}
}
