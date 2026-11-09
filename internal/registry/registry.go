// Package registry stores kernels and root filesystem images and installs prebuilt Firecracker CI images.
package registry

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tokongs/sbx/internal/api"
)

// Config configures a Registry.
type Config struct {
	// Dir is the registry's root directory.
	Dir string
	// FirecrackerBin is queried for its version to pick matching CI images.
	FirecrackerBin string
	// InitBin is the static sbx-init program installed in root filesystems built from containers.
	InitBin string
	// OnProgress, if set, is called as downloads progress. It must not block.
	OnProgress func(api.DownloadProgress)
}

// Registry stores kernels and root filesystem images on disk and keeps a JSON manifest describing them.
//
// Layout:
//
//	<dir>/images.json         manifest
//	<dir>/images/<id>/<file>  image contents
type Registry struct {
	dir            string
	firecrackerBin string
	initBin        string
	onProgress     func(api.DownloadProgress)

	mu     sync.Mutex
	images []api.Image
}

// New opens the registry rooted at cfg.Dir, creating it if needed.
func New(cfg Config) (*Registry, error) {
	if err := os.MkdirAll(filepath.Join(cfg.Dir, "images"), 0o755); err != nil {
		return nil, fmt.Errorf("create registry directory: %w", err)
	}

	r := &Registry{
		dir:            cfg.Dir,
		firecrackerBin: cfg.FirecrackerBin,
		initBin:        cfg.InitBin,
		onProgress:     cfg.OnProgress,
	}
	if err := r.load(); err != nil {
		return nil, err
	}

	return r, nil
}

// Dir returns the registry's root directory.
func (r *Registry) Dir() string {
	return r.dir
}

// ListImages returns all images of the given kind, or every image if kind is empty, newest first.
func (r *Registry) ListImages(kind api.ImageKind) []api.Image {
	r.mu.Lock()
	defer r.mu.Unlock()

	out := make([]api.Image, 0, len(r.images))
	for _, img := range r.images {
		if kind == "" || img.Kind == kind {
			out = append(out, img)
		}
	}

	slices.SortFunc(out, func(a, b api.Image) int { return b.AddedAt.Compare(a.AddedAt) })

	return out
}

// GetImage returns the image with the given ID.
func (r *Registry) GetImage(id string) (api.Image, error) {
	r.mu.Lock()
	defer r.mu.Unlock()

	i := r.indexOf(id)
	if i < 0 {
		return api.Image{}, fmt.Errorf("image %q %w", id, api.ErrNotFound)
	}

	return r.images[i], nil
}

// Add streams an image into the registry. source is a free-form note on where it came from.
//
// It deliberately takes a stream rather than a path: the daemon runs as root, and reading paths chosen by clients
// would let anyone with socket access read any file on the host.
func (r *Registry) Add(kind api.ImageKind, name, source string, src io.Reader) (api.Image, error) {
	return r.add(kind, name, source, imageMeta{}, src)
}

// DownloadImage fetches an image over HTTP(S) into the registry.
func (r *Registry) DownloadImage(ctx context.Context, kind api.ImageKind, name, url string) (api.Image, error) {
	body, err := r.openDownload(ctx, url)
	if err != nil {
		return api.Image{}, fmt.Errorf("download image: %w", err)
	}
	defer body.Close()

	return r.add(kind, name, url, imageMeta{}, body)
}

// RemoveImage deletes an image and its contents from the registry.
func (r *Registry) RemoveImage(id string) error {
	r.mu.Lock()
	defer r.mu.Unlock()

	i := r.indexOf(id)
	if i < 0 {
		return fmt.Errorf("image %q %w", id, api.ErrNotFound)
	}

	images := slices.Delete(slices.Clone(r.images), i, i+1)
	if err := r.save(images); err != nil {
		return err
	}

	r.images = images

	if err := os.RemoveAll(filepath.Join(r.dir, "images", id)); err != nil {
		return fmt.Errorf("remove image files: %w", err)
	}

	return nil
}

// imageMeta is what an image records about how sandboxes use it, beyond its contents.
type imageMeta struct {
	init         string
	networkAllow []string
}

