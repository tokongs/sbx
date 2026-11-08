package registry

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/tokongs/sbx/internal/api"
)

func fakeImage(header []byte, offset int64) io.Reader {
	buf := make([]byte, 4096)
	copy(buf[offset:], header)

	return bytes.NewReader(buf)
}

func TestRegistryImportListRemove(t *testing.T) {
	dir := t.TempDir()

	r, err := New(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}

	kernel, err := r.Add(api.ImageKindKernel, "test-kernel", "test", fakeImage([]byte("\x7fELF"), 0))
	if err != nil {
		t.Fatalf("import kernel: %v", err)
	}

	if kernel.Format != api.FormatELF || filepath.Base(kernel.Path) != "vmlinux" {
		t.Errorf("kernel = %+v, want elf stored as vmlinux", kernel)
	}

	rootfs, err := r.Add(api.ImageKindRootfs, "test-rootfs", "test", fakeImage([]byte{0x53, 0xEF}, 1080))
	if err != nil {
		t.Fatalf("import rootfs: %v", err)
	}

	if rootfs.Format != api.FormatExt4 {
		t.Errorf("rootfs format = %q, want %q", rootfs.Format, api.FormatExt4)
	}

	if _, err := r.Add(api.ImageKindKernel, "TEST-kernel", "test", fakeImage([]byte("\x7fELF"), 0)); err == nil {
		t.Error("duplicate name: got nil error")
	}

	// The manifest must survive a reopen.
	r2, err := New(Config{Dir: dir})
	if err != nil {
		t.Fatal(err)
	}

	if got := len(r2.ListImages("")); got != 2 {
		t.Fatalf("after reopen: %d images, want 2", got)
	}

	if got := len(r2.ListImages(api.ImageKindKernel)); got != 1 {
		t.Errorf("kernels = %d, want 1", got)
	}

	if err := r2.RemoveImage(kernel.ID); err != nil {
		t.Fatal(err)
	}

	if _, err := os.Stat(filepath.Dir(kernel.Path)); !os.IsNotExist(err) {
		t.Errorf("kernel directory still exists: %v", err)
	}

	if _, err := r2.GetImage(kernel.ID); err == nil {
		t.Error("removed image still found")
	}
}

func TestRegistryRejectsWrongFormat(t *testing.T) {
	r, err := New(Config{Dir: t.TempDir()})
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name    string
		kind    api.ImageKind
		header  []byte
		offset  int64
		wantErr string
	}{
		{"ext4 as kernel", api.ImageKindKernel, []byte{0x53, 0xEF}, 1080, "cannot be in ext4"},
		{"elf as rootfs", api.ImageKindRootfs, []byte("\x7fELF"), 0, "cannot be in elf"},
		{"bzImage", api.ImageKindKernel, []byte("HdrS"), 0x202, "compressed bzImage"},
		{"garbage", api.ImageKindRootfs, nil, 0, "unrecognised"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := r.Add(tt.kind, tt.name, "test", fakeImage(tt.header, tt.offset))
			if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
				t.Errorf("err = %v, want containing %q", err, tt.wantErr)
			}
		})
	}

	entries, err := os.ReadDir(filepath.Join(r.Dir(), "images"))
	if err != nil {
		t.Fatal(err)
	}

	if len(entries) != 0 {
		t.Errorf("rejected imports left %d entries behind", len(entries))
	}
}
