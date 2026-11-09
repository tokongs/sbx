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

// Launch boots a sandbox.
func (c *Client) Launch(ctx context.Context, req LaunchRequest) (Sandbox, error) {
	var out Sandbox
	err := c.doJSON(ctx, http.MethodPost, "/v1/sandboxes", req, &out)

	return out, err
}

// Stop terminates a sandbox.
func (c *Client) Stop(ctx context.Context, id string) error {
	return c.do(ctx, http.MethodPost, "/v1/sandboxes/"+url.PathEscape(id)+"/stop", nil, nil, nil)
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

// Shell opens an interactive shell in a sandbox, sized rows by cols. The returned connection carries the terminal's
// raw bytes in both directions until the shell exits.
func (c *Client) Shell(ctx context.Context, id string, rows, cols uint16, term string) (io.ReadWriteCloser, error) {
	if c.socket == "" {
		return nil, errors.New("shell needs a client connected to the sbxd socket")
	}

	var d net.Dialer

	conn, err := d.DialContext(ctx, "unix", c.socket)
	if err != nil {
		return nil, c.wrapDialError(err)
	}

	q := url.Values{"rows": {strconv.Itoa(int(rows))}, "cols": {strconv.Itoa(int(cols))}, "term": {term}}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet,
		c.base+"/v1/sandboxes/"+url.PathEscape(id)+"/shell?"+q.Encode(), nil)
	if err != nil {
		conn.Close()
		return nil, err
	}

	req.Header.Set("Connection", "Upgrade")
	req.Header.Set("Upgrade", ShellProtocol)

	if err := req.Write(conn); err != nil {
		conn.Close()
		return nil, err
	}

	br := bufio.NewReader(conn)

	resp, err := http.ReadResponse(br, req)
	if err != nil {
		conn.Close()
		return nil, err
	}

	if resp.StatusCode != http.StatusSwitchingProtocols {
		defer conn.Close()
		defer resp.Body.Close()

		return nil, decodeError(resp)
	}

	return &upgradedConn{Conn: conn, r: br}, nil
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
