package network

import (
	"fmt"
	"os/exec"
	"strings"
)

// firewalldZone is the firewalld zone sandbox taps are put in while firewalld runs. firewalld's other zones reject
// what they don't expect, such as a sandbox's DNS queries to the host, and a reject in any table is final. Trusting
// the taps in firewalld is safe because sbx's own table runs before firewalld's and drops everything its rules don't
// allow, so firewalld only ever sees traffic sbx has already accepted.
const firewalldZone = "trusted"

// firewalldRunning reports whether firewalld is managing the host's firewall.
func firewalldRunning() bool {
	if _, err := exec.LookPath("firewall-cmd"); err != nil {
		return false
	}

	return exec.Command("firewall-cmd", "--state").Run() == nil
}

// trustInFirewalld puts a tap in firewalld's trusted zone, moving it out of any zone it was given, until firewalld
// is reloaded or the tap is removed. It does nothing if firewalld isn't running.
func trustInFirewalld(tap string) error {
	if !firewalldRunning() {
		return nil
	}

	out, err := exec.Command("firewall-cmd", "--zone="+firewalldZone, "--change-interface="+tap).CombinedOutput()
	if err != nil {
		return fmt.Errorf("add %s to firewalld's %s zone: %w: %s", tap, firewalldZone, err,
			strings.TrimSpace(string(out)))
	}

	return nil
}

// untrustInFirewalld removes a tap from firewalld's trusted zone, if it is there.
func untrustInFirewalld(tap string) {
	if !firewalldRunning() {
		return
	}

	// Fails harmlessly when the tap isn't in the zone, for instance after firewalld was reloaded.
	exec.Command("firewall-cmd", "--zone="+firewalldZone, "--remove-interface="+tap).Run()
}
