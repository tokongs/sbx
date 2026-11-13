package main

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tokongs/sbx/internal/api"
)

// startMCPService runs serveMCP on a socket in a temporary directory with the given servers, until the test ends.
func startMCPService(t *testing.T, servers map[string]mcpServer) string {
	t.Helper()

	path := filepath.Join(t.TempDir(), "sbx", "mcp.sock")

	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)

	go func() {
		done <- serveMCP(ctx, path, func() (userConfig, error) {
			return userConfig{MCP: servers, path: "config.toml"}, nil
		})
	}()

	t.Cleanup(func() {
		cancel()

		if err := <-done; err != nil {
			t.Errorf("serveMCP() = %v", err)
		}
	})

	// Wait for it to listen.
	for range 100 {
		if c, err := net.Dial("unix", path); err == nil {
			c.Close()
			return path
		}

		time.Sleep(10 * time.Millisecond)
	}

	t.Fatal("serveMCP didn't start listening")

	return ""
}

// requestMCP connects to the service as sbxd does and returns the connection and its answer line.
func requestMCP(t *testing.T, path, server string) (*net.UnixConn, *bufio.Reader, string) {
	t.Helper()

	c, err := net.Dial("unix", path)
	if err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() { c.Close() })

	header, _ := json.Marshal(api.MCPHeader{SandboxID: "vm-0123456789ab", SandboxName: "proj", Server: server})
	fmt.Fprintf(c, "%s\n", header)

	r := bufio.NewReader(c)

	answer, err := r.ReadString('\n')
	if err != nil {
		t.Fatalf("read answer: %v", err)
	}

	return c.(*net.UnixConn), r, strings.TrimSuffix(answer, "\n")
}

func TestServeMCP(t *testing.T) {
	path := startMCPService(t, map[string]mcpServer{
		"echo":     {Command: []string{"sh", "-c", `echo "$SBX_SANDBOX $SBX_SANDBOX_ID"; echo noise >&2; exec cat`}},
		"stubborn": {Command: []string{"sh", "-c", `trap "" TERM; echo ready; sleep 60`}},
		"missing":  {Command: []string{"/nonexistent/server"}},
	})

	t.Run("relays the server's stdio", func(t *testing.T) {
		c, r, answer := requestMCP(t, path, "echo")
		if answer != "ok" {
			t.Fatalf("answer = %q; want ok", answer)
		}

		io.WriteString(c, "request")
		c.CloseWrite()

		out, err := io.ReadAll(r)
		if err != nil || string(out) != "proj vm-0123456789ab\nrequest" {
			t.Errorf("got %q, %v; want the sandbox's name and ID, then the echoed request", out, err)
		}
	})

	t.Run("refuses servers it doesn't define", func(t *testing.T) {
		_, _, answer := requestMCP(t, path, "linear")
		if !strings.HasPrefix(answer, `error no MCP server named "linear"`) {
			t.Errorf("answer = %q; want an error", answer)
		}
	})

	t.Run("reports a server that can't start", func(t *testing.T) {
		_, _, answer := requestMCP(t, path, "missing")
		if !strings.HasPrefix(answer, "error ") {
			t.Errorf("answer = %q; want an error", answer)
		}
	})

	t.Run("kills a server that outlives its sandbox's connection", func(t *testing.T) {
		old := mcpStopGrace
		mcpStopGrace = 100 * time.Millisecond

		t.Cleanup(func() { mcpStopGrace = old })

		c, r, answer := requestMCP(t, path, "stubborn")
		if answer != "ok" {
			t.Fatalf("answer = %q; want ok", answer)
		}

		if line, _ := r.ReadString('\n'); line != "ready\n" {
			t.Fatalf("got %q; want the server running", line)
		}

		c.CloseWrite()

		ended := make(chan struct{})

		go func() {
			io.ReadAll(r)
			close(ended)
		}()

		select {
		case <-ended:
		case <-time.After(5 * time.Second):
			t.Fatal("the server kept running after the sandbox hung up")
		}
	})
}

func TestCheckMCPServers(t *testing.T) {
	user := userConfig{MCP: map[string]mcpServer{"github": {Command: []string{"github-mcp-server", "stdio"}}}}

	if err := checkMCPServers(user, []string{"github"}); err != nil {
		t.Errorf("checkMCPServers() = %v", err)
	}

	if err := checkMCPServers(user, []string{"linear"}); err == nil || !strings.Contains(err.Error(), "[mcp.linear]") {
		t.Errorf("checkMCPServers() = %v; want advice on defining the server", err)
	}

	if err := checkMCPServers(user, []string{"Bad Name"}); err == nil {
		t.Error("checkMCPServers() accepted an invalid name")
	}
}

func TestSplitList(t *testing.T) {
	if got := splitList(" github, ,linear,"); !slices.Equal(got, []string{"github", "linear"}) {
		t.Errorf("splitList() = %q", got)
	}

	if got := splitList(""); got != nil {
		t.Errorf("splitList(\"\") = %q; want nothing", got)
	}
}

func TestSandboxInfoListsMCPServers(t *testing.T) {
	got := sandboxInfo(api.Sandbox{ID: "vm-abc", MCP: []string{"github"}})

	for _, want := range []string{"## MCP servers", "- `github`", api.SbxInit + " mcp <name>"} {
		if !strings.Contains(got, want) {
			t.Errorf("sandboxInfo() doesn't contain %q:\n%s", want, got)
		}
	}

	if strings.Contains(sandboxInfo(api.Sandbox{ID: "vm-abc"}), "MCP") {
		t.Error("sandboxInfo() mentions MCP for a sandbox without servers")
	}
}
