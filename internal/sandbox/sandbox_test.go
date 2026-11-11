package sandbox

import (
	"bufio"
	"errors"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/registry"
	"golang.org/x/sys/unix"
)

// TestMain keeps tests away from the host's jails and cgroups, which New prunes and which may belong to sandboxes
// the installed sbxd is running.
func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "sbx-sandbox-test")
	if err != nil {
		panic(err)
	}

	jailerBaseDir = filepath.Join(dir, "jailer")
	cgroupBase = filepath.Join(dir, "cgroup")

	code := m.Run()

	os.RemoveAll(dir)
	os.Exit(code)
}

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

func TestResolveResources(t *testing.T) {
	got, err := resolveResources(api.Resources{})
	if err != nil || got != (api.Resources{CPUs: defaultCPUs, MemoryMiB: defaultMemoryMiB, DiskGiB: defaultDiskGiB}) {
		t.Errorf("defaults = %+v, %v", got, err)
	}

	if got, err := resolveResources(api.Resources{CPUs: 8, MemoryMiB: 8192, DiskGiB: 64}); err != nil ||
		got.CPUs != 8 || got.MemoryMiB != 8192 || got.DiskGiB != 64 {
		t.Errorf("explicit = %+v, %v", got, err)
	}

	for _, bad := range []api.Resources{{CPUs: -1}, {CPUs: 33}, {MemoryMiB: 64}, {DiskGiB: -2}} {
		if _, err := resolveResources(bad); err == nil {
			t.Errorf("resolveResources(%+v) succeeded, want an error", bad)
		}
	}
}

func TestNamesCantLookLikeIDs(t *testing.T) {
	for _, name := range []string{"dev", "my-repo", "a.b_c"} {
		if !validName(name) {
			t.Errorf("%q is rejected", name)
		}
	}

	for _, name := range []string{"", "Dev", "-x", "a/b", "a b", strings.Repeat("a", 64), "vm-0123456789ab"} {
		if validName(name) {
			t.Errorf("%q is accepted", name)
		}
	}
}

func TestMachineConfigDoesNotForwardSignals(t *testing.T) {
	cfg := machineConfig(&api.Sandbox{ID: "vm-0123456789ab"}, nil)

	// nil makes the SDK forward SIGTERM to the VM, which kills sandboxes whenever sbxd restarts.
	if cfg.ForwardSignals == nil || len(cfg.ForwardSignals) != 0 {
		t.Errorf("ForwardSignals = %v, want an empty, non-nil list", cfg.ForwardSignals)
	}
}

