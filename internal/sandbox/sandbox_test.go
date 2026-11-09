package sandbox

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/registry"
	"golang.org/x/sys/unix"
)

func TestRecoverMarksDeadSandboxStopped(t *testing.T) {
	r, err := registry.New(registry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	s := &Manager{registry: r}

	// A record whose process is our own PID: alive, but not a firecracker process for this VM.
	sb := api.Sandbox{ID: "vm-test", State: api.SandboxRunning, PID: os.Getpid(), StartedAt: time.Now()}
	if err := os.MkdirAll(s.sandboxDir(sb.ID), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := s.saveRecord(sb); err != nil {
		t.Fatal(err)
	}

	recovered := New(r, nil, errors.New("networking is disabled in tests")).List()
	if len(recovered) != 1 {
		t.Fatalf("got %d sandboxes, want 1", len(recovered))
	}

	if got := recovered[0]; got.State != api.SandboxStopped || got.Error == "" {
		t.Errorf("sandbox = %+v, want stopped with an error", got)
	}

	// The stopped state must be persisted, not just held in memory.
	if got := New(r, nil, errors.New("networking is disabled in tests")).List()[0].State; got != api.SandboxStopped {
		t.Errorf("after second recover: state = %q, want stopped", got)
	}
}

func TestWaitPidfdReturnsOnExit(t *testing.T) {
	cmd := exec.Command("sleep", "0.2")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}

	pidfd, err := unix.PidfdOpen(cmd.Process.Pid, 0)
	if err != nil {
		t.Fatal(err)
	}

	done := make(chan error, 1)
	go func() { done <- waitPidfd(pidfd) }()

	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("waitPidfd did not return after the process exited")
	}

	cmd.Wait()
}

func TestIsSandboxProcess(t *testing.T) {
	if isSandboxProcess(os.Getpid(), "vm-test") {
		t.Error("test binary reported as a firecracker process")
	}

	if isSandboxProcess(1<<30, "vm-test") {
		t.Error("nonexistent PID reported as a sandbox process")
	}
}

func TestVsockConnect(t *testing.T) {
	tests := []struct {
		name    string
		reply   string
		wantErr bool
	}{
		{"accepted", "OK 1073741824\n", false},
		{"no listener", "", true},
		{"garbage", "NOPE\n", true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			host, fc := net.Pipe()
			defer host.Close()

			// Plays Firecracker: check the request, reply, then send guest data right after the reply.
			go func() {
				defer fc.Close()

				req, err := bufio.NewReader(fc).ReadString('\n')
				if err != nil || req != "CONNECT 1024\n" {
					t.Errorf("request = %q, %v; want CONNECT 1024", req, err)
					return
				}

				if tt.reply != "" {
					io.WriteString(fc, tt.reply+"guest data")
				}
			}()

			err := vsockConnect(host, api.ShellPort)
			if (err != nil) != tt.wantErr {
				t.Fatalf("vsockConnect() error = %v, wantErr %v", err, tt.wantErr)
			}

			if err != nil {
				return
			}

			// The handshake must not swallow guest data that follows the reply.
			data, err := io.ReadAll(host)
			if err != nil || string(data) != "guest data" {
				t.Errorf("data after handshake = %q, %v; want %q", data, err, "guest data")
			}
		})
	}
}

func TestConsole(t *testing.T) {
	r, err := registry.New(registry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	s := &Manager{registry: r, sandboxes: []*api.Sandbox{{ID: "vm-test"}}}

	if err := os.MkdirAll(s.sandboxDir("vm-test"), 0o755); err != nil {
		t.Fatal(err)
	}

	if out, err := s.Console("vm-test", 10); err != nil || len(out) != 0 {
		t.Errorf("Console() before boot = %q, %v; want empty", out, err)
	}

	log := filepath.Join(s.sandboxDir("vm-test"), "console.log")
	if err := os.WriteFile(log, []byte("booting\nready\n"), 0o640); err != nil {
		t.Fatal(err)
	}

	if out, err := s.Console("vm-test", 6); err != nil || string(out) != "ready\n" {
		t.Errorf("Console(tail 6) = %q, %v; want %q", out, err, "ready\n")
	}

	if out, err := s.Console("vm-test", 1<<20); err != nil || string(out) != "booting\nready\n" {
		t.Errorf("Console(all) = %q, %v; want the whole log", out, err)
	}

	if _, err := s.Console("vm-missing", 10); !errors.Is(err, api.ErrNotFound) {
		t.Errorf("Console(unknown) error = %v, want ErrNotFound", err)
	}
}

func TestMarkStoppedIgnoresRequestedStop(t *testing.T) {
	r, err := registry.New(registry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	stopped := &api.Sandbox{ID: "vm-stopped", State: api.SandboxRunning}
	crashed := &api.Sandbox{ID: "vm-crashed", State: api.SandboxRunning}
	s := &Manager{registry: r, sandboxes: []*api.Sandbox{stopped, crashed}, stopping: map[string]bool{stopped.ID: true}}

	for _, sb := range s.sandboxes {
		if err := os.MkdirAll(s.sandboxDir(sb.ID), 0o755); err != nil {
			t.Fatal(err)
		}

		s.markStopped(sb, errors.New("signal: terminated"))
	}

	if stopped.State != api.SandboxStopped || stopped.Error != "" {
		t.Errorf("sandbox stopped on request = %+v, want stopped without an error", stopped)
	}

	if crashed.State != api.SandboxStopped || crashed.Error == "" {
		t.Errorf("sandbox that died = %+v, want stopped with its error", crashed)
	}

	if s.stopping[stopped.ID] {
		t.Error("stop request still recorded after the sandbox stopped")
	}
}
