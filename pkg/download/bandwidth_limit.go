// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"context"
	"fmt"
	"io"
	"strings"

	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/units/sizex"
)

// maxRateLimitReadChunk 是限速读的单次最大申请字节数（避免大 buffer 一次等待过久）。
const maxRateLimitReadChunk = 32 * 1024

// ParseBandwidthLimit 解析带宽上限文本（ByteSize/s，如 "5MiB/s"、"500KB/s"、"2MB"）。
// 空串返回 0（不限速）。
func ParseBandwidthLimit(s string) (int64, error) {
	raw := strings.TrimSpace(s)
	if raw == "" {
		return 0, nil
	}
	if strings.HasSuffix(strings.ToLower(raw), "/s") {
		raw = strings.TrimSpace(raw[:len(raw)-2])
	}
	n, err := sizex.ParseSize(raw)
	if err != nil {
		return 0, fmt.Errorf("bandwidth_limit: %w", err)
	}
	return n, nil
}

// rateLimitedBody 用共享 TokenBucket 对响应体读取限速（ctx 取消立即返回）。
type rateLimitedBody struct {
	ctx    context.Context
	body   io.ReadCloser
	bucket *files.TokenBucket
}

func newRateLimitedBody(ctx context.Context, body io.ReadCloser, bucket *files.TokenBucket) io.ReadCloser {
	if bucket == nil {
		return body
	}
	return &rateLimitedBody{ctx: ctx, body: body, bucket: bucket}
}

func (r *rateLimitedBody) Read(p []byte) (int, error) {
	if len(p) > maxRateLimitReadChunk {
		p = p[:maxRateLimitReadChunk]
	}
	if err := r.bucket.WaitN(r.ctx, int64(len(p))); err != nil {
		return 0, err
	}
	return r.body.Read(p)
}

func (r *rateLimitedBody) Close() error { return r.body.Close() }
