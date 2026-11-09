// Package sandbox boots Firecracker VMs through the jailer and tracks them across daemon restarts.
package sandbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/firecracker-microvm/firecracker-go-sdk"
	"github.com/firecracker-microvm/firecracker-go-sdk/client/models"
	"github.com/google/uuid"
	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/network"
	"github.com/tokongs/sbx/internal/registry"
	"golang.org/x/sys/unix"
)

const (
	// FirecrackerBin is the Firecracker binary the jailer runs. It must be statically linked, like the official
	// release builds, because the jailer runs it in an empty chroot. `task install:firecracker` installs it.
	FirecrackerBin = "/usr/local/bin/firecracker"

	jailerBin     = "/usr/local/bin/jailer"
	jailerBaseDir = "/srv/jailer"

	// JailerUID and JailerGID are the user and group Firecracker runs as inside the jail.
	JailerUID = 100001
	JailerGID = 100001

	// bootTimeout bounds how long a sandbox may take to start before it is killed.
	bootTimeout = 15 * time.Second

	// vsockPath is the host end of the guest's vsock device. Like the API socket it is inside the VM's chroot.
	vsockPath = "/vsock.sock"

	// guestCID is the guest's vsock address. Each VM has its own device, so they can all use the same one.
	guestCID = 3

	// vsockHandshakeTimeout bounds how long Firecracker may take to answer a CONNECT request.
	vsockHandshakeTimeout = 5 * time.Second
)

// Manager launches sandboxes and tracks their lifecycle. Each sandbox's record is persisted to
// <data>/sandboxes/<id>/sandbox.json so VMs that outlive the daemon are found again when it restarts.
type Manager struct {
	registry *registry.Registry

	mu        sync.Mutex
	sandboxes []*api.Sandbox
	// stopping holds sandboxes Stop was called for, whose exit is expected rather than an error.
	stopping map[string]bool

	// network connects sandboxes to the network. It is nil when the host can't, for the reason in networkErr.
	network    *network.Manager
	networkErr error
}

// New creates a Manager and re-attaches to sandboxes left running by a previous daemon process. net is nil if the
// host can't network sandboxes, for the reason netErr; sandboxes without network access still work then.
func New(reg *registry.Registry, net *network.Manager, netErr error) *Manager {
	s := &Manager{registry: reg, network: net, networkErr: netErr}

	if err := s.recover(); err != nil {
		log.Printf("recover sandboxes: %v", err)
	}

	// Remove tap devices of sandboxes that stopped while sbxd wasn't running.
	if net != nil {
		net.Prune()
	}

	return s
}

// List returns a snapshot of all known sandboxes, newest first.
func (s *Manager) List() []api.Sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()

	out := make([]api.Sandbox, 0, len(s.sandboxes))
	for _, sb := range s.sandboxes {
		out = append(out, *sb)
	}

	slices.SortFunc(out, func(a, b api.Sandbox) int { return b.StartedAt.Compare(a.StartedAt) })

	return out
}

