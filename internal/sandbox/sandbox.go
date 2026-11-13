// Package sandbox boots Firecracker VMs through the jailer and tracks them across daemon restarts.
package sandbox

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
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

	jailerBin = "/usr/local/bin/jailer"

	// JailerUID and JailerGID are the user and group Firecracker runs as inside the jail.
	JailerUID = 100001
	JailerGID = 100001

	// bootTimeout bounds how long a sandbox may take to start before it is killed.
	bootTimeout = 15 * time.Second

	// vsockPath is the host end of the guest's vsock device. Like the API socket it is inside the VM's chroot.
	vsockPath = "/vsock.sock"

	// guestCID is the guest's vsock address. Each VM has its own device, so they can all use the same one.
	guestCID = 3

	// bootGrace is how long after starting a guest connections it refuses are retried, as it may still be booting.
	bootGrace = 20 * time.Second

	// vsockHandshakeTimeout bounds how long Firecracker may take to answer a CONNECT request.
	vsockHandshakeTimeout = 5 * time.Second

	// apiSock is Firecracker's API socket. The path is inside the VM's chroot, so it doesn't need to be unique.
	apiSock = "/run/firecracker.socket"

	// shutdownTimeout bounds how long a guest may take to shut down cleanly before it is killed.
	shutdownTimeout = 30 * time.Second

	// killTimeout bounds how long a killed VM may take to exit.
	killTimeout = 10 * time.Second
)

// Default resources for sandboxes whose launch doesn't set them. Firecracker allocates guest memory lazily, so a
// generous default costs only what the guest uses, and disk images are sparse.
const (
	defaultCPUs      = 2
	defaultMemoryMiB = 2048
	defaultDiskGiB   = 16

	maxCPUs      = 32
	maxMemoryMiB = 256 << 10
	maxDiskGiB   = 4 << 10
)

// Host paths the jailer uses. They are variables so tests can point them elsewhere: sbxd removes what it finds
// there that no running sandbox owns.
var (
	jailerBaseDir = "/srv/jailer"

	// cgroupBase is where the jailer creates each VM's cgroup, named after the Firecracker binary and the VM ID.
	cgroupBase = "/sys/fs/cgroup"
)

var (
	// vmIDPattern matches the IDs sbx gives sandboxes. Paths built from IDs are only removed if they match it.
	vmIDPattern = regexp.MustCompile(`^vm-[0-9a-f]{12}$`)

	// namePattern matches sandbox names. validName also rejects names that look like IDs.
	namePattern = regexp.MustCompile(`^[a-z0-9][a-z0-9_.-]{0,62}$`)
)

// Manager launches sandboxes and tracks their lifecycle. Each sandbox's record is persisted to
// <data>/sandboxes/<id>/sandbox.json so VMs that outlive the daemon are found again when it restarts.
type Manager struct {
	registry *registry.Registry

	mu        sync.Mutex
	sandboxes []*api.Sandbox
	// stopping holds sandboxes Stop was called for, whose exit is expected rather than an error.
	stopping map[string]bool
	// busy holds sandboxes being created, started, stopped or destroyed, which other operations must wait for.
	busy map[string]bool
	// exited has a channel for each running sandbox that is closed when its VM exits.
	exited map[string]chan struct{}

	// network connects sandboxes to the network. It is nil when the host can't, for the reason in networkErr.
	network    *network.Manager
	networkErr error

	// mcp relays running sandboxes' MCP connections, for those offered MCP servers.
	mcp map[string]*mcpRelay
}

// New creates a Manager and re-attaches to sandboxes left running by a previous daemon process. net is nil if the
// host can't network sandboxes, for the reason netErr; sandboxes without network access still work then.
func New(reg *registry.Registry, net *network.Manager, netErr error) *Manager {
	s := &Manager{
		registry:   reg,
		network:    net,
		networkErr: netErr,
		stopping:   map[string]bool{},
		busy:       map[string]bool{},
		exited:     map[string]chan struct{}{},
		mcp:        map[string]*mcpRelay{},
	}

	if err := s.recover(); err != nil {
		log.Printf("recover sandboxes: %v", err)
	}

	s.prune()

	// Remove tap devices of sandboxes that stopped while sbxd wasn't running.
	if net != nil {
		net.Prune()
	}

	return s
}

