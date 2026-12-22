// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package opjobs

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"
)

func waitJobStatus(t *testing.T, m *Manager, id string, want Status) Job {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for {
		job, ok := m.Get(id)
		if !ok {
			t.Fatalf("job %s 不存在", id)
		}
		if job.Status == want {
			return job
		}
		if time.Now().After(deadline) {
			t.Fatalf("job %s 未达到状态 %s（当前 %+v）", id, want, job)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestManager_SubmitSuccessAndMetaSnapshot(t *testing.T) {
	t.Parallel()
	m := NewManager(10)
	gate := make(chan struct{})
	meta := map[string]any{"state_base": "/data/state"}
	job := m.Submit(context.Background(), "upload", meta, func(ctx context.Context) (any, error) {
		if ctx == nil {
			t.Error("ctx 不应为空")
		}
		<-gate
		return map[string]any{"uploaded": 2}, nil
	})
	meta["state_base"] = "mutated-after-submit"
	if job.Status != StatusRunning || job.Action != "upload" || job.ID == "" || job.StartedAt == "" {
		t.Fatalf("初始 job 快照不符: %+v", job)
	}
	if job.Meta["state_base"] != "/data/state" {
		t.Fatalf("meta 应浅拷贝保存: %+v", job.Meta)
	}
	running, ok := m.Get(job.ID)
	if !ok || running.Status != StatusRunning || running.Meta["state_base"] != "/data/state" {
		t.Fatalf("运行中 Get 不符: ok=%v %+v", ok, running)
	}
	close(gate)
	done := waitJobStatus(t, m, job.ID, StatusSucceeded)
	if done.FinishedAt == "" || done.Error != "" {
		t.Fatalf("成功 job 字段不符: %+v", done)
	}
	res, _ := done.Result.(map[string]any)
	if res == nil || res["uploaded"] != 2 {
		t.Fatalf("成功结果不符: %+v", done.Result)
	}
}

func TestManager_FailureAndUnknown(t *testing.T) {
	t.Parallel()
	m := NewManager(10)
	job := m.Submit(context.Background(), "audit", nil, func(context.Context) (any, error) {
		return nil, errors.New("boom")
	})
	done := waitJobStatus(t, m, job.ID, StatusFailed)
	if done.Error != "boom" || done.Result != nil || done.FinishedAt == "" {
		t.Fatalf("失败 job 字段不符: %+v", done)
	}
	if _, ok := m.Get("no-such"); ok {
		t.Fatal("未知 job 应返回 false")
	}
}

func TestManager_ListOrderAndPrune(t *testing.T) {
	t.Parallel()
	m := NewManager(2)
	var ids []string
	for i := range 3 {
		gate := make(chan struct{})
		job := m.Submit(context.Background(), "op", map[string]any{"i": i}, func(context.Context) (any, error) {
			<-gate
			return nil, nil
		})
		ids = append(ids, job.ID)
		close(gate)
	}
	list := m.List()
	if len(list) != 2 {
		t.Fatalf("maxKeep=2 应保留 2 条: %d", len(list))
	}
	// 最新在前：第 3、2 条保留，第 1 条被裁掉。
	if list[0].ID != ids[2] || list[1].ID != ids[1] {
		t.Fatalf("List 顺序/裁剪不符: got=%v ids=%v", []string{list[0].ID, list[1].ID}, ids)
	}
	if _, ok := m.Get(ids[0]); ok {
		t.Fatal("最旧 job 应已被裁掉")
	}
}

func TestManager_ConcurrentSubmit(t *testing.T) {
	t.Parallel()
	m := NewManager(50)
	var wg sync.WaitGroup
	for i := range 20 {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			m.Submit(context.Background(), "op", map[string]any{"i": i}, func(context.Context) (any, error) {
				return i, nil
			})
		}(i)
	}
	wg.Wait()
	if got := len(m.List()); got != 20 {
		t.Fatalf("并发提交后数量=%d want 20", got)
	}
	for _, job := range m.List() {
		waitJobStatus(t, m, job.ID, StatusSucceeded)
	}
}
