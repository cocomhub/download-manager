// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"context"
	"sync"
	"testing"
	"time"
)

func TestDomainLimiterConcurrent(t *testing.T) {
	t.Parallel()
	dl := NewDomainLimiter()
	dl.Set("example.com", 5)

	var wg sync.WaitGroup
	for range 100 {
		wg.Go(func() {
			if err := dl.Acquire(t.Context(), "https://example.com/file"); err != nil {
				t.Errorf("Acquire should succeed: %v", err)
				return
			}
			time.Sleep(time.Millisecond) // simulate work
			dl.Release("https://example.com/file")
		})
	}
	wg.Wait()

	// After all goroutines complete, cur should be 0
	if cur := dl.usedFor("example.com"); cur != 0 {
		t.Errorf("expected cur to be 0 after all releases, got %d", cur)
	}
}

func TestDomainLimiterSetWakeup(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 2)

	// Acquire 2 slots
	if err := dl.Acquire(t.Context(), "https://example.com/file1"); err != nil {
		t.Fatalf("Acquire should succeed: %v", err)
	}
	if err := dl.Acquire(t.Context(), "https://example.com/file2"); err != nil {
		t.Fatalf("Acquire should succeed: %v", err)
	}

	// 3rd acquire blocks
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	acquired3 := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		close(ready)
		err := dl.Acquire(ctx, "https://example.com/file3")
		acquired3 <- err
	}()
	<-ready

	// 注意：ready 通道仅通知 goroutine 已启动，但 Acquire 可能在 close 后仍未进入阻塞。
	// 2s 超时作为兜底，确保测试不会因竞态窗口而挂起。

	// Increase limit to 3, should wake up the waiter
	dl.Set("example.com", 3)

	select {
	case err := <-acquired3:
		if err != nil {
			t.Fatalf("Acquire should succeed after limit increase: %v", err)
		}
	case <-time.After(2 * time.Second):
		cancel()
		t.Fatal("3rd acquire should have been unblocked after limit increase")
	}

	dl.Release("https://example.com/file1")
	dl.Release("https://example.com/file2")
	dl.Release("https://example.com/file3")
	cancel()
}

func TestDomainLimiterReleaseNoWaiters(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 1)

	// Acquire and release without any waiting goroutines
	if err := dl.Acquire(t.Context(), "https://example.com/file1"); err != nil {
		t.Fatalf("Acquire should succeed: %v", err)
	}
	// Release should not panic or block
	dl.Release("https://example.com/file1")

	// Verify we can acquire again
	if err := dl.Acquire(t.Context(), "https://example.com/file2"); err != nil {
		t.Fatalf("Acquire should succeed after release: %v", err)
	}
	dl.Release("https://example.com/file2")
}

func TestDomainLimiterAcquireAfterCancel(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 1)

	// Acquire 1 slot
	if err := dl.Acquire(t.Context(), "https://example.com/file1"); err != nil {
		t.Fatalf("Acquire should succeed: %v", err)
	}

	// 2nd acquire blocks, cancel it
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	acquired2 := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		close(ready)
		err := dl.Acquire(ctx, "https://example.com/file2")
		acquired2 <- err
	}()
	<-ready
	cancel()

	select {
	case err := <-acquired2:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire should have returned after context cancellation")
	}

	// Release the first slot
	dl.Release("https://example.com/file1")

	// Now acquire again should work — the cancelled waiter was removed from the queue
	if err := dl.Acquire(t.Context(), "https://example.com/file3"); err != nil {
		t.Fatalf("Acquire should succeed after cancel+release: %v", err)
	}
	dl.Release("https://example.com/file3")
}

func TestDomainLimiterCancelThenRelease(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 1)

	if err := dl.Acquire(t.Context(), "https://example.com/file1"); err != nil {
		t.Fatalf("Acquire should succeed: %v", err)
	}

	// 2nd acquire blocks, cancel it
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	acquired2 := make(chan error, 1)
	ready := make(chan struct{})
	go func() {
		close(ready)
		err := dl.Acquire(ctx, "https://example.com/file2")
		acquired2 <- err
	}()
	<-ready
	cancel()

	select {
	case err := <-acquired2:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire should have returned after context cancellation")
	}

	// Release the first slot — the cancelled waiter was already removed from the queue
	// Release should not try to close an already-closed channel
	dl.Release("https://example.com/file1")
	// No panic, no deadlock: verified by reaching here
}

func TestDomainLimiterAcquireAlreadyCancelled(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 1)

	// 使用已取消的 context 调用 Acquire
	ctx, cancel := context.WithCancel(t.Context())
	cancel() // 立即取消
	err := dl.Acquire(ctx, "https://example.com/file1")
	if err != context.Canceled {
		t.Fatalf("expected context.Canceled for already-cancelled context, got %v", err)
	}
	// 验证 cur 未被增加
	if cur := dl.usedFor("example.com"); cur != 0 {
		t.Errorf("expected cur=0 after cancelled acquire, got %d", cur)
	}
}

func TestDomainLimiterAlreadyCancelledAllSlotsFull(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 1)

	// 占满所有 slot
	if err := dl.Acquire(t.Context(), "https://example.com/file1"); err != nil {
		t.Fatalf("Acquire should succeed: %v", err)
	}

	// 用已取消的 context 尝试获取
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := dl.Acquire(ctx, "https://example.com/file2")
	if err != context.Canceled {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// 验证 waiter 队列未被污染
	if waiters := dl.Waiting(); waiters != 0 {
		t.Errorf("expected 0 waiters after cancelled acquire, got %d", waiters)
	}

	dl.Release("https://example.com/file1")
}

