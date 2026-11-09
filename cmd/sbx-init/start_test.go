package main

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/tokongs/sbx/internal/api"
)

func TestRunStartScripts(t *testing.T) {
	dir := t.TempDir()
	out := t.TempDir()

	scripts := map[string]struct {
		body string
		mode os.FileMode
	}{
		// Runs with the image's environment.
		"10-service": {"#!/bin/sh\necho \"$GREETING\" > " + filepath.Join(out, "ran") + "\n", 0o755},
		// Not executable, so it is skipped.
		"20-notes": {"#!/bin/sh\ntouch " + filepath.Join(out, "skipped") + "\n", 0o644},
		// A failing script doesn't stop the others.
		"05-fails": {"#!/bin/sh\nexit 3\n", 0o755},
	}

	for name, s := range scripts {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(s.body), s.mode); err != nil {
			t.Fatal(err)
		}
	}

	r := newReaper()
	go r.run()

	runStartScripts(dir, api.ContainerConfig{Env: []string{"GREETING=hello"}}, r)

	deadline := time.Now().Add(5 * time.Second)

	for {
		data, err := os.ReadFile(filepath.Join(out, "ran"))
		if err == nil && string(data) == "hello\n" {
			break
		}

		if time.Now().After(deadline) {
			t.Fatalf("start script didn't run with the image's environment: %q, %v", data, err)
		}

		time.Sleep(10 * time.Millisecond)
	}

	if _, err := os.Stat(filepath.Join(out, "skipped")); err == nil {
		t.Error("a non-executable file was run")
	}

	// A missing directory is fine.
	runStartScripts(filepath.Join(dir, "missing"), api.ContainerConfig{}, r)
}

func TestLookPath(t *testing.T) {
	dir := t.TempDir()
	zsh := filepath.Join(dir, "zsh")

	if err := os.WriteFile(zsh, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}

	if got, err := lookPath("zsh", "/nonexistent:"+dir); err != nil || got != zsh {
		t.Errorf("lookPath(zsh) = %q, %v; want %q", got, err, zsh)
	}

	if got, err := lookPath(zsh, ""); err != nil || got != zsh {
		t.Errorf("lookPath(%s) = %q, %v", zsh, got, err)
	}

	// A shell that isn't installed must fail, so the caller falls back to the login shell.
	for _, missing := range []string{"fish", "/usr/bin/fish-not-here", dir} {
		if _, err := lookPath(missing, dir); err == nil {
			t.Errorf("lookPath(%q) succeeded, want an error", missing)
		}
	}
}
