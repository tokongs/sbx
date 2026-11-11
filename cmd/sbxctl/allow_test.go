package main

import (
	"slices"
	"testing"
)

func TestEditAllow(t *testing.T) {
	tests := []struct {
		name               string
		allow, entries     []string
		remove             bool
		wantAllow, changed []string
	}{
		{"add", []string{"github.com"}, []string{"nodejs.org"}, false,
			[]string{"github.com", "nodejs.org"}, []string{"nodejs.org"}},
		{"add existing", []string{"github.com"}, []string{"GitHub.com "}, false,
			[]string{"github.com"}, nil},
		{"add twice", nil, []string{"nodejs.org", "nodejs.org"}, false,
			[]string{"nodejs.org"}, []string{"nodejs.org"}},
		{"remove", []string{"github.com", "nodejs.org"}, []string{"NodeJS.org"}, true,
			[]string{"github.com"}, []string{"NodeJS.org"}},
		{"remove missing", []string{"github.com"}, []string{"nodejs.org"}, true,
			[]string{"github.com"}, nil},
		{"remove last", []string{"github.com"}, []string{"github.com"}, true,
			[]string{}, []string{"github.com"}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			before := slices.Clone(tt.allow)

			got, changed := editAllow(tt.allow, tt.entries, tt.remove)
			if !slices.Equal(got, tt.wantAllow) || !slices.Equal(changed, tt.changed) {
				t.Errorf("editAllow() = %q, %q; want %q, %q", got, changed, tt.wantAllow, tt.changed)
			}

			// An empty allowlist means no network, so it must be sent as [] rather than null.
			if got == nil {
				t.Error("editAllow() returned nil")
			}

			if !slices.Equal(tt.allow, before) {
				t.Errorf("editAllow() changed its input to %q", tt.allow)
			}
		})
	}
}
