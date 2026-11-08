// Command sbxd is the privileged sbx daemon. It owns the image registry and launches Firecracker sandboxes through
// the jailer, and serves an HTTP API on a unix socket that the sbx GUI and sbxctl talk to.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"syscall"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/daemon"
	"github.com/tokongs/sbx/internal/registry"
	"github.com/tokongs/sbx/internal/sandbox"
)

func main() {
	socket := flag.String("socket", api.DefaultSocket, "unix socket to listen on")
	group := flag.String("group", "sbx", "group allowed to use the socket")
	dataDir := flag.String("data", envOr("SBX_DATA_DIR", "/var/lib/sbx"), "directory for images and sandbox state")
	initBin := flag.String("init", envOr("SBX_INIT", defaultInitBin), "static sbx-init program for container rootfs")
	flag.Parse()

	if os.Geteuid() != 0 {
		log.Print("warning: not running as root; launching sandboxes through the jailer will fail")
	}

	if err := run(*socket, *group, *dataDir, *initBin); err != nil {
		log.Fatal(err)
	}
}

// defaultInitBin is where task install:daemon installs sbx-init.
const defaultInitBin = "/usr/local/lib/sbx/sbx-init"

func run(socket, group, dataDir, initBin string) error {
	events := daemon.NewBroker()

	reg, err := registry.New(registry.Config{
		Dir:            dataDir,
		FirecrackerBin: sandbox.FirecrackerBin,
		InitBin:        initBin,
		OnProgress:     events.Publish,
	})
	if err != nil {
		return err
	}

	mgr := sandbox.New(reg)

	ln, err := listen(socket, group)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           daemon.NewServer(reg, mgr, events),
		ReadHeaderTimeout: 10 * time.Second,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	go func() {
		<-ctx.Done()

		// Sandboxes are not stopped: they run detached and are picked up again on the next start.
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		srv.Shutdown(shutdownCtx)
	}()

	log.Printf("sbxd listening on %s (data in %s)", socket, dataDir)

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	return nil
}

// listen creates the API socket, readable and writable only by root and the given group.
func listen(socket, group string) (net.Listener, error) {
	if err := os.MkdirAll(filepath.Dir(socket), 0o755); err != nil {
		return nil, fmt.Errorf("create socket directory: %w", err)
	}

	// A socket left behind by a crashed daemon would make Listen fail.
	if err := os.Remove(socket); err != nil && !errors.Is(err, os.ErrNotExist) {
		return nil, fmt.Errorf("remove stale socket: %w", err)
	}

	// Create the socket with restrictive permissions so there is no window where anyone can connect.
	oldMask := syscall.Umask(0o177)
	ln, err := net.Listen("unix", socket)
	syscall.Umask(oldMask)

	if err != nil {
		return nil, fmt.Errorf("listen on %s: %w", socket, err)
	}

	g, err := user.LookupGroup(group)
	if err != nil {
		log.Printf("warning: group %q not found; only sbxd's own user can use %s", group, socket)
		return ln, nil
	}

	gid, err := strconv.Atoi(g.Gid)
	if err != nil {
		ln.Close()
		return nil, fmt.Errorf("parse gid %q: %w", g.Gid, err)
	}

	if err := os.Chown(socket, 0, gid); err != nil {
		ln.Close()
		return nil, fmt.Errorf("chown socket: %w", err)
	}

	if err := os.Chmod(socket, 0o660); err != nil {
		ln.Close()
		return nil, fmt.Errorf("chmod socket: %w", err)
	}

	return ln, nil
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return fallback
}
