// Command sbxctl manages sbx images and sandboxes from the command line by talking to sbxd.
package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/tokongs/sbx/internal/api"
	"golang.org/x/sys/unix"
)

const usage = `usage: sbxctl [-socket path] <command> [args]

Images:
  images [kernel|rootfs]               list installed images
  catalog                              list Firecracker CI images
  install <name>                       install a Firecracker CI image
  import <kernel|rootfs> <name> <file> upload a local image
  download <kernel|rootfs> <name> <url>
                                       have sbxd download an image
  build [-f Dockerfile] <name> <dir> [-- docker build flags]
                                       build a Dockerfile into a rootfs
  rm <image>                           remove an image (ID or name)

Sandboxes (referred to by ID or name; commands default to the sandbox of the nearest sbx.toml):
  ps                                   list sandboxes
  launch [flags] [[<kernel>] <rootfs>] create a sandbox and boot it, with settings from the
                                       nearest sbx.toml overridden by flags; see launch -h. Flags:
         -config file                  read settings from file instead
         -name n                       name it
         -repo path [-dir dir]         copy a local Git repository's current branch into it
         -cpus n -memory MiB -disk GiB resources (default 2, 2048, 16)
         -allow list | -no-network     hosts it may reach, e.g. "github.com,*.golang.org,
                                       github.com:22,203.0.113.0/24" or "*"; the default is
                                       the rootfs image's own list. See "Networking" in the README
         -mcp list                     MCP servers from ~/.config/sbx/config.toml it may use
  start <sandbox>...                   boot stopped sandboxes again from their disks
  stop <sandbox>...                    shut sandboxes down cleanly, keeping their disks
  destroy <sandbox>...                 stop sandboxes and delete them with their disks
  shell <sandbox>                      open a shell in a sandbox (exit the shell to leave)
  exec [-dir d] <sandbox> -- <cmd>...  run a command in a sandbox and exit with its status
  dotfiles [<sandbox>]                 copy the dotfiles listed in ~/.config/sbx/config.toml
                                       into a sandbox again; new sandboxes get them at launch
  logs [-network] <sandbox>            print a sandbox's console log, or with -network
                                       the names its DNS resolver allowed and refused
  allow [-rm] [-sandbox s] [<entry>...]
                                       list a sandbox's network allowlist, or add entries to it
                                       (or with -rm, remove them) without restarting it

Git:
  Sandboxes created with -repo get a remote named sbx-<sandbox> in the host repository, with
  a URL like sbx://<sandbox>/<path>. "git fetch" from it needs sbxctl installed as
  git-remote-sbx as well (task install:daemon does that).

MCP:
  mcp serve                            run the MCP servers in ~/.config/sbx/config.toml for
                                       sandboxes that use them (as the sbx-mcp user service)

Other:
  completion <zsh|bash>                print a shell completion script
`

func main() {
	// Git runs this program as git-remote-sbx for sbx:// remotes, with its own arguments.
	if filepath.Base(os.Args[0]) == remoteHelperName {
		c := api.NewClient(envOr("SBX_SOCKET", api.DefaultSocket))
		if err := remoteHelper(context.Background(), c, os.Args[1:]); err != nil {
			fmt.Fprintln(os.Stderr, "git-remote-sbx:", err)
			os.Exit(128)
		}

		return
	}

	socket := flag.String("socket", envOr("SBX_SOCKET", api.DefaultSocket), "sbxd socket")
	flag.Usage = func() { fmt.Fprint(os.Stderr, usage) }
	flag.Parse()

	if flag.NArg() == 0 {
		flag.Usage()
		os.Exit(2)
	}

	ctx, cancel := signal.NotifyContext(context.Background(), os.Interrupt)
	defer cancel()

	c := api.NewClient(*socket)
	if err := run(ctx, c, flag.Arg(0), flag.Args()[1:]); err != nil {
		fmt.Fprintln(os.Stderr, "sbxctl:", err)
		os.Exit(1)
	}
}

