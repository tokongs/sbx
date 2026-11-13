package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/tokongs/sbx/internal/api"
)

const allowUsage = "usage: allow [-rm] [-sandbox <sandbox>] [<entry>...]"

// allowCmd lists a sandbox's network allowlist, or adds entries to it or removes them, while it runs.
func allowCmd(ctx context.Context, c *api.Client, args []string) error {
	flags := flag.NewFlagSet("allow", flag.ContinueOnError)
	remove := flags.Bool("rm", false, "remove the entries instead of adding them")
	ref := flags.String("sandbox", "", "the sandbox (default the sandbox of the nearest "+configName+")")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, allowUsage)
		flags.PrintDefaults()
	}

	if err := flags.Parse(args); err != nil {
		return err
	}

	if *ref == "" {
		name, err := defaultSandbox()
		if err != nil {
			return err
		}

		*ref = name
	}

	sb, err := findSandbox(ctx, c, *ref)
	if err != nil {
		return err
	}

	entries := flags.Args()

	if len(entries) == 0 {
		if *remove {
			return errors.New(allowUsage)
		}

		if len(sb.Network.Allow) == 0 {
			fmt.Fprintf(os.Stderr, "%s has no network access\n", sandboxRef(sb))
		}

		for _, e := range sb.Network.Allow {
			fmt.Println(e)
		}

		return nil
	}

	allow, changed := editAllow(sb.Network.Allow, entries, *remove)
	if len(changed) == 0 {
		fmt.Fprintf(os.Stderr, "%s: allowlist unchanged\n", sandboxRef(sb))
		return nil
	}

	updated, err := c.SetNetwork(ctx, sb.ID, api.Network{Allow: allow})
	if err != nil {
		return err
	}

	// A stopped sandbox gets it when it starts.
	if updated.State == api.SandboxRunning {
		if err := writeSandboxInfo(ctx, c, updated); err != nil {
			fmt.Fprintf(os.Stderr, "warning: describing the sandbox to agents in it: %v\n", err)
		}
	}

	verb := "allowed"
	if *remove {
		verb = "removed"
	}

	fmt.Fprintf(os.Stderr, "%s: %s %s\n", sandboxRef(sb), verb, strings.Join(changed, ", "))

	if sb.State != api.SandboxRunning {
		fmt.Fprintln(os.Stderr, "  it takes effect when the sandbox starts")
	} else if *remove {
		fmt.Fprintln(os.Stderr, "  open connections keep working; new ones need the name looked up again")
	}

	if cfg, err := projectConfig(); err == nil && cfg.path != "" {
		if name, err := cfg.sandboxName(); err == nil && (name == sb.Name || name == sb.ID) {
			fmt.Fprintf(os.Stderr, "  %s is unchanged; edit its allow to keep this for new sandboxes\n", cfg.path)
		}
	}

	return nil
}

// editAllow returns allow with entries added, or with remove, taken out, and the entries that changed it. Entries are
// compared as sbxd parses them, ignoring case and surrounding space.
func editAllow(allow, entries []string, remove bool) (result, changed []string) {
	normalize := func(e string) string { return strings.ToLower(strings.TrimSpace(e)) }
	has := func(list []string, e string) bool {
		return slices.ContainsFunc(list, func(o string) bool { return normalize(o) == normalize(e) })
	}

	result = slices.Clone(allow)

	for _, e := range entries {
		if normalize(e) == "" || has(changed, e) {
			continue
		}

		switch {
		case remove && has(result, e):
			result = slices.DeleteFunc(result, func(o string) bool { return normalize(o) == normalize(e) })
		case !remove && !has(result, e):
			result = append(result, strings.TrimSpace(e))
		default:
			continue
		}

		changed = append(changed, strings.TrimSpace(e))
	}

	if result == nil {
		result = []string{}
	}

	return result, changed
}

// findSandbox returns the sandbox with the given ID or name.
func findSandbox(ctx context.Context, c *api.Client, ref string) (api.Sandbox, error) {
	sandboxes, err := c.ListSandboxes(ctx)
	if err != nil {
		return api.Sandbox{}, err
	}

	for _, sb := range sandboxes {
		if sb.ID == ref || sb.Name != "" && sb.Name == ref {
			return sb, nil
		}
	}

	return api.Sandbox{}, fmt.Errorf("sandbox %q %w", ref, api.ErrNotFound)
}
