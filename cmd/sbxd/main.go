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
	"net/netip"
	"os"
	"os/exec"
	"os/signal"
	"os/user"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/daemon"
	"github.com/tokongs/sbx/internal/network"
	"github.com/tokongs/sbx/internal/registry"
	"github.com/tokongs/sbx/internal/sandbox"
)

func main() {
	socket := flag.String("socket", api.DefaultSocket, "unix socket to listen on")
	group := flag.String("group", "sbx", "group allowed to use the socket")
	dataDir := flag.String("data", envOr("SBX_DATA_DIR", "/var/lib/sbx"), "directory for images and sandbox state")
	initBin := flag.String("init", envOr("SBX_INIT", defaultInitBin), "static sbx-init program for container rootfs")
	subnet := flag.String("subnet", network.DefaultSubnet.String(), "IPv4 range for sandbox addresses (a /30 each)")
	dnsServers := flag.String("dns", "", "comma-separated DNS servers (host:port) sandboxes' resolvers forward to "+
		"(default: those in /etc/resolv.conf)")
	flag.Parse()

	if os.Geteuid() != 0 {
		log.Print("warning: not running as root; launching sandboxes through the jailer will fail")
	}

	netCfg, err := networkConfig(*subnet, *dnsServers)
	if err != nil {
		log.Fatal(err)
	}

	if err := run(*socket, *group, *dataDir, *initBin, netCfg); err != nil {
		log.Fatal(err)
	}
}

// defaultInitBin is where task install:daemon installs sbx-init.
const defaultInitBin = "/usr/local/lib/sbx/sbx-init"

func networkConfig(subnet, dnsServers string) (network.Config, error) {
	prefix, err := netip.ParsePrefix(subnet)
	if err != nil {
		return network.Config{}, fmt.Errorf("-subnet: %w", err)
	}

	cfg := network.Config{Subnet: prefix, TapUID: sandbox.JailerUID, TapGID: sandbox.JailerGID}

	for s := range strings.SplitSeq(dnsServers, ",") {
		if s = strings.TrimSpace(s); s != "" {
			cfg.Upstream = append(cfg.Upstream, s)
		}
	}

	return cfg, nil
}

func run(socket, group, dataDir, initBin string, netCfg network.Config) error {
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

	// Sandboxes without network access work even if the host can't network sandboxes.
	netMgr, netErr := network.New(netCfg)
	if netErr != nil {
		log.Printf("sandbox networking is unavailable: %v", netErr)
	}

	mgr := sandbox.New(reg, netMgr, netErr)

	ln, err := listen(socket, group)
	if err != nil {
		return err
	}

	srv := &http.Server{
		Handler:           daemon.NewServer(reg, mgr, events),
		ReadHeaderTimeout: 10 * time.Second,
		ConnContext:       daemon.ConnContext,
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	done := make(chan struct{})

	go func() {
		defer close(done)

		<-ctx.Done()

		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()

		srv.Shutdown(shutdownCtx)

		// Sandboxes run detached and are picked up again when sbxd restarts. When the whole system is going down,
		// though, they would be killed without a chance to write their data, so shut them down cleanly first.
		if systemShuttingDown() {
			log.Print("system is shutting down; stopping sandboxes")
			mgr.StopAll()
		}
	}()

	log.Printf("sbxd listening on %s (data in %s)", socket, dataDir)

	if err := srv.Serve(ln); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}

	<-done

	return nil
}

// systemShuttingDown reports whether systemd is stopping the system, as opposed to only restarting sbxd.
func systemShuttingDown() bool {
	// is-system-running exits non-zero in most states, including this one, so only its output counts.
	out, _ := exec.Command("systemctl", "is-system-running").Output()

	return strings.TrimSpace(string(out)) == "stopping"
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
