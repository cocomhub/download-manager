// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package task

import (
	"path/filepath"
	"testing"
)

func TestPathStrategyResolveSanitizesTitle(t *testing.T) {
	base := t.TempDir()
	s := NewPathStrategy("first_fixed", base)

	cases := []struct {
		title    string
		wantBase string
	}{
		{"../evil", "_evil.mp4"},
		{`a\b`, "a_b.mp4"},
		{"CON", "_CON.mp4"},
		{"..", "download.mp4"},
	}
	for _, tc := range cases {
		video, image := s.Resolve(base, "task-1", tc.title, "video")
		if filepath.Dir(video) != base {
			t.Fatalf("title %q: video path %q escaped base %q", tc.title, video, base)
		}
		if got := filepath.Base(video); got != tc.wantBase {
			t.Fatalf("title %q: video base = %q, want %q", tc.title, got, tc.wantBase)
		}
		if filepath.Dir(image) != base {
			t.Fatalf("title %q: image path %q escaped base %q", tc.title, image, base)
		}
	}
}