func run(ctx context.Context, c *api.Client, cmd string, args []string) error {
	switch cmd {
	case "images":
		var kind api.ImageKind
		if len(args) > 0 {
			kind = api.ImageKind(args[0])
		}

		return listImages(ctx, c, kind)
	case "catalog":
		return listCatalog(ctx, c)
	case "install":
		if len(args) != 1 {
			return errors.New("usage: install <name>")
		}

		return install(ctx, c, args[0])
	case "import":
		if len(args) != 3 {
			return errors.New("usage: import <kernel|rootfs> <name> <file>")
		}

		return importFile(ctx, c, api.ImageKind(args[0]), args[1], args[2])
	case "download":
		if len(args) != 3 {
			return errors.New("usage: download <kernel|rootfs> <name> <url>")
		}

		req := api.DownloadRequest{Kind: api.ImageKind(args[0]), Name: args[1], URL: args[2]}

		return withProgress(ctx, c, req.URL, func() error {
			img, err := c.DownloadImage(ctx, req)
			if err == nil {
				fmt.Println(img.ID)
			}

			return err
		})
	case "build":
		return build(ctx, c, args)
	case "rm":
		if len(args) != 1 {
			return errors.New("usage: rm <image>")
		}

		img, err := resolveImage(ctx, c, "", args[0])
		if err != nil {
			return err
		}

		return c.RemoveImage(ctx, img.ID)
	case "ps":
		return listSandboxes(ctx, c)
	case "launch":
		return launch(ctx, c, args)
	case "start":
		return start(ctx, c, args)
	case "stop":
		return stop(ctx, c, args)
	case "destroy":
		return destroy(ctx, c, args)
	case "exec":
		return execCmd(ctx, c, args)
	case "dotfiles":
		return dotfilesCmd(ctx, c, args)
	case "mcp":
		return mcpCmd(ctx, args)
	case "completion":
		if len(args) != 1 {
			return errors.New("usage: completion <zsh|bash>")
		}

		script, err := completionScript(args[0])
		if err != nil {
			return err
		}

		fmt.Print(script)

		return nil
	case "__complete":
		printCompletions(c, args)

		return nil
	case "logs":
		return logs(ctx, c, args)
	case "allow":
		return allowCmd(ctx, c, args)
	case "shell":
		args, err := sandboxArgs(args)
		if err != nil {
			return err
		}

		if len(args) != 1 {
			return errors.New("usage: shell [<sandbox>]")
		}

		return shell(ctx, c, args[0])
	}

	return fmt.Errorf("unknown command %q", cmd)
}

func listImages(ctx context.Context, c *api.Client, kind api.ImageKind) error {
	images, err := c.ListImages(ctx, kind)
	if err != nil {
		return err
	}

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "ID\tKIND\tNAME\tFORMAT\tSIZE\tSHA256")

	for _, img := range images {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%s\t%s\t%s\n",
			img.ID[:8], img.Kind, img.Name, img.Format, formatSize(img.Size), img.SHA256[:12])
	}

	return tw.Flush()
}

func listCatalog(ctx context.Context, c *api.Client) error {
	cat, err := c.Catalog(ctx)
	if err != nil {
		return err
	}

	fmt.Printf("Firecracker CI %s (%s)\n\n", cat.CIVersion, cat.Arch)

	tw := tabwriter.NewWriter(os.Stdout, 0, 0, 2, ' ', 0)
	fmt.Fprintln(tw, "KIND\tNAME\tSIZE\tINSTALLED")

	for _, e := range cat.Entries {
		fmt.Fprintf(tw, "%s\t%s\t%s\t%v\n", e.Kind, e.Name, formatSize(e.Size), e.Installed)
	}

	return tw.Flush()
}

