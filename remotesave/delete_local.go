// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/download-manager/core"
	"github.com/cocomhub/download-manager/model"
)

// deleteLocalMainFileAfterSync 在任务开启 remote_save.delete_local 且对象已完整同步后，
// 删除主视频本地文件（obj.SavePath），释放本地磁盘；封面/截图/预览等小文件保留。
//
// 安全约束（禁止静默误删）：
//   - 默认不删除（TaskConfig.DeleteLocal 默认 false，需任务显式开启）；
//   - 仅当 RemoteSave 状态为 synced（无冲突/失败/跳过）时执行；
//   - 仅删除 manifest 中状态为 uploaded/reused 且本地 sha256 == remote sha256 的主视频；
//   - 删除前重算本地文件 sha256，与上传记录的 SHA256 一致才继续；
//   - 删除前回源 Stat 核对远端仍存在且 checksum 一致；
//   - 任一核对失败只告警并保留本地文件。
func (s *Service) deleteLocalMainFileAfterSync(
	ctx context.Context, task core.Task, cfg TaskConfig, obj *model.DownloadObject, client Client, man *Manifest,
) {
	if !cfg.DeleteLocal || obj == nil || obj.GetStatus() != model.StatusCompleted {
		return
	}
	if strings.TrimSpace(obj.SavePath) == "" {
		return
	}
	state := obj.GetRemoteSave()
	if state == nil || state.Status != model.RemoteSaveStatusSynced {
		return
	}
	dir := saveDir(task)
	if dir == "" {
		return
	}
	rel, err := LocalRel(dir, obj.SavePath)
	if err != nil {
		s.Logger().Warn("remote-save delete_local: 本地路径不在任务目录内，保留本地文件", "task_id", task.ID(), "url", obj.URL, "path", obj.SavePath, "error", err)
		return
	}
	entries := manifestEntriesForObject(man.Snapshot(), obj.URL)
	entry, ok := entries[rel]
	if !ok || (entry.Status != model.RemoteFileStatusUploaded && entry.Status != model.RemoteFileStatusReused) {
		return
	}
	if entry.RemotePath == "" || entry.SHA256 == "" || !strings.EqualFold(entry.SHA256, entry.RemoteSHA256) {
		s.Logger().Warn("remote-save delete_local: 主文件远端校验证据不完整，保留本地文件", "task_id", task.ID(), "url", obj.URL, "rel", rel)
		return
	}
	abs := filepath.Join(dir, filepath.FromSlash(rel))
	if checkedRel, rerr := LocalRel(dir, abs); rerr != nil || checkedRel != rel {
		s.Logger().Warn("remote-save delete_local: 归一化路径不一致，保留本地文件", "task_id", task.ID(), "url", obj.URL, "rel", rel)
		return
	}
	st, err := os.Lstat(abs)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			// 本地已不存在（上次删除成功但未来得及落状态）：收敛 LocalDeleted 标记。
			if !state.LocalDeleted {
				state.LocalDeleted = true
				s.persistState(task, obj, cfg, state)
			}
			return
		}
		s.Logger().Warn("remote-save delete_local: 本地文件 stat 失败，保留", "task_id", task.ID(), "url", obj.URL, "path", abs, "error", err)
		return
	}
	if !st.Mode().IsRegular() {
		return
	}
	localSum, herr := hashFile(ctx, abs)
	if herr != nil {
		s.Logger().Warn("remote-save delete_local: 本地 sha256 复算失败，保留", "task_id", task.ID(), "url", obj.URL, "path", abs, "error", herr)
		return
	}
	if !strings.EqualFold(localSum, entry.SHA256) {
		s.Logger().Warn("remote-save delete_local: 本地文件已变化（与已上传 sha256 不一致），拒绝删除",
			"task_id", task.ID(), "url", obj.URL, "path", abs, "local_sha256", localSum, "uploaded_sha256", entry.SHA256)
		return
	}
	if client == nil {
		s.Logger().Warn("remote-save delete_local: 无法构造远端客户端核对，保留本地文件", "task_id", task.ID(), "url", obj.URL)
		return
	}
	fi, serr := client.Stat(ctx, entry.RemotePath)
	if serr != nil || fi == nil || fi.Checksum == "" || !strings.EqualFold(fi.Checksum, entry.SHA256) {
		s.Logger().Warn("remote-save delete_local: 远端 Stat 核对不通过，保留本地文件",
			"task_id", task.ID(), "url", obj.URL, "remote", entry.RemotePath, "error", serr)
		return
	}
	if rerr := os.Remove(abs); rerr != nil {
		s.Logger().Warn("remote-save delete_local: 删除本地文件失败", "task_id", task.ID(), "url", obj.URL, "path", abs, "error", rerr)
		return
	}
	state.LocalDeleted = true
	s.persistState(task, obj, cfg, state)
	s.Logger().Info("remote-save 已删除已校验主视频本地文件（delete_local）",
		"task_id", task.ID(), "url", obj.URL, "path", abs, "remote", entry.RemotePath, "bytes", st.Size())
}