// List returns a snapshot of all known sandboxes, newest first.
func (s *Manager) List() []api.Sandbox {
	s.mu.Lock()

	out := make([]api.Sandbox, 0, len(s.sandboxes))
	for _, sb := range s.sandboxes {
		out = append(out, *sb)
	}
	s.mu.Unlock()

	for i := range out {
		out[i].DiskUsage = allocatedBytes(s.sandboxDir(out[i].ID))
	}

	slices.SortFunc(out, func(a, b api.Sandbox) int { return b.StartedAt.Compare(a.StartedAt) })

	return out
}

// Storage reports the free space on the filesystem holding sbxd's data, which sandboxes and images grow into.
func (s *Manager) Storage() (api.Storage, error) {
	var st unix.Statfs_t
	if err := unix.Statfs(s.registry.Dir(), &st); err != nil {
		return api.Storage{}, err
	}

	return api.Storage{
		Dir:   s.registry.Dir(),
		Free:  int64(st.Bavail) * st.Bsize,
		Total: int64(st.Blocks) * st.Bsize,
	}, nil
}

// allocatedBytes is the space the files under dir take on disk, which for sparse files like grown sandbox disks is
// less than their size. Files hard-linked from elsewhere, such as the kernel, are counted too.
func allocatedBytes(dir string) int64 {
	var total int64

	filepath.WalkDir(dir, func(_ string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return nil
		}

		info, err := d.Info()
		if err != nil {
			return nil
		}

		if st, ok := info.Sys().(*syscall.Stat_t); ok {
			total += st.Blocks * 512
		}

		return nil
	})

	return total
}

// Launch creates a sandbox from the registry kernel and rootfs images a request names, and boots it. The sandbox gets
// its own copy of the rootfs and its own link to the kernel, so it can be started again after it stops even if the
// images are removed. If booting fails, nothing of the sandbox is left behind. owner is the user launching it, whose
// MCP service the sandbox's MCP connections go to, or -1 if unknown, which only works for sandboxes that use none.
func (s *Manager) Launch(req api.LaunchRequest, owner int) (api.Sandbox, error) {
	kernel, err := s.registry.GetImage(req.KernelID)
	if err != nil {
		return api.Sandbox{}, fmt.Errorf("kernel: %w", err)
	}

	if kernel.Kind != api.ImageKindKernel {
		return api.Sandbox{}, api.Invalidf("image %q is a %s, not a kernel", kernel.Name, kernel.Kind)
	}

	rootfs, err := s.registry.GetImage(req.RootfsID)
	if err != nil {
		return api.Sandbox{}, fmt.Errorf("rootfs: %w", err)
	}

	if rootfs.Kind != api.ImageKindRootfs {
		return api.Sandbox{}, api.Invalidf("image %q is a %s, not a rootfs", rootfs.Name, rootfs.Kind)
	}

	netAccess, policy, err := resolveNetwork(req.Network, rootfs)
	if err != nil {
		return api.Sandbox{}, err
	}

	if !policy.Empty() && s.network == nil {
		return api.Sandbox{}, api.Invalidf("sandbox networking is unavailable on this host: %v", s.networkErr)
	}

	res, err := resolveResources(req.Resources)
	if err != nil {
		return api.Sandbox{}, err
	}

	mcp, err := validateMCP(req.MCP, owner)
	if err != nil {
		return api.Sandbox{}, err
	}

	if req.Name != "" && !validName(req.Name) {
		return api.Sandbox{}, api.Invalidf("invalid sandbox name %q: use lowercase letters, digits, '.', '_' and '-'",
			req.Name)
	}

	now := time.Now().UTC()
	sb := &api.Sandbox{
		ID:        "vm-" + strings.ReplaceAll(uuid.NewString(), "-", "")[:12],
		Name:      req.Name,
		KernelID:  kernel.ID,
		RootfsID:  rootfs.ID,
		State:     api.SandboxStopped,
		CreatedAt: now,
		StartedAt: now,
		Network:   netAccess,
		Resources: res,
		MCP:       mcp,
		OwnerUID:  owner,
	}

	// Claim the name and mark the sandbox busy in one step, so concurrent launches can't take the same name and
	// nothing else touches the sandbox before it is ready.
	s.mu.Lock()
	if req.Name != "" && slices.ContainsFunc(s.sandboxes, func(o *api.Sandbox) bool { return o.Name == req.Name }) {
		s.mu.Unlock()
		return api.Sandbox{}, api.Invalidf("a sandbox named %q already exists", req.Name)
	}

	s.sandboxes = append(s.sandboxes, sb)
	s.busy[sb.ID] = true
	s.mu.Unlock()

	defer s.release(sb.ID)

	if err := s.create(sb, kernel, rootfs); err != nil {
		s.forget(sb.ID)
		return api.Sandbox{}, err
	}

	if err := s.boot(sb); err != nil {
		s.forget(sb.ID)
		return api.Sandbox{}, err
	}

	return s.snapshot(sb), nil
}

