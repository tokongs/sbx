package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/unixpeer"
	"golang.org/x/sys/unix"
)

// mcpHeaderTimeout bounds how long sbxd may take to say which sandbox and server a connection is for.
const mcpHeaderTimeout = 10 * time.Second

// mcpStopGrace is how long a server may keep running after its sandbox hangs up before it is killed. Tests shorten
// it.
var mcpStopGrace = 5 * time.Second

const mcpUsage = `usage: mcp serve

Runs the MCP servers defined in ~/.config/sbx/config.toml for sandboxes that ask for them, as you, until stopped.
sbxd forwards sandboxes' connections to it; each connection gets its own server process. Run it as a systemd user
service: systemctl --user enable --now sbx-mcp`

// mcpCmd handles "sbxctl mcp".
func mcpCmd(ctx context.Context, args []string) error {
	if len(args) != 1 || args[0] != "serve" {
		return errors.New(mcpUsage)
	}

	// The journal timestamps the service's log.
	log.SetFlags(0)

	// systemd stops the service with SIGTERM; stop the servers it runs too.
	ctx, stop := signal.NotifyContext(ctx, unix.SIGTERM)
	defer stop()

	return serveMCP(ctx, api.MCPSocket(os.Getuid()), loadUserConfig)
}

// serveMCP listens for sbxd's MCP connections on path until ctx is done. It reads the user's config for each
// connection, so changes to servers apply without restarting it.
func serveMCP(ctx context.Context, path string, config func() (userConfig, error)) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}

	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("remove old socket: %w", err)
	}

	// Only this user and root, which sbxd runs as, may connect.
	oldMask := syscall.Umask(0o177)
	ln, err := net.Listen("unix", path)
	syscall.Umask(oldMask)

	if err != nil {
		return err
	}

	go func() {
		<-ctx.Done()
		ln.Close()
	}()

	log.Printf("serving MCP servers to sandboxes on %s", path)

	var wg sync.WaitGroup
	defer wg.Wait()

	for {
		conn, err := ln.Accept()
		if err != nil {
			if ctx.Err() != nil {
				return nil
			}

			return err
		}

		wg.Add(1)

		go func() {
			defer wg.Done()
			handleMCPConn(ctx, conn, config)
		}()
	}
}

// handleMCPConn runs the server a sandbox asked for and connects it to the sandbox until either ends.
func handleMCPConn(ctx context.Context, conn net.Conn, config func() (userConfig, error)) {
	defer conn.Close()

	// The socket's permissions already keep others out; this makes sure of it.
	if uid, ok := unixpeer.UID(conn); ok && uid != 0 && uid != os.Getuid() {
		log.Printf("refused a connection from user %d", uid)
		return
	}

	conn.SetDeadline(time.Now().Add(mcpHeaderTimeout))

	var h api.MCPHeader

	line, err := bufio.NewReader(io.LimitReader(conn, 4096)).ReadString('\n')
	if err == nil {
		err = json.Unmarshal([]byte(line), &h)
	}

	if err != nil {
		log.Printf("read request: %v", err)
		return
	}

	conn.SetDeadline(time.Time{})

	sandbox := h.SandboxName
	if sandbox == "" {
		sandbox = h.SandboxID
	}

	logf := func(format string, args ...any) {
		log.Printf("%s/%s: %s", sandbox, h.Server, fmt.Sprintf(format, args...))
	}

	cmd, err := mcpCommand(ctx, h, config)
	if err != nil {
		logf("%v", err)
		fmt.Fprintf(conn, "error %v\n", err)

		return
	}

	if err := runMCPServer(cmd, conn, logf); err != nil {
		logf("%v", err)
	}
}

// mcpCommand builds the command for the server a sandbox asked for.
func mcpCommand(ctx context.Context, h api.MCPHeader, config func() (userConfig, error)) (*exec.Cmd, error) {
	cfg, err := config()
	if err != nil {
		return nil, err
	}

	srv, ok := cfg.MCP[h.Server]
	if !ok || len(srv.Command) == 0 {
		return nil, fmt.Errorf("no MCP server named %q in %s", h.Server, cfg.path)
	}

	cmd := exec.CommandContext(ctx, srv.Command[0], srv.Command[1:]...)
	cmd.Env = append(os.Environ(), "SBX_SANDBOX="+h.SandboxName, "SBX_SANDBOX_ID="+h.SandboxID)

	// In a process group of its own, so stopping it stops whatever it started too.
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Cancel = func() error { return unix.Kill(-cmd.Process.Pid, unix.SIGKILL) }

	return cmd, nil
}