// Launch boots a sandbox from the given registry kernel and rootfs images and returns once it is running. The VM
// runs in its own session with its console written to a file, so it keeps running if the daemon exits.
//
// netReq sets the sandbox's network access; nil uses the rootfs image's default.
func (s *Manager) Launch(kernelID, rootfsID string, netReq *api.Network) (api.Sandbox, error) {
	kernel, err := s.registry.GetImage(kernelID)
	if err != nil {
		return api.Sandbox{}, fmt.Errorf("kernel: %w", err)
	}

	if kernel.Kind != api.ImageKindKernel {
		return api.Sandbox{}, api.Invalidf("image %q is a %s, not a kernel", kernel.Name, kernel.Kind)
	}

	rootfs, err := s.registry.GetImage(rootfsID)
	if err != nil {
		return api.Sandbox{}, fmt.Errorf("rootfs: %w", err)
	}

	if rootfs.Kind != api.ImageKindRootfs {
		return api.Sandbox{}, api.Invalidf("image %q is a %s, not a rootfs", rootfs.Name, rootfs.Kind)
	}

	netAccess, policy, err := resolveNetwork(netReq, rootfs)
	if err != nil {
		return api.Sandbox{}, err
	}

	if !policy.Empty() && s.network == nil {
		return api.Sandbox{}, api.Invalidf("sandbox networking is unavailable on this host: %v", s.networkErr)
	}

	// The jailer requires its chroot base directory to exist already.
	if err := os.MkdirAll(jailerBaseDir, 0o755); err != nil {
		return api.Sandbox{}, fmt.Errorf("create jailer directory: %w", err)
	}

	vmID := "vm-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12]

	diskPath, err := s.prepareRootfs(vmID, rootfs)
	if err != nil {
		return api.Sandbox{}, fmt.Errorf("prepare rootfs: %w", err)
	}

	// Sandboxes allowed no network get no network device at all. Others need theirs before Firecracker starts.
	var iface *api.NetworkInterface

	if !policy.Empty() {
		ni, err := s.attachNetwork(vmID, nil, policy)
		if err != nil {
			return api.Sandbox{}, err
		}

		iface = &ni
	}

	launched := false

	defer func() {
		if !launched && iface != nil {
			s.network.Detach(vmID)
		}
	}()

	consolePath := filepath.Join(s.sandboxDir(vmID), "console.log")

	console, err := os.OpenFile(consolePath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return api.Sandbox{}, fmt.Errorf("create console log: %w", err)
	}

	// The child gets its own copy of the descriptor, so ours can be closed once it has started.
	defer console.Close()

	// The path is inside the VM's chroot, so it doesn't need to be unique and its directory must exist there.
	apiSock := "/run/firecracker.socket"

	// The SDK stops the VM when the contexts passed to NewMachine and Start are cancelled. They are never
	// cancelled here so the VM's lifetime is independent of this call and of the sbx process.
	ctx := context.Background()

	m, err := firecracker.NewMachine(ctx, firecracker.Config{
		// Without a log path Firecracker logs to stdout, which jailerCommand sends to the console log.
		SocketPath: apiSock,
		Seccomp:    firecracker.SeccompConfig{Enabled: true},
		JailerCfg: &firecracker.JailerConfig{
			ID:             vmID,
			UID:            new(JailerUID),
			GID:            new(JailerGID),
			NumaNode:       new(0),
			ExecFile:       FirecrackerBin,
			JailerBinary:   jailerBin,
			ChrootBaseDir:  jailerBaseDir,
			CgroupVersion:  "2",
			Daemonize:      false,
			ChrootStrategy: firecracker.NewNaiveChrootStrategy(kernel.Path),
		},
		KernelImagePath: kernel.Path,
		Drives: []models.Drive{
			{
				DriveID:      new("rootfs"),
				PathOnHost:   new(diskPath),
				IsRootDevice: new(true),
				IsReadOnly:   new(rootfs.ReadOnly()),
			},
		},
		MachineCfg: models.MachineConfiguration{
			VcpuCount:  new(int64(2)),
			MemSizeMib: new(int64(512)),
		},
		VsockDevices: []firecracker.VsockDevice{
			{ID: "vsock", Path: vsockPath, CID: guestCID},
		},
		NetworkInterfaces: firecrackerInterfaces(iface),
		KernelArgs:        kernelArgs(rootfs),
	}, firecracker.WithProcessRunner(jailerCommand(vmID, apiSock, console)))
	if err != nil {
		return api.Sandbox{}, fmt.Errorf("new machine: %w", err)
	}

	// Kill the VM if it hasn't finished booting in time.
	bootTimer := time.AfterFunc(bootTimeout, func() { m.StopVMM() })

	if err := m.Start(ctx); err != nil {
		bootTimer.Stop()
		return api.Sandbox{}, fmt.Errorf("start machine: %w", err)
	}

	if !bootTimer.Stop() {
		return api.Sandbox{}, fmt.Errorf("start machine: timed out after %s", bootTimeout)
	}

	pid, err := m.PID()
	if err != nil {
		m.StopVMM()
		return api.Sandbox{}, fmt.Errorf("get VM pid: %w", err)
	}

	sb := &api.Sandbox{
		ID:         vmID,
		KernelID:   kernelID,
		RootfsID:   rootfsID,
		State:      api.SandboxRunning,
		PID:        pid,
		SocketPath: m.Cfg.SocketPath,
		StartedAt:  time.Now().UTC(),
		Network:    netAccess,
		Interface:  iface,
	}

	if err := s.saveRecord(*sb); err != nil {
		m.StopVMM()
		return api.Sandbox{}, fmt.Errorf("save sandbox record: %w", err)
	}

	// From here markStopped detaches the network when the VM exits.
	launched = true

	s.mu.Lock()
	s.sandboxes = append(s.sandboxes, sb)
	s.mu.Unlock()

	go func() {
		// Wait reaps the child; it returns the exit error if the VM did not shut down cleanly.
		s.markStopped(sb, m.Wait(context.Background()))
	}()

	return *sb, nil
}