func install(ctx context.Context, c *api.Client, name string) error {
	cat, err := c.Catalog(ctx)
	if err != nil {
		return err
	}

	for _, e := range cat.Entries {
		if e.Name != name {
			continue
		}

		return withProgress(ctx, c, e.URL, func() error {
			img, err := c.InstallFromCatalog(ctx, e)
			if err == nil {
				fmt.Println(img.ID)
			}

			return err
		})
	}

	return fmt.Errorf("no CI image named %q; see sbxctl catalog", name)
}

func importFile(ctx context.Context, c *api.Client, kind api.ImageKind, name, path string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()

	img, err := c.UploadImage(ctx, kind, name, "upload:"+filepath.Base(path), f)
	if err != nil {
		return err
	}

	fmt.Println(img.ID)

	return nil
}

func logs(ctx context.Context, c *api.Client, args []string) error {
	flags := flag.NewFlagSet("logs", flag.ContinueOnError)
	network := flags.Bool("network", false, "show the names the sandbox's DNS resolver allowed and refused")

	if err := flags.Parse(args); err != nil {
		return err
	}

	refs, err := sandboxArgs(flags.Args())
	if err != nil {
		return err
	}

	if len(refs) != 1 {
		return errors.New("usage: logs [-network] [<sandbox>]")
	}

	read := c.Console
	if *network {
		read = c.NetworkLog
	}

	out, err := read(ctx, refs[0], 1<<20)
	if err != nil {
		return err
	}

	fmt.Print(out)

	return nil
}

// describeNetwork summarizes a sandbox's network access.
func describeNetwork(n api.Network) string {
	switch {
	case len(n.Allow) == 0:
		return "none"
	case slices.Contains(n.Allow, "*"):
		return "all"
	}

	return strings.Join(n.Allow, ",")
}

// resolveImage finds an image by full ID, unique ID prefix or name.
func resolveImage(ctx context.Context, c *api.Client, kind api.ImageKind, ref string) (api.Image, error) {
	images, err := c.ListImages(ctx, kind)
	if err != nil {
		return api.Image{}, err
	}

	var matches []api.Image
	for _, img := range images {
		if img.ID == ref || img.Name == ref {
			return img, nil
		}

		if strings.HasPrefix(img.ID, ref) {
			matches = append(matches, img)
		}
	}

	switch len(matches) {
	case 0:
		return api.Image{}, fmt.Errorf("no %simage %q", kindPrefix(kind), ref)
	case 1:
		return matches[0], nil
	}

	return api.Image{}, fmt.Errorf("%q matches %d images; use more of the ID", ref, len(matches))
}

// withProgress runs fn while printing progress events for url to stderr.
func withProgress(ctx context.Context, c *api.Client, url string, fn func() error) error {
	// Progress uses carriage returns to redraw one line, which only makes sense on a terminal.
	if _, err := unix.IoctlGetTermios(int(os.Stderr.Fd()), unix.TCGETS); err != nil {
		return fn()
	}

	watchCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	go c.WatchProgress(watchCtx, func(p api.DownloadProgress) {
		switch {
		case p.URL != url:
			return
		case p.Phase == api.PhaseConverting:
			fmt.Fprintf(os.Stderr, "\r\033[Kconverting to ext4…")
		case p.Total > 0:
			fmt.Fprintf(os.Stderr, "\r\033[K%s / %s (%d%%)",
				formatSize(p.Received), formatSize(p.Total), p.Received*100/p.Total)
		default:
			fmt.Fprintf(os.Stderr, "\r\033[K%s", formatSize(p.Received))
		}
	})

	err := fn()
	fmt.Fprint(os.Stderr, "\r\033[K")

	return err
}

func kindPrefix(kind api.ImageKind) string {
	if kind == "" {
		return ""
	}

	return string(kind) + " "
}

func formatSize(n int64) string {
	units := []string{"B", "KiB", "MiB", "GiB"}
	f := float64(n)

	i := 0
	for f >= 1024 && i < len(units)-1 {
		f /= 1024
		i++
	}

	if i == 0 {
		return fmt.Sprintf("%d B", n)
	}

	return fmt.Sprintf("%.1f %s", f, units[i])
}

func envOr(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}

	return fallback
}
