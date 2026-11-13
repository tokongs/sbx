package main

import (
	"strings"
	"testing"

	"github.com/tokongs/sbx/internal/api"
)

func TestSandboxInfo(t *testing.T) {
	tests := []struct {
		name     string
		sb       api.Sandbox
		want     []string
		dontWant []string
	}{
		{
			name: "allowlist",
			sb: api.Sandbox{
				ID: "abc", Name: "proj", Network: api.Network{Allow: []string{"github.com", "*.golang.org"}},
				Resources: api.Resources{CPUs: 4, MemoryMiB: 8192, DiskGiB: 24},
			},
			want: []string{
				"- Name: proj", "4 vCPUs, 8192 MiB of memory, a 24 GiB disk", "- `github.com`", "- `*.golang.org`",
				"sbxctl allow -sandbox proj <host>",
			},
			dontWant: []string{"no network device", "stop the sandbox"},
		},
		{
			name:     "no network",
			sb:       api.Sandbox{ID: "abc", Network: api.Network{Allow: []string{}}},
			want:     []string{"- Name: abc", "no network device", "stop the sandbox"},
			dontWant: []string{"Resources", "REFUSED"},
		},
		{
			name:     "everything",
			sb:       api.Sandbox{ID: "abc", Name: "proj", Network: api.Network{Allow: []string{"*"}}},
			want:     []string{"Every public address"},
			dontWant: []string{"- `*`"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := sandboxInfo(tt.sb)

			for _, w := range tt.want {
				if !strings.Contains(got, w) {
					t.Errorf("sandboxInfo() doesn't contain %q:\n%s", w, got)
				}
			}

			for _, w := range tt.dontWant {
				if strings.Contains(got, w) {
					t.Errorf("sandboxInfo() contains %q:\n%s", w, got)
				}
			}
		})
	}
}
