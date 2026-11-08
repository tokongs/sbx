package main

import (
	"context"
	"slices"
	"testing"

	"github.com/tokongs/sbx/internal/api"
)

func TestCompletionsWithoutDaemon(t *testing.T) {
	// Nothing listens here, so candidates that need sbxd come back empty instead of failing.
	c := api.NewClient(t.TempDir() + "/missing.sock")

	tests := []struct {
		words []string
		want  []string
	}{
		{[]string{""}, []string{"images", "launch", "shell", "completion"}},
		{[]string{"import", ""}, []string{"kernel", "rootfs"}},
		{[]string{"import", "kernel", "name", ""}, []string{completeFiles}},
		{[]string{"-socket", "/x", "images", ""}, []string{"kernel", "rootfs"}},
		{[]string{"completion", ""}, []string{"zsh", "bash"}},
		{[]string{"build", "go", ""}, []string{completeDirs}},
		{[]string{"build", "-f", ""}, []string{completeFiles}},
		{[]string{"build", "-f", "Dockerfile", "go", ""}, []string{completeDirs}},
		{[]string{"shell", ""}, nil},
		{[]string{"ps", ""}, nil},
	}

	for _, tt := range tests {
		var got []string
		for _, cand := range completions(context.Background(), c, tt.words) {
			got = append(got, cand.value)
		}

		for _, w := range tt.want {
			if !slices.Contains(got, w) {
				t.Errorf("completions(%q) = %q, want it to contain %q", tt.words, got, w)
			}
		}

		if tt.want == nil && got != nil {
			t.Errorf("completions(%q) = %q, want none", tt.words, got)
		}
	}
}
