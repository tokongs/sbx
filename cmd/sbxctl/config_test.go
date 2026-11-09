package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/tokongs/sbx/internal/api"
)

func TestConfig(t *testing.T) {
	project := filepath.Join(t.TempDir(), "My Project")
	sub := filepath.Join(project, "a", "b")

	if err := os.MkdirAll(sub, 0o755); err != nil {
		t.Fatal(err)
	}

	writeFile(t, filepath.Join(project, configName), `
image = "go-dev"
cpus = 4
memory = 8192
disk = 32
dir = "~/src/proj"
allow = ["proxy.golang.org", "api.anthropic.com"]
remotes = { origin = "https://github.com/example/proj.git" }
`)

	// The file is found from subdirectories, as .git is.
	path, err := findConfig(sub)
	if err != nil || path != filepath.Join(project, configName) {
		t.Fatalf("findConfig = %q, %v", path, err)
	}

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	if cfg.Image != "go-dev" || cfg.CPUs != 4 || cfg.Memory != 8192 || cfg.Disk != 32 || cfg.Dir != "~/src/proj" {
		t.Errorf("config = %+v", cfg)
	}

	if !cfg.allowSet || !slices.Equal(cfg.Allow, []string{"proxy.golang.org", "api.anthropic.com"}) {
		t.Errorf("allow = %q (set %v)", cfg.Allow, cfg.allowSet)
	}

	if cfg.Remotes["origin"] != "https://github.com/example/proj.git" {
		t.Errorf("remotes = %v", cfg.Remotes)
	}

	if cfg.projectDir() != project {
		t.Errorf("projectDir = %q, want %q", cfg.projectDir(), project)
	}

	// Without a name, the directory's name is made into one.
	if name, err := cfg.sandboxName(); err != nil || name != "my-project" {
		t.Errorf("sandboxName = %q, %v; want my-project", name, err)
	}

	if none, err := findConfig(t.TempDir()); err != nil || none != "" {
		t.Errorf("findConfig without a file = %q, %v", none, err)
	}
}

func TestConfigAllow(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, configName)

	// Unset means the image's own list; empty means no network. They must stay distinguishable.
	writeFile(t, path, `image = "x"`)

	if cfg, err := loadConfig(path); err != nil || cfg.allowSet {
		t.Errorf("unset allow: set = %v, %v", cfg.allowSet, err)
	}

	writeFile(t, path, `allow = []`)

	if cfg, err := loadConfig(path); err != nil || !cfg.allowSet || len(cfg.Allow) != 0 {
		t.Errorf("empty allow: %q, set = %v, %v", cfg.Allow, cfg.allowSet, err)
	}
}

func TestConfigErrors(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, configName)

	// An unknown key is only a warning, so files written for a newer sbxctl still work.
	writeFile(t, path, "image = \"x\"\nmemroy = 4096\n")

	if cfg, err := loadConfig(path); err != nil || cfg.Image != "x" {
		t.Errorf("unknown key: %+v, %v; want the rest of the file loaded", cfg, err)
	}

	writeFile(t, path, "cpus = \"four\"\n")

	if _, err := loadConfig(path); err == nil {
		t.Error("wrong type was accepted")
	}

	// A name that can't be derived must be set.
	cfg := config{path: filepath.Join(string(filepath.Separator), "___", configName)}
	if _, err := cfg.sandboxName(); err == nil {
		t.Error("sandboxName from an unusable directory name succeeded")
	}
}

func TestConfigBuildOptions(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, configName)

	writeFile(t, path, "image = \"proj-dev\"\nbuild = \"tools/sbx\"\ndockerfile = \"tools/sbx/Dev.Dockerfile\"\n")

	cfg, err := loadConfig(path)
	if err != nil {
		t.Fatal(err)
	}

	// Paths are relative to the config file, wherever sbxctl runs from.
	opts, err := cfg.buildOptions()
	if err != nil || opts.Name != "proj-dev" || opts.ContextDir != filepath.Join(dir, "tools/sbx") ||
		opts.Dockerfile != filepath.Join(dir, "tools/sbx/Dev.Dockerfile") {
		t.Errorf("buildOptions = %+v, %v", opts, err)
	}

	if _, err := (config{path: path, Image: "x"}).buildOptions(); err == nil {
		t.Error("buildOptions without build succeeded")
	}
}

func TestWithUserAllow(t *testing.T) {
	img := api.Image{NetworkAllow: []string{"github.com"}}
	extra := []string{"api.mason-registry.dev", "github.com"}

	// Added to the image's default, without duplicates.
	if got := withUserAllow(nil, img, extra); got == nil ||
		!slices.Equal(got.Allow, []string{"github.com", "api.mason-registry.dev"}) {
		t.Errorf("with the image's default: %+v", got)
	}

	// Added to the launch's own list.
	launch := &api.Network{Allow: []string{"proxy.golang.org"}}
	if got := withUserAllow(launch, img, extra); !slices.Equal(got.Allow,
		[]string{"proxy.golang.org", "api.mason-registry.dev", "github.com"}) {
		t.Errorf("with the launch's list: %+v", got)
	}

	// A sandbox without network stays without, whether the launch or the image says so.
	if got := withUserAllow(&api.Network{Allow: []string{}}, img, extra); len(got.Allow) != 0 {
		t.Errorf("-no-network gained %q", got.Allow)
	}

	if got := withUserAllow(nil, api.Image{}, extra); got != nil {
		t.Errorf("an offline image gained %+v", got)
	}
}
