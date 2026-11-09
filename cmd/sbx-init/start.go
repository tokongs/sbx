package main

import (
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"syscall"

	"github.com/tokongs/sbx/internal/api"
	"golang.org/x/sys/unix"
)

// startDir holds the executables sbx-init starts at boot, in name order, as root. Images use it for services such
// as a Docker daemon, since sbx-init doesn't run their CMD. A script that starts a service should exec it in the
// foreground, so it stays a child of sbx-init.
const startDir = "/etc/sbx/start.d"

// runStartScripts starts every executable in dir without waiting for it, and logs when one exits. Their output goes
// to the console, which `sbxctl logs` shows.
func runStartScripts(dir string, cfg api.ContainerConfig, r *reaper) {
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}

	if err != nil {
		log.Printf("start scripts: %v", err)
		return
	}

	root := account{name: "root", home: "/root", shell: "/bin/sh"}
	env := shellEnv(cfg.Env, root, "dumb")

	for _, e := range entries {
		path := filepath.Join(dir, e.Name())

		info, err := os.Stat(path)
		if err != nil || !info.Mode().IsRegular() || info.Mode()&0o111 == 0 {
			continue
		}

		cmd := &exec.Cmd{
			Path:   path,
			Args:   []string{path},
			Env:    slices.Clone(env),
			Dir:    "/",
			Stdout: os.Stdout,
			Stderr: os.Stderr,
			// A session of its own, so shutting the VM down can signal it like everything else.
			SysProcAttr: &syscall.SysProcAttr{Setsid: true},
		}

		done, err := r.start(cmd)
		if err != nil {
			log.Printf("start %s: %v", path, err)
			continue
		}

		log.Printf("started %s", path)

		go func() {
			if ws := <-done; ws.ExitStatus() != 0 || ws.Signaled() {
				log.Printf("%s exited: %v", path, waitStatusString(ws))
			}
		}()
	}
}

func waitStatusString(ws unix.WaitStatus) string {
	if ws.Signaled() {
		return "killed by " + ws.Signal().String()
	}

	return fmt.Sprintf("exit status %d", ws.ExitStatus())
}
