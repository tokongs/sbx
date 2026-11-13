// Command sbx-init is PID 1 in sandboxes built from container images. It mounts the kernel filesystems, starts the
// image's start scripts, reaps orphaned processes, serves shells and commands on vsock, and shuts the VM down
// cleanly when asked.
//
// sbx copies it into every root filesystem built from a container image, so it must be statically linked: build
// it with CGO_ENABLED=0.
package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"os"
	"os/signal"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"golang.org/x/sys/unix"
)

func main() {
	log.SetFlags(0)
	log.SetPrefix("sbx-init: ")

	// Coding agents in the guest run it as a bridge to the host's MCP servers.
	if len(os.Args) > 1 && os.Args[1] == "mcp" {
		os.Exit(mcpMain(os.Args[2:]))
	}

	if os.Getpid() != 1 {
		log.Fatal("must run as PID 1")
	}

	if err := setup(); err != nil {
		// Without the basics there is nothing useful to do, and PID 1 exiting panics the kernel, which stops the VM.
		log.Fatalf("setup: %v", err)
	}

	cfg, err := loadConfig(api.ImageConfigPath)
	if err != nil {
		log.Printf("image config: %v; using defaults", err)
	}

	reaper := newReaper()
	go reaper.run()

	runStartScripts(startDir, cfg, reaper)

	go func() {
		err := serveVsock(api.ShellPort, func(conn *os.File) { serveShell(conn, cfg, reaper) })
		log.Printf("shell server stopped: %v", err)
	}()

	go func() {
		err := serveVsock(api.ExecPort, func(conn *os.File) { serveExec(conn, cfg, reaper) })
		log.Printf("exec server stopped: %v", err)
	}()

	shutdown := make(chan struct{}, 1)

	go func() {
		err := serveVsock(api.ControlPort, func(conn *os.File) { serveControl(conn, shutdown) })
		log.Printf("control server stopped: %v", err)
	}()

	log.Printf("ready, serving shells on vsock port %d and commands on port %d", api.ShellPort, api.ExecPort)

	waitForShutdown(shutdown)
}

// serveControl answers one request from sbxd.
func serveControl(conn *os.File, shutdown chan<- struct{}) {
	defer closeConn(conn)

	line, err := readLine(conn, 256)
	if err != nil {
		return
	}

	switch line {
	case "shutdown":
		fmt.Fprintln(conn, "ok")

		select {
		case shutdown <- struct{}{}:
		default:
		}
	default:
		fmt.Fprintf(conn, "unknown request %q\n", line)
	}
}

