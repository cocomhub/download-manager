// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/download-manager/core"
	"github.com/cocomhub/download-manager/downloader"
	"github.com/cocomhub/download-manager/model"
	"github.com/cocomhub/download-manager/pkg/download"
	"github.com/cocomhub/download-manager/pkg/logutil"
	"github.com/cocomhub/download-manager/remotesave"
	"github.com/cocomhub/sproxy/pkg/pipe"
)

// isCancelled 从 storage 重新读取对象状态检查是否已取消，
// 避免 download() 中的本地指针（obj）可能在 CancelObject 修改 storage 后变为 stale。
func (m *Manager) isCancelled(t core.Task, obj *model.DownloadObject) bool {
	if obj.GetStatus() == model.StatusCancelled {
		return true
	}
	st := t.Storage()
	if st == nil {
		return false
	}
	current, err := st.Get(obj.URL)
	if err != nil || current == nil {
		return false
	}
	return current.GetStatus() == model.StatusCancelled
}

// isObjectGone 从 storage 重读确认对象是否已被删除（DeleteObjectsBatch 从存储移除）。
// 用于下载完成/失败回写前拦截：对象已不存在则跳过一切状态写回，
// 避免被删除对象以 completed/failed 状态「复活」落库（FileStorage.Update 是纯 upsert）。
func (m *Manager) isObjectGone(t core.Task, url string) bool {
	st := t.Storage()
	if st == nil {
		return false
	}
	current, err := st.Get(url)
	return err != nil || current == nil
}

