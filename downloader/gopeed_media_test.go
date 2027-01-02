// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package downloader

import "testing"

func TestPickPikPakTargetUsesSproxyMediaVideoExt(t *testing.T) {
	d := &GopeedDownloader{}
	files := []pikpakFile{
		{Name: "cover.jpg", Size: 999999},
		{Name: "MOVIE.RMVB", Size: 100},
	}
	got := d.pickPikPakTarget(files, "https://example.com/share")
	if got == nil || got.Name != "MOVIE.RMVB" {
		t.Fatalf("pickPikPakTarget = %+v, want MOVIE.RMVB (pkg/media video ext)", got)
	}
}
