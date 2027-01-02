// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"context"
	"fmt"
	"log/slog"
	"net/url"
	"sync"
	"sync/atomic"

	"github.com/cocomhub/download-manager/pkg/logutil"
	"github.com/cocomhub/sproxy/pkg/waitq"
)

// domainResource 是 waitq.Resource 的域名并发槽实现。
// limit=0 表示无限制；used 记录已占用槽位（Acquire 成功 +1，Release -1）。
type domainResource struct {
	name  string
	limit atomic.Int64
	used  atomic.Int64
}

func (r *domainResource) Name() string    { return r.name }
func (r *domainResource) Capacity() int64 { return r.limit.Load() }
func (r *domainResource) Used() int64     { return r.used.Load() }

func (r *domainResource) TryAcquire(n int64) error {
	for {
		cur := r.used.Load()
		limit := r.limit.Load()
		if limit > 0 && cur+n > limit {
			return waitq.ErrInsufficient
		}
		if r.used.CompareAndSwap(cur, cur+n) {
			return nil
		}
	}
}

func (r *domainResource) Release(n int64) { r.used.Add(-n) }

// DomainLimiter 提供基于域名的并发连接数限制。
// 等待语义复用 sproxy pkg/waitq（FIFO 排队、无惊群唤醒、取消/超时、统计），
// 并通过共享锁协作避免丢唤醒窗口。
type DomainLimiter struct {
	mu        sync.Mutex
	q         *waitq.Queue
	resources map[string]*domainResource
}

// NewDomainLimiter 创建并返回一个新的 DomainLimiter 实例。
func NewDomainLimiter() *DomainLimiter {
	return &DomainLimiter{
		q:         waitq.New(waitq.Options{}),
		resources: make(map[string]*domainResource),
	}
}

// resourceLocked 获取或创建 host 对应的资源（调用者须持 d.mu）。
func (d *DomainLimiter) resourceLocked(host string) *domainResource {
	r, ok := d.resources[host]
	if !ok {
		r = &domainResource{name: "domain:" + host}
		d.resources[host] = r
	}
	return r
}

// Set 设置指定主机的最大并发连接数。
// 如果 max <= 0，会被钳位为 1。
func (d *DomainLimiter) Set(host string, max int) {
	if max <= 0 {
		max = 1
	}
	d.mu.Lock()
	r := d.resourceLocked(host)
	r.limit.Store(int64(max))
	d.q.NotifyAll()
	d.mu.Unlock()
}

// Acquire 尝试获取一个域的连接槽位，支持 context 取消。
// 如果当前连接数已达到限制，会阻塞直到有释放信号或 context 被取消。
func (d *DomainLimiter) Acquire(ctx context.Context, rawURL string) error {
	u, err := url.Parse(rawURL)
	if err != nil {
		return fmt.Errorf("domainlimiter: invalid URL: %w", err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	host := u.Host
	d.mu.Lock()
	r := d.resourceLocked(host)
	d.mu.Unlock()

	_, err = d.q.AcquireUnder(ctx, waitq.Request{
		Group:    []waitq.Resource{r},
		N:        1,
		Priority: waitq.Normal,
	}, &d.mu)
	return err
}

// Release 释放一个域的连接槽位，并唤醒一个等待者。
func (d *DomainLimiter) Release(rawURL string) {
	u, err := url.Parse(rawURL)
	if err != nil {
		slog.Warn("DomainLimiter: failed to parse URL in Release, skipping", "url", rawURL, logutil.LogKeyError, err)
		return
	}
	host := u.Host
	d.mu.Lock()
	if r, ok := d.resources[host]; ok {
		if r.used.Load() > 0 {
			r.Release(1)
		}
		d.q.Notify(r)
	}
	d.mu.Unlock()
}

// Remove 删除指定主机的限制（恢复无限制），并唤醒等待该主机的 waiter。
func (d *DomainLimiter) Remove(host string) {
	d.mu.Lock()
	if r, ok := d.resources[host]; ok {
		r.limit.Store(0)
	}
	d.q.NotifyAll()
	d.mu.Unlock()
}

// RemoveDomainLimits 删除指定域名列表的并发限制（core.DomainLimiter 兼容路径）。
func (d *DomainLimiter) RemoveDomainLimits(domains []string) {
	for _, host := range domains {
		d.Remove(host)
	}
}

// Waiting 返回当前排队等待的请求数（可观测性）。
func (d *DomainLimiter) Waiting() int { return d.q.Waiting() }

// Stats 返回 waitq 统计快照（可观测性）。
func (d *DomainLimiter) Stats() waitq.Stats { return d.q.Stats() }

// usedFor 返回 host 当前占用槽位（测试/诊断用）。
func (d *DomainLimiter) usedFor(host string) int64 {
	d.mu.Lock()
	defer d.mu.Unlock()
	if r, ok := d.resources[host]; ok {
		return r.used.Load()
	}
	return 0
}