// setup mounts the filesystems every program expects and prepares the system.
func setup() error {
	mounts := []struct {
		source, target, fstype string
		flags                  uintptr
		data                   string
		mode                   os.FileMode
	}{
		{"proc", "/proc", "proc", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, "", 0o555},
		{"sysfs", "/sys", "sysfs", unix.MS_NOSUID | unix.MS_NODEV | unix.MS_NOEXEC, "", 0o555},
		{"devtmpfs", "/dev", "devtmpfs", unix.MS_NOSUID, "mode=0755", 0o755},
		{"devpts", "/dev/pts", "devpts", unix.MS_NOSUID | unix.MS_NOEXEC, "gid=5,mode=0620,ptmxmode=0666", 0o755},
		{"tmpfs", "/dev/shm", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV, "mode=1777", 0o1777},
		{"tmpfs", "/run", "tmpfs", unix.MS_NOSUID | unix.MS_NODEV, "mode=0755", 0o755},
	}

	for _, m := range mounts {
		if err := os.MkdirAll(m.target, m.mode); err != nil {
			return err
		}

		// The kernel may already have mounted devtmpfs on /dev.
		err := unix.Mount(m.source, m.target, m.fstype, m.flags, m.data)
		if err != nil && !errors.Is(err, unix.EBUSY) {
			return fmt.Errorf("mount %s: %w", m.target, err)
		}
	}

	// Container images may leave /tmp out or with the wrong mode.
	if err := os.MkdirAll("/tmp", 0o1777); err != nil {
		return err
	}

	if err := os.Chmod("/tmp", 0o1777|os.ModeSticky); err != nil {
		return err
	}

	// /dev/ptmx must refer to the devpts instance mounted above.
	if err := os.Remove("/dev/ptmx"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	if err := os.Symlink("pts/ptmx", "/dev/ptmx"); err != nil {
		return err
	}

	if err := devLinks("/dev"); err != nil {
		return err
	}

	// Container runtimes such as Docker need the unified cgroup hierarchy. Without it everything else still works.
	if err := unix.Mount("cgroup2", "/sys/fs/cgroup", "cgroup2", unix.MS_NOSUID|unix.MS_NODEV|unix.MS_NOEXEC,
		"nsdelegate"); err != nil && !errors.Is(err, unix.EBUSY) {
		log.Printf("mount /sys/fs/cgroup: %v", err)
	}

	if err := writeResolvConf(); err != nil {
		log.Printf("configure DNS: %v", err)
	}

	if err := unix.Sethostname([]byte("sbx")); err != nil {
		return fmt.Errorf("set hostname: %w", err)
	}

	if err := loopbackUp(); err != nil {
		log.Printf("bring up loopback: %v", err)
	}

	// Turn Ctrl-Alt-Del, which Firecracker can send, into SIGINT so the VM shuts down cleanly instead of resetting.
	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_CAD_OFF); err != nil {
		log.Printf("disable Ctrl-Alt-Del: %v", err)
	}

	return nil
}

func loopbackUp() error {
	fd, err := unix.Socket(unix.AF_INET, unix.SOCK_DGRAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return err
	}
	defer unix.Close(fd)

	ifr, err := unix.NewIfreq("lo")
	if err != nil {
		return err
	}

	if err := unix.IoctlIfreq(fd, unix.SIOCGIFFLAGS, ifr); err != nil {
		return err
	}

	ifr.SetUint16(ifr.Uint16() | unix.IFF_UP)

	return unix.IoctlIfreq(fd, unix.SIOCSIFFLAGS, ifr)
}

func loadConfig(path string) (api.ContainerConfig, error) {
	var cfg api.ContainerConfig

	data, err := os.ReadFile(path)
	if err != nil {
		return cfg, err
	}

	return cfg, json.Unmarshal(data, &cfg)
}

// waitForShutdown blocks until init is asked to stop, by a signal or by sbxd, then stops every process and reboots,
// which makes Firecracker exit.
func waitForShutdown(requested <-chan struct{}) {
	sigs := make(chan os.Signal, 1)
	signal.Notify(sigs, unix.SIGINT, unix.SIGTERM)

	select {
	case sig := <-sigs:
		log.Printf("%v received, shutting down", sig)
	case <-requested:
		log.Print("shutdown requested, shutting down")
	}

	unix.Kill(-1, unix.SIGTERM)
	time.Sleep(2 * time.Second)
	unix.Kill(-1, unix.SIGKILL)

	unix.Sync()

	if err := unix.Reboot(unix.LINUX_REBOOT_CMD_RESTART); err != nil {
		log.Fatalf("reboot: %v", err)
	}
}

// devLinks creates the links into /proc that programs expect in dev, which devtmpfs leaves out and systemd, udev and
// container runtimes create elsewhere: /dev/fd, which bash's process substitution and many scripts use, and
// /dev/stdin, /dev/stdout and /dev/stderr. It replaces whatever is there already.
func devLinks(dev string) error {
	links := []struct{ name, target string }{
		{"fd", "/proc/self/fd"},
		{"stdin", "/proc/self/fd/0"},
		{"stdout", "/proc/self/fd/1"},
		{"stderr", "/proc/self/fd/2"},
	}

	for _, l := range links {
		path := dev + "/" + l.name

		if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}

		if err := os.Symlink(l.target, path); err != nil {
			return err
		}
	}

	return nil
}
