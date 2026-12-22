// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/core"
	"github.com/cocomhub/download-manager/model"
)

func sha256Hex(b []byte) string {
	s := sha256.Sum256(b)
	return hex.EncodeToString(s[:])
}

func newPolicyService(t *testing.T, task core.Task, client Client, remoteSave map[string]any, persist func(core.Task, *model.DownloadObject)) *Service {
	t.Helper()
	remoteSave["enabled"] = true
	if _, ok := remoteSave["volume"]; !ok {
		remoteSave["volume"] = "baidu"
	}
	if _, ok := remoteSave["dir"]; !ok {
		remoteSave["dir"] = "hanime/2.5D"
	}
	cfg := &config.Config{
		Sproxy: config.Sproxy{
			APIURL:          "https://sproxy.example.com",
			PlayBaseURL:     "https://sproxy.example.com",
			AccessKey:       "ak",
			AccessKeySecret: "sk",
			AccessKeyID:     "id",
			PlayTTL:         time.Hour,
		},
		RemoteSave: config.RemoteSaveSettings{SettleSeconds: 1},
		Tasks: []config.Task{{
			ID:    task.ID(),
			Extra: map[string]any{"remote_save": remoteSave},
		}},
	}
	s := New(Options{
		Cfg:       func() *config.Config { return cfg },
		Tasks:     func() []core.Task { return []core.Task{task} },
		WorkDir:   t.TempDir(),
		ClientFor: func(config.Sproxy, string) (Client, error) { return client, nil },
		Persist:   persist,
	})
	s.ctx = context.Background()
	return s
}

func writeOldFile(t *testing.T, path string, content []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, content, 0o644); err != nil {
		t.Fatal(err)
	}
	old := time.Now().Add(-time.Hour).Truncate(time.Second)
	if err := os.Chtimes(path, old, old); err != nil {
		t.Fatal(err)
	}
}

