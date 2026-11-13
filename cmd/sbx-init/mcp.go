package main

import (
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tokongs/sbx/internal/api"
	"golang.org/x/sys/unix"
)

const mcpUsage = "usage: sbx-init mcp <server>"

// mcpMain runs "sbx-init mcp <server>", which coding agents in the guest start as a stdio MCP server. It connects
// its stdin and stdout to the server of that name, which runs on the host as the user who launched the sandbox. It
// returns the exit status.
func mcpMain(args []string) int {
	if len(args) != 1 || !api.ValidMCPName(args[0]) {
		fmt.Fprintln(os.Stderr, mcpUsage)
		return 2
	}

	conn, err := dialHostVsock(api.MCPPort)
	if err != nil {
		fmt.Fprintf(os.Stderr, "sbx-init mcp: connect to the host: %v (was this sandbox offered MCP servers?)\n", err)
		return 1
	}
	defer conn.Close()

	closeWrite := func() { unix.Shutdown(int(conn.Fd()), unix.SHUT_WR) }

	if err := bridgeMCP(conn, closeWrite, args[0], os.Stdin, os.Stdout); err != nil {
		fmt.Fprintf(os.Stderr, "sbx-init mcp: %s: %v\n", args[0], err)
		return 1
	}

	return 0
}

// dialHostVsock connects to a vsock port on the host.
func dialHostVsock(port uint32) (*os.File, error) {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}

	if err := unix.Connect(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_HOST, Port: port}); err != nil {
		unix.Close(fd)
		return nil, err
	}

	return os.NewFile(uintptr(fd), "vsock"), nil
}

// bridgeMCP asks the host for an MCP server and relays stdin to it and its output to stdout until it exits.
func bridgeMCP(conn io.ReadWriter, closeWrite func(), name string, stdin io.Reader, stdout io.Writer) error {
	if _, err := fmt.Fprintf(conn, "%s\n", name); err != nil {
		return err
	}

	reply, err := readLine(conn, 1024)
	if err != nil {
		return fmt.Errorf("read the host's answer: %w", err)
	}

	if msg, ok := strings.CutPrefix(reply, "error "); ok {
		return errors.New(msg)
	}

	if reply != "ok" {
		return fmt.Errorf("unexpected answer from the host: %q", reply)
	}

	go func() {
		io.Copy(conn, stdin)
		closeWrite()
	}()

	// The server's output ends when it exits.
	_, err = io.Copy(stdout, conn)

	return err
}
