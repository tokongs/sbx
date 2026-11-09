package main

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestResolveUser(t *testing.T) {
	dir := t.TempDir()
	passwd := filepath.Join(dir, "passwd")
	group := filepath.Join(dir, "group")

	writeFile(t, passwd, "root:x:0:0:root:/root:/bin/sh\n"+
		"dev:x:1000:1000::/home/dev:/usr/sbin/nologin\n")
	writeFile(t, group, "root:x:0:\n"+
		"dev:x:1000:\n"+
		"docker:x:999:dev,other\n"+
		"staff:x:50:\n")

	tests := []struct {
		spec       string
		wantName   string
		wantUID    uint32
		wantGID    uint32
		wantGroups []uint32
		wantHome   string
		wantErr    bool
	}{
		{spec: "", wantName: "root", wantUID: 0, wantGID: 0, wantGroups: []uint32{0}, wantHome: "/root"},
		{spec: "dev", wantName: "dev", wantUID: 1000, wantGID: 1000, wantGroups: []uint32{1000, 999}, wantHome: "/home/dev"},
		{spec: "1000", wantName: "dev", wantUID: 1000, wantGID: 1000, wantGroups: []uint32{1000, 999}, wantHome: "/home/dev"},
		{spec: "dev:staff", wantName: "dev", wantUID: 1000, wantGID: 50, wantGroups: []uint32{50}, wantHome: "/home/dev"},
		{spec: "4242:4343", wantUID: 4242, wantGID: 4343, wantGroups: []uint32{4343}, wantHome: "/"},
		{spec: "4242", wantUID: 4242, wantGID: 0, wantGroups: []uint32{0}, wantHome: "/"},
		{spec: "nobody", wantErr: true},
		{spec: "dev:nogroup", wantErr: true},
	}

	for _, tt := range tests {
		got, err := resolveUser(tt.spec, passwd, group)
		if (err != nil) != tt.wantErr {
			t.Errorf("resolveUser(%q) error = %v, wantErr %v", tt.spec, err, tt.wantErr)
			continue
		}

		if err != nil {
			continue
		}

		if got.name != tt.wantName || got.uid != tt.wantUID || got.gid != tt.wantGID || got.home != tt.wantHome ||
			!slices.Equal(got.groups, tt.wantGroups) {
			t.Errorf("resolveUser(%q) = %+v, want name %q uid %d gid %d groups %v home %q",
				tt.spec, got, tt.wantName, tt.wantUID, tt.wantGID, tt.wantGroups, tt.wantHome)
		}

		// nologin is never used as the shell.
		if got.shell == "/usr/sbin/nologin" {
			t.Errorf("resolveUser(%q) shell = nologin", tt.spec)
		}
	}
}

func TestShellEnv(t *testing.T) {
	acct := account{name: "dev", home: "/home/dev", shell: "/bin/bash"}

	got := shellEnv([]string{"PATH=/go/bin:/usr/bin", "GOPATH=/go", "HOME=/wrong"}, acct, "xterm-kitty")
	want := []string{"PATH=/go/bin:/usr/bin", "GOPATH=/go", "HOME=/home/dev", "USER=dev", "LOGNAME=dev",
		"SHELL=/bin/bash", "TERM=xterm-kitty"}

	if !slices.Equal(got, want) {
		t.Errorf("shellEnv() = %q, want %q", got, want)
	}

	if got := shellEnv(nil, acct, "xterm"); !slices.Contains(got, "PATH="+defaultPath) {
		t.Errorf("shellEnv(nil) = %q, want default PATH", got)
	}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()

	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestResolvConf(t *testing.T) {
	pnp := "#MANUAL\nnameserver 10.234.0.1\nnameserver 0.0.0.0\nbootserver 10.234.0.1\n"

	if got, want := resolvConf(pnp), "nameserver 10.234.0.1\n"; got != want {
		t.Errorf("resolvConf() = %q, want %q", got, want)
	}

	if got := resolvConf("#MANUAL\n"); got != "" {
		t.Errorf("resolvConf() without nameservers = %q, want empty", got)
	}
}