func TestParseTaskConfig_RemotePolicySwitchesDefaultFalse(t *testing.T) {
	t.Parallel()
	cfg, err := ParseTaskConfig(map[string]any{"remote_save": map[string]any{
		"enabled": true, "volume": "baidu", "dir": "x",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if cfg.DeleteLocal || cfg.PreferRemote || cfg.DisableAuto {
		t.Fatalf("策略开关必须默认 false: %+v", cfg)
	}
	cfg2, err := ParseTaskConfig(map[string]any{"remote_save": map[string]any{
		"enabled": true, "volume": "baidu", "dir": "x",
		"delete_local": true, "prefer_remote": true, "disable_auto": true,
	}})
	if err != nil {
		t.Fatal(err)
	}
	if !cfg2.DeleteLocal || !cfg2.PreferRemote || !cfg2.DisableAuto {
		t.Fatalf("策略开关未解析: %+v", cfg2)
	}
}

func TestService_DeleteLocalDefaultKeepsFileEvenIfPreferRemote(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	video := filepath.Join(dir, "video.mp4")
	body := []byte("video-body")
	writeOldFile(t, video, body)
	obj := &model.DownloadObject{TaskID: "t1", URL: "u1", SavePath: video, Status: model.StatusCompleted}
	store := &fakeStorage{objs: map[string]*model.DownloadObject{"u1": obj}}
	task := &fakeTask{id: "t1", saveDir: dir, store: store}
	client := &fakeClient{files: map[string]*FileInfo{}, metas: map[string]MetaInfo{}, afterUpload: func(local, _ string) string {
		b, _ := os.ReadFile(local)
		return sha256Hex(b)
	}}
	svc := newPolicyService(t, task, client, map[string]any{"prefer_remote": true}, func(core.Task, *model.DownloadObject) {})
	svc.handle(request{taskID: "t1", url: "u1"})

	rs := obj.GetRemoteSave()
	if rs == nil || rs.Status != model.RemoteSaveStatusSynced {
		t.Fatalf("应同步成功: %+v", rs)
	}
	if !rs.PreferRemote {
		t.Fatalf("prefer_remote 未写入状态: %+v", rs)
	}
	if rs.PlayURL == "" || !strings.Contains(rs.PlayURL, "/download?") {
		t.Fatalf("prefer_remote 应生成签名播放链接: %+v", rs)
	}
	if rs.LocalDeleted {
		t.Fatalf("默认 delete_local=false 不应标记本地已删: %+v", rs)
	}
	if _, err := os.Stat(video); err != nil {
		t.Fatalf("默认 delete_local=false 必须保留本地文件: %v", err)
	}
}

func TestService_DeleteLocalDeletesVerifiedMainVideoOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	video := filepath.Join(dir, "video.mp4")
	cover := filepath.Join(dir, "cover.jpg")
	writeOldFile(t, video, []byte("video-body"))
	writeOldFile(t, cover, []byte("cover-body"))
	obj := &model.DownloadObject{
		TaskID: "t1", URL: "u1", SavePath: video, Status: model.StatusCompleted,
		Metadata: map[string]string{"code": "ABC-001"},
		Extra:    map[string]any{"local_cover": cover},
	}
	store := &fakeStorage{objs: map[string]*model.DownloadObject{"u1": obj}}
	task := &fakeTask{id: "t1", saveDir: dir, store: store}
	client := &fakeClient{files: map[string]*FileInfo{}, metas: map[string]MetaInfo{}, afterUpload: func(local, _ string) string {
		b, _ := os.ReadFile(local)
		return sha256Hex(b)
	}}
	svc := newPolicyService(t, task, client, map[string]any{"delete_local": true}, func(core.Task, *model.DownloadObject) {})
	svc.handle(request{taskID: "t1", url: "u1"})

	rs := obj.GetRemoteSave()
	if rs == nil || rs.Status != model.RemoteSaveStatusSynced {
		t.Fatalf("应同步成功: %+v", rs)
	}
	if !rs.LocalDeleted {
		t.Fatalf("delete_local=true 应标记 LocalDeleted: %+v", rs)
	}
	if _, err := os.Stat(video); !os.IsNotExist(err) {
		t.Fatalf("主视频应已删除: %v", err)
	}
	if _, err := os.Stat(cover); err != nil {
		t.Fatalf("封面小文件不应删除: %v", err)
	}
	// 远端文件仍存在且校验和一致。
	fi, err := client.Stat(context.Background(), "hanime/2.5D/video.mp4")
	if err != nil || fi == nil || fi.Checksum != sha256Hex([]byte("video-body")) {
		t.Fatalf("远端主视频应保留且一致: %+v err=%v", fi, err)
	}
}

func TestDeleteLocalMainFileAfterSync_RefusesUnverifiedDeletion(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name        string
		localBody   []byte
		remoteSum   string
		wantDeleted bool
	}{
		{"本地文件在核对前已变化", []byte("changed-local"), sha256Hex([]byte("uploaded")), false},
		{"远端 checksum 不一致", []byte("uploaded"), sha256Hex([]byte("other-remote")), false},
		{"本地与远端均一致", []byte("uploaded"), sha256Hex([]byte("uploaded")), true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			dir := t.TempDir()
			video := filepath.Join(dir, "video.mp4")
			writeOldFile(t, video, tc.localBody)
			obj := &model.DownloadObject{TaskID: "t1", URL: "u1", SavePath: video, Status: model.StatusCompleted}
			store := &fakeStorage{objs: map[string]*model.DownloadObject{"u1": obj}}
			task := &fakeTask{id: "t1", saveDir: dir, store: store}
			client := &fakeClient{files: map[string]*FileInfo{}, metas: map[string]MetaInfo{}}
			remote := "hanime/2.5D/video.mp4"
			client.files[remote] = &FileInfo{Size: int64(len(tc.localBody)), Checksum: tc.remoteSum}
			svc := newPolicyService(t, task, client, map[string]any{"delete_local": true}, func(core.Task, *model.DownloadObject) {})
			// 预置已同步状态与 manifest 上传证据。
			uploadedSum := sha256Hex([]byte("uploaded"))
			man := svc.manifest(task.ID())
			man.Put(ManifestEntry{
				Path: "video.mp4", ObjectURL: "u1", RemotePath: remote,
				Size: int64(len(tc.localBody)), SHA256: uploadedSum, RemoteSHA256: uploadedSum,
				Status: model.RemoteFileStatusUploaded,
			})
			obj.SetRemoteSave(&model.RemoteSaveState{Status: model.RemoteSaveStatusSynced, RemotePath: remote})
			cfg, err := ParseTaskConfig(map[string]any{"remote_save": map[string]any{
				"enabled": true, "volume": "baidu", "dir": "hanime/2.5D", "delete_local": true,
			}})
			if err != nil {
				t.Fatal(err)
			}
			svc.deleteLocalMainFileAfterSync(context.Background(), task, cfg, obj, client, man)
			_, statErr := os.Stat(video)
			deleted := os.IsNotExist(statErr)
			if deleted != tc.wantDeleted {
				t.Fatalf("deleted=%v want %v (statErr=%v state=%+v)", deleted, tc.wantDeleted, statErr, obj.GetRemoteSave())
			}
			if obj.GetRemoteSave().LocalDeleted != tc.wantDeleted {
				t.Fatalf("LocalDeleted=%v want %v", obj.GetRemoteSave().LocalDeleted, tc.wantDeleted)
			}
		})
	}
}

