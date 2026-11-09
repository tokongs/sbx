package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"
	"sync"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/dockerenv"
	"github.com/wailsapp/wails/v3/pkg/application"
)

const (
	// progressEvent carries download and upload progress to the frontend.
	progressEvent = "images:progress"
	// buildLogEvent carries the output of environment builds to the frontend, one line per event.
	buildLogEvent = "images:build-log"
)

func init() {
	application.RegisterEvent[api.DownloadProgress](progressEvent)
	application.RegisterEvent[BuildLogLine](buildLogEvent)
}

// BuildLogLine is one line of output from an environment build.
type BuildLogLine struct {
	Name string `json:"name"`
	Line string `json:"line"`
}

// ImageService exposes sbxd's image registry and environment builds to the frontend.
type ImageService struct {
	client *api.Client
	cancel context.CancelFunc
}

// ServiceStartup relays sbxd's progress stream to the frontend, reconnecting if the daemon restarts.
func (s *ImageService) ServiceStartup(context.Context, application.ServiceOptions) error {
	ctx, cancel := context.WithCancel(context.Background())
	s.cancel = cancel

	go func() {
		for ctx.Err() == nil {
			err := s.client.WatchProgress(ctx, emitProgress)
			if ctx.Err() != nil {
				return
			}

			log.Printf("progress stream: %v; reconnecting", err)

			select {
			case <-ctx.Done():
			case <-time.After(2 * time.Second):
			}
		}
	}()

	return nil
}

// ServiceShutdown stops relaying progress.
func (s *ImageService) ServiceShutdown() error {
	if s.cancel != nil {
		s.cancel()
	}

	return nil
}

// ListImages lists images of the given kind, or all images if kind is empty.
func (s *ImageService) ListImages(ctx context.Context, kind api.ImageKind) ([]api.Image, error) {
	return s.client.ListImages(ctx, kind)
}

// PickFile opens a native file dialog and returns the selected path, or "" if cancelled.
func (s *ImageService) PickFile(title string) (string, error) {
	return application.Get().Dialog.OpenFile().
		SetTitle(title).
		CanChooseFiles(true).
		PromptForSingleSelection()
}

// PickDirectory opens a native directory dialog and returns the selected path, or "" if cancelled.
func (s *ImageService) PickDirectory(title string) (string, error) {
	return application.Get().Dialog.OpenFile().
		SetTitle(title).
		CanChooseDirectories(true).
		CanChooseFiles(false).
		PromptForSingleSelection()
}

// ImportImage reads a local file as the current user and uploads it to sbxd. Progress events are keyed by path.
func (s *ImageService) ImportImage(ctx context.Context, kind api.ImageKind, name, path string) (api.Image, error) {
	f, err := os.Open(path)
	if err != nil {
		return api.Image{}, fmt.Errorf("open image: %w", err)
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return api.Image{}, err
	}

	body := &uploadProgress{
		r: f,
		p: api.DownloadProgress{URL: path, Phase: api.PhaseDownloading, Total: info.Size()},
	}

	return s.client.UploadImage(ctx, kind, name, "upload:"+filepath.Base(path), body)
}

// DownloadImage has sbxd download an image.
func (s *ImageService) DownloadImage(ctx context.Context, kind api.ImageKind, name, url string) (api.Image, error) {
	return s.client.DownloadImage(ctx, api.DownloadRequest{Kind: kind, Name: name, URL: url})
}

// BuildEnvironment builds the Dockerfile in dir with the user's Docker and imports it as a rootfs named name. Its
// output is sent as build log events.
func (s *ImageService) BuildEnvironment(ctx context.Context, name, dir string) (api.Image, error) {
	out := &lineWriter{emit: func(line string) {
		emit(buildLogEvent, BuildLogLine{Name: name, Line: line})
	}}
	defer out.Flush()

	return dockerenv.Build(ctx, s.client, dockerenv.Options{Name: name, ContextDir: dir, Output: out})
}

// RemoveImage deletes an image.
func (s *ImageService) RemoveImage(ctx context.Context, id string) error {
	return s.client.RemoveImage(ctx, id)
}

