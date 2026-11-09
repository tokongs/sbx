package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"syscall"

	"github.com/tokongs/sbx/internal/api"
	"golang.org/x/sys/unix"
)

// serveExec runs one command for an exec connection: it reads an api.ExecRequest line, then relays stdin frames to
// the command and its output back as frames, and ends with its exit status. Commands run as the image's user, like
// shells, so files they create belong to that user.
func serveExec(conn *os.File, cfg api.ContainerConfig, r *reaper) {
	defer closeConn(conn)

	out := &lockedWriter{w: conn}

	// sbxd connects and hangs up without a request to find out whether this init serves exec.
	line, err := readLine(conn, 1<<20)
	if errors.Is(err, io.EOF) && line == "" {
		return
	}

	if err != nil {
		log.Printf("exec: read request: %v", err)
		return
	}

	code, err := runExec(line, conn, out, cfg, r)
	if err != nil {
		log.Printf("exec: %v", err)
		api.WriteFrame(out, api.FrameStderr, fmt.Appendf(nil, "sbx-init: %v\n", err))
	}

	api.WriteFrame(out, api.FrameExit, api.ExitPayload(code))
}

func runExec(line string, conn *os.File, out io.Writer, cfg api.ContainerConfig, r *reaper) (int, error) {
	var req api.ExecRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		return 127, fmt.Errorf("parse request: %w", err)
	}

	if len(req.Args) == 0 {
		return 127, errors.New("no command given")
	}

	acct, err := resolveUser(cfg.User, "/etc/passwd", "/etc/group")
	if err != nil {
		return 127, err
	}

	env := shellEnv(append(cfg.Env, req.Env...), acct, "dumb")

	path, err := lookPath(req.Args[0], envValue(env, "PATH"))
	if err != nil {
		return 127, err
	}

	dir := req.Dir
	if dir == "" {
		dir = workDir(cfg.WorkingDir, acct.home)
	}

	stdinR, stdinW, err := os.Pipe()
	if err != nil {
		return 127, err
	}
	defer stdinW.Close()

	stdoutR, stdoutW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		return 127, err
	}

	stderrR, stderrW, err := os.Pipe()
	if err != nil {
		stdinR.Close()
		stdoutR.Close()
		stdoutW.Close()

		return 127, err
	}

	cmd := &exec.Cmd{
		Path:   path,
		Args:   req.Args,
		Env:    env,
		Dir:    dir,
		Stdin:  stdinR,
		Stdout: stdoutW,
		Stderr: stderrW,
		SysProcAttr: &syscall.SysProcAttr{
			// Its own process group, so everything it starts can be stopped if the caller goes away.
			Setsid:     true,
			Credential: &syscall.Credential{Uid: acct.uid, Gid: acct.gid, Groups: acct.groups},
		},
	}

	done, err := r.start(cmd)

	// The child has its own copies now. Closing ours makes the output pipes end when the command's side closes.
	stdinR.Close()
	stdoutW.Close()
	stderrW.Close()

	if err != nil {
		stdoutR.Close()
		stderrR.Close()

		return 127, fmt.Errorf("start %s: %w", req.Args[0], err)
	}

	pid := cmd.Process.Pid
	exited := make(chan struct{})

	go func() {
		copyStdin(stdinW, conn)

		// The caller went away. Stop the command if it is still running.
		select {
		case <-exited:
		default:
			unix.Kill(-pid, unix.SIGTERM)
		}
	}()

	var wg sync.WaitGroup

	for _, p := range []struct {
		r   *os.File
		typ byte
	}{{stdoutR, api.FrameStdout}, {stderrR, api.FrameStderr}} {
		wg.Go(func() {
			defer p.r.Close()
			io.Copy(api.FrameWriter{W: out, Type: p.typ}, p.r)
		})
	}

	ws := <-done
	close(exited)

	// All output must reach the caller before the exit status, as programs like git rely on reading all of it.
	wg.Wait()

	switch {
	case ws.Exited():
		return ws.ExitStatus(), nil
	case ws.Signaled():
		return 128 + int(ws.Signal()), nil
	}

	return 1, nil
}

// copyStdin writes stdin frames from conn to w until the connection ends. An empty frame closes w, as does a
// command that stops reading, but the connection is read to its end either way so its closing is noticed.
func copyStdin(w *os.File, conn io.Reader) {
	defer w.Close()

	for {
		typ, payload, err := api.ReadFrame(conn)
		if err != nil {
			return
		}

		if typ != api.FrameStdin {
			continue
		}

		if len(payload) == 0 {
			w.Close()
			continue
		}

		// A write fails once w is closed or the command closed its stdin; the input is dropped then.
		w.Write(payload)
	}
}

// lookPath finds a command in pathList, the PATH of the environment it will run in rather than sbx-init's own.
func lookPath(name, pathList string) (string, error) {
	if strings.Contains(name, "/") {
		if info, err := os.Stat(name); err != nil || info.IsDir() || info.Mode()&0o111 == 0 {
			return "", fmt.Errorf("%s: not an executable", name)
		}

		return name, nil
	}

	for dir := range strings.SplitSeq(pathList, ":") {
		if dir == "" {
			continue
		}

		p := filepath.Join(dir, name)
		if info, err := os.Stat(p); err == nil && !info.IsDir() && info.Mode()&0o111 != 0 {
			return p, nil
		}
	}

	return "", fmt.Errorf("%s: command not found", name)
}

func envValue(env []string, name string) string {
	for _, kv := range env {
		if v, ok := strings.CutPrefix(kv, name+"="); ok {
			return v
		}
	}

	return ""
}

// lockedWriter serializes writes, so frames from stdout and stderr don't interleave.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.w.Write(p)
}
