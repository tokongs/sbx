package main

import (
	"errors"
	"os"
	"strings"
)

// writeResolvConf points the guest at the DNS server the kernel was configured with. sbx passes the sandbox's
// address, gateway and DNS server with the kernel's ip= argument, and the kernel lists the DNS servers in
// /proc/net/pnp. Sandboxes without network have none, and their resolv.conf is left alone.
func writeResolvConf() error {
	data, err := os.ReadFile("/proc/net/pnp")
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return err
	}

	conf := resolvConf(string(data))
	if conf == "" {
		return nil
	}

	// Replace rather than write through it: images often make it a symlink to a resolver that isn't running here.
	if err := os.Remove("/etc/resolv.conf"); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}

	return os.WriteFile("/etc/resolv.conf", []byte(conf), 0o644)
}

// resolvConf turns the contents of /proc/net/pnp into a resolv.conf, or "" if it names no DNS server.
func resolvConf(pnp string) string {
	var b strings.Builder

	for line := range strings.SplitSeq(pnp, "\n") {
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "nameserver" && fields[1] != "0.0.0.0" {
			b.WriteString(line + "\n")
		}
	}

	return b.String()
}