// create gives a new sandbox its directory, disk and kernel, and saves its record.
func (s *Manager) create(sb *api.Sandbox, kernel, rootfs api.Image) error {
	dir := s.sandboxDir(sb.ID)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}

	disk, err := prepareRootfs(dir, rootfs, sb.Resources.DiskGiB)
	if err != nil {
		return fmt.Errorf("prepare rootfs: %w", err)
	}

	kernelPath := filepath.Join(dir, "vmlinux")
	if err := linkOrCopy(kernel.Path, kernelPath); err != nil {
		return fmt.Errorf("prepare kernel: %w", err)
	}

	sb.Boot = api.BootConfig{Kernel: kernelPath, Disk: disk, ReadOnly: rootfs.ReadOnly(), Init: rootfs.Init}

	return s.saveRecord(s.snapshot(sb))
}

// forget removes a sandbox that failed to launch, with everything it left on the host.
func (s *Manager) forget(id string) {
	if err := s.removeFiles(id); err != nil {
		log.Printf("sandbox %s: clean up failed launch: %v", id, err)
	}

	s.mu.Lock()
	s.sandboxes = slices.DeleteFunc(s.sandboxes, func(sb *api.Sandbox) bool { return sb.ID == id })
	s.mu.Unlock()
}

// Start boots a stopped sandbox again from its disk.
func (s *Manager) Start(ref string) (api.Sandbox, error) {
	sb, err := s.acquire(ref)
	if err != nil {
		return api.Sandbox{}, err
	}
	defer s.release(sb.ID)

	s.mu.Lock()
	state := sb.State
	s.mu.Unlock()

	if state == api.SandboxRunning {
		return api.Sandbox{}, api.Invalidf("sandbox %s is already running", sb.ID)
	}

	if sb.Boot.Disk == "" {
		return api.Sandbox{}, api.Invalidf("sandbox %s was created by an older sbxd and can't be started again; "+
			"destroy it", sb.ID)
	}

	if err := s.boot(sb); err != nil {
		return api.Sandbox{}, err
	}

	return s.snapshot(sb), nil
}

