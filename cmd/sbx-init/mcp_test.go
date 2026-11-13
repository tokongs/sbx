package main

import (
	"bufio"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"golang.org/x/sys/unix"
)

// unixPair returns two connected unix stream sockets, which can be half-closed like a vsock connection.
func unixPair(t *testing.T) (*net.UnixConn, *net.UnixConn) {
	t.Helper()

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	var conns [2]*net.UnixConn

	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")

		c, err := net.FileConn(f)
		f.Close()

		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { c.Close() })
		conns[i] = c.(*net.UnixConn)
	}

	return conns[0], conns[1]
}

func TestBridgeMCP(t *testing.T) {
	t.Run("relays stdio once the host is ready", func(t *testing.T) {
		guest, host := unixPair(t)

		var stdout strings.Builder

		done := make(chan error, 1)

		go func() {
			done <- bridgeMCP(guest, func() { guest.CloseWrite() }, "github", strings.NewReader("request"), &stdout)
		}()

		r := bufio.NewReader(host)

		if name, err := r.ReadString('\n'); err != nil || name != "github\n" {
			t.Fatalf("host got %q, %v; want the server's name", name, err)
		}

		io.WriteString(host, "ok\nresponse")
		host.CloseWrite()

		// Stdin reaches the host and ends there when it does.
		if got, err := io.ReadAll(r); err != nil || string(got) != "request" {
			t.Errorf("host got %q, %v; want stdin", got, err)
		}

		if err := <-done; err != nil {
			t.Fatalf("bridgeMCP() = %v", err)
		}

		if stdout.String() != "response" {
			t.Errorf("stdout = %q; want the server's output", stdout.String())
		}
	})

	t.Run("reports the host's refusal", func(t *testing.T) {
		guest, host := unixPair(t)

		go func() {
			bufio.NewReader(host).ReadString('\n')
			io.WriteString(host, "error this sandbox wasn't offered an MCP server named \"github\"\n")
			host.Close()
		}()

		var stdout strings.Builder

		err := bridgeMCP(guest, func() {}, "github", strings.NewReader(""), &stdout)
		if err == nil || !strings.Contains(err.Error(), "wasn't offered") {
			t.Errorf("bridgeMCP() = %v; want the host's reason", err)
		}

		if stdout.Len() > 0 {
			t.Errorf("stdout = %q; want nothing before the host is ready", stdout.String())
		}
	})
}