// ListCatalog lists the Firecracker CI images available to sbxd.
func (s *ImageService) ListCatalog(ctx context.Context) (api.Catalog, error) {
	return s.client.Catalog(ctx)
}

// InstallFromCatalog installs a Firecracker CI image.
func (s *ImageService) InstallFromCatalog(ctx context.Context, entry api.CatalogEntry) (api.Image, error) {
	return s.client.InstallFromCatalog(ctx, entry)
}

// SandboxService exposes sbxd's sandboxes to the frontend.
type SandboxService struct {
	client *api.Client
}

// ListSandboxes lists all sandboxes, newest first. It fails when sbxd can't be reached.
func (s *SandboxService) ListSandboxes(ctx context.Context) ([]api.Sandbox, error) {
	return s.client.ListSandboxes(ctx)
}

// LaunchSandbox creates a sandbox and boots it. name is optional. network sets its network access; nil uses the
// rootfs image's default. Zero resources pick sbxd's defaults.
func (s *SandboxService) LaunchSandbox(
	ctx context.Context, kernelID, rootfsID, name string, network *api.Network, resources api.Resources,
) (api.Sandbox, error) {
	return s.client.Launch(ctx, api.LaunchRequest{
		KernelID:  kernelID,
		RootfsID:  rootfsID,
		Name:      name,
		Network:   network,
		Resources: resources,
	})
}

// Storage reports the free space where sbxd keeps images and sandboxes.
func (s *SandboxService) Storage(ctx context.Context) (api.Storage, error) {
	return s.client.Storage(ctx)
}

// StopSandbox shuts a sandbox down, keeping its disk.
func (s *SandboxService) StopSandbox(ctx context.Context, id string) error {
	return s.client.Stop(ctx, id)
}

// StartSandbox boots a stopped sandbox again from its disk.
func (s *SandboxService) StartSandbox(ctx context.Context, id string) (api.Sandbox, error) {
	return s.client.Start(ctx, id)
}

// DestroySandbox deletes a sandbox and its disk, stopping it first if it is running.
func (s *SandboxService) DestroySandbox(ctx context.Context, id string) error {
	return s.client.Destroy(ctx, id)
}

// Console returns the end of a sandbox's console log.
func (s *SandboxService) Console(ctx context.Context, id string) (string, error) {
	return s.client.Console(ctx, id, 256<<10)
}

// NetworkLog returns the end of the log of names a sandbox's DNS resolver allowed and refused.
func (s *SandboxService) NetworkLog(ctx context.Context, id string) (string, error) {
	return s.client.NetworkLog(ctx, id, 256<<10)
}

func emitProgress(p api.DownloadProgress) {
	emit(progressEvent, p)
}

func emit(name string, data any) {
	if app := application.Get(); app != nil {
		app.Event.Emit(name, data)
	}
}

// uploadProgress reports how much of a local file has been sent to sbxd.
type uploadProgress struct {
	r    io.Reader
	p    api.DownloadProgress
	last time.Time
}

func (u *uploadProgress) Read(b []byte) (int, error) {
	n, err := u.r.Read(b)
	u.p.Received += int64(n)

	if err == io.EOF || time.Since(u.last) >= 100*time.Millisecond {
		u.last = time.Now()
		emitProgress(u.p)
	}

	return n, err
}

// lineWriter calls emit for every complete line written to it. Docker writes stdout and stderr from separate
// goroutines, so it is safe for concurrent use.
type lineWriter struct {
	emit func(string)

	mu  sync.Mutex
	buf []byte
}

func (w *lineWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	w.buf = append(w.buf, p...)

	for {
		i := bytes.IndexByte(w.buf, '\n')
		if i < 0 {
			break
		}

		w.emit(string(bytes.TrimRight(w.buf[:i], "\r")))
		w.buf = w.buf[i+1:]
	}

	return len(p), nil
}

// Flush emits a final line that has no newline.
func (w *lineWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()

	if len(w.buf) > 0 {
		w.emit(string(w.buf))
		w.buf = nil
	}
}
