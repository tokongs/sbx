package main

import (
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"golang.org/x/sys/unix"
)

// defaultPath is used when the image doesn't set PATH, matching Docker's default.
const defaultPath = "/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin"

// serveShells accepts vsock connections on api.ShellPort and runs an interactive shell for each.
func serveShells(cfg api.ContainerConfig, r *reaper) error {
	fd, err := unix.Socket(unix.AF_VSOCK, unix.SOCK_STREAM|unix.SOCK_CLOEXEC, 0)
	if err != nil {
		return fmt.Errorf("create vsock socket: %w", err)
	}

	if err := unix.Bind(fd, &unix.SockaddrVM{CID: unix.VMADDR_CID_ANY, Port: api.ShellPort}); err != nil {
		return fmt.Errorf("bind vsock port %d: %w", api.ShellPort, err)
	}

	if err := unix.Listen(fd, 16); err != nil {
		return fmt.Errorf("listen on vsock: %w", err)
	}

	for {
		nfd, _, err := unix.Accept4(fd, unix.SOCK_CLOEXEC)
		if errors.Is(err, unix.EINTR) {
			continue
		}

		if err != nil {
			return fmt.Errorf("accept: %w", err)
		}

		go serveShell(os.NewFile(uintptr(nfd), "vsock"), cfg, r)
	}
}

// serveShell runs one shell on a new pty and connects it to conn until the shell exits or conn closes. sbxd sends
// "<rows> <cols> <TERM>\n" before anything else.
func serveShell(conn *os.File, cfg api.ContainerConfig, r *reaper) {
	defer conn.Close()

	if err := runShell(conn, cfg, r); err != nil {
		log.Printf("shell: %v", err)
		fmt.Fprintf(conn, "sbx-init: %v\r\n", err)
	}
}

func runShell(conn *os.File, cfg api.ContainerConfig, r *reaper) error {
	line, err := readLine(conn)
	if err != nil {
		return fmt.Errorf("read terminal settings: %w", err)
	}

	var (
		rows, cols uint16
		term       string
	)

	if _, err := fmt.Sscan(line, &rows, &cols, &term); err != nil {
		return fmt.Errorf("parse terminal settings %q: %w", line, err)
	}

	acct, err := resolveUser(cfg.User, "/etc/passwd", "/etc/group")
	if err != nil {
		return err
	}

	master, slave, err := openPTY(rows, cols)
	if err != nil {
		return err
	}
	defer master.Close()

	// Programs like sudo and ssh open the terminal by name, so the user must own it.
	if err := slave.Chown(int(acct.uid), int(acct.gid)); err != nil {
		slave.Close()
		return fmt.Errorf("chown pty: %w", err)
	}

	cmd := exec.Command(acct.shell)
	cmd.Env = shellEnv(cfg.Env, acct, term)
	cmd.Dir = workDir(cfg.WorkingDir, acct.home)
	cmd.Stdin, cmd.Stdout, cmd.Stderr = slave, slave, slave
	cmd.SysProcAttr = &syscall.SysProcAttr{
		Setsid:     true,
		Setctty:    true,
		Ctty:       0,
		Credential: &syscall.Credential{Uid: acct.uid, Gid: acct.gid, Groups: acct.groups},
	}

	done, err := r.start(cmd)
	slave.Close()

	if err != nil {
		return fmt.Errorf("start %s: %w", acct.shell, err)
	}

	pid := cmd.Process.Pid

	// The user went away: hang up the shell's session, as a terminal closing would.
	go func() {
		io.Copy(master, conn)
		unix.Kill(-pid, unix.SIGHUP)
	}()

	output := make(chan struct{})
	go func() {
		// Ends with EIO once every process has closed the terminal.
		io.Copy(conn, master)
		close(output)
	}()

	<-done

	// Let the shell's last output through, but don't wait for background jobs that still hold the terminal.
	select {
	case <-output:
	case <-time.After(500 * time.Millisecond):
	}

	return nil
}

// readLine reads up to a newline one byte at a time, so nothing after it is consumed.
func readLine(f *os.File) (string, error) {
	var line []byte

	b := make([]byte, 1)
	for len(line) < 256 {
		if _, err := f.Read(b); err != nil {
			return "", err
		}

		if b[0] == '\n' {
			return string(line), nil
		}

		line = append(line, b[0])
	}

	return "", errors.New("line too long")
}

// openPTY allocates a pseudo-terminal of the given size.
func openPTY(rows, cols uint16) (master, slave *os.File, err error) {
	master, err = os.OpenFile("/dev/ptmx", os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, nil, fmt.Errorf("open pty: %w", err)
	}

	fd := int(master.Fd())

	if err := unix.IoctlSetPointerInt(fd, unix.TIOCSPTLCK, 0); err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("unlock pty: %w", err)
	}

	n, err := unix.IoctlGetUint32(fd, unix.TIOCGPTN)
	if err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("get pty number: %w", err)
	}

	slave, err = os.OpenFile(fmt.Sprintf("/dev/pts/%d", n), os.O_RDWR|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		master.Close()
		return nil, nil, fmt.Errorf("open pty: %w", err)
	}

	if err := unix.IoctlSetWinsize(int(slave.Fd()), unix.TIOCSWINSZ, &unix.Winsize{Row: rows, Col: cols}); err != nil {
		master.Close()
		slave.Close()

		return nil, nil, fmt.Errorf("set pty size: %w", err)
	}

	return master, slave, nil
}

// shellEnv is the image's environment with the variables a login sets. The shell isn't a login shell, because
// profile scripts such as Debian's /etc/profile would replace the image's PATH.
func shellEnv(imageEnv []string, acct account, term string) []string {
	set := map[string]string{
		"HOME":    acct.home,
		"USER":    acct.name,
		"LOGNAME": acct.name,
		"SHELL":   acct.shell,
		"TERM":    term,
	}

	env := slices.DeleteFunc(slices.Clone(imageEnv), func(kv string) bool {
		name, _, _ := strings.Cut(kv, "=")
		_, override := set[name]

		return override
	})

	if !slices.ContainsFunc(env, func(kv string) bool { return strings.HasPrefix(kv, "PATH=") }) {
		env = append(env, "PATH="+defaultPath)
	}

	for _, name := range []string{"HOME", "USER", "LOGNAME", "SHELL", "TERM"} {
		if set[name] != "" {
			env = append(env, name+"="+set[name])
		}
	}

	return env
}

// workDir picks the image's WORKDIR, falling back to the user's home and then /.
func workDir(imageDir, home string) string {
	for _, dir := range []string{imageDir, home} {
		if dir == "" {
			continue
		}

		if info, err := os.Stat(dir); err == nil && info.IsDir() {
			return dir
		}
	}

	return "/"
}
