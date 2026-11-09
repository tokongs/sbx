package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"path/filepath"
	"testing"
)

func TestHomeRelative(t *testing.T) {
	home := "/home/me"

	for entry, want := range map[string]string{
		"~/.config/nvim":            ".config/nvim",
		".gitconfig":                ".gitconfig",
		"/home/me/.config/starship": ".config/starship",
	} {
		if got, err := homeRelative(home, entry); err != nil || got != want {
			t.Errorf("homeRelative(%q) = %q, %v; want %q", entry, got, err, want)
		}
	}

	// Dotfiles land at the same place under the sandbox's home, so they must be inside the host's.
	for _, entry := range []string{"/etc/passwd", "~/../other", "~/", "/home/me"} {
		if _, err := homeRelative(home, entry); err == nil {
			t.Errorf("homeRelative(%q) succeeded, want an error", entry)
		}
	}
}

func TestWriteDotfiles(t *testing.T) {
	home := t.TempDir()
	stow := filepath.Join(home, "dotfiles", "nvim")

	// A config managed with GNU Stow: ~/.config/nvim links into ~/dotfiles, and links back up its own tree.
	if err := os.MkdirAll(filepath.Join(stow, "lua"), 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(stow, "init.lua"), "vim.o.number = true\n")
	writeFile(t, filepath.Join(stow, "lua", "keys.lua"), "-- keys\n")

	if err := os.Symlink("..", filepath.Join(stow, "lua", "loop")); err != nil {
		t.Fatal(err)
	}

	if err := os.MkdirAll(filepath.Join(home, ".config"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink(stow, filepath.Join(home, ".config", "nvim")); err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	if err := writeDotfiles(&buf, home, []string{".config/nvim"}); err != nil {
		t.Fatal(err)
	}

	got := map[string]string{}

	tr := tar.NewReader(&buf)
	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			t.Fatal(err)
		}

		data, _ := io.ReadAll(tr)
		got[hdr.Name] = string(data)

		if hdr.Typeflag == tar.TypeSymlink {
			t.Errorf("%s is a link; links should be followed", hdr.Name)
		}
	}

	if got[".config/nvim/init.lua"] != "vim.o.number = true\n" || got[".config/nvim/lua/keys.lua"] != "-- keys\n" {
		t.Errorf("archive = %q, want the linked config's files under .config/nvim", got)
	}

	if _, ok := got[".config/nvim/lua/loop/"]; ok {
		t.Error("followed a link back up the tree")
	}

	if err := writeDotfiles(io.Discard, home, []string{".missing"}); err == nil {
		t.Error("a missing dotfile was accepted")
	}
}
