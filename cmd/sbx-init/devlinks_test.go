package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDevLinks(t *testing.T) {
	dev := t.TempDir()

	// A leftover file is replaced, as on a /dev that isn't fresh.
	if err := os.WriteFile(filepath.Join(dev, "stdout"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	if err := devLinks(dev); err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		"fd":     "/proc/self/fd",
		"stdin":  "/proc/self/fd/0",
		"stdout": "/proc/self/fd/1",
		"stderr": "/proc/self/fd/2",
	}

	for name, target := range want {
		got, err := os.Readlink(filepath.Join(dev, name))
		if err != nil || got != target {
			t.Errorf("%s -> %q (%v), want %q", name, got, err, target)
		}
	}

	// Running it again, as after a restart without a fresh /dev, works.
	if err := devLinks(dev); err != nil {
		t.Errorf("second run: %v", err)
	}
}
