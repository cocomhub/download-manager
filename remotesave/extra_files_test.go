// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/download-manager/core"
	"github.com/cocomhub/download-manager/model"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func TestExtraFilePaths_BSONAndAnyForms(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		raw  any
		want []string
	}{
		{"map string", []map[string]string{{"path": "/a.mp4"}}, []string{"/a.mp4"}},
		{"any map", []any{map[string]any{"path": "/b.jpg"}}, []string{"/b.jpg"}},
		{"bson A/D", bson.A{bson.D{{Key: "path", Value: "/c.srt"}}}, []string{"/c.srt"}},
		{"bson M", bson.A{bson.M{"path": "/d.png"}}, []string{"/d.png"}},
		{"ignore missing", []any{map[string]any{"type": "video"}}, nil},
	}
	for _, tc := range cases {
		got := extraFilePaths(tc.raw)
		if len(got) != len(tc.want) {
			t.Fatalf("%s: got=%v want=%v", tc.name, got, tc.want)
		}
		for i := range got {
			if got[i] != tc.want[i] {
				t.Fatalf("%s: got=%v want=%v", tc.name, got, tc.want)
			}
		}
	}
}

func TestService_ObjectFilesIncludesCompositeExtraFiles(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	seriesDir := filepath.Join(dir, "NHDTC")
	for _, name := range []string{
		"NHDTC-263 title.mp4",
		"NHDTC-263 title.jpg",
		"NHDTC-263 title.srt",
		"NHDTC-263 title_preview.mp4",
		"NHDTC-263 title_thumb.jpg",
	} {
		if err := os.MkdirAll(seriesDir, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(seriesDir, name), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	// hls 临时分片不应进入上传清单。
	if err := os.MkdirAll(filepath.Join(seriesDir, "NHDTC-263 title.mp4.hls-parts"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(seriesDir, "NHDTC-263 title.mp4.hls-parts", "0001.ts"), []byte("ts"), 0o644); err != nil {
		t.Fatal(err)
	}
	obj := &model.DownloadObject{
		URL:      "u1",
		SavePath: filepath.Join(seriesDir, "NHDTC-263 title.mp4"),
		Metadata: map[string]string{"code": "NHDTC-263"},
		Extra: map[string]any{
			"files": []map[string]string{
				{"type": "video", "path": filepath.Join(seriesDir, "NHDTC-263 title.mp4")},
				{"type": "image", "path": filepath.Join(seriesDir, "NHDTC-263 title.jpg")},
				{"type": "subtitle", "path": filepath.Join(seriesDir, "NHDTC-263 title.srt")},
			},
		},
	}
	task := &fakeTask{
		id: "t1", saveDir: dir, store: &fakeStorage{},
		small: []core.SmallObjectInfo{
			{SavePath: filepath.Join(seriesDir, "NHDTC-263 title_preview.mp4"), Rel: "preview"},
			{SavePath: filepath.Join(seriesDir, "NHDTC-263 title_thumb.jpg"), Rel: "thumb"},
		},
	}
	svc := &Service{}
	files, err := svc.objectFiles(task, obj)
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]bool{}
	for _, f := range files {
		rel, rerr := LocalRel(dir, f.abs)
		if rerr != nil {
			t.Fatal(rerr)
		}
		got[rel] = true
	}
	want := []string{
		"NHDTC/NHDTC-263 title.mp4",
		"NHDTC/NHDTC-263 title.jpg",
		"NHDTC/NHDTC-263 title.srt",
		"NHDTC/NHDTC-263 title_preview.mp4",
		"NHDTC/NHDTC-263 title_thumb.jpg",
	}
	for _, rel := range want {
		if !got[rel] {
			t.Errorf("missing composite/small file in upload list: %q (got=%v)", rel, got)
		}
	}
	if len(got) != len(want) {
		t.Fatalf("多余文件进入上传清单（不应含 .hls-parts）: %v", got)
	}
}
