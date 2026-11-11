package daemon

import (
	"bytes"
	"context"
	"errors"
	"net"
	"net/http"
	"path/filepath"
	"testing"
	"time"

	"github.com/tokongs/sbx/internal/api"
	"github.com/tokongs/sbx/internal/registry"
	"github.com/tokongs/sbx/internal/sandbox"
)

// startDaemon serves the API on a unix socket in a temp dir and returns a client for it.
func startDaemon(t *testing.T) (*api.Client, *Broker) {
	t.Helper()

	events := NewBroker()

	reg, err := registry.New(registry.Config{Dir: t.TempDir(), OnProgress: events.Publish})
	if err != nil {
		t.Fatal(err)
	}

	socket := filepath.Join(t.TempDir(), "sbx.sock")

	ln, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}

	mgr := sandbox.New(reg, nil, errors.New("networking is disabled in tests"))
	srv := &http.Server{Handler: NewServer(reg, mgr, events)}
	go srv.Serve(ln)
	t.Cleanup(func() { srv.Close() })

	return api.NewClient(socket), events
}

func fakeKernel() *bytes.Reader {
	buf := make([]byte, 4096)
	copy(buf, "\x7fELF")

	return bytes.NewReader(buf)
}

func TestImageLifecycle(t *testing.T) {
	c, _ := startDaemon(t)
	ctx := context.Background()

	img, err := c.UploadImage(ctx, api.ImageKindKernel, "k1", "test", fakeKernel())
	if err != nil {
		t.Fatalf("upload: %v", err)
	}

	if img.Format != api.FormatELF || img.Name != "k1" {
		t.Errorf("uploaded image = %+v", img)
	}

	images, err := c.ListImages(ctx, api.ImageKindKernel)
	if err != nil || len(images) != 1 {
		t.Fatalf("list kernels = %v, %v; want 1 image", images, err)
	}

	if images, _ := c.ListImages(ctx, api.ImageKindRootfs); len(images) != 0 {
		t.Errorf("list rootfs = %v, want none", images)
	}

	if got, err := c.GetImage(ctx, img.ID); err != nil || got.ID != img.ID {
		t.Errorf("get = %+v, %v", got, err)
	}

	if err := c.RemoveImage(ctx, img.ID); err != nil {
		t.Fatalf("remove: %v", err)
	}

	if _, err := c.GetImage(ctx, img.ID); !errors.Is(err, api.ErrNotFound) {
		t.Errorf("get removed image: err = %v, want ErrNotFound", err)
	}
}

func TestErrorsMapToSentinels(t *testing.T) {
	c, _ := startDaemon(t)
	ctx := context.Background()

	tests := []struct {
		name string
		call func() error
		want error
	}{
		{"rootfs uploaded as kernel", func() error {
			buf := make([]byte, 4096)
			buf[1080], buf[1081] = 0x53, 0xEF

			_, err := c.UploadImage(ctx, api.ImageKindKernel, "x", "test", bytes.NewReader(buf))
			return err
		}, api.ErrInvalid},
		{"missing name", func() error {
			_, err := c.UploadImage(ctx, api.ImageKindKernel, "", "test", fakeKernel())
			return err
		}, api.ErrInvalid},
		{"non-http download", func() error {
			_, err := c.DownloadImage(ctx, api.DownloadRequest{
				Kind: api.ImageKindKernel, Name: "x", URL: "file:///etc/shadow",
			})
			return err
		}, api.ErrInvalid},
		{"non-CI catalog install", func() error {
			_, err := c.InstallFromCatalog(ctx, api.CatalogEntry{
				Kind: api.ImageKindKernel, Name: "x", URL: "https://example.com/vmlinux",
			})
			return err
		}, api.ErrInvalid},
		{"launch unknown images", func() error {
			_, err := c.Launch(ctx, api.LaunchRequest{KernelID: "nope", RootfsID: "nope"})
			return err
		}, api.ErrNotFound},
		{"stop unknown sandbox", func() error {
			return c.Stop(ctx, "nope")
		}, api.ErrNotFound},
		{"set network of unknown sandbox", func() error {
			_, err := c.SetNetwork(ctx, "nope", api.Network{Allow: []string{"github.com"}})
			return err
		}, api.ErrNotFound},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if err := tt.call(); !errors.Is(err, tt.want) {
				t.Errorf("err = %v, want %v", err, tt.want)
			}
		})
	}
}

func TestProgressStream(t *testing.T) {
	c, events := startDaemon(t)

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	got := make(chan api.DownloadProgress, 1)
	go c.WatchProgress(ctx, func(p api.DownloadProgress) {
		select {
		case got <- p:
		default:
		}
	})

	want := api.DownloadProgress{URL: "https://example.com/x", Phase: api.PhaseDownloading, Received: 5, Total: 10}

	// Keep publishing until the subscription is established; the broker drops events with no subscribers.
	tick := time.NewTicker(20 * time.Millisecond)
	defer tick.Stop()

	for {
		select {
		case p := <-got:
			if p != want {
				t.Fatalf("got %+v, want %+v", p, want)
			}

			return
		case <-tick.C:
			events.Publish(want)
		case <-ctx.Done():
			t.Fatal("no progress event received")
		}
	}
}

func TestClientExplainsMissingDaemon(t *testing.T) {
	c := api.NewClient(filepath.Join(t.TempDir(), "missing.sock"))

	_, err := c.ListImages(context.Background(), "")
	if err == nil || !bytes.Contains([]byte(err.Error()), []byte("sbxd is not running")) {
		t.Errorf("err = %v, want a hint that sbxd is not running", err)
	}
}
