package registry

import (
	"archive/tar"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/tokongs/sbx/internal/api"
)

func TestPrepareContainerRoot(t *testing.T) {
	dir := t.TempDir()
	root := filepath.Join(dir, "root")
	outside := filepath.Join(dir, "outside")

	if err := os.MkdirAll(filepath.Join(root, "etc"), 0o755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(outside, []byte("host file"), 0o644); err != nil {
		t.Fatal(err)
	}

	// A hostile image points files sbx writes at the host, both absolutely and relatively.
	if err := os.Symlink(outside, filepath.Join(root, "etc", "resolv.conf")); err != nil {
		t.Fatal(err)
	}

	if err := os.Symlink("../../outside", filepath.Join(root, "etc", "hosts")); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(root, ".dockerenv"), nil, 0o644); err != nil {
		t.Fatal(err)
	}

	cfg := api.ContainerConfig{Env: []string{"PATH=/go/bin:/usr/bin"}, WorkingDir: "/src", User: "dev"}
	if err := prepareContainerRoot(root, cfg, []byte("init")); err != nil {
		t.Fatalf("prepareContainerRoot: %v", err)
	}

	if data, _ := os.ReadFile(outside); string(data) != "host file" {
		t.Errorf("file outside the root = %q, want it untouched", data)
	}

	if info, err := os.Lstat(filepath.Join(root, "etc", "resolv.conf")); err != nil || !info.Mode().IsRegular() {
		t.Errorf("resolv.conf = %v, %v; want a regular file", info, err)
	}

	if data, _ := os.ReadFile(filepath.Join(root, "sbin", "sbx-init")); string(data) != "init" {
		t.Errorf("sbx-init = %q, want the init program", data)
	}

	var got api.ContainerConfig
	data, _ := os.ReadFile(filepath.Join(root, "etc", "sbx", "image.json"))
	if err := json.Unmarshal(data, &got); err != nil || got.User != "dev" || got.WorkingDir != "/src" {
		t.Errorf("image.json = %s, %v; want the image config", data, err)
	}

	if _, err := os.Stat(filepath.Join(root, ".dockerenv")); !os.IsNotExist(err) {
		t.Errorf(".dockerenv still exists: %v", err)
	}

	if info, err := os.Stat(filepath.Join(root, "tmp")); err != nil || info.Mode()&os.ModeSticky == 0 {
		t.Errorf("tmp = %v, %v; want a sticky directory", info, err)
	}
}

func TestAddContainer(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root to unpack files with their owners")
	}

	for _, bin := range []string{"tar", "mkfs.ext4", "debugfs"} {
		if _, err := exec.LookPath(bin); err != nil {
			t.Skipf("needs %s", bin)
		}
	}

	dir := t.TempDir()
	initBin := filepath.Join(dir, "sbx-init")

	if err := os.WriteFile(initBin, []byte("init"), 0o755); err != nil {
		t.Fatal(err)
	}

	r, err := New(Config{Dir: filepath.Join(dir, "registry"), InitBin: initBin})
	if err != nil {
		t.Fatal(err)
	}

	// A container export with a file owned by a regular user and a symlink pointing at the host.
	var export bytes.Buffer

	tw := tar.NewWriter(&export)
	for _, h := range []*tar.Header{
		{Name: "etc/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "etc/resolv.conf", Typeflag: tar.TypeSymlink, Linkname: "/etc/shadow"},
		{Name: "home/", Typeflag: tar.TypeDir, Mode: 0o755},
		{Name: "home/dev/", Typeflag: tar.TypeDir, Mode: 0o755, Uid: 1000, Gid: 1000},
		{Name: "home/dev/notes", Typeflag: tar.TypeReg, Mode: 0o600, Uid: 1000, Gid: 1000, Size: 2},
	} {
		if err := tw.WriteHeader(h); err != nil {
			t.Fatal(err)
		}

		if h.Size > 0 {
			tw.Write([]byte("hi"))
		}
	}

	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}

	img, err := r.AddContainer(context.Background(), "env", "test", api.ContainerConfig{User: "dev"}, &export)
	if err != nil {
		t.Fatalf("AddContainer: %v", err)
	}

	if img.Kind != api.ImageKindRootfs || img.Format != api.FormatExt4 || img.Init != api.SbxInit {
		t.Errorf("image = %+v, want an ext4 rootfs booting %s", img, api.SbxInit)
	}

	debugfs := func(cmd string) string {
		out, err := exec.Command("debugfs", "-R", cmd, img.Path).Output()
		if err != nil {
			t.Fatalf("debugfs %s: %v", cmd, err)
		}

		return string(out)
	}

	if out := debugfs("stat /home/dev/notes"); !strings.Contains(out, "User:  1000") {
		t.Errorf("/home/dev/notes lost its owner:\n%s", out)
	}

	if out := debugfs("cat /sbin/sbx-init"); out != "init" {
		t.Errorf("/sbin/sbx-init = %q, want the init program", out)
	}

	if out := debugfs("cat /etc/sbx/image.json"); !strings.Contains(out, `"User": "dev"`) {
		t.Errorf("image.json = %q, want the image config", out)
	}
}

func TestAddContainerRejectsBadNetworkLabel(t *testing.T) {
	dir := t.TempDir()
	initBin := filepath.Join(dir, "sbx-init")

	if err := os.WriteFile(initBin, []byte("init"), 0o755); err != nil {
		t.Fatal(err)
	}

	r, err := New(Config{Dir: filepath.Join(dir, "registry"), InitBin: initBin})
	if err != nil {
		t.Fatal(err)
	}

	cfg := api.ContainerConfig{Labels: map[string]string{api.NetworkAllowLabel: "github.com, bad host:99999"}}

	_, err = r.AddContainer(context.Background(), "env", "test", cfg, strings.NewReader(""))
	if !errors.Is(err, api.ErrInvalid) {
		t.Errorf("AddContainer with a bad label = %v, want an invalid request error", err)
	}
}

func TestSplitList(t *testing.T) {
	got := splitList(" proxy.golang.org, *.github.com\n github.com,,")
	want := []string{"proxy.golang.org", "*.github.com", "github.com"}

	if !slices.Equal(got, want) {
		t.Errorf("splitList() = %q, want %q", got, want)
	}
}