func TestDomainLimiterMultipleDomains(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("a.com", 1)
	dl.Set("b.com", 2)

	// 占满 a.com
	if err := dl.Acquire(t.Context(), "https://a.com/1"); err != nil {
		t.Fatalf("Acquire a.com/1 should succeed: %v", err)
	}
	// 占满 b.com
	if err := dl.Acquire(t.Context(), "https://b.com/1"); err != nil {
		t.Fatalf("Acquire b.com/1 should succeed: %v", err)
	}
	if err := dl.Acquire(t.Context(), "https://b.com/2"); err != nil {
		t.Fatalf("Acquire b.com/2 should succeed: %v", err)
	}

	// 验证各域名独立计数
	curA := dl.usedFor("a.com")
	curB := dl.usedFor("b.com")
	if curA != 1 {
		t.Errorf("expected a.com cur=1, got %d", curA)
	}
	if curB != 2 {
		t.Errorf("expected b.com cur=2, got %d", curB)
	}

	dl.Release("https://a.com/1")
	dl.Release("https://b.com/1")
	dl.Release("https://b.com/2")
}

func TestDomainLimiterSetZeroMax(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 0) // 应被钳位为 1

	if err := dl.Acquire(t.Context(), "https://example.com/file1"); err != nil {
		t.Fatalf("Acquire should succeed: %v", err)
	}

	// 第二个 acquire 应阻塞
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	acquired2 := make(chan error, 1)
	go func() {
		err := dl.Acquire(ctx, "https://example.com/file2")
		acquired2 <- err
	}()
	// 验证确实阻塞
	time.Sleep(50 * time.Millisecond)
	select {
	case <-acquired2:
		t.Fatal("Acquire should block when limit=1")
	default:
	}

	cancel()
	select {
	case err := <-acquired2:
		if err != context.Canceled {
			t.Fatalf("expected context.Canceled, got %v", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Acquire should return after cancel")
	}

	dl.Release("https://example.com/file1")

	// 验证 Set(..., -1) 也被钳位为 1
	dl.Set("example.com", -1)
	if err := dl.Acquire(t.Context(), "https://example.com/file3"); err != nil {
		t.Fatalf("Acquire after Set(-1) should succeed: %v", err)
	}
	dl.Release("https://example.com/file3")
}

func waitForCondition(t *testing.T, cond func() bool, msg string) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal(msg)
}

func TestDomainLimiterWaitqFIFOAndStats(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 1)
	if err := dl.Acquire(t.Context(), "https://example.com/slot"); err != nil {
		t.Fatalf("Acquire slot: %v", err)
	}

	order := make(chan string, 2)
	go func() {
		if err := dl.Acquire(t.Context(), "https://example.com/a"); err == nil {
			order <- "a"
		}
	}()
	waitForCondition(t, func() bool { return dl.Waiting() == 1 }, "waiter a not queued")
	go func() {
		if err := dl.Acquire(t.Context(), "https://example.com/b"); err == nil {
			order <- "b"
		}
	}()
	waitForCondition(t, func() bool { return dl.Waiting() == 2 }, "waiter b not queued")

	dl.Release("https://example.com/slot")
	select {
	case got := <-order:
		if got != "a" {
			t.Fatalf("first woken = %q, want a (FIFO)", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter a not woken")
	}
	if dl.Stats().Acquired < 2 {
		t.Fatalf("Stats().Acquired = %d, want >=2", dl.Stats().Acquired)
	}

	dl.Release("https://example.com/a")
	select {
	case got := <-order:
		if got != "b" {
			t.Fatalf("second woken = %q, want b", got)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("waiter b not woken")
	}
	dl.Release("https://example.com/b")
	if cur := dl.usedFor("example.com"); cur != 0 {
		t.Fatalf("used = %d, want 0", cur)
	}
}

func TestDomainLimiterCancelReleaseRace(t *testing.T) {
	dl := NewDomainLimiter()
	dl.Set("example.com", 1)

	type acquireResult struct {
		err      error
		acquired bool
	}

	// 多轮：每轮先占满一个 slot，然后启动一个要取消的 acquire，再 release
	for range 100 {
		if err := dl.Acquire(t.Context(), "https://example.com/file1"); err != nil {
			t.Fatalf("Acquire should succeed: %v", err)
		}

		ctx, cancel := context.WithCancel(t.Context())
		resultCh := make(chan acquireResult, 1)
		go func() {
			err := dl.Acquire(ctx, "https://example.com/file2")
			resultCh <- acquireResult{err: err, acquired: err == nil}
		}()

		time.Sleep(time.Millisecond)
		cancel()
		dl.Release("https://example.com/file1")

		select {
		case res := <-resultCh:
			if res.err != nil && res.err != context.Canceled {
				t.Fatalf("expected nil or context.Canceled, got %v", res.err)
			}
			if res.acquired {
				dl.Release("https://example.com/file2")
			}
		case <-time.After(time.Second):
			t.Fatal("timed out")
		}
	}

	cur := dl.usedFor("example.com")
	waiters := dl.Waiting()
	if cur != 0 {
		t.Errorf("expected cur=0, got %d", cur)
	}
	if waiters != 0 {
		t.Errorf("expected 0 waiters, got %d", waiters)
	}
}
