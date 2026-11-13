package main

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"maps"
	"os"
	"os/exec"
	"os/signal"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/dockerenv"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

// defaultKernel is the kernel `task images:import` installs, which launch uses unless told otherwise.
const defaultKernel = "sbx-kernel"

// guestReadyTimeout bounds how long launch waits for a new sandbox's init to accept commands.
const guestReadyTimeout = 30 * time.Second

func listSandboxes(ctx context.Context, c *api.Client) error {
	sandboxes, err := c.ListSandboxes(ctx)
	if err != nil {
		return err
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tNAME\tSTATE\tSTARTED\tRESOURCES\tADDRESS\tNETWORK\tERROR")

	for _, sb := range sandboxes {
		addr := "-"
		if sb.Interface != nil && sb.State == api.SandboxRunning {
			addr = sb.Interface.GuestIP
		}

		name := sb.Name
		if name == "" {
			name = "-"
		}

		res := "-"
		if r := sb.Resources; r.CPUs > 0 {
			res = fmt.Sprintf("%d CPU, %d MiB, %d GiB", r.CPUs, r.MemoryMiB, r.DiskGiB)
		}

		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\t%s\t%s\n", sb.ID, name, sb.State,
			sb.StartedAt.Local().Format(time.DateTime), res, addr, describeNetwork(sb.Network),
			strings.Join(strings.Fields(sb.Error), " "))
	}

	return tw.Flush()
}

const launchUsage = `usage: launch [flags] [[<kernel>] <rootfs>]

Creates a sandbox from a rootfs image and boots it. The kernel defaults to ` + defaultKernel + `.

Settings come from the nearest ` + configName + ` in this directory or its parents, if there is one, and flags
override them. With a config file, the sandbox is named after the project directory and gets a copy of its Git
repository unless the file or flags say otherwise. If the file says how to build its image, launch builds it when
it doesn't exist yet. The dotfiles listed in ~/.config/sbx/config.toml are copied into every new sandbox.

Flags:`

