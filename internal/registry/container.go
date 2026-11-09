package registry

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"unicode"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/network"
)

// containerHeadroom is extra free space in root filesystems built from container images, for the work done in them.
const containerHeadroom = 2 << 30

// AddContainer builds a root filesystem from a container's filesystem, read from src as a tar stream like the one
// "docker export" writes. It installs sbx-init as the guest's init program, with cfg as the image configuration
// it applies to shells.
func (r *Registry) AddContainer(
	ctx context.Context, name, source string, cfg api.ContainerConfig, src io.Reader,
) (api.Image, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return api.Image{}, api.Invalidf("image name is required")
	}

	if r.initBin == "" {
		return api.Image{}, errors.New("sbxd has no sbx-init program configured")
	}

	initProgram, err := os.ReadFile(r.initBin)
	if err != nil {
		return api.Image{}, fmt.Errorf("read sbx-init (install it with task install:daemon): %w", err)
	}

	networkAllow := splitList(cfg.Labels[api.NetworkAllowLabel])
	if _, err := network.ParsePolicy(networkAllow); err != nil {
		return api.Image{}, api.Invalidf("label %s: %v", api.NetworkAllowLabel, err)
	}

	if r.nameTaken(api.ImageKindRootfs, name) {
		return api.Image{}, api.Invalidf("a rootfs named %q already exists", name)
	}

	// Unpacking as a regular user would make every file in the guest owned by that user.
	if os.Geteuid() != 0 {
		return api.Image{}, errors.New("building a rootfs from a container must run as root to preserve file ownership")
	}

	work, err := os.MkdirTemp(r.dir, ".container-*")
	if err != nil {
		return api.Image{}, fmt.Errorf("create work directory: %w", err)
	}
	defer os.RemoveAll(work)

	root := filepath.Join(work, "root")
	if err := os.Mkdir(root, 0o755); err != nil {
		return api.Image{}, err
	}

	// GNU tar refuses members outside the directory and defers creating symlinks that could redirect later members
	// out of it.
	var stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, "tar", "--extract", "--numeric-owner", "--same-permissions",
		"--xattrs", "--xattrs-include=*", "--directory", root, "--file", "-")
	cmd.Stdin = src
	cmd.Stderr = &stderr

	if err := cmd.Run(); err != nil {
		return api.Image{}, fmt.Errorf("unpack container: %w: %s", err, bytes.TrimSpace(stderr.Bytes()))
	}

	if err := prepareContainerRoot(root, cfg, initProgram); err != nil {
		return api.Image{}, fmt.Errorf("prepare rootfs: %w", err)
	}

	ext4, err := dirToExt4(ctx, root, work, containerHeadroom)
	if err != nil {
		return api.Image{}, err
	}

	f, err := os.Open(ext4)
	if err != nil {
		return api.Image{}, err
	}
	defer f.Close()

	return r.add(api.ImageKindRootfs, name, source, imageMeta{init: api.SbxInit, networkAllow: networkAllow}, f)
}

// prepareContainerRoot turns an unpacked container filesystem into one sbx-init can boot. The tree comes from an
// untrusted image, so all access goes through os.Root, which keeps symlinks from resolving outside it.
func prepareContainerRoot(dir string, cfg api.ContainerConfig, initProgram []byte) error {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	defer root.Close()

	for _, d := range []string{"proc", "sys", "dev", "run", "tmp", "etc/sbx", "sbin"} {
		if err := root.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}

	if err := root.Chmod("tmp", 0o777|fs.ModeSticky); err != nil {
		return err
	}

	cfgJSON, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return err
	}

	files := []rootFile{
		{api.SbxInit, initProgram, 0o755},
		{api.ImageConfigPath, cfgJSON, 0o644},
		// Docker manages these while a container runs, so exports hold empty placeholders.
		{"/etc/hostname", []byte("sbx\n"), 0o644},
		{"/etc/hosts", []byte("127.0.0.1\tlocalhost\n127.0.1.1\tsbx\n::1\t\tlocalhost ip6-localhost ip6-loopback\n"), 0o644},
		{"/etc/resolv.conf", nil, 0o644},
	}

	for _, f := range files {
		name := f.path[1:]

		// Replace rather than write through whatever is there, which may be a symlink.
		if err := root.Remove(name); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}

		if err := root.WriteFile(name, f.data, f.mode); err != nil {
			return err
		}
	}

	if err := root.Remove(".dockerenv"); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}

// rootFile is a file sbx writes into a container's filesystem.
type rootFile struct {
	path string
	data []byte
	mode fs.FileMode
}

// splitList splits a comma- or whitespace-separated list, dropping empty entries.
func splitList(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || unicode.IsSpace(r) })
}