// boot starts a sandbox's VM from its boot configuration and returns once it is running. The VM runs in its own
// session with its console written to a file, so it keeps running if the daemon exits. The caller must hold the
// sandbox busy.
func (s *Manager) boot(sb *api.Sandbox) error {
	_, policy, err := resolveNetwork(&sb.Network, api.Image{})
	if err != nil {
		return err
	}

	// The jailer requires its chroot base directory to exist already, and refuses to reuse an old chroot.
	if err := os.MkdirAll(jailerBaseDir, 0o755); err != nil {
		return fmt.Errorf("create jailer directory: %w", err)
	}

	if err := removeJail(sb.ID); err != nil {
		return err
	}

	// Sandboxes allowed no network get no network device at all. Others need theirs before Firecracker starts.
	var iface *api.NetworkInterface

	if !policy.Empty() {
		ni, err := s.attachNetwork(sb.ID, nil, policy)
		if err != nil {
			return err
		}

		iface = &ni
	}

	launched := false

	defer func() {
		if !launched && iface != nil {
			s.network.Detach(sb.ID)
		}
	}()

	console, err := os.OpenFile(filepath.Join(s.sandboxDir(sb.ID), "console.log"),
		os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o640)
	if err != nil {
		return fmt.Errorf("create console log: %w", err)
	}

	// The child gets its own copy of the descriptor, so ours can be closed once it has started.
	defer console.Close()

	// The SDK stops the VM when the contexts passed to NewMachine and Start are cancelled. They are never
	// cancelled here so the VM's lifetime is independent of this call and of the sbx process.
	ctx := context.Background()

	m, err := firecracker.NewMachine(ctx, machineConfig(sb, iface),
		firecracker.WithProcessRunner(jailerCommand(sb.ID, apiSock, console)))
	if err != nil {
		return fmt.Errorf("new machine: %w", err)
	}

	// Kill the VM if it hasn't finished booting in time.
	bootTimer := time.AfterFunc(bootTimeout, func() { m.StopVMM() })

	if err := m.Start(ctx); err != nil {
		bootTimer.Stop()
		return fmt.Errorf("start machine: %w", err)
	}

	if !bootTimer.Stop() {
		return fmt.Errorf("start machine: timed out after %s", bootTimeout)
	}

	pid, err := m.PID()
	if err != nil {
		m.StopVMM()
		return fmt.Errorf("get VM pid: %w", err)
	}

	s.mu.Lock()
	sb.State = api.SandboxRunning
	sb.Error = ""
	sb.PID = pid
	sb.SocketPath = m.Cfg.SocketPath
	sb.StartedAt = time.Now().UTC()
	sb.Interface = iface
	rec := *sb
	s.mu.Unlock()

	if err := s.saveRecord(rec); err != nil {
		m.StopVMM()
		return fmt.Errorf("save sandbox record: %w", err)
	}

	// From here markStopped detaches the network when the VM exits.
	launched = true

	// The sandbox works without its MCP servers, so a failure is only logged.
	if err := s.startMCP(rec); err != nil {
		log.Printf("sandbox %s: %v", sb.ID, err)
	}

	exited := make(chan struct{})

	s.mu.Lock()
	s.exited[sb.ID] = exited
	s.mu.Unlock()

	go func() {
		// Wait reaps the child; it returns the exit error if the VM did not shut down cleanly.
		s.markStopped(sb, m.Wait(context.Background()))
	}()

	return nil
}

func machineConfig(sb *api.Sandbox, iface *api.NetworkInterface) firecracker.Config {
	return firecracker.Config{
		// Without a log path Firecracker logs to stdout, which jailerCommand sends to the console log.
		SocketPath: apiSock,
		Seccomp:    firecracker.SeccompConfig{Enabled: true},
		JailerCfg: &firecracker.JailerConfig{
			ID:             sb.ID,
			UID:            new(JailerUID),
			GID:            new(JailerGID),
			NumaNode:       new(0),
			ExecFile:       FirecrackerBin,
			JailerBinary:   jailerBin,
			ChrootBaseDir:  jailerBaseDir,
			CgroupVersion:  "2",
			Daemonize:      false,
			ChrootStrategy: firecracker.NewNaiveChrootStrategy(sb.Boot.Kernel),
		},
		KernelImagePath: sb.Boot.Kernel,
		Drives: []models.Drive{
			{
				DriveID:      new("rootfs"),
				PathOnHost:   new(sb.Boot.Disk),
				IsRootDevice: new(true),
				IsReadOnly:   new(sb.Boot.ReadOnly),
				// Pass the guest's flushes on to the host, so data the guest synced survives a host crash too.
				CacheType: new(models.DriveCacheTypeWriteback),
			},
		},
		MachineCfg: models.MachineConfiguration{
			VcpuCount:  new(int64(sb.Resources.CPUs)),
			MemSizeMib: new(int64(sb.Resources.MemoryMiB)),
		},
		VsockDevices: []firecracker.VsockDevice{
			{ID: "vsock", Path: vsockPath, CID: guestCID},
		},
		NetworkInterfaces: firecrackerInterfaces(iface),
		KernelArgs:        kernelArgs(sb.Boot.Init),
		// Left nil, the SDK passes SIGTERM and other signals sbxd gets on to every VM it started, so restarting
		// sbxd would kill them. Sandboxes outlive sbxd, and sbxd stops them itself when it means to.
		ForwardSignals: []os.Signal{},
	}
}

