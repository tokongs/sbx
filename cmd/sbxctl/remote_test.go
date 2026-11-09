package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/tokongs/sbx/internal/api"
)

// TestMain lets the test binary stand in for git-remote-sbx: tests put a link to it by that name on PATH, and git
// runs it for sbx:// remotes.
func TestMain(m *testing.M) {
	if filepath.Base(os.Args[0]) == remoteHelperName {
		main()
		os.Exit(0)
	}

	os.Exit(m.Run())
}

func TestParseRemoteURL(t *testing.T) {
	tests := []struct {
		url, sandbox, path string
		ok                 bool
	}{
		{"sbx://dev/home/dev/repo", "dev", "/home/dev/repo", true},
		{"vm-0123456789ab/srv/x", "vm-0123456789ab", "/srv/x", true},
		{"sbx://dev", "", "", false},
		{"sbx:///home/dev", "", "", false},
		{"sbx://dev/", "", "", false},
	}

	for _, tt := range tests {
		sb, path, err := parseRemoteURL(tt.url)
		if (err == nil) != tt.ok || sb != tt.sandbox || path != tt.path {
			t.Errorf("parseRemoteURL(%q) = %q, %q, %v; want %q, %q, ok=%v", tt.url, sb, path, err, tt.sandbox,
				tt.path, tt.ok)
		}
	}
}

// TestRepoRoundTrip copies a repository into a "sandbox", commits there, and fetches the commit back, through
// sbxctl's real Git plumbing. The sandbox is a fake sbxd that runs exec requests on the host.
func TestRepoRoundTrip(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git is not installed")
	}

	tmp := t.TempDir()
	socket := fakeSbxd(t, tmp)

	bin := filepath.Join(tmp, "bin")
	if err := os.Mkdir(bin, 0o755); err != nil {
		t.Fatal(err)
	}

	self, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(self, filepath.Join(bin, remoteHelperName)); err != nil {
		t.Fatal(err)
	}

	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("SBX_SOCKET", socket)
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	t.Setenv("HOME", tmp)
	t.Setenv("GIT_AUTHOR_NAME", "Test")
	t.Setenv("GIT_AUTHOR_EMAIL", "test@example.com")
	t.Setenv("GIT_COMMITTER_NAME", "Test")
	t.Setenv("GIT_COMMITTER_EMAIL", "test@example.com")

	host := filepath.Join(tmp, "host")
	git(t, "", "init", "-q", "-b", "feature", host)
	writeFile(t, filepath.Join(host, "README"), "hello\n")
	git(t, host, "add", "README")
	git(t, host, "commit", "-q", "-m", "initial")

	hostHead := git(t, host, "rev-parse", "HEAD")

	repo, err := openHostRepo(filepath.Join(host))
	if err != nil {
		t.Fatal(err)
	}

	if repo.branch != "feature" {
		t.Errorf("branch = %q, want feature", repo.branch)
	}

	repo.remotes = map[string]string{"origin": "https://github.com/example/proj.git"}

	c := api.NewClient(socket)
	guest := filepath.Join(tmp, "guest", "repo")
	sb := api.Sandbox{ID: "vm-0123456789ab", Name: "dev"}

	if err := seedRepo(context.Background(), c, sb, repo, guest); err != nil {
		t.Fatal(err)
	}

	// The sandbox has the branch checked out, with its files.
	if got := git(t, guest, "rev-parse", "HEAD"); got != hostHead {
		t.Errorf("sandbox HEAD = %s, want %s", got, hostHead)
	}

	if data, err := os.ReadFile(filepath.Join(guest, "README")); err != nil || string(data) != "hello\n" {
		t.Errorf("sandbox README = %q, %v; want the host's file", data, err)
	}

	// Remotes from sbx.toml are added to the sandbox's copy, so it can fetch from upstream itself.
	if got := git(t, guest, "remote", "get-url", "origin"); got != "https://github.com/example/proj.git" {
		t.Errorf("sandbox origin = %q, want the configured URL", got)
	}

	if got := git(t, host, "remote", "get-url", "sbx-dev"); got != "sbx://dev"+guest {
		t.Errorf("remote URL = %q, want sbx://dev%s", got, guest)
	}

	// An agent commits in the sandbox.
	writeFile(t, filepath.Join(guest, "README"), "hello from the sandbox\n")
	git(t, guest, "commit", "-q", "-am", "agent change")

	guestHead := git(t, guest, "rev-parse", "HEAD")

	git(t, host, "fetch", "-q", "sbx-dev")

	if got := git(t, host, "rev-parse", "refs/remotes/sbx-dev/feature"); got != guestHead {
		t.Errorf("fetched sbx-dev/feature = %s, want %s", got, guestHead)
	}

	// Fetching never moves the host's own branches or touches its work tree.
	if got := git(t, host, "rev-parse", "feature"); got != hostHead {
		t.Errorf("host branch moved to %s", got)
	}

	if data, _ := os.ReadFile(filepath.Join(host, "README")); string(data) != "hello\n" {
		t.Errorf("host work tree changed: README = %q", data)
	}

	// A failing service's status reaches git.
	git(t, host, "remote", "add", "broken", "sbx://dev"+filepath.Join(tmp, "missing"))

	cmd := exec.Command("git", "-C", host, "fetch", "-q", "broken")
	if out, err := cmd.CombinedOutput(); err == nil {
		t.Errorf("fetch from a missing repository succeeded: %s", out)
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()

	if dir != "" {
		args = append([]string{"-C", dir}, args...)
	}

	out, err := exec.Command("git", args...).CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, out)
	}

	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, path, data string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