func launch(ctx context.Context, c *api.Client, args []string) error {
	flags := flag.NewFlagSet("launch", flag.ContinueOnError)
	name := flags.String("name", "", "name the sandbox, so commands can use the name instead of its ID")
	allow := flags.String("allow", "", "comma-separated hosts the sandbox may reach, replacing the image's list")
	noNetwork := flags.Bool("no-network", false, "allow no network access")
	cpus := flags.Int("cpus", 0, "number of vCPUs (default 2)")
	memory := flags.Int("memory", 0, "memory in MiB (default 2048)")
	disk := flags.Int("disk", 0, "root filesystem size in GiB (default 16)")
	repo := flags.String("repo", "", "push the current branch of this local Git repository into the sandbox")
	dir := flags.String("dir", "", "where -repo goes in the sandbox (default ~/<repository name>)")
	mcp := flags.String("mcp", "", "comma-separated MCP servers from ~/.config/sbx/config.toml the sandbox may use")
	flags.Usage = func() {
		fmt.Fprintln(os.Stderr, launchUsage)
		flags.PrintDefaults()
	}

	configPath := flags.String("config", "", "read settings from this file instead of the nearest "+configName)

	if err := flags.Parse(args); err != nil {
		return err
	}

	set := map[string]bool{}
	flags.Visit(func(f *flag.Flag) { set[f.Name] = true })

	cfg, err := launchConfig(*configPath)
	if err != nil {
		return err
	}

	if cfg.path != "" {
		fmt.Fprintf(os.Stderr, "config: %s\n", cfg.path)
	}

	kernelRef, rootfsRef := cmp.Or(cfg.Kernel, defaultKernel), cfg.Image

	switch flags.NArg() {
	case 0:
	case 1:
		rootfsRef = flags.Arg(0)
	case 2:
		kernelRef, rootfsRef = flags.Arg(0), flags.Arg(1)
	default:
		flags.Usage()
		return errors.New("too many arguments")
	}

	if rootfsRef == "" {
		flags.Usage()
		return fmt.Errorf("launch needs a rootfs image, as an argument or as image in %s", configName)
	}

	if cfg.path != "" {
		if !set["name"] {
			if *name, err = cfg.sandboxName(); err != nil {
				return err
			}
		}

		if !set["cpus"] {
			*cpus = cfg.CPUs
		}

		if !set["memory"] {
			*memory = cfg.Memory
		}

		if !set["disk"] {
			*disk = cfg.Disk
		}

		if !set["dir"] {
			*dir = cfg.Dir
		}

		// The project's repository goes into the sandbox, if the project is in one.
		if !set["repo"] {
			if _, err := gitOutput(cfg.projectDir(), "rev-parse", "--show-toplevel"); err == nil {
				*repo = cfg.projectDir()
			}
		}
	}

	if *dir != "" && *repo == "" {
		return errors.New("-dir needs -repo")
	}

	var mcpServers []string

	switch {
	case set["mcp"]:
		mcpServers = splitList(*mcp)
	case cfg.path != "":
		mcpServers = cfg.MCP
	}

	var network *api.Network

	switch {
	case *noNetwork && *allow != "":
		return errors.New("-allow and -no-network can't be combined")
	case *noNetwork:
		network = &api.Network{Allow: []string{}}
	case *allow != "":
		network = &api.Network{Allow: strings.Split(*allow, ",")}
	case cfg.allowSet:
		network = &api.Network{Allow: append([]string{}, cfg.Allow...)}
	}

	// Check the user's config and the repository before creating anything.
	user, err := loadUserConfig()
	if err != nil {
		return err
	}

	if err := checkMCPServers(user, mcpServers); err != nil {
		return err
	}

	var src *hostRepo

	if *repo != "" {
		r, err := openHostRepo(*repo)
		if err != nil {
			return err
		}

		r.remotes = cfg.Remotes
		src = &r
	}

	kernel, err := resolveImage(ctx, c, api.ImageKindKernel, kernelRef)
	if err != nil {
		return err
	}

	rootfs, err := resolveImage(ctx, c, api.ImageKindRootfs, rootfsRef)
	if err != nil && cfg.Build != "" && rootfsRef == cfg.Image {
		// The project says how to build its image, so build it the first time.
		fmt.Fprintf(os.Stderr, "building image %s from %s\n", cfg.Image, cfg.resolve(cfg.Build))

		opts, berr := cfg.buildOptions()
		if berr != nil {
			return berr
		}

		rootfs, err = dockerenv.Build(ctx, c, opts)
	}

	if err != nil {
		return err
	}

	network = withUserAllow(network, rootfs, user.Allow)

	sb, err := c.Launch(ctx, api.LaunchRequest{
		KernelID:  kernel.ID,
		RootfsID:  rootfs.ID,
		Name:      *name,
		Network:   network,
		Resources: api.Resources{CPUs: *cpus, MemoryMiB: *memory, DiskGiB: *disk},
		MCP:       mcpServers,
	})
	if err != nil {
		return err
	}

	if sb.Interface != nil {
		fmt.Fprintf(os.Stderr, "network: %s (address %s)\n", describeNetwork(sb.Network), sb.Interface.GuestIP)
	} else {
		fmt.Fprintln(os.Stderr, "network: none")
	}

	if len(user.Dotfiles) > 0 {
		// The sandbox is usable without them, so a failure is only reported.
		err := waitForGuest(ctx, c, sandboxRef(sb))
		if err == nil {
			err = copyDotfiles(ctx, c, sandboxRef(sb), user.Dotfiles)
		}

		if err != nil {
			fmt.Fprintf(os.Stderr, "warning: %v; retry with: sbxctl dotfiles %s\n", err, sandboxRef(sb))
		}
	}

	// After the dotfiles, so they can't replace it.
	updateSandboxInfo(ctx, c, sb)

	if len(sb.MCP) > 0 {
		registerMCP(ctx, c, sb)
	}

	if src != nil {
		if err := seedRepo(ctx, c, sb, *src, *dir); err != nil {
			return fmt.Errorf("sandbox %s is running, but copying the repository failed: %w", sb.ID, err)
		}
	}

	fmt.Println(sandboxRef(sb))

	return nil
}

// withUserAllow adds the user's own allowlist entries to a sandbox's network access: the launch's, or the image's
// default when the launch doesn't set one. A sandbox that would get no network stays without.
func withUserAllow(network *api.Network, rootfs api.Image, extra []string) *api.Network {
	base := rootfs.NetworkAllow
	if network != nil {
		base = network.Allow
	}

	if len(extra) == 0 || len(base) == 0 {
		return network
	}

	allow := slices.Clone(base)

	for _, e := range extra {
		if !slices.Contains(allow, e) {
			allow = append(allow, e)
		}
	}

	return &api.Network{Allow: allow}
}

// launchConfig loads the config file launch uses: the given one, or else the project's, if any.
func launchConfig(path string) (config, error) {
	if path != "" {
		return loadConfig(path)
	}

	return projectConfig()
}

// sandboxRef is how to refer to a sandbox in commands and remote URLs: its name if it has one, else its ID.
func sandboxRef(sb api.Sandbox) string {
	if sb.Name != "" {
		return sb.Name
	}

	return sb.ID
}

func start(ctx context.Context, c *api.Client, args []string) error {
	args, err := sandboxArgs(args)
	if err != nil {
		return err
	}

	for _, ref := range args {
		sb, err := c.Start(ctx, ref)
		if err != nil {
			return err
		}

		// Its allowlist may have changed while it was stopped.
		updateSandboxInfo(ctx, c, sb)

		fmt.Println(sandboxRef(sb))
	}

	return nil
}