// resolveResources fills in defaults and checks limits.
func resolveResources(r api.Resources) (api.Resources, error) {
	if r.CPUs == 0 {
		r.CPUs = defaultCPUs
	}

	if r.MemoryMiB == 0 {
		r.MemoryMiB = defaultMemoryMiB
	}

	if r.DiskGiB == 0 {
		r.DiskGiB = defaultDiskGiB
	}

	switch {
	case r.CPUs < 1 || r.CPUs > maxCPUs:
		return r, api.Invalidf("cpus must be between 1 and %d", maxCPUs)
	case r.MemoryMiB < 128 || r.MemoryMiB > maxMemoryMiB:
		return r, api.Invalidf("memory must be between 128 and %d MiB", maxMemoryMiB)
	case r.DiskGiB < 1 || r.DiskGiB > maxDiskGiB:
		return r, api.Invalidf("disk must be between 1 and %d GiB", maxDiskGiB)
	}

	return r, nil
}

// Stop shuts a running sandbox down and returns once its VM has exited. sbx-init is asked over vsock to stop its
// processes, sync the disk and power off; other guests get a Ctrl-Alt-Del. Guests that don't shut down in time are
// killed. The sandbox's disk is kept.
func (s *Manager) Stop(ref string) error {
	sb, err := s.acquire(ref)
	if err != nil {
		return err
	}
	defer s.release(sb.ID)

	return s.stop(sb)
}

// StopAll shuts every running sandbox down in parallel, as Stop does, and returns once they have all stopped.
func (s *Manager) StopAll() {
	var wg sync.WaitGroup

	for _, sb := range s.List() {
		if sb.State != api.SandboxRunning {
			continue
		}

		wg.Go(func() {
			if err := s.Stop(sb.ID); err != nil {
				log.Printf("sandbox %s: %v", sb.ID, err)
			}
		})
	}

	wg.Wait()
}

func (s *Manager) stop(sb *api.Sandbox) error {
	s.mu.Lock()
	running := sb.State == api.SandboxRunning
	pid, id := sb.PID, sb.ID
	exited := s.exited[id]
	s.mu.Unlock()

	// Make sure the PID still belongs to this VM before signalling it.
	if !running || exited == nil || !isSandboxProcess(pid, id) {
		return nil
	}

	s.mu.Lock()
	s.stopping[id] = true
	s.mu.Unlock()

	// sbx-init shuts down when asked over vsock. Other guests, such as ones running systemd, may answer
	// Ctrl-Alt-Del instead, if their kernel has a keyboard driver.
	err := s.requestShutdown(id)
	if err != nil {
		err = sendCtrlAltDel(filepath.Join(chrootDir(id), apiSock))
	}

	if err != nil {
		log.Printf("sandbox %s: ask guest to shut down: %v; killing it", id, err)
	} else {
		select {
		case <-exited:
			return nil
		case <-time.After(shutdownTimeout):
			log.Printf("sandbox %s: guest didn't shut down within %s; killing it", id, shutdownTimeout)
		}
	}

	if err := unix.Kill(pid, unix.SIGKILL); err != nil && !errors.Is(err, unix.ESRCH) {
		return fmt.Errorf("stop sandbox: %w", err)
	}

	select {
	case <-exited:
		return nil
	case <-time.After(killTimeout):
		return fmt.Errorf("stop sandbox: VM process %d didn't exit after being killed", pid)
	}
}