// Stop terminates a running sandbox, including ones started by a previous daemon process.
func (s *Manager) Stop(id string) error {
	s.mu.Lock()
	i := slices.IndexFunc(s.sandboxes, func(sb *api.Sandbox) bool { return sb.ID == id })
	if i < 0 {
		s.mu.Unlock()
		return fmt.Errorf("sandbox %q %w", id, api.ErrNotFound)
	}

	sb := *s.sandboxes[i]
	s.mu.Unlock()

	if sb.State != api.SandboxRunning {
		return nil
	}

	// Make sure the PID still belongs to this VM before signalling it.
	if !isSandboxProcess(sb.PID, sb.ID) {
		return nil
	}

	s.mu.Lock()
	if s.stopping == nil {
		s.stopping = map[string]bool{}
	}

	s.stopping[sb.ID] = true
	s.mu.Unlock()

	if err := unix.Kill(sb.PID, unix.SIGTERM); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("stop sandbox: %w", err)
	}

	return nil
}

// Console returns up to the last limit bytes of a sandbox's console log: the guest's serial console and Firecracker's
// own log.
func (s *Manager) Console(id string, limit int64) ([]byte, error) {
	return s.readLog(id, "console.log", limit)
}

// NetworkLog returns up to the last limit bytes of the log of names a sandbox's DNS resolver allowed or refused.
func (s *Manager) NetworkLog(id string, limit int64) ([]byte, error) {
	return s.readLog(id, networkLog, limit)
}

func (s *Manager) readLog(id, name string, limit int64) ([]byte, error) {
	s.mu.Lock()
	known := slices.ContainsFunc(s.sandboxes, func(sb *api.Sandbox) bool { return sb.ID == id })
	s.mu.Unlock()

	if !known {
		return nil, fmt.Errorf("sandbox %q %w", id, api.ErrNotFound)
	}

	f, err := os.Open(filepath.Join(s.sandboxDir(id), name))
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}

	if err != nil {
		return nil, err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return nil, err
	}

	offset := max(info.Size()-limit, 0)

	return io.ReadAll(io.NewSectionReader(f, offset, info.Size()-offset))
}

// kernelArgs returns the guest kernel command line for a root filesystem.
func kernelArgs(rootfs api.Image) string {
	args := "console=ttyS0 reboot=k panic=1 pci=off"
	if rootfs.Init != "" {
		args += " init=" + rootfs.Init
	}

	return args
}