// add stores an image read from src.
func (r *Registry) add(kind api.ImageKind, name, source string, meta imageMeta, src io.Reader) (api.Image, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return api.Image{}, api.Invalidf("image name is required")
	}

	if kind != api.ImageKindKernel && kind != api.ImageKindRootfs {
		return api.Image{}, api.Invalidf("unknown image kind %q", kind)
	}

	if r.nameTaken(kind, name) {
		return api.Image{}, api.Invalidf("a %s named %q already exists", kind, name)
	}

	// Stream into a temp file inside the registry so the final rename stays on one filesystem.
	tmp, err := os.CreateTemp(filepath.Join(r.dir, "images"), ".incoming-*")
	if err != nil {
		return api.Image{}, fmt.Errorf("create temp file: %w", err)
	}
	defer os.Remove(tmp.Name())
	defer tmp.Close()

	h := sha256.New()
	size, err := io.Copy(io.MultiWriter(tmp, h), src)
	if err != nil {
		return api.Image{}, fmt.Errorf("copy image: %w", err)
	}

	format, err := detectFormat(tmp)
	if err != nil {
		return api.Image{}, err
	}

	if err := checkFormat(kind, format); err != nil {
		return api.Image{}, err
	}

	if err := tmp.Chmod(0o644); err != nil {
		return api.Image{}, fmt.Errorf("chmod image: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return api.Image{}, fmt.Errorf("close image: %w", err)
	}

	id := uuid.NewString()
	imgDir := filepath.Join(r.dir, "images", id)
	if err := os.Mkdir(imgDir, 0o755); err != nil {
		return api.Image{}, fmt.Errorf("create image directory: %w", err)
	}

	img := api.Image{
		ID:           id,
		Name:         name,
		Kind:         kind,
		Format:       format,
		Path:         filepath.Join(imgDir, fileName(kind, format)),
		Size:         size,
		SHA256:       hex.EncodeToString(h.Sum(nil)),
		Source:       source,
		AddedAt:      time.Now().UTC(),
		Init:         meta.init,
		NetworkAllow: meta.networkAllow,
	}

	if err := os.Rename(tmp.Name(), img.Path); err != nil {
		os.RemoveAll(imgDir)
		return api.Image{}, fmt.Errorf("store image: %w", err)
	}

	r.mu.Lock()
	defer r.mu.Unlock()

	// Re-check under the lock: another import with the same name may have finished meanwhile.
	if r.nameTakenLocked(kind, name) {
		os.RemoveAll(imgDir)
		return api.Image{}, api.Invalidf("a %s named %q already exists", kind, name)
	}

	images := append(slices.Clone(r.images), img)
	if err := r.save(images); err != nil {
		os.RemoveAll(imgDir)
		return api.Image{}, err
	}

	r.images = images

	return img, nil
}

func (r *Registry) nameTaken(kind api.ImageKind, name string) bool {
	r.mu.Lock()
	defer r.mu.Unlock()

	return r.nameTakenLocked(kind, name)
}

func (r *Registry) nameTakenLocked(kind api.ImageKind, name string) bool {
	return slices.ContainsFunc(r.images, func(img api.Image) bool {
		return img.Kind == kind && strings.EqualFold(img.Name, name)
	})
}

func (r *Registry) indexOf(id string) int {
	return slices.IndexFunc(r.images, func(img api.Image) bool { return img.ID == id })
}

func (r *Registry) manifestPath() string {
	return filepath.Join(r.dir, "images.json")
}

func (r *Registry) load() error {
	data, err := os.ReadFile(r.manifestPath())
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("read manifest: %w", err)
	}

	if err := json.Unmarshal(data, &r.images); err != nil {
		return fmt.Errorf("parse manifest %s: %w", r.manifestPath(), err)
	}

	return nil
}

// save atomically writes images to the manifest. Callers must hold r.mu.
func (r *Registry) save(images []api.Image) error {
	data, err := json.MarshalIndent(images, "", "  ")
	if err != nil {
		return fmt.Errorf("encode manifest: %w", err)
	}

	tmp, err := os.CreateTemp(r.dir, ".images-*.json")
	if err != nil {
		return fmt.Errorf("create manifest: %w", err)
	}
	defer os.Remove(tmp.Name())

	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return fmt.Errorf("write manifest: %w", err)
	}

	if err := tmp.Close(); err != nil {
		return fmt.Errorf("close manifest: %w", err)
	}

	if err := os.Rename(tmp.Name(), r.manifestPath()); err != nil {
		return fmt.Errorf("replace manifest: %w", err)
	}

	return nil
}

// detectFormat identifies an image from its magic bytes.
func detectFormat(f io.ReaderAt) (string, error) {
	head := make([]byte, 4)
	if _, err := f.ReadAt(head, 0); err != nil {
		return "", fmt.Errorf("read image header: %w", err)
	}

	switch string(head) {
	case "\x7fELF":
		return api.FormatELF, nil
	case "hsqs":
		return api.FormatSquashfs, nil
	}

	// The ext4 superblock starts at byte 1024; its magic 0xEF53 sits 56 bytes in, little-endian.
	magic := make([]byte, 2)
	if _, err := f.ReadAt(magic, 1080); err == nil && magic[0] == 0x53 && magic[1] == 0xEF {
		return api.FormatExt4, nil
	}

	// A compressed x86 bzImage (what distros ship as vmlinuz) has "HdrS" at 0x202.
	hdr := make([]byte, 4)
	if _, err := f.ReadAt(hdr, 0x202); err == nil && string(hdr) == "HdrS" {
		return "", api.Invalidf("image is a compressed bzImage (vmlinuz); Firecracker needs an uncompressed vmlinux ELF")
	}

	return "", api.Invalidf("unrecognised image format: expected a vmlinux ELF, ext4 or squashfs image")
}

func checkFormat(kind api.ImageKind, format string) error {
	switch {
	case kind == api.ImageKindKernel && format == api.FormatELF:
		return nil
	case kind == api.ImageKindRootfs && (format == api.FormatExt4 || format == api.FormatSquashfs):
		return nil
	}

	return api.Invalidf("a %s image cannot be in %s format", kind, format)
}

func fileName(kind api.ImageKind, format string) string {
	if kind == api.ImageKindKernel {
		return "vmlinux"
	}

	return "rootfs." + format
}