func (m *Manager) download(t core.Task, obj *model.DownloadObject) {
	start := time.Now()
	// 登记为「真正在途」：排空退出只等待这些对象，不等待排队项。
	m.inflight.Store(obj.URL, struct{}{})
	defer func() {
		m.inflight.Delete(obj.URL)
		// 若已触发排空退出且这是最后一个在途对象，关闭 drainDone 通知 main 可退出。
		if m.drainMode.Load() && !m.hasInflight() {
			m.notifyDrainDone()
		}
	}()
	defer m.cleanupAfterDownload(t, obj)

	// Check if manager is stopping — avoids overwriting status set by Stop()
	select {
	case <-m.stopChan:
		slog.Info("Download skipped — manager stopping", logutil.LogKeyURL, obj.URL)
		return
	default:
	}

	// 对象可能在下发前被 DeleteObjectsBatch 从存储移除，直接终止下载
	// （避免本次下载结束后回写「复活」该对象）。
	if m.isObjectGone(t, obj.URL) {
		slog.Info("Download: object was deleted before download, aborting",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
		return
	}

	// 定期清理小对象 tracker，防止内存泄漏
	defer m.soTracker.Delete(obj.URL)

	// 检查 resolve 是否过期，过期则重新 resolve
	if m.resolveCache.IsExpired(obj.URL) {
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := t.ResolveObject(ctx, obj); err != nil {
			slog.Error("Download: resolve expired and re-resolve failed", logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, logutil.LogKeyError, err)
			if obj.GetStatus() != model.StatusFailedPermanent {
				t.UpdateStatus(obj, model.StatusFailed, err)
			}
			return
		}
		m.resolveCache.MarkResolved(obj.URL)
		slog.Debug("Download: re-resolved expired object", logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
	}

	// 发起小对象下载（不阻塞主体下载）
	m.enqueueSmallObjects(t, obj)

	// 检查对象是否已被取消，避免覆盖 CancelObject 设置的 cancelled 状态。
	// 对象可能在 enqueue 和 worker 取出之间被取消。
	if m.isCancelled(t, obj) {
		slog.Info("Download: object was cancelled before download started, preserving cancelled status",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
		return
	}

	// 用 SetStatusUnlessCancelled 原子更新：避免「isCancelled 检查 → UpdateStatus(Downloading)」
	// 窗口内 CancelTask/CancelObject 置 cancelled 后被覆盖回 downloading 的竞态。
	if guard, ok := t.(core.TaskStatusGuarder); ok {
		if !guard.SetStatusUnlessCancelled(obj, model.StatusDownloading, nil) {
			slog.Info("Download: object cancelled during status transition, aborting",
				logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
			return
		}
	} else {
		t.UpdateStatus(obj, model.StatusDownloading, nil)
	}
	m.publish(core.Event{Type: core.EventObjectUpdate, Payload: obj})
	m.publish(core.Event{Type: core.EventSharedObjectUpdate, Payload: obj})

	dl := m.selectDownloader(obj)
	if m.remoteSave != nil && obj.IsCloudDownload() {
		if err := m.remoteSave.PrepareCloud(t, obj); err != nil {
			if errors.Is(err, remotesave.ErrTargetExists) {
				// 目标已存在：fail-closed，等待 UI 人工选择（reuse/overwrite/rename）。
				t.UpdateStatus(obj, model.StatusFailedPermanent, err)
				m.publish(core.Event{Type: core.EventObjectUpdate, Payload: obj})
				m.publish(core.Event{Type: core.EventSharedObjectUpdate, Payload: obj})
				return
			}
			m.handleDownloadError(t, obj, err)
			return
		}
	}

	// Create per-download context tied to manager lifecycle for cancellation
	dlCtx, dlCancel := context.WithCancel(context.Background())
	defer dlCancel()
	go func() {
		select {
		case <-m.stopChan:
			dlCancel()
		case <-dlCtx.Done():
		}
	}()

	// Periodic worker heartbeat during long downloads
	heartbeatStop := make(chan struct{})
	defer close(heartbeatStop)
	go m.heartbeatLoop(heartbeatStop, dlCtx)

	// Propagate context to downloader if supported（优先按 URL 注入，避免共享实例
	// 并发下载时上下文互相覆盖）
	if nd, ok := dl.(core.ContextInjecterFor); ok {
		nd.SetContextFor(obj.URL, dlCtx)
	} else if nd, ok := dl.(core.ContextInjecter); ok {
		nd.SetContext(dlCtx)
	}

	// 设置 metadata flusher
	m.setupMetadataFlusher(dl, t, obj)

	err := dl.Download(obj, t.GetDownloadHeaders())
	if err != nil {
		m.handleDownloadError(t, obj, err)
	} else {
		m.handleDownloadSuccess(t, obj, start)
	}
}

// cleanupAfterDownload 处理下载结束后的清理工作：释放 activeDownloads、删除 downloadingObj 跟踪、广播任务更新、通知调度器。
func (m *Manager) cleanupAfterDownload(t core.Task, obj *model.DownloadObject) {
	if _, stillActive := m.downloadingObj.Load(obj.URL); stillActive {
		m.mu.Lock()
		if m.activeDownloads[t.ID()] > 0 {
			m.activeDownloads[t.ID()]--
		}
		m.mu.Unlock()
	}

	m.downloadingObj.Delete(obj.URL)
	m.lastProgress.Delete(obj.URL)

	m.BroadcastTaskUpdate(t.ID())

	select {
	case m.schedulerSignal <- struct{}{}:
	default:
	}
}

// heartbeatLoop 在下载期间定期更新 worker heartbeat，防止 health check 超时。
func (m *Manager) heartbeatLoop(stop <-chan struct{}, ctx context.Context) {
	hbTick := time.NewTicker(5 * time.Second)
	defer hbTick.Stop()
	for {
		select {
		case <-hbTick.C:
			m.workerHeartbeat.Store(time.Now())
		case <-stop:
			return
		case <-ctx.Done():
			return
		}
	}
}

// setupMetadataFlusher 注册 metadata flusher 回调，确保 ETag/checksum 在提取后立即持久化。
func (m *Manager) setupMetadataFlusher(dl core.Downloader, t core.Task, obj *model.DownloadObject) {
	if mf, ok := dl.(interface{ SetMetadataFlusher(func()) }); ok {
		mf.SetMetadataFlusher(func() {
			st := t.Storage()
			if st == nil {
				return
			}
			if err := st.Update(obj); err != nil {
				slog.Error("Metadata flush: store.Update failed",
					logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, logutil.LogKeyError, err)
				return
			}
			if flusher, ok := st.(interface{ ForceFlush() error }); ok {
				if err := flusher.ForceFlush(); err != nil {
					slog.Error("Metadata flush: ForceFlush failed",
						logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, logutil.LogKeyError, err)
				}
			}
		})
	} else {
		slog.Warn("Metadata flush not supported — crash may lose ETag/checksum",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
	}
}

// handleDownloadError 根据错误类型分发处理：取消、复合空列表、或一般下载错误。
func (m *Manager) handleDownloadError(t core.Task, obj *model.DownloadObject, err error) {
	// 对象已被删除（DeleteObjectsBatch）则放弃一切失败回写，避免「复活」。
	if m.isObjectGone(t, obj.URL) {
		slog.Info("Download: object was deleted during download, skipping error writeback",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
		return
	}
	if m.isCancelled(t, obj) {
		m.publish(core.Event{Type: core.EventObjectUpdate, Payload: obj})
		m.publish(core.Event{Type: core.EventSharedObjectUpdate, Payload: obj})
		return
	}
	if errors.Is(err, downloader.ErrCompositeEmpty) {
		m.handleCompositeEmptyError(t, obj, err)
		return
	}
	m.handleGeneralDownloadError(t, obj, err)
}

// handleCompositeEmptyError 处理复合下载空列表错误：重新 resolve 后放回 pending，指数退避。
func (m *Manager) handleCompositeEmptyError(t core.Task, obj *model.DownloadObject, err error) {
	counter := syncMapCounter(&m.compositeResolveCount, obj.URL)
	count := counter.Add(1)
	if count > 10 {
		slog.Error("Composite resolve retry exhausted, marking as permanent failure",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
		m.compositeResolveCount.Delete(obj.URL)
		t.UpdateStatus(obj, model.StatusFailedPermanent, err)
		if ft, ok := t.(core.FailedTaskMarker); ok {
			ft.MarkAsFailed(obj, err)
		}
		m.publish(core.Event{Type: core.EventObjectUpdate, Payload: obj})
		m.publish(core.Event{Type: core.EventSharedObjectUpdate, Payload: obj})
		return
	}

	// 指数退避：2^(count-1) 秒，最大 3600 秒（可被 Stop/ctx 打断，避免阻塞排空/退出）
	backoff := min(time.Duration(1<<(count-1))*time.Second, time.Hour)
	slog.Warn("Composite download with empty file list, re-resolving",
		logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, "attempt", count, "backoff", backoff)

	sleepCtx, sleepCancel := m.stopAwareContext(context.Background())
	serr := pipe.Sleep(sleepCtx, backoff)
	sleepCancel()
	if serr != nil {
		slog.Info("Composite re-resolve backoff interrupted by stop",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, logutil.LogKeyError, serr)
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if resolveErr := t.ResolveObject(ctx, obj); resolveErr != nil {
		slog.Error("Re-resolve after composite empty failed",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, logutil.LogKeyError, resolveErr)
	}
	t.UpdateStatus(obj, model.StatusPending, nil)
	m.publish(core.Event{Type: core.EventObjectUpdate, Payload: obj})
	m.publish(core.Event{Type: core.EventSharedObjectUpdate, Payload: obj})
	select {
	case m.schedulerSignal <- struct{}{}:
	default:
	}
}

// handleGeneralDownloadError 处理一般下载失败（非 composite empty）。
func (m *Manager) handleGeneralDownloadError(t core.Task, obj *model.DownloadObject, err error) {
	slog.Error("Download failed", logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, logutil.LogKeyError, err)
	t.UpdateStatus(obj, model.StatusFailed, err)
	mt := m.getOrCreateMetrics(t.ID())
	mt.failures.Add(1)
	mt.lastActive.Store(time.Now().Unix())

	if download.IsNoTry(err) {
		if ft, ok := t.(core.FailedTaskMarker); ok {
			ft.MarkAsFailed(obj, err)
		}
	}

	if errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		return
	}

	counter := syncMapCounter(&m.failedCount, obj.URL)
	c := counter.Add(1)
	if c > 1 {
		m.getOrCreateMetrics(t.ID()).retried.Add(1)
	}

	maxRetries := m.currentCfg().Downloader.MaxRetries
	if maxRetries <= 0 {
		maxRetries = 5
	}
	if c >= int64(maxRetries) {
		if ft, ok := t.(core.FailedTaskMarker); ok {
			ft.MarkAsFailed(obj, fmt.Errorf("max retries reached: %w", err))
		}
	}

	isPermanent := download.IsNoTry(err) || (maxRetries > 0 && c >= int64(maxRetries))
	m.recordFailure(t.ID(), obj.URL, err.Error(), int(c), isPermanent)
	m.publish(core.Event{Type: core.EventObjectUpdate, Payload: obj})
	m.publish(core.Event{Type: core.EventSharedObjectUpdate, Payload: obj})
}

// handleDownloadSuccess 处理下载成功后的逻辑：等待小对象、检查取消、标记 completed、更新 metrics。
func (m *Manager) handleDownloadSuccess(t core.Task, obj *model.DownloadObject, start time.Time) {
	if soTracker := m.soTrackerForObj(obj.URL); soTracker != nil {
		errs := soTracker.WaitAll(5 * time.Minute)
		for _, e := range errs {
			if e != nil {
				slog.Warn("Small-object download had error", logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL, logutil.LogKeyError, e)
			}
		}
		m.soTracker.Delete(obj.URL)
	}

	// 对象可能已在下载期间被 DeleteObjectsBatch 删除，跳过 completed 回写避免「复活」。
	if m.isObjectGone(t, obj.URL) {
		slog.Info("Download: object was deleted during download, skipping completion writeback",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
		return
	}
	if m.isCancelled(t, obj) {
		slog.Info("Download: object was cancelled before completion, preserving cancelled status",
			logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)
		m.failedCount.Delete(obj.URL)
		return
	}

	t.UpdateStatus(obj, model.StatusCompleted, nil)
	if m.remoteSave != nil {
		if obj.IsCloudDownload() {
			m.remoteSave.NotifyCloudCompleted(t, obj)
		}
		m.remoteSave.NotifyObjectCompleted(t, obj)
	}
	m.failedCount.Delete(obj.URL)
	m.totalDownloads.Add(1)
	m.applyGroupPriorityPolicies(t, obj)
	mt := m.getOrCreateMetrics(t.ID())
	mt.completed.Add(1)
	elapsed := time.Since(start).Seconds() * 1000
	if mt.avgLatencyMs.Load() == 0 {
		mt.avgLatencyMs.Store(int64(elapsed))
	} else {
		for {
			old := mt.avgLatencyMs.Load()
			newVal := int64(float64(old)*0.7 + elapsed*0.3)
			if mt.avgLatencyMs.CompareAndSwap(old, newVal) {
				break
			}
		}
	}
	mt.lastActive.Store(time.Now().Unix())
	m.publish(core.Event{Type: core.EventObjectUpdate, Payload: obj})
	m.publish(core.Event{Type: core.EventSharedObjectUpdate, Payload: obj})
}

// syncMapCounter 从 sync.Map 加载或存储 atomic.Int64 计数器，应对类型断言竞争，返回稳定的 *atomic.Int64。
func syncMapCounter(m *sync.Map, key string) *atomic.Int64 {
	v, _ := m.LoadOrStore(key, new(atomic.Int64))
	counter, ok := v.(*atomic.Int64)
	if !ok {
		m.Store(key, new(atomic.Int64))
		raw, _ := m.Load(key)
		counter, ok = raw.(*atomic.Int64)
		if !ok {
			fallback := new(atomic.Int64)
			m.Store(key, fallback)
			counter = fallback
		}
	}
	return counter
}

// soTrackerForObj 返回指定对象的小对象 tracker（如果存在）。
func (m *Manager) soTrackerForObj(url string) *objectTracker {
	if v, ok := m.soTracker.Load(url); ok {
		return v.(*objectTracker)
	}
	return nil
}

// forceDownload bypasses the queue and runs immediately
func (m *Manager) forceDownload(t core.Task, obj *model.DownloadObject) {
	// 排空模式：不再发起新的强制下载。
	if m.drainMode.Load() {
		return
	}
	if _, loaded := m.downloadingObj.LoadOrStore(obj.URL, obj); loaded {
		return // Already downloading
	}

	slog.Info("Force starting download", logutil.LogKeyTaskID, t.ID(), logutil.LogKeyURL, obj.URL)

	m.mu.Lock()
	m.activeDownloads[t.ID()]++
	m.mu.Unlock()

	// Run in separate goroutine, bypassing worker pool limits
	m.forceWg.Go(func() {
		m.download(t, obj)
	})
}

// getOrCreateMetrics 返回 taskID 对应的 taskMetrics，不存在时新建。
func (m *Manager) getOrCreateMetrics(taskID string) *taskMetrics {
	if v, ok := m.metrics.Load(taskID); ok {
		if mt, ok := v.(*taskMetrics); ok {
			return mt
		}
	}
	mt := &taskMetrics{}
	if v, loaded := m.metrics.LoadOrStore(taskID, mt); loaded {
		if existing, ok := v.(*taskMetrics); ok {
			return existing
		}
	}
	return mt
}

// RetryObject resets the status of an object to pending and forces download（委托 ObjectController）。
func (m *Manager) RetryObject(taskID, url string) error {
	return m.objectCtrl.RetryObject(taskID, url)
}

// RetryAllFailed resets all failed objects in a task（委托 ObjectController）。
func (m *Manager) RetryAllFailed(taskID string) error {
	return m.objectCtrl.RetryAllFailed(taskID)
}

// hasInflight 报告是否有仍在执行的 download 对象。
func (m *Manager) hasInflight() bool {
	empty := true
	m.inflight.Range(func(_, _ any) bool {
		empty = false
		return false
	})
	return !empty
}

// countInflight 返回当前在途下载数。
func (m *Manager) countInflight() int {
	n := 0
	m.inflight.Range(func(_, _ any) bool {
		n++
		return true
	})
	return n
}