// requestShutdown asks a guest's sbx-init to shut down.
func (s *Manager) requestShutdown(id string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, err := s.DialGuest(ctx, id, api.ControlPort)
	if err != nil {
		return err
	}
	defer conn.Close()

	if err := conn.SetDeadline(time.Now().Add(5 * time.Second)); err != nil {
		return err
	}

	if _, err := io.WriteString(conn, "shutdown\n"); err != nil {
		return err
	}

	reply, err := bufio.NewReader(conn).ReadString('\n')
	if err != nil {
		return fmt.Errorf("shutdown request: %w", err)
	}

	if reply != "ok\n" {
		return fmt.Errorf("shutdown request: guest answered %q", reply)
	}

	return nil
}

// sendCtrlAltDel presses Ctrl-Alt-Del in a VM through Firecracker's API.
func sendCtrlAltDel(socket string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c := firecracker.NewClient(socket, nil, false)
	action := models.InstanceActionInfoActionTypeSendCtrlAltDel

	_, err := c.CreateSyncAction(ctx, &models.InstanceActionInfo{ActionType: &action})

	return err
}

// Destroy stops a sandbox if it is running and removes it and everything it has on the host: its VM, network
// device and firewall rules, jail, cgroup, disk and logs. It is safe to retry if it fails part way.
func (s *Manager) Destroy(ref string) error {
	sb, err := s.acquire(ref)
	if err != nil {
		return err
	}
	defer s.release(sb.ID)

	// stop returns once markStopped has detached the network and saved the record.
	if err := s.stop(sb); err != nil {
		return err
	}

	if err := s.removeFiles(sb.ID); err != nil {
		return fmt.Errorf("destroy sandbox %s: %w", sb.ID, err)
	}

	s.mu.Lock()
	s.sandboxes = slices.DeleteFunc(s.sandboxes, func(o *api.Sandbox) bool { return o.ID == sb.ID })
	s.mu.Unlock()

	return nil
}

// removeFiles removes a stopped sandbox's jail, cgroup and directory.
func (s *Manager) removeFiles(id string) error {
	if !vmIDPattern.MatchString(id) {
		return fmt.Errorf("refusing to remove files of malformed sandbox ID %q", id)
	}

	var errs []error

	if err := removeJail(id); err != nil {
		errs = append(errs, err)
	}

	// Remove the record first, so a sandbox whose removal fails part way isn't found again with half its files.
	if err := os.Remove(filepath.Join(s.sandboxDir(id), "sandbox.json")); err != nil &&
		!errors.Is(err, os.ErrNotExist) {
		errs = append(errs, err)
	}

	if err := os.RemoveAll(s.sandboxDir(id)); err != nil {
		errs = append(errs, err)
	}

	return errors.Join(errs...)
}

// removeJail removes a VM's chroot and cgroup, which the jailer creates on every start and leaves behind when the VM
// exits. The chroot holds hard links to the sandbox's kernel and disk, so removing it doesn't touch them.
func removeJail(id string) error {
	if !vmIDPattern.MatchString(id) {
		return fmt.Errorf("refusing to remove jail of malformed sandbox ID %q", id)
	}

	var errs []error

	if err := os.RemoveAll(filepath.Dir(chrootDir(id))); err != nil {
		errs = append(errs, fmt.Errorf("remove jail: %w", err))
	}

	cgroup := filepath.Join(cgroupBase, filepath.Base(FirecrackerBin), id)
	if err := unix.Rmdir(cgroup); err != nil && !errors.Is(err, unix.ENOENT) {
		errs = append(errs, fmt.Errorf("remove cgroup %s: %w", cgroup, err))
	}

	return errors.Join(errs...)
}

