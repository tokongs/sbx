package sandbox

import (
	"bufio"
	"encoding/json"
	"io"
	"net"
	"os"
	"strings"
	"testing"

	"github.com/tokongs/sbx/internal/api"
	"golang.org/x/sys/unix"
)

// socketPair returns two connected unix stream sockets, which can be half-closed like the real connections.
func socketPair(t *testing.T) (net.Conn, net.Conn) {
	t.Helper()

	fds, err := unix.Socketpair(unix.AF_UNIX, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		t.Fatal(err)
	}

	conns := make([]net.Conn, 2)

	for i, fd := range fds {
		f := os.NewFile(uintptr(fd), "socketpair")

		c, err := net.FileConn(f)
		f.Close()

		if err != nil {
			t.Fatal(err)
		}

		t.Cleanup(func() { c.Close() })
		conns[i] = c
	}

	return conns[0], conns[1]
}

func TestValidateMCP(t *testing.T) {
	got, err := validateMCP([]string{"github", "linear", "github"}, 1000)
	if err != nil || strings.Join(got, ",") != "github,linear" {
		t.Errorf("validateMCP() = %q, %v; want github,linear", got, err)
	}

	if got, err := validateMCP(nil, -1); err != nil || got != nil {
		t.Errorf("validateMCP(nil, -1) = %q, %v; want nothing, since no owner is needed", got, err)
	}

	if _, err := validateMCP([]string{"github"}, -1); err == nil {
		t.Error("validateMCP() accepted servers without knowing who launched the sandbox")
	}

	for _, bad := range []string{"", "GitHub", "../x", "a b", "-x", strings.Repeat("a", 64)} {
		if _, err := validateMCP([]string{bad}, 1000); err == nil {
			t.Errorf("validateMCP() accepted %q", bad)
		}
	}
}

func TestRelayMCP(t *testing.T) {
	sb := api.Sandbox{ID: "vm-0123456789ab", Name: "proj", MCP: []string{"github"}, OwnerUID: 1000}

	t.Run("relays an offered server", func(t *testing.T) {
		guest, guestHost := socketPair(t)
		service, serviceHost := socketPair(t)

		done := make(chan struct{})

		go func() {
			relayMCP(guestHost, sb, func() (net.Conn, error) { return serviceHost, nil })
			close(done)
		}()

		io.WriteString(guest, "github\n")

		r := bufio.NewReader(service)

		line, err := r.ReadString('\n')
		if err != nil {
			t.Fatal(err)
		}

		var h api.MCPHeader
		if err := json.Unmarshal([]byte(line), &h); err != nil {
			t.Fatal(err)
		}

		if h != (api.MCPHeader{SandboxID: sb.ID, SandboxName: "proj", Server: "github"}) {
			t.Errorf("header = %+v", h)
		}

		// The service answers, and the server's stdio follows in both directions.
		io.WriteString(service, "ok\nfrom server")
		service.(*net.UnixConn).CloseWrite()

		io.WriteString(guest, "from guest")
		guest.(*net.UnixConn).CloseWrite()

		fromService, err := io.ReadAll(guest)
		if err != nil || string(fromService) != "ok\nfrom server" {
			t.Errorf("guest got %q, %v", fromService, err)
		}

		fromGuest, err := io.ReadAll(r)
		if err != nil || string(fromGuest) != "from guest" {
			t.Errorf("service got %q, %v", fromGuest, err)
		}

		<-done
	})

	t.Run("refuses a server the sandbox wasn't offered", func(t *testing.T) {
		guest, guestHost := socketPair(t)

		go relayMCP(guestHost, sb, func() (net.Conn, error) {
			t.Error("connected to the MCP service for a server the sandbox wasn't offered")
			return nil, io.EOF
		})

		io.WriteString(guest, "linear\n")

		reply, err := io.ReadAll(guest)
		if err != nil || !strings.HasPrefix(string(reply), "error ") {
			t.Errorf("guest got %q, %v; want an error", reply, err)
		}
	})

	t.Run("reports a service that isn't running", func(t *testing.T) {
		guest, guestHost := socketPair(t)

		go relayMCP(guestHost, sb, func() (net.Conn, error) { return nil, io.ErrUnexpectedEOF })

		io.WriteString(guest, "github\n")

		reply, _ := io.ReadAll(guest)
		if !strings.HasPrefix(string(reply), "error server github: ") {
			t.Errorf("guest got %q; want an error", reply)
		}
	})
}

func TestReadMCPLineStopsAtNewline(t *testing.T) {
	r := strings.NewReader("github\nrest")

	name, err := readMCPLine(r)
	if err != nil || name != "github" {
		t.Fatalf("readMCPLine() = %q, %v", name, err)
	}

	if rest, _ := io.ReadAll(r); string(rest) != "rest" {
		t.Errorf("readMCPLine() consumed past the newline; left %q", rest)
	}

	if _, err := readMCPLine(strings.NewReader(strings.Repeat("a", 100))); err == nil {
		t.Error("readMCPLine() accepted an overlong line")
	}
}

func TestDialMCPServiceChecksTheUser(t *testing.T) {
	// No service runs for this UID, so the error should say how to start one.
	_, err := dialMCPService(1 << 30)
	if err == nil || !strings.Contains(err.Error(), "systemctl --user enable --now sbx-mcp") {
		t.Errorf("dialMCPService() = %v; want advice on starting the service", err)
	}
}