func stop(ctx context.Context, c *api.Client, args []string) error {
	args, err := sandboxArgs(args)
	if err != nil {
		return err
	}

	for _, ref := range args {
		if err := c.Stop(ctx, ref); err != nil {
			return err
		}
	}

	return nil
}

func destroy(ctx context.Context, c *api.Client, args []string) error {
	args, err := sandboxArgs(args)
	if err != nil {
		return err
	}

	for _, ref := range args {
		if err := c.Destroy(ctx, ref); err != nil {
			return err
		}

		fmt.Fprintf(os.Stderr, "destroyed %s\n", ref)
	}

	return nil
}

const execUsage = "usage: exec [-dir dir] [<sandbox>] -- <command> [args...]"

// execCmd runs a command in a sandbox with this process's standard streams and exits with its status.
func execCmd(ctx context.Context, c *api.Client, args []string) error {
	flags := flag.NewFlagSet("exec", flag.ContinueOnError)
	dir := flags.String("dir", "", "working directory (default the image's WORKDIR)")
	flags.Usage = func() { fmt.Fprintln(os.Stderr, execUsage) }

	if err := flags.Parse(args); err != nil {
		return err
	}

	rest := flags.Args()

	// The flag package consumes a "--" it reaches before any argument, which means no sandbox was given.
	if i := slices.Index(args, "--"); i >= 0 && len(rest) == len(args)-i-1 {
		name, err := defaultSandbox()
		if err != nil {
			return err
		}

		rest = append([]string{name}, rest...)
	} else if len(rest) > 1 && rest[1] == "--" {
		rest = append(rest[:1], rest[2:]...)
	}

	if len(rest) < 2 {
		return errors.New(execUsage)
	}

	code, err := c.RunExec(ctx, rest[0], api.ExecRequest{Args: rest[1:], Dir: *dir}, os.Stdin, os.Stdout,
		os.Stderr)
	if err != nil {
		return err
	}

	os.Exit(code)

	return nil
}

// shell connects the terminal to a shell in the sandbox until the shell exits.
func shell(ctx context.Context, c *api.Client, id string) error {
	in := int(os.Stdin.Fd())
	if !term.IsTerminal(in) {
		return errors.New("shell needs a terminal on stdin")
	}

	out := int(os.Stdout.Fd())

	cols, rows, err := term.GetSize(out)
	if err != nil {
		cols, rows = 80, 24
	}

	user, err := loadUserConfig()
	if err != nil {
		return err
	}

	conn, err := c.Shell(ctx, id, uint16(rows), uint16(cols), envOr("TERM", "xterm-256color"), user.Shell)
	if err != nil {
		return err
	}
	defer conn.Close()

	// Raw mode passes every key, including Ctrl-C, through to the guest.
	state, err := term.MakeRaw(in)
	if err != nil {
		return err
	}
	defer term.Restore(in, state)

	if !conn.Framed {
		fmt.Fprint(os.Stderr, "sbxctl: this image's sbx-init is too old to resize the terminal; rebuild it\r\n")
		go io.Copy(conn, os.Stdin)

		_, err = io.Copy(os.Stdout, conn)

		return err
	}

	w := &lockedWriter{w: conn}

	go io.Copy(api.FrameWriter{W: w, Type: api.FrameStdin}, os.Stdin)

	winch := make(chan os.Signal, 1)
	signal.Notify(winch, unix.SIGWINCH)
	defer signal.Stop(winch)

	go func() {
		for range winch {
			if cols, rows, err := term.GetSize(out); err == nil {
				api.WriteFrame(w, api.FrameResize, api.ResizePayload(uint16(rows), uint16(cols)))
			}
		}
	}()

	_, err = io.Copy(os.Stdout, conn)

	return err
}

// lockedWriter serializes writes, so frames written from several goroutines don't interleave.
type lockedWriter struct {
	mu sync.Mutex
	w  io.Writer
}

func (l *lockedWriter) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()

	return l.w.Write(p)
}

// hostRepo is a Git repository on the host that a sandbox gets a copy of.
type hostRepo struct {
	root   string
	branch string
	// remotes are Git remotes, by name, to add to the copy in the sandbox.
	remotes map[string]string
}

func openHostRepo(dir string) (hostRepo, error) {
	root, err := gitOutput(dir, "rev-parse", "--show-toplevel")
	if err != nil {
		return hostRepo{}, fmt.Errorf("%s is not in a Git repository: %w", dir, err)
	}

	if _, err := gitOutput(root, "rev-parse", "--verify", "-q", "HEAD"); err != nil {
		return hostRepo{}, fmt.Errorf("%s has no commits to copy", root)
	}

	// A detached HEAD goes into a branch named main.
	branch, err := gitOutput(root, "symbolic-ref", "--short", "-q", "HEAD")
	if err != nil {
		branch = "main"
	}

	return hostRepo{root: root, branch: branch}, nil
}

