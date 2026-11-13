package main

import (
	"archive/tar"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/tokongs/sbx/internal/api"
)

// userConfig is the user's own sbxctl settings, from ~/.config/sbx/config.toml. Unlike a project's sbx.toml, they
// apply to every sandbox the user launches.
type userConfig struct {
	// Dotfiles are files and directories under the home directory that are copied into every new sandbox, to the
	// same place under the sandbox user's home, such as "~/.config/nvim", or elsewhere with "host:sandbox". Everything listed is readable by whatever
	// runs in the sandbox, so don't list credentials.
	Dotfiles []string `toml:"dotfiles"`

	// Allow adds hosts to every sandbox's network allowlist, such as those an editor's plugins download from. They
	// are only added to sandboxes that have network access already, so a sandbox meant to be offline stays offline.
	Allow []string `toml:"allow"`

	// Shell is the shell `sbxctl shell` starts, such as "zsh" or "/usr/bin/fish", if the sandbox has it. Otherwise,
	// and by default, it's the image user's login shell.
	Shell string `toml:"shell"`

	// MCP defines MCP servers, by name, that `sbxctl mcp serve` runs on the host for sandboxes that ask for them in
	// their sbx.toml or with launch -mcp. They run as the user, with the user's credentials, which never enter the
	// sandbox.
	MCP map[string]mcpServer `toml:"mcp"`

	path string
}

// mcpServer is an MCP server the host runs for sandboxes.
type mcpServer struct {
	// Command runs the server, speaking MCP on its stdin and stdout.
	Command []string `toml:"command"`
}

// userConfigPath is where the user's config lives.
func userConfigPath() (string, error) {
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}

	return filepath.Join(dir, "sbx", "config.toml"), nil
}

// loadUserConfig reads the user's config, or returns a zero one if there is none.
func loadUserConfig() (userConfig, error) {
	path, err := userConfigPath()
	if err != nil {
		return userConfig{}, err
	}

	var c userConfig

	md, err := toml.DecodeFile(path, &c)
	if errors.Is(err, fs.ErrNotExist) {
		return userConfig{}, nil
	}

	if err != nil {
		return userConfig{}, fmt.Errorf("%s: %w", path, err)
	}

	warnUnknownSettings(path, md)

	c.path = path

	return c, nil
}

// dotfilesCmd copies the user's dotfiles into a sandbox again, for instance after changing them. Files the sandbox
// has that were removed on the host stay.
func dotfilesCmd(ctx context.Context, c *api.Client, args []string) error {
	refs, err := sandboxArgs(args)
	if err != nil {
		return err
	}

	if len(refs) != 1 {
		return errors.New("usage: dotfiles [<sandbox>]")
	}

	cfg, err := loadUserConfig()
	if err != nil {
		return err
	}

	if len(cfg.Dotfiles) == 0 {
		path, _ := userConfigPath()
		return fmt.Errorf("no dotfiles to copy; list them in %s, e.g. dotfiles = [\"~/.config/nvim\"]", path)
	}

	return copyDotfiles(ctx, c, refs[0], cfg.Dotfiles)
}

// copyDotfiles copies files and directories under the host home directory into the same places under the sandbox
// user's home, as a tar stream unpacked by tar in the sandbox.
func copyDotfiles(ctx context.Context, c *api.Client, ref string, entries []string) error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}

	var (
		files  []dotfile
		copied []string
	)

	for _, e := range entries {
		f, err := parseDotfile(home, e)
		if err != nil {
			return err
		}

		// One missing entry, such as a token not set up on this machine, shouldn't keep the others out.
		if _, err := os.Stat(filepath.Join(home, f.src)); errors.Is(err, fs.ErrNotExist) {
			fmt.Fprintf(os.Stderr, "warning: dotfile %s doesn't exist; skipping it\n", e)
			continue
		}

		files = append(files, f)
		copied = append(copied, e)
	}

	if len(files) == 0 {
		return nil
	}

	pr, pw := io.Pipe()

	go func() {
		pw.CloseWithError(writeDotfiles(pw, home, files))
	}()

	var stderr strings.Builder

	code, err := c.RunExec(ctx, ref, api.ExecRequest{
		Args: []string{"sh", "-c", `mkdir -p "$HOME" && exec tar -x -f - -C "$HOME"`},
	}, pr, io.Discard, &stderr)

	// Reading stops early if tar fails, so unblock the writer.
	pr.Close()

	if err != nil {
		return fmt.Errorf("copy dotfiles: %w", err)
	}

	if code != 0 {
		return fmt.Errorf("copy dotfiles: tar in the sandbox exited with %d: %s", code, strings.TrimSpace(stderr.String()))
	}

	fmt.Fprintf(os.Stderr, "dotfiles: copied %s\n", strings.Join(copied, ", "))

	return nil
}

