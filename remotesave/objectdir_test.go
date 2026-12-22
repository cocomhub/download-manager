// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"path"
	"testing"

	"github.com/cocomhub/download-manager/model"
)

func TestObjectKey_Priority(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		obj  *model.DownloadObject
		want string
	}{
		{"code", &model.DownloadObject{Metadata: map[string]string{"code": "ABC-001"}}, "ABC-001"},
		{"code lowercase → uppercase", &model.DownloadObject{Metadata: map[string]string{"code": "nhdtc-263"}}, "NHDTC-263"},
		{"content_group", &model.DownloadObject{Metadata: map[string]string{"content_group": "XYZ-002"}}, "XYZ-002"},
		{"id", &model.DownloadObject{ID: 407014}, "407014"},
		{"title", &model.DownloadObject{Metadata: map[string]string{"title": "标题"}}, "标题"},
	}
	for _, c := range cases {
		if got := ObjectKey(c.obj); got != c.want {
			t.Errorf("%s: ObjectKey=%q want %q", c.name, got, c.want)
		}
	}
}

func TestObjectRemotePaths_DisabledKeepsRel(t *testing.T) {
	t.Parallel()
	obj := &model.DownloadObject{Metadata: map[string]string{"code": "ABC-001"}}
	got := objectRemotePaths(obj, nil, []string{"sub/x.mp4"}, TaskConfig{Dir: "hanime/2.5D"})
	if got["sub/x.mp4"] != "hanime/2.5D/sub/x.mp4" {
		t.Fatalf("got %q", got["sub/x.mp4"])
	}
}

func TestObjectRemotePaths_ObjectDirsAndCollision(t *testing.T) {
	t.Parallel()
	obj := &model.DownloadObject{Metadata: map[string]string{"code": "ABC-001"}}
	cfg := TaskConfig{Dir: "hanime/2.5D", ObjectDirs: true}
	got := objectRemotePaths(obj, nil, []string{"a/x.mp4", "b/x.mp4"}, cfg)
	if got["a/x.mp4"] != "hanime/2.5D/ABC/ABC-001/x.mp4" {
		t.Fatalf("first=%q", got["a/x.mp4"])
	}
	second := got["b/x.mp4"]
	if second == "hanime/2.5D/ABC/ABC-001/x.mp4" || len(second) <= len("hanime/2.5D/ABC/ABC-001/x.mp4") {
		t.Fatalf("collision 未消歧: %q", second)
	}
}

// TestObjectRemotePaths_NHDTCAlignedWith18084 锁定与 :18084 已有 NHDTC 目录命名对齐：
// <dir>/<series>/<code>/<原文件名>，且系列目录不重复。
func TestObjectRemotePaths_NHDTCAlignedWith18084(t *testing.T) {
	t.Parallel()
	obj := &model.DownloadObject{Metadata: map[string]string{"code": "nhdtc-263"}}
	rels := []string{
		"NHDTC/NHDTC-263 路線バスで乗車5分のショートタイム指入れ羞恥.mp4",
		"NHDTC/NHDTC-263 路線バスで乗車5分のショートタイム指入れ羞恥.jpg",
		"NHDTC/NHDTC-263 路線バスで乗車5分のショートタイム指入れ羞恥_preview.mp4",
		"NHDTC/NHDTC-263 路線バスで乗車5分のショートタイム指入れ羞恥_thumb.jpg",
	}
	cfg := TaskConfig{Dir: "jav/makers/natural-high", ObjectDirs: true}
	got := objectRemotePaths(obj, nil, rels, cfg)
	wantPrefix := "jav/makers/natural-high/NHDTC/NHDTC-263/"
	for _, rel := range rels {
		want := wantPrefix + path.Base(rel)
		if got[rel] != want {
			t.Errorf("rel=%q got=%q want=%q", rel, got[rel], want)
		}
	}
	// 兼容旧配置：cfg.Dir 已以系列段结尾时不重复追加 NHDTC。
	cfgLegacy := TaskConfig{Dir: "jav/makers/natural-high/NHDTC", ObjectDirs: true}
	gotLegacy := objectRemotePaths(obj, nil, rels[:1], cfgLegacy)
	if gotLegacy[rels[0]] != expectedNHDTC263Path(rels[0]) {
		t.Fatalf("legacy dir doubled series: %q", gotLegacy[rels[0]])
	}
}

func expectedNHDTC263Path(rel string) string {
	return "jav/makers/natural-high/NHDTC/NHDTC-263/" + path.Base(rel)
}