// prune removes what sandboxes that are no longer running left behind: jails and cgroups, which are recreated on
// every start, and directories of sandboxes whose launch or destruction was cut short.
func (s *Manager) prune() {
	s.mu.Lock()
	running := map[string]bool{}
	known := map[string]bool{}

	for _, sb := range s.sandboxes {
		known[sb.ID] = true
		running[sb.ID] = sb.State == api.SandboxRunning
	}
	s.mu.Unlock()

	jails, _ := os.ReadDir(filepath.Join(jailerBaseDir, filepath.Base(FirecrackerBin)))
	cgroups, _ := os.ReadDir(filepath.Join(cgroupBase, filepath.Base(FirecrackerBin)))

	for _, e := range slices.Concat(jails, cgroups) {
		if id := e.Name(); e.IsDir() && vmIDPattern.MatchString(id) && !running[id] {
			if err := removeJail(id); err != nil {
				log.Printf("prune sandbox %s: %v", id, err)
			}
		}
	}

	dirs, _ := os.ReadDir(filepath.Join(s.registry.Dir(), "sandboxes"))
	for _, e := range dirs {
		if id := e.Name(); e.IsDir() && vmIDPattern.MatchString(id) && !known[id] {
			log.Printf("prune sandbox %s: removing directory without a record", id)

			if err := os.RemoveAll(s.sandboxDir(id)); err != nil {
				log.Printf("prune sandbox %s: %v", id, err)
			}
		}
	}
}

// validName reports whether a sandbox name is well formed and can't be mistaken for an ID.
func validName(name string) bool {
	return namePattern.MatchString(name) && !vmIDPattern.MatchString(name)
}

// acquire finds a sandbox by ID or name and marks it busy until release is called.
func (s *Manager) acquire(ref string) (*api.Sandbox, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sb := s.findLocked(ref)
	if sb == nil {
		return nil, fmt.Errorf("sandbox %q %w", ref, api.ErrNotFound)
	}

	if s.busy[sb.ID] {
		return nil, api.Invalidf("sandbox %s is busy starting, stopping or being destroyed; try again", sb.ID)
	}

	s.busy[sb.ID] = true

	return sb, nil
}

func (s *Manager) release(id string) {
	s.mu.Lock()
	delete(s.busy, id)
	s.mu.Unlock()
}

// findLocked returns the sandbox with the given ID or name, or nil.
func (s *Manager) findLocked(ref string) *api.Sandbox {
	for _, sb := range s.sandboxes {
		if sb.ID == ref || sb.Name != "" && sb.Name == ref {
			return sb
		}
	}

	return nil
}

// Get returns a sandbox by ID or name.
func (s *Manager) Get(ref string) (api.Sandbox, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	sb := s.findLocked(ref)
	if sb == nil {
		return api.Sandbox{}, fmt.Errorf("sandbox %q %w", ref, api.ErrNotFound)
	}

	return *sb, nil
}