// fakeSbxd serves sbxd's exec endpoint on a unix socket in dir, running commands on the host with the guest's
// framing, and returns the socket's path.
func fakeSbxd(t *testing.T, dir string) string {
	t.Helper()

	socket := filepath.Join(dir, "sbx.sock")

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/sandboxes/{id}/exec", func(w http.ResponseWriter, r *http.Request) {
		conn, buf, err := http.NewResponseController(w).Hijack()
		if err != nil {
			t.Error(err)
			return
		}
		defer conn.Close()

		fmt.Fprintf(buf, "HTTP/1.1 101 Switching Protocols\r\nUpgrade: %s\r\nConnection: Upgrade\r\n\r\n",
			api.ExecProtocol)
		buf.Flush()

		fakeExec(buf.Reader, conn)
	})

	srv := &http.Server{Handler: mux}
	go srv.Serve(ln)

	t.Cleanup(func() { srv.Close() })

	return socket
}

// fakeExec does what sbx-init's exec server does, without changing users.
func fakeExec(in *bufio.Reader, out io.Writer) {
	var mu sync.Mutex

	send := func(typ byte, p []byte) {
		mu.Lock()
		defer mu.Unlock()

		api.WriteFrame(out, typ, p)
	}

	line, err := in.ReadString('\n')
	if err != nil {
		return
	}

	var req api.ExecRequest
	if err := json.Unmarshal([]byte(line), &req); err != nil {
		send(api.FrameExit, api.ExitPayload(127))
		return
	}

	cmd := exec.Command(req.Args[0], req.Args[1:]...)
	cmd.Dir = req.Dir
	cmd.Env = append(os.Environ(), req.Env...)

	stdin, _ := cmd.StdinPipe()
	cmd.Stdout = frameFunc(func(p []byte) { send(api.FrameStdout, p) })
	cmd.Stderr = frameFunc(func(p []byte) { send(api.FrameStderr, p) })

	if err := cmd.Start(); err != nil {
		send(api.FrameStderr, []byte(err.Error()+"\n"))
		send(api.FrameExit, api.ExitPayload(127))

		return
	}

	go func() {
		defer stdin.Close()

		for {
			typ, p, err := api.ReadFrame(in)
			if err != nil || typ == api.FrameStdin && len(p) == 0 {
				return
			}

			stdin.Write(p)
		}
	}()

	code := 0

	var exitErr *exec.ExitError
	if err := cmd.Wait(); errors.As(err, &exitErr) {
		code = exitErr.ExitCode()
	}

	send(api.FrameExit, api.ExitPayload(code))
}

type frameFunc func([]byte)

func (f frameFunc) Write(p []byte) (int, error) {
	f(append([]byte(nil), p...))
	return len(p), nil
}