// seedRepo creates a repository in the sandbox and pushes the host repository's current branch into it, checked out.
// It adds a remote to the host repository for fetching the sandbox's commits back. Nothing in the sandbox can
// write to the host repository: the host only ever fetches from it, into the remote's own refs.
func seedRepo(ctx context.Context, c *api.Client, sb api.Sandbox, repo hostRepo, dir string) error {
	ref := sandboxRef(sb)

	if err := waitForGuest(ctx, c, ref); err != nil {
		return err
	}

	if dir == "" {
		dir = filepath.Base(repo.root)
	}

	dir = strings.TrimPrefix(dir, "~/")

	if !path.IsAbs(dir) {
		home, err := guestOutput(ctx, c, ref, "sh", "-c", `printf %s "$HOME"`)
		if err != nil {
			return fmt.Errorf("find home directory in sandbox: %w", err)
		}

		dir = path.Join(home, dir)
	}

	// Pushing to the checked-out branch updates the work tree, so the sandbox starts with the files in place.
	script := `set -e
git init -q -b "$1" "$2"
git -C "$2" config receive.denyCurrentBranch updateInstead
[ -z "$3" ] || git -C "$2" config user.name "$3"
[ -z "$4" ] || git -C "$2" config user.email "$4"`

	// Commits made in the sandbox are attributed to the host's identity; it is not a credential.
	userName, _ := gitOutput(repo.root, "config", "user.name")
	userEmail, _ := gitOutput(repo.root, "config", "user.email")

	if _, err := guestOutput(ctx, c, ref, "sh", "-c", script, "sh", repo.branch, dir, userName,
		userEmail); err != nil {
		return fmt.Errorf("create repository in sandbox: %w", err)
	}

	for _, name := range slices.Sorted(maps.Keys(repo.remotes)) {
		if _, err := guestOutput(ctx, c, ref, "git", "-C", dir, "remote", "add", name, repo.remotes[name]); err != nil {
			return fmt.Errorf("add remote %s in sandbox: %w", name, err)
		}
	}

	remote := "sbx-" + ref
	url := "sbx://" + ref + dir

	if _, err := gitOutput(repo.root, "remote", "get-url", remote); err == nil {
		_, err = gitOutput(repo.root, "remote", "set-url", remote, url)
		if err != nil {
			return err
		}
	} else if _, err := gitOutput(repo.root, "remote", "add", remote, url); err != nil {
		return err
	}

	push := exec.CommandContext(ctx, "git", "-C", repo.root, "push", "-q", remote,
		"HEAD:refs/heads/"+repo.branch)
	push.Stdout, push.Stderr = os.Stderr, os.Stderr

	if err := push.Run(); err != nil {
		return fmt.Errorf("git push to sandbox: %w", err)
	}

	fmt.Fprintf(os.Stderr, "repository: %s on branch %s, Git remote %q in %s\n", dir, repo.branch, remote, repo.root)
	fmt.Fprintf(os.Stderr, "  fetch its commits with: git fetch %s\n", remote)

	return nil
}

// waitForGuest waits until a freshly booted sandbox's init accepts commands.
func waitForGuest(ctx context.Context, c *api.Client, ref string) error {
	ctx, cancel := context.WithTimeout(ctx, guestReadyTimeout)
	defer cancel()

	for {
		code, err := c.RunExec(ctx, ref, api.ExecRequest{Args: []string{"true"}}, nil, io.Discard, io.Discard)
		if err == nil && code == 0 {
			return nil
		}

		select {
		case <-ctx.Done():
			if err == nil {
				err = fmt.Errorf("true exited with %d", code)
			}

			return fmt.Errorf("sandbox didn't accept commands within %s (does its image use sbx-init?): %w",
				guestReadyTimeout, err)
		case <-time.After(200 * time.Millisecond):
		}
	}
}

// guestOutput runs a command in a sandbox and returns its trimmed standard output.
func guestOutput(ctx context.Context, c *api.Client, ref string, args ...string) (string, error) {
	var stdout, stderr bytes.Buffer

	code, err := c.RunExec(ctx, ref, api.ExecRequest{Args: args}, nil, &stdout, &stderr)
	if err != nil {
		return "", err
	}

	if code != 0 {
		return "", fmt.Errorf("%s exited with %d: %s", args[0], code, strings.TrimSpace(stderr.String()))
	}

	return strings.TrimSpace(stdout.String()), nil
}

// gitOutput runs git in dir and returns its trimmed standard output.
func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)

	var stderr bytes.Buffer
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("git %s: %s", args[0], msg)
		}

		return "", fmt.Errorf("git %s: %w", args[0], err)
	}

	return strings.TrimSpace(string(out)), nil
}
