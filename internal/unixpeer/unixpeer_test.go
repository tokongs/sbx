package unixpeer

import (
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestUID(t *testing.T) {
	ln, err := net.Listen("unix", filepath.Join(t.TempDir(), "s.sock"))
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()

	accepted := make(chan net.Conn, 1)

	go func() {
		c, err := ln.Accept()
		if err == nil {
			accepted <- c
		}
	}()

	dialed, err := net.Dial("unix", ln.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	defer dialed.Close()

	server := <-accepted
	defer server.Close()

	// Both ends are this process, so both see this user.
	for _, c := range []net.Conn{dialed, server} {
		if uid, ok := UID(c); !ok || uid != os.Getuid() {
			t.Errorf("UID() = %d, %v; want %d", uid, ok, os.Getuid())
		}
	}

	tcp, _ := net.Pipe()
	defer tcp.Close()

	if _, ok := UID(tcp); ok {
		t.Error("UID() claimed to know the peer of a connection that isn't a unix socket")
	}
}