func TestRecoverDoesNotBlockOnLiveSandbox(t *testing.T) {
	r, err := registry.New(registry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh")
	}

	// A process that passes isSandboxProcess: argv[0] names firecracker and the arguments hold the VM ID. The
	// trailing ":" keeps the shell from exec'ing sleep, which would replace that command line.
	const id = "vm-0123456789ab"

	vm := &exec.Cmd{Path: sh, Args: []string{"firecracker", "-c", "sleep 30; :", id}}
	if err := vm.Start(); err != nil {
		t.Fatal(err)
	}

	exited := make(chan struct{})
	go func() { vm.Wait(); close(exited) }()

	t.Cleanup(func() { vm.Process.Kill(); <-exited })

	// Until the child has exec'd, its command line is still the test binary's.
	for start := time.Now(); !isSandboxProcess(vm.Process.Pid, id); time.Sleep(time.Millisecond) {
		if time.Since(start) > 5*time.Second {
			t.Fatal("fake firecracker process never showed its command line")
		}
	}

	seed := &Manager{registry: r}
	sb := api.Sandbox{ID: id, State: api.SandboxRunning, PID: vm.Process.Pid, StartedAt: time.Now()}

	if err := os.MkdirAll(seed.sandboxDir(id), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := seed.saveRecord(sb); err != nil {
		t.Fatal(err)
	}

	created := make(chan *Manager, 1)
	go func() { created <- New(r, nil, errors.New("networking is disabled in tests")) }()

	var s *Manager

	select {
	case s = <-created:
	case <-time.After(5 * time.Second):
		t.Fatal("New blocked while a recovered sandbox was still running")
	}

	if got, _ := s.Get(id); got.State != api.SandboxRunning {
		t.Fatalf("recovered sandbox state = %q, want running", got.State)
	}

	vm.Process.Kill()
	<-exited

	deadline := time.Now().Add(5 * time.Second)
	for {
		if got, _ := s.Get(id); got.State == api.SandboxStopped {
			break
		}

		if time.Now().After(deadline) {
			t.Fatal("sandbox wasn't marked stopped after its process exited")
		}

		time.Sleep(20 * time.Millisecond)
	}
}

func TestDiskUsageAndStorage(t *testing.T) {
	r, err := registry.New(registry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	s := New(r, nil, errors.New("networking is disabled in tests"))
	sb := api.Sandbox{ID: "vm-0123456789ab", State: api.SandboxStopped, StartedAt: time.Now()}

	if err := os.MkdirAll(s.sandboxDir(sb.ID), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := s.saveRecord(sb); err != nil {
		t.Fatal(err)
	}

	// A grown disk is sparse: 64 MiB in size, but only 1 MiB written.
	disk, err := os.Create(filepath.Join(s.sandboxDir(sb.ID), "rootfs.ext4"))
	if err != nil {
		t.Fatal(err)
	}

	disk.Write(make([]byte, 1<<20))
	disk.Truncate(64 << 20)
	disk.Close()

	s = New(r, nil, errors.New("networking is disabled in tests"))

	usage := s.List()[0].DiskUsage
	if usage < 1<<20 || usage > 8<<20 {
		t.Errorf("DiskUsage = %d, want about 1 MiB: what is allocated, not the sparse size", usage)
	}

	st, err := s.Storage()
	if err != nil || st.Total <= 0 || st.Free <= 0 || st.Free > st.Total || st.Dir != r.Dir() {
		t.Errorf("Storage = %+v, %v", st, err)
	}
}

func TestSetNetwork(t *testing.T) {
	r, err := registry.New(registry.Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	stopped := &api.Sandbox{ID: "vm-stopped", Name: "stopped", State: api.SandboxStopped,
		Network: api.Network{Allow: []string{"github.com"}}}
	offline := &api.Sandbox{ID: "vm-offline", State: api.SandboxRunning, Network: api.Network{Allow: []string{}}}
	s := &Manager{registry: r, sandboxes: []*api.Sandbox{stopped, offline}, busy: map[string]bool{},
		networkErr: errors.New("networking is disabled in tests")}

	for _, sb := range s.sandboxes {
		if err := os.MkdirAll(s.sandboxDir(sb.ID), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	// A stopped sandbox keeps its new allowlist for when it starts, also across sbxd restarts.
	got, err := s.SetNetwork("stopped", api.Network{Allow: []string{"github.com", "nodejs.org"}})
	if err != nil {
		t.Fatal(err)
	}

	want := []string{"github.com", "nodejs.org"}
	if !slices.Equal(got.Network.Allow, want) {
		t.Errorf("SetNetwork() returned allow %v, want %v", got.Network.Allow, want)
	}

	recovered := New(r, nil, errors.New("networking is disabled in tests"))
	if sb, err := recovered.Get("stopped"); err != nil || !slices.Equal(sb.Network.Allow, want) {
		t.Errorf("after recover: allow %v (%v), want %v", sb.Network.Allow, err, want)
	}

	if _, err := s.SetNetwork("stopped", api.Network{Allow: []string{"not a host"}}); !errors.Is(err, api.ErrInvalid) {
		t.Errorf("invalid entry: err = %v, want ErrInvalid", err)
	}

	// Only booting adds a network device.
	if _, err := s.SetNetwork("vm-offline", api.Network{Allow: []string{"github.com"}}); !errors.Is(err,
		api.ErrInvalid) {
		t.Errorf("running sandbox without a network device: err = %v, want ErrInvalid", err)
	}

	if len(offline.Network.Allow) != 0 {
		t.Errorf("rejected change was applied: allow %v", offline.Network.Allow)
	}

	if _, err := s.SetNetwork("nope", api.Network{}); !errors.Is(err, api.ErrNotFound) {
		t.Errorf("unknown sandbox: err = %v, want ErrNotFound", err)
	}
}

func TestRevokes(t *testing.T) {
	tests := []struct {
		old, allow []string
		want       bool
	}{
		{[]string{"github.com"}, []string{"github.com", "nodejs.org"}, false},
		{[]string{"github.com", "nodejs.org"}, []string{"github.com"}, true},
		{[]string{"GitHub.com "}, []string{"github.com"}, false},
		{nil, []string{"github.com"}, false},
		{[]string{"*"}, []string{"github.com"}, true},
	}

	for _, tt := range tests {
		if got := revokes(tt.old, tt.allow); got != tt.want {
			t.Errorf("revokes(%v, %v) = %v, want %v", tt.old, tt.allow, got, tt.want)
		}
	}
}