// DialGuest opens a stream to a vsock port in a running sandbox.
func (s *Manager) DialGuest(ctx context.Context, id string, port uint32) (net.Conn, error) {
	s.mu.Lock()
	i := slices.IndexFunc(s.sandboxes, func(sb *api.Sandbox) bool { return sb.ID == id })
	running := i >= 0 && s.sandboxes[i].State == api.SandboxRunning
	s.mu.Unlock()

	if i < 0 {
		return nil, fmt.Errorf("sandbox %q %w", id, api.ErrNotFound)
	}

	if !running {
		return nil, api.Invalidf("sandbox %q is not running", id)
	}

	var d net.Dialer

	conn, err := d.DialContext(ctx, "unix", filepath.Join(chrootDir(id), vsockPath))
	if err != nil {
		return nil, fmt.Errorf("connect to vsock: %w", err)
	}

	if err := vsockConnect(conn, port); err != nil {
		conn.Close()
		return nil, err
	}

	return conn, nil
}

// vsockConnect performs Firecracker's handshake for host-initiated vsock connections: the host sends
// "CONNECT <port>\n" on the VM's vsock socket and Firecracker replies "OK <host port>\n" once the guest has accepted.
func vsockConnect(conn net.Conn, port uint32) error {
	if err := conn.SetDeadline(time.Now().Add(vsockHandshakeTimeout)); err != nil {
		return err
	}

	if _, err := fmt.Fprintf(conn, "CONNECT %d\n", port); err != nil {
		return fmt.Errorf("vsock handshake: %w", err)
	}

	// Read one byte at a time so none of the guest's data after the reply is consumed.
	var reply []byte

	b := make([]byte, 1)
	for len(reply) < 64 {
		if _, err := conn.Read(b); err != nil {
			// Firecracker closes the connection when nothing in the guest listens on the port.
			return fmt.Errorf("connect to guest vsock port %d: %w (is the guest listening?)", port, err)
		}

		if b[0] == '\n' {
			break
		}

		reply = append(reply, b[0])
	}

	if !strings.HasPrefix(string(reply), "OK ") {
		return fmt.Errorf("connect to guest vsock port %d: unexpected reply %q", port, reply)
	}

	return conn.SetDeadline(time.Time{})
}

// chrootDir is the root of a VM's jail, which is where paths Firecracker is given resolve on the host.
func chrootDir(vmID string) string {
	return filepath.Join(jailerBaseDir, filepath.Base(FirecrackerBin), vmID, "root")
}

// jailerCommand builds the jailer invocation the SDK would, but detached from sbx: the VM gets its own session so
// it doesn't receive signals aimed at sbx's process group, and writes its console to a file instead of sbx's
// stdout, which would break the VM with SIGPIPE once sbx exits.
func jailerCommand(vmID, apiSock string, console *os.File) *exec.Cmd {
	cmd := firecracker.NewJailerCommandBuilder().
		WithBin(jailerBin).
		WithID(vmID).
		WithUID(JailerUID).
		WithGID(JailerGID).
		WithNumaNode(0).
		WithExecFile(FirecrackerBin).
		WithChrootBaseDir(jailerBaseDir).
		WithCgroupVersion("2").
		WithFirecrackerArgs("--api-sock", apiSock, "--level", "Debug").
		WithStdout(console).
		WithStderr(console).
		Build(context.Background())

	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}

	return cmd
}

