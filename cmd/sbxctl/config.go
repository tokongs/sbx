package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/BurntSushi/toml"
	"github.com/tokongs/sbx/internal/dockerenv"
)

// configName is the project file sbxctl looks for in the current directory and its parents.
const configName = "sbx.toml"

// config is a project's sandbox settings, from an sbx.toml file. Command-line flags override them.
type config struct {
	// Name names the project's sandbox. It defaults to the name of the directory holding the file.
	Name string `toml:"name"`
	// Image is the rootfs image to launch, and Kernel the kernel (default sbx-kernel).
	Image  string `toml:"image"`
	Kernel string `toml:"kernel"`

	// Build is the Docker build context Image is built from, and Dockerfile the file in it (default
	// <build>/Dockerfile), both relative to the config file. With Build set, launch builds Image if it doesn't
	// exist, and "sbxctl build" rebuilds it.
	Build      string `toml:"build"`
	Dockerfile string `toml:"dockerfile"`

	CPUs   int `toml:"cpus"`
	Memory int `toml:"memory"`
	Disk   int `toml:"disk"`

	// Dir is where the repository goes in the sandbox (default ~/<repository name>).
	Dir string `toml:"dir"`

	// Remotes are Git remotes to add to the repository in the sandbox, by name, such as an HTTPS origin the sandbox
	// can fetch from with a read-only token.
	Remotes map[string]string `toml:"remotes"`

	// Allow is the network allowlist. Unset means the image's own list; an empty list means no network.
	Allow    []string `toml:"allow"`
	allowSet bool

	// MCP names MCP servers from the user's own config that the sandbox may use. A project can only choose among
	// them: what runs on the host is only ever up to the user.
	MCP []string `toml:"mcp"`

	// path is the file the config came from, and empty if there is none.
	path string
}

// projectDir is the directory holding the config file, whose repository launch copies into the sandbox.
func (c config) projectDir() string {
	return filepath.Dir(c.path)
}

// buildOptions returns how to build the project's image, resolving paths against the config file's directory.
func (c config) buildOptions() (dockerenv.Options, error) {
	if c.Build == "" {
		return dockerenv.Options{}, fmt.Errorf("%s doesn't say how to build its image: set build", c.path)
	}

	if c.Image == "" {
		return dockerenv.Options{}, fmt.Errorf("%s: build needs image, the name to build it as", c.path)
	}

	opts := dockerenv.Options{Name: c.Image, ContextDir: c.resolve(c.Build), Output: os.Stderr}
	if c.Dockerfile != "" {
		opts.Dockerfile = c.resolve(c.Dockerfile)
	}

	return opts, nil
}

// resolve makes a path from the config file relative to its directory.
func (c config) resolve(p string) string {
	if filepath.IsAbs(p) {
		return p
	}

	return filepath.Join(c.projectDir(), p)
}

// sandboxName is the name of the project's sandbox: the configured one, or the project directory's name made
// valid.
func (c config) sandboxName() (string, error) {
	if c.Name != "" {
		return c.Name, nil
	}

	name := strings.Trim(invalidNameChars.ReplaceAllString(strings.ToLower(filepath.Base(c.projectDir())), "-"),
		"-._")
	if name == "" {
		return "", fmt.Errorf("%s: set name, as the directory's name can't be used as one", c.path)
	}

	return name[:min(len(name), 63)], nil
}

var invalidNameChars = regexp.MustCompile(`[^a-z0-9_.-]+`)

// findConfig looks for sbx.toml in dir and its parents, and returns its path, or "" if there is none.
func findConfig(dir string) (string, error) {
	dir, err := filepath.Abs(dir)
	if err != nil {
		return "", err
	}

	for {
		path := filepath.Join(dir, configName)

		if _, err := os.Stat(path); err == nil {
			return path, nil
		} else if !errors.Is(err, fs.ErrNotExist) {
			return "", err
		}

		parent := filepath.Dir(dir)
		if parent == dir {
			return "", nil
		}

		dir = parent
	}
}

// loadConfig reads a config file. Unknown keys are reported, so typos don't go unnoticed.
func loadConfig(path string) (config, error) {
	var c config

	md, err := toml.DecodeFile(path, &c)
	if err != nil {
		return config{}, fmt.Errorf("%s: %w", path, err)
	}

	warnUnknownSettings(path, md)

	abs, err := filepath.Abs(path)
	if err != nil {
		return config{}, err
	}

	c.path = abs
	c.allowSet = md.IsDefined("allow")

	return c, nil
}

// projectConfig loads the sbx.toml that applies to the current directory. It returns a zero config if there is none.
func projectConfig() (config, error) {
	path, err := findConfig(".")
	if err != nil || path == "" {
		return config{}, err
	}

	return loadConfig(path)
}

// defaultSandbox returns the sandbox the current project's sbx.toml names, for commands given no sandbox.
func defaultSandbox() (string, error) {
	cfg, err := projectConfig()
	if err != nil {
		return "", err
	}

	if cfg.path == "" {
		return "", fmt.Errorf("no sandbox given, and no %s in this directory or its parents", configName)
	}

	return cfg.sandboxName()
}

// sandboxArgs returns the sandboxes a command was given, or the project's if none were.
func sandboxArgs(args []string) ([]string, error) {
	if len(args) > 0 {
		return args, nil
	}

	name, err := defaultSandbox()
	if err != nil {
		return nil, err
	}

	return []string{name}, nil
}

// warnUnknownSettings reports settings sbxctl doesn't know. They are warnings rather than errors: a project's
// sbx.toml is shared by people whose sbxctl may be older than the file, and a setting it doesn't know yet shouldn't
// stop it working.
func warnUnknownSettings(path string, md toml.MetaData) {
	for _, key := range md.Undecoded() {
		fmt.Fprintf(os.Stderr, "warning: %s: unknown setting %q is ignored (a typo, or for a newer sbxctl?)\n",
			path, key.String())
	}
}