func TestService_DisableAutoAllowsManualTriggerOnly(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	video := filepath.Join(dir, "video.mp4")
	writeOldFile(t, video, []byte("video-body"))
	obj := &model.DownloadObject{TaskID: "t1", URL: "u1", SavePath: video, Status: model.StatusCompleted}
	store := &fakeStorage{objs: map[string]*model.DownloadObject{"u1": obj}}
	task := &fakeTask{id: "t1", saveDir: dir, store: store}
	client := &fakeClient{files: map[string]*FileInfo{}, metas: map[string]MetaInfo{}, afterUpload: func(local, _ string) string {
		b, _ := os.ReadFile(local)
		return sha256Hex(b)
	}}
	svc := newPolicyService(t, task, client, map[string]any{"disable_auto": true}, func(core.Task, *model.DownloadObject) {})
	svc.started = true

	// 自动通知（下载完成）不应入队。
	svc.NotifyObjectCompleted(task, obj)
	if len(svc.queue) != 0 {
		t.Fatalf("disable_auto=true 自动通知不应入队, len=%d", len(svc.queue))
	}
	// 手动触发应入队且标记 manual；模拟 worker 取出执行后可上传。
	if err := svc.TriggerObject("t1", "u1", false); err != nil {
		t.Fatalf("TriggerObject: %v", err)
	}
	if len(svc.queue) != 1 {
		t.Fatalf("手动触发应入队, len=%d", len(svc.queue))
	}
	r := <-svc.queue
	if !r.manual || r.taskID != "t1" || r.url != "u1" {
		t.Fatalf("手动请求标记错误: %+v", r)
	}
	svc.handle(r)
	if client.uploads != 1 || obj.GetRemoteSave() == nil || obj.GetRemoteSave().Status != model.RemoteSaveStatusSynced {
		t.Fatalf("disable_auto 下手动触发应正常上传: uploads=%d state=%+v", client.uploads, obj.GetRemoteSave())
	}

	// 非手动请求被 disable_auto 拦截。
	obj2 := &model.DownloadObject{TaskID: "t1", URL: "u2", SavePath: video, Status: model.StatusCompleted}
	store.objs["u2"] = obj2
	svc.handle(request{taskID: "t1", url: "u2"})
	if client.uploads != 1 {
		t.Fatalf("非手动请求不应在 disable_auto 下执行, uploads=%d", client.uploads)
	}
}
