package main

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/tokongs/sbx/internal/api"
)

// sandboxInfoPath is where sbxctl describes a sandbox to what runs in it, relative to the sandbox user's home.
// Images point coding agents at it from their instructions, such as with an @~/.sbx/sandbox.md import in a
// CLAUDE.md, so agents know their resources and what they may reach.
const sandboxInfoPath = ".sbx/sandbox.md"

// sandboxInfo describes a sandbox for coding agents in it, as Markdown. It holds only what can change from one
// sandbox to the next; what's true of every sandbox from an image belongs in the image.
func sandboxInfo(sb api.Sandbox) string {
	var b strings.Builder

	fmt.Fprintln(&b, "# This sandbox")
	fmt.Fprintln(&b)
	fmt.Fprintf(&b, "This file is written by sbxctl on the host when the sandbox is launched or started, and when "+
		"its network allowlist changes. Editing it changes nothing.\n\n")

	fmt.Fprintf(&b, "- Name: %s\n", sandboxRef(sb))

	if r := sb.Resources; r.CPUs > 0 {
		fmt.Fprintf(&b, "- Resources: %d vCPUs, %d MiB of memory, a %d GiB disk\n", r.CPUs, r.MemoryMiB, r.DiskGiB)
	}

	fmt.Fprintln(&b)
	fmt.Fprintln(&b, "## Network")
	fmt.Fprintln(&b)

	switch allow := sb.Network.Allow; {
	case len(allow) == 0:
		fmt.Fprintln(&b, "None: the sandbox has no network device.")
	case len(allow) == 1 && allow[0] == "*":
		fmt.Fprintln(&b, "Every public address, on every port. Private ranges and the host are not reachable.")
	default:
		fmt.Fprintln(&b, "Only these destinations are reachable. Entries without a port allow ports 80 and 443, and "+
			"`*.example.com` matches subdomains only.")
		fmt.Fprintln(&b)

		for _, e := range allow {
			fmt.Fprintf(&b, "- `%s`\n", e)
		}
	}

	if len(sb.Network.Allow) > 0 {
		fmt.Fprintln(&b)
		fmt.Fprintf(&b, "Names that aren't allowed get a REFUSED answer from DNS, and connections to addresses "+
			"that weren't looked up through an allowed name are dropped. Don't retry or work around it: ask the "+
			"user to allow the destination with `sbxctl allow -sandbox %s <host>` on the host.\n", sandboxRef(sb))
	} else {
		fmt.Fprintln(&b)
		fmt.Fprintf(&b, "If the task needs the network, ask the user to stop the sandbox, allow what it needs with "+
			"`sbxctl allow -sandbox %s <host>` and start it again.\n", sandboxRef(sb))
	}

	if len(sb.MCP) > 0 {
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "## MCP servers")
		fmt.Fprintln(&b)
		fmt.Fprintln(&b, "These MCP servers run on the host, with the user's credentials, which are not in the "+
			"sandbox. They work without network access. Use them for what they offer instead of looking for "+
			"credentials or other ways in:")
		fmt.Fprintln(&b)

		for _, n := range sb.MCP {
			fmt.Fprintf(&b, "- `%s`\n", n)
		}

		fmt.Fprintln(&b)
		fmt.Fprintf(&b, "Coding agents have them registered as stdio servers running `%s mcp <name>`.\n", api.SbxInit)
	}

	return b.String()
}

// writeSandboxInfo writes sandboxInfo into the running sandbox, as its image's user.
func writeSandboxInfo(ctx context.Context, c *api.Client, sb api.Sandbox) error {
	var stderr strings.Builder

	script := `set -e
mkdir -p "$HOME/$(dirname "$1")"
cat > "$HOME/$1.tmp"
mv "$HOME/$1.tmp" "$HOME/$1"`

	code, err := c.RunExec(ctx, sandboxRef(sb), api.ExecRequest{Args: []string{"sh", "-c", script, "sh",
		sandboxInfoPath}}, strings.NewReader(sandboxInfo(sb)), io.Discard, &stderr)
	if err != nil {
		return fmt.Errorf("write ~/%s: %w", sandboxInfoPath, err)
	}

	if code != 0 {
		return fmt.Errorf("write ~/%s: sh exited with %d: %s", sandboxInfoPath, code, strings.TrimSpace(stderr.String()))
	}

	return nil
}

// updateSandboxInfo writes sandboxInfo into a sandbox that was just booted, once it accepts commands. The sandbox
// works without it, so failures are only reported.
func updateSandboxInfo(ctx context.Context, c *api.Client, sb api.Sandbox) {
	err := waitForGuest(ctx, c, sandboxRef(sb))
	if err == nil {
		err = writeSandboxInfo(ctx, c, sb)
	}

	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: describing the sandbox to agents in it: %v\n", err)
	}
}