// runMCPServer starts cmd, tells the sandbox it's ready, and relays the sandbox's connection to its stdin and its
// stdout back until it exits. Its stderr goes to the service's log. When the sandbox hangs up, the server's stdin is
// closed, which ends most servers; ones that keep running are killed.
func runMCPServer(cmd *exec.Cmd, conn net.Conn, logf func(string, ...any)) error {
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return err
	}

	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}

	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}

	if err := cmd.Start(); err != nil {
		fmt.Fprintf(conn, "error start the server: %v\n", err)
		return err
	}

	logf("started")

	if _, err := fmt.Fprintln(conn, "ok"); err != nil {
		cmd.Cancel()
		cmd.Wait()

		return err
	}

	var wg sync.WaitGroup

	wg.Add(1)

	go func() {
		defer wg.Done()

		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			logf("%s", sc.Text())
		}
	}()

	exited := make(chan struct{})

	go func() {
		io.Copy(stdin, conn)
		stdin.Close()

		select {
		case <-exited:
		case <-time.After(mcpStopGrace):
			cmd.Cancel()
		}
	}()

	io.Copy(conn, stdout)
	wg.Wait()

	err = cmd.Wait()
	close(exited)

	if cw, ok := conn.(interface{ CloseWrite() error }); ok {
		cw.CloseWrite()
	}

	if err != nil {
		return fmt.Errorf("exited: %w", err)
	}

	logf("exited")

	return nil
}

// checkMCPServers checks that the user's config defines the MCP servers a launch asks for.
func checkMCPServers(user userConfig, names []string) error {
	for _, n := range names {
		if !api.ValidMCPName(n) {
			return fmt.Errorf("invalid MCP server name %q: use lowercase letters, digits, '_' and '-'", n)
		}

		if srv, ok := user.MCP[n]; !ok || len(srv.Command) == 0 {
			path, _ := userConfigPath()
			return fmt.Errorf("MCP server %q isn't defined in %s; add it as [mcp.%s] with a command", n, path, n)
		}
	}

	return nil
}

// registerMCP adds a sandbox's MCP servers to the coding agents installed in it, Claude Code and Codex, as stdio
// servers run by sbx-init's bridge. The sandbox works without them, so failures are only reported.
func registerMCP(ctx context.Context, c *api.Client, sb api.Sandbox) {
	script := `for n in "$@"; do
	if command -v claude >/dev/null 2>&1; then
		claude mcp remove --scope user "$n" >/dev/null 2>&1
		claude mcp add --scope user "$n" -- ` + api.SbxInit + ` mcp "$n" >/dev/null && echo "claude:$n"
	fi
	if command -v codex >/dev/null 2>&1; then
		codex mcp remove "$n" >/dev/null 2>&1
		codex mcp add "$n" -- ` + api.SbxInit + ` mcp "$n" >/dev/null && echo "codex:$n"
	fi
done`

	var stdout, stderr strings.Builder

	args := append([]string{"sh", "-c", script, "sh"}, sb.MCP...)

	code, err := c.RunExec(ctx, sandboxRef(sb), api.ExecRequest{Args: args}, nil, &stdout, &stderr)
	if err == nil && code != 0 {
		err = fmt.Errorf("exited with %d: %s", code, strings.TrimSpace(stderr.String()))
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: registering MCP servers with the agents in the sandbox: %v\n", err)
		return
	}

	agents := map[string][]string{}

	for _, l := range strings.Fields(stdout.String()) {
		if agent, name, ok := strings.Cut(l, ":"); ok {
			agents[name] = append(agents[name], agent)
		}
	}

	for _, n := range sb.MCP {
		if len(agents[n]) == 0 {
			fmt.Fprintf(os.Stderr, "mcp: %s (no agent found to register it with; run %s mcp %s as a stdio server)\n",
				n, api.SbxInit, n)
			continue
		}

		fmt.Fprintf(os.Stderr, "mcp: %s, registered with %s\n", n, strings.Join(agents[n], " and "))
	}
}

// splitList splits a comma-separated flag value, dropping empty entries.
func splitList(s string) []string {
	var out []string

	for e := range strings.SplitSeq(s, ",") {
		if e = strings.TrimSpace(e); e != "" {
			out = append(out, e)
		}
	}

	return out
}
