// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"os"
	"path/filepath"
	"testing"
)

func TestResolveDestUsesCloudfilenameRules(t *testing.T) {
	tests := []struct {
		name string
		url  string
		want string
	}{
		{name: "query illegal chars", url: "https://example.com/dir/video.mp4?token=a/b", want: "video.mp4_token=a_b"},
		{name: "trailing slash", url: "https://example.com/dir/", want: "index.html"},
		{name: "windows reserved", url: "https://example.com/CON", want: "_CON"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, err := resolveDest(tc.url, "")
			if err != nil {
				t.Fatalf("resolveDest: %v", err)
			}
			if got != tc.want {
				t.Fatalf("resolveDest(%q) = %q, want %q", tc.url, got, tc.want)
			}
		})
	}

	dir := t.TempDir()
	got, err := resolveDest("https://example.com/dir/video.mp4?token=a/b", dir)
	if err != nil {
		t.Fatalf("resolveDest dir: %v", err)
	}
	if want := filepath.Join(dir, "video.mp4_token=a_b"); got != want {
		t.Fatalf("resolveDest dir = %q, want %q", got, want)
	}
	if _, err := os.Stat(dir); err != nil {
		t.Fatal(err)
	}
}
