// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package downloader

import (
	"path/filepath"
	"testing"

	"github.com/cocomhub/download-manager/model"
)

func TestResultPath_SanitizesGopeedFileName(t *testing.T) {
	saveDir := t.TempDir()
	d := &GopeedDownloader{}
	obj := &model.DownloadObject{
		URL:      "http://example.com/movie.mp4",
		SavePath: filepath.Join(saveDir, "movie.mp4"),
	}
	got := d.resultPath(obj, []gopeedFile{{Name: "../../evil.mp4"}})
	if filepath.Dir(got) != saveDir {
		t.Fatalf("resultPath escaped download dir: %q (dir %q)", got, saveDir)
	}
	if base := filepath.Base(got); base != "_.._evil.mp4" {
		t.Fatalf("sanitized base = %q, want %q", base, "_.._evil.mp4")
	}
}