func (s *Manager) snapshot(sb *api.Sandbox) api.Sandbox {
	s.mu.Lock()
	defer s.mu.Unlock()

	return *sb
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

func (s *Manager) readLog(ref, name string, limit int64) ([]byte, error) {
	sb, err := s.Get(ref)
	if err != nil {
		return nil, err
	}

	f, err := os.Open(filepath.Join(s.sandboxDir(sb.ID), name))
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

// kernelArgs returns the guest kernel command line for a root filesystem's init program.
func kernelArgs(init string) string {
	args := "console=ttyS0 reboot=k panic=1 pci=off"
	if init != "" {
		args += " init=" + init
	}

	return args
}

// DialGuest opens a stream to a vsock port in a running sandbox, given by ID or name.
func (s *Manager) DialGuest(ctx context.Context, ref string, port uint32) (net.Conn, error) {
	sb, err := s.Get(ref)
	if err != nil {
		return nil, err
	}

	if sb.State != api.SandboxRunning {
		return nil, api.Invalidf("sandbox %s is not running; start it with sbxctl start", sb.ID)
	}

	id := sb.ID

	// A guest that has just booted may not be listening yet. Keep trying for a while rather than failing whoever
	// connects right after launch or start.
	for {
		conn, err := s.dialGuest(ctx, id, port)
		if err == nil || time.Since(sb.StartedAt) > bootGrace || ctx.Err() != nil {
			return conn, err
		}

		select {
		case <-ctx.Done():
			return nil, err
		case <-time.After(100 * time.Millisecond):
		}
	}
}

// dialGuest makes one attempt to connect to a guest vsock port.
func (s *Manager) dialGuest(ctx context.Context, id string, port uint32) (net.Conn, error) {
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
		// Info keeps Firecracker's API and lifecycle messages. Debug logs every vsock packet, which floods the
		// console log with the traffic of shells, exec and Git, and pushes the guest's own messages out of view.
		WithFirecrackerArgs("--api-sock", apiSock, "--level", "Info").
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

		if err := s.startMCP(*sb); err != nil {
			log.Printf("sandbox %s: %v", sb.ID, err)
		}

		s.exited[sb.ID] = make(chan struct{})

		// The wait must happen inside the goroutine: as an argument of the go statement it would be evaluated
		// here, blocking startup until the VM exits.
		go func() { s.markStopped(sb, waitPidfd(pidfd)) }()
	}

	return nil
}

func (s *Manager) markStopped(sb *api.Sandbox, exitErr error) {
	s.detachNetwork(sb)
	s.stopMCP(sb.ID)

	s.mu.Lock()
	sb.State = api.SandboxStopped

	// A VM killed by Stop exits with "signal: terminated", which is what was asked for.
	if exitErr != nil && !s.stopping[sb.ID] {
		sb.Error = exitErr.Error()
	}

	delete(s.stopping, sb.ID)

	exited := s.exited[sb.ID]
	delete(s.exited, sb.ID)

	rec := *sb
	s.mu.Unlock()

	if err := s.saveRecord(rec); err != nil {
		log.Printf("save sandbox %s: %v", sb.ID, err)
	}

	if exited != nil {
		close(exited)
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

// prepareRootfs gives a sandbox its own root filesystem in dir. The jailer hard-links drives into the chroot, so a
// writable image must be copied first or every sandbox would share (and corrupt) the registry's copy. Writable ext4
// images smaller than diskGiB grow to it; the file is sparse, so space the guest doesn't use costs nothing.
func prepareRootfs(dir string, img api.Image, diskGiB int) (string, error) {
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

	if img.Format == api.FormatExt4 {
		if err := growExt4(dst, int64(diskGiB)<<30); err != nil {
			return "", err
		}
	}

	// The jailed firecracker process drops to JailerUID and must be able to write its disk.
	if err := os.Chown(dst, JailerUID, JailerGID); err != nil {
		return "", err
	}

	return dst, nil
}

// growExt4 grows an unmounted ext4 image and its filesystem to size bytes, unless it is already at least that big.
func growExt4(path string, size int64) error {
	info, err := os.Stat(path)
	if err != nil {
		return err
	}

	if info.Size() >= size {
		return nil
	}

	if err := os.Truncate(path, size); err != nil {
		return err
	}

	// resize2fs insists on a freshly checked filesystem. e2fsck exits 1 when it fixed something, which is fine.
	if out, err := exec.Command("e2fsck", "-f", "-p", path).CombinedOutput(); err != nil {
		var exitErr *exec.ExitError
		if !errors.As(err, &exitErr) || exitErr.ExitCode() > 1 {
			return fmt.Errorf("e2fsck: %w: %s", err, out)
		}
	}

	if out, err := exec.Command("resize2fs", path).CombinedOutput(); err != nil {
		return fmt.Errorf("resize2fs: %w: %s", err, out)
	}

	return nil
}

// linkOrCopy hard-links src to dst, or copies it if they are on different filesystems.
func linkOrCopy(src, dst string) error {
	err := os.Link(src, dst)
	if errors.Is(err, unix.EXDEV) {
		return copyFile(src, dst)
	}

	return err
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