// homeRelative returns entry's path relative to home. Entries may start with "~/" and must be inside home, since
// they are copied to the same place under the sandbox's home.
func homeRelative(home, entry string) (string, error) {
	p := entry
	if rest, ok := strings.CutPrefix(entry, "~/"); ok {
		p = filepath.Join(home, rest)
	} else if !filepath.IsAbs(p) {
		p = filepath.Join(home, p)
	}

	rel, err := filepath.Rel(home, filepath.Clean(p))
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
		return "", fmt.Errorf("dotfile %q must be inside your home directory", entry)
	}

	return rel, nil
}

// dotfile is a file or directory to copy: src on the host and dst in the sandbox, both relative to the home
// directories.
type dotfile struct {
	src, dst string
}

// parseDotfile parses a dotfiles entry: a path, copied to the same place in the sandbox, or "host:sandbox" to copy
// it elsewhere, such as "~/.config/sbx/gh:~/.config/gh" to give the sandbox its own GitHub CLI config.
func parseDotfile(home, entry string) (dotfile, error) {
	src, dst, mapped := strings.Cut(entry, ":")
	if !mapped {
		dst = src
	}

	srcRel, err := homeRelative(home, src)
	if err != nil {
		return dotfile{}, err
	}

	dstRel, err := homeRelative(home, dst)
	if err != nil {
		return dotfile{}, err
	}

	return dotfile{src: srcRel, dst: dstRel}, nil
}

// writeDotfiles writes a tar archive of files, each under its sandbox path. Symbolic links are followed, so dotfiles
// managed by tools that link them into place, such as GNU Stow, arrive as the files they point to.
func writeDotfiles(w io.Writer, home string, files []dotfile) error {
	tw := tar.NewWriter(w)

	for _, f := range files {
		if err := addDotfile(tw, filepath.Join(home, f.src), filepath.ToSlash(f.dst), map[string]bool{}); err != nil {
			return err
		}
	}

	return tw.Close()
}

// addDotfile adds path to the archive as name, recursing into directories. seen holds the real paths of the
// directories being added, so a link back up the tree can't recurse forever.
func addDotfile(tw *tar.Writer, path, name string, seen map[string]bool) error {
	info, err := os.Stat(path)
	if err != nil {
		return fmt.Errorf("dotfile %s: %w", path, err)
	}

	switch {
	case info.IsDir():
		real, err := filepath.EvalSymlinks(path)
		if err != nil {
			return err
		}

		if seen[real] {
			return nil
		}

		seen[real] = true
		defer delete(seen, real)

		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeDir, Name: name + "/", Mode: int64(info.Mode().Perm()), ModTime: info.ModTime(),
		}); err != nil {
			return err
		}

		entries, err := os.ReadDir(path)
		if err != nil {
			return err
		}

		for _, e := range entries {
			if err := addDotfile(tw, filepath.Join(path, e.Name()), name+"/"+e.Name(), seen); err != nil {
				return err
			}
		}

		return nil
	case info.Mode().IsRegular():
		f, err := os.Open(path)
		if err != nil {
			return err
		}
		defer f.Close()

		if err := tw.WriteHeader(&tar.Header{
			Typeflag: tar.TypeReg, Name: name, Mode: int64(info.Mode().Perm()), Size: info.Size(),
			ModTime: info.ModTime(),
		}); err != nil {
			return err
		}

		_, err = io.Copy(tw, f)

		return err
	}

	// Sockets, pipes and devices have no business in a sandbox.
	return nil
}
