// Package dockerenv builds sandbox environments from Dockerfiles: it builds the image with the local Docker and
// streams the container's filesystem to sbxd, which turns it into a bootable root filesystem.
package dockerenv

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"github.com/tokongs/sbx/internal/api"
)

// Options describes an environment build.
type Options struct {
	// Name is the name of the resulting rootfs image.
	Name string
	// ContextDir is the Docker build context.
	ContextDir string
	// Dockerfile is the Dockerfile to build. Empty means <ContextDir>/Dockerfile.
	Dockerfile string
	// DockerFlags are passed to docker build as they are.
	DockerFlags []string
	// Output receives docker's output and progress messages. Nil discards them.
	Output io.Writer
}

// Build builds an environment and imports it into sbxd as a rootfs.
func Build(ctx context.Context, c *api.Client, opts Options) (api.Image, error) {
	out := opts.Output
	if out == nil {
		out = io.Discard
	}

	// Fail before a possibly long build if the import would be refused anyway.
	images, err := c.ListImages(ctx, api.ImageKindRootfs)
	if err != nil {
		return api.Image{}, err
	}

	if slices.ContainsFunc(images, func(img api.Image) bool { return strings.EqualFold(img.Name, opts.Name) }) {
		return api.Image{}, api.Invalidf("a rootfs named %q already exists", opts.Name)
	}

	imageID, err := dockerBuild(ctx, opts, out)
	if err != nil {
		return api.Image{}, err
	}

	cfg, err := imageConfig(ctx, imageID)
	if err != nil {
		return api.Image{}, err
	}

	source, err := filepath.Abs(opts.ContextDir)
	if err != nil {
		return api.Image{}, err
	}

	fmt.Fprintln(out, "Converting the image to a sandbox rootfs…")

	return exportTo(ctx, imageID, out, func(export io.Reader) (api.Image, error) {
		return c.ImportContainer(ctx, opts.Name, "dockerfile:"+source, cfg, export)
	})
}

// dockerBuild runs docker build and returns the built image's ID.
func dockerBuild(ctx context.Context, opts Options, out io.Writer) (string, error) {
	iid, err := os.CreateTemp("", "sbx-iid-*")
	if err != nil {
		return "", err
	}

	iid.Close()
	defer os.Remove(iid.Name())

	// Plain progress output reads well both in a terminal and in a log view.
	args := []string{"build", "--progress", "plain", "--iidfile", iid.Name()}
	if opts.Dockerfile != "" {
		args = append(args, "--file", opts.Dockerfile)
	}

	args = append(args, opts.DockerFlags...)
	args = append(args, opts.ContextDir)

	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stdout, cmd.Stderr = out, out

	if err := cmd.Run(); err != nil {
		return "", fmt.Errorf("docker build: %w", err)
	}

	id, err := os.ReadFile(iid.Name())
	if err != nil {
		return "", err
	}

	return strings.TrimSpace(string(id)), nil
}

// imageConfig reads the parts of an image's configuration that sandboxes use.
func imageConfig(ctx context.Context, imageID string) (api.ContainerConfig, error) {
	var cfg api.ContainerConfig

	data, err := dockerOutput(ctx, "image", "inspect", "--format", "{{json .Config}}", imageID)
	if err != nil {
		return cfg, err
	}

	if err := json.Unmarshal(data, &cfg); err != nil {
		return cfg, fmt.Errorf("parse image config: %w", err)
	}

	return cfg, nil
}

// exportTo creates a container from the image without starting it and passes its filesystem, as a tar stream, to
// upload.
func exportTo(
	ctx context.Context, imageID string, out io.Writer, upload func(io.Reader) (api.Image, error),
) (api.Image, error) {
	// The command is never run, but images without one can't be created otherwise.
	created, err := dockerOutput(ctx, "create", imageID, "/sbx-export")
	if err != nil {
		return api.Image{}, err
	}

	containerID := strings.TrimSpace(string(created))
	defer exec.Command("docker", "rm", containerID).Run()

	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	cmd := exec.CommandContext(ctx, "docker", "export", containerID)
	cmd.Stderr = out

	export, err := cmd.StdoutPipe()
	if err != nil {
		return api.Image{}, err
	}

	if err := cmd.Start(); err != nil {
		return api.Image{}, fmt.Errorf("docker export: %w", err)
	}

	img, uploadErr := upload(export)

	// If the upload failed, docker export may be blocked writing; stop it.
	if uploadErr != nil {
		cancel()
	}

	if err := cmd.Wait(); err != nil && uploadErr == nil {
		return api.Image{}, fmt.Errorf("docker export: %w", err)
	}

	return img, uploadErr
}

func dockerOutput(ctx context.Context, args ...string) ([]byte, error) {
	var stderr bytes.Buffer

	cmd := exec.CommandContext(ctx, "docker", args...)
	cmd.Stderr = &stderr

	out, err := cmd.Output()
	if err != nil {
		return nil, fmt.Errorf("docker %s: %w: %s", args[0], err, bytes.TrimSpace(stderr.Bytes()))
	}

	return out, nil
}
