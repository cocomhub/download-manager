// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package opjobs 提供 Web/API 长耗时操作的进程内异步任务管理（通用能力，供各应用复用）：
//   - Submit 启动操作并立即返回任务快照（含唯一 ID/Action/Meta/StartedAt）；
//   - Get/List 查询任务状态与结果（线程安全，结果按引用保存，调用方不应再修改）；
//   - 仅保留最近 maxKeep 条任务（超过裁掉最旧；运行中任务被裁掉时仍可继续执行完毕，
//     只是不再出现在查询结果中）。
package opjobs

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/sproxy/pkg/errtext"
)

// Status 是异步任务状态：running → succeeded | failed。
type Status string

const (
	StatusRunning   Status = "running"
	StatusSucceeded Status = "succeeded"
	StatusFailed    Status = "failed"
)

// Job 是异步任务的只读快照（JSON 字段供 Web UI/脚本直接消费）。
type Job struct {
	ID         string         `json:"id"`
	Action     string         `json:"action"`
	Status     Status         `json:"status"`
	StartedAt  string         `json:"started_at"`
	FinishedAt string         `json:"finished_at,omitempty"`
	Error      string         `json:"error,omitempty"`
	Meta       map[string]any `json:"meta,omitempty"`
	Result     any            `json:"result,omitempty"`
}

// Manager 是并发安全的异步任务注册表。
type Manager struct {
	mu    sync.Mutex
	jobs  map[string]*Job
	order []string
	max   int
	seq   atomic.Uint64
}

// NewManager 创建任务管理器；maxKeep <= 0 时使用默认 100。
func NewManager(maxKeep int) *Manager {
	if maxKeep <= 0 {
		maxKeep = 100
	}
	return &Manager{jobs: make(map[string]*Job), max: maxKeep}
}

// Submit 启动一个异步任务：fn 在独立 goroutine 中执行，立即返回 running 快照。
// meta 会被浅拷贝保存（后续调用方修改原 map 不影响任务快照）；ctx 为空时使用 context.Background()。
func (m *Manager) Submit(ctx context.Context, action string, meta map[string]any, fn func(context.Context) (any, error)) Job {
	if ctx == nil {
		ctx = context.Background()
	}
	if fn == nil {
		fn = func(context.Context) (any, error) { return nil, nil }
	}
	now := time.Now().UTC()
	id := fmt.Sprintf("job-%d-%d", now.UnixNano(), m.seq.Add(1))
	metaCopy := cloneMeta(meta)
	job := &Job{
		ID: id, Action: action, Status: StatusRunning,
		StartedAt: now.Format(time.RFC3339), Meta: metaCopy,
	}
	m.mu.Lock()
	m.jobs[id] = job
	m.order = append(m.order, id)
	for len(m.order) > m.max {
		delete(m.jobs, m.order[0])
		m.order = m.order[1:]
	}
	snapshot := cloneJob(job)
	m.mu.Unlock()

	go func() {
		result, err := fn(ctx)
		m.mu.Lock()
		defer m.mu.Unlock()
		job.FinishedAt = time.Now().UTC().Format(time.RFC3339)
		if err != nil {
			job.Status = StatusFailed
			job.Error = errtext.StringOrUnknown(err)
			return
		}
		job.Status = StatusSucceeded
		job.Result = result
	}()
	return snapshot
}

// Get 返回指定任务的当前快照；不存在返回 false。
func (m *Manager) Get(id string) (Job, bool) {
	m.mu.Lock()
	defer m.mu.Unlock()
	job, ok := m.jobs[id]
	if !ok {
		return Job{}, false
	}
	return cloneJob(job), true
}

// List 返回当前保留的任务快照（最新提交在前）。
func (m *Manager) List() []Job {
	m.mu.Lock()
	defer m.mu.Unlock()
	out := make([]Job, 0, len(m.order))
	for _, v := range slices.Backward(m.order) {
		if job, ok := m.jobs[v]; ok {
			out = append(out, cloneJob(job))
		}
	}
	return out
}

func cloneJob(job *Job) Job {
	if job == nil {
		return Job{}
	}
	cp := *job
	cp.Meta = cloneMeta(job.Meta)
	return cp
}

func cloneMeta(meta map[string]any) map[string]any {
	if len(meta) == 0 {
		return nil
	}
	cp := make(map[string]any, len(meta))
	maps.Copy(cp, meta)
	return cp
}
