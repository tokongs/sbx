package main

import (
	"errors"
	"os"
	"os/exec"
	"os/signal"
	"sync"

	"golang.org/x/sys/unix"
)

// reaper waits for every child of PID 1, including orphans re-parented to it, and tells whoever started a process
// through it when that process exits. Processes must not be waited for any other way, such as exec.Cmd.Wait, or
// their exits get lost.
type reaper struct {
	mu      sync.Mutex
	waiters map[int]chan unix.WaitStatus
}

func newReaper() *reaper {
	return &reaper{waiters: map[int]chan unix.WaitStatus{}}
}

func (r *reaper) run() {
	sigchld := make(chan os.Signal, 1)
	signal.Notify(sigchld, unix.SIGCHLD)

	for {
		var ws unix.WaitStatus

		pid, err := unix.Wait4(-1, &ws, 0, nil)
		switch {
		case errors.Is(err, unix.ECHILD):
			<-sigchld
			continue
		case err != nil:
			continue
		}

		r.mu.Lock()
		if done, ok := r.waiters[pid]; ok {
			done <- ws
			close(done)
			delete(r.waiters, pid)
		}
		r.mu.Unlock()
	}
}

// start starts cmd and returns a channel that receives its wait status when it exits, and is then closed.
func (r *reaper) start(cmd *exec.Cmd) (<-chan unix.WaitStatus, error) {
	// Holding the lock across Start means the reaper can't look up the new process before it is registered, even if
	// it exits immediately.
	r.mu.Lock()
	defer r.mu.Unlock()

	if err := cmd.Start(); err != nil {
		return nil, err
	}

	done := make(chan unix.WaitStatus, 1)
	r.waiters[cmd.Process.Pid] = done

	return done, nil
}