// recover loads persisted sandbox records and re-attaches to the VMs that are still running.
func (s *Manager) recover() error {
	entries, err := os.ReadDir(filepath.Join(s.registry.Dir(), "sandboxes"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	for _, e := range entries {
		data, err := os.ReadFile(filepath.Join(s.sandboxDir(e.Name()), "sandbox.json"))
		if errors.Is(err, os.ErrNotExist) {
			continue
		}

		if err != nil {
			log.Printf("read sandbox %s: %v", e.Name(), err)
			continue
		}

		sb := &api.Sandbox{}
		if err := json.Unmarshal(data, sb); err != nil {
			log.Printf("parse sandbox %s: %v", e.Name(), err)
			continue
		}

		s.sandboxes = append(s.sandboxes, sb)

		if sb.State != api.SandboxRunning {
			continue
		}

		// Open the pidfd before checking the process so a recycled PID can't slip in between.
		pidfd, err := unix.PidfdOpen(sb.PID, 0)
		if err != nil || !isSandboxProcess(sb.PID, sb.ID) {
			if err == nil {
				unix.Close(pidfd)
			}

			s.markStopped(sb, errors.New("exited while sbxd was not running"))
			continue
		}

		if sb.Interface != nil {
			if err := s.reattachNetwork(sb); err != nil {
				log.Printf("sandbox %s: %v", sb.ID, err)
			}
		}

		go s.markStopped(sb, waitPidfd(pidfd))
	}

	return nil
}

func (s *Manager) markStopped(sb *api.Sandbox, exitErr error) {
	s.detachNetwork(sb)

	s.mu.Lock()
	sb.State = api.SandboxStopped

	// A VM killed by Stop exits with "signal: terminated", which is what was asked for.
	if exitErr != nil && !s.stopping[sb.ID] {
		sb.Error = exitErr.Error()
	}

	delete(s.stopping, sb.ID)

	rec := *sb
	s.mu.Unlock()

	if err := s.saveRecord(rec); err != nil {
		log.Printf("save sandbox %s: %v", sb.ID, err)
	}
}

func (s *Manager) sandboxDir(vmID string) string {
	return filepath.Join(s.registry.Dir(), "sandboxes", vmID)
}

func (s *Manager) saveRecord(sb api.Sandbox) error {
	data, err := json.MarshalIndent(sb, "", "  ")
	if err != nil {
		return err
	}

	path := filepath.Join(s.sandboxDir(sb.ID), "sandbox.json")
	tmp := path + ".tmp"

	if err := os.WriteFile(tmp, data, 0o644); err != nil {
		return err
	}

	return os.Rename(tmp, path)
}

// waitPidfd blocks until the process behind pidfd exits, then closes it. It works for processes that are not our
// children, such as VMs started by an earlier sbx process.
func waitPidfd(pidfd int) error {
	defer unix.Close(pidfd)

	fds := []unix.PollFd{{Fd: int32(pidfd), Events: unix.POLLIN}}
	for {
		_, err := unix.Poll(fds, -1)
		if !errors.Is(err, unix.EINTR) {
			if err != nil {
				return fmt.Errorf("wait for VM: %w", err)
			}

			return nil
		}
	}
}

// isSandboxProcess reports whether pid is the firecracker process for the given VM ID. The jailer execs
// firecracker with "--id <vmID>", which guards against signalling an unrelated process that reused the PID.
func isSandboxProcess(pid int, vmID string) bool {
	cmdline, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		return false
	}

	args := strings.Split(string(cmdline), "\x00")

	return slices.Contains(args, vmID) && strings.Contains(filepath.Base(args[0]), "firecracker")
}

// prepareRootfs gives the sandbox its own root filesystem. The jailer hard-links drives into the chroot, so a
// writable image must be copied first or every sandbox would share (and corrupt) the registry's copy.
func (s *Manager) prepareRootfs(vmID string, img api.Image) (string, error) {
	dir := s.sandboxDir(vmID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}

	dst := filepath.Join(dir, filepath.Base(img.Path))

	if img.ReadOnly() {
		if err := os.Link(img.Path, dst); err != nil {
			return "", err
		}

		return dst, nil
	}

	if err := copyFile(img.Path, dst); err != nil {
		return "", err
	}

	// The jailed firecracker process drops to JailerUID and must be able to write its disk.
	if err := os.Chown(dst, JailerUID, JailerGID); err != nil {
		return "", err
	}

	return dst, nil
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()

	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}

	// On Linux this uses copy_file_range, which reflinks on filesystems that support it.
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}

	return out.Close()
}
