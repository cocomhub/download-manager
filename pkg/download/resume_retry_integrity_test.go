// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download_test

import (
	"context"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/cocomhub/download-manager/pkg/download"
)

type partialErrBody struct {
	data []byte
	pos  int
	err  error
}

func (b *partialErrBody) Read(p []byte) (int, error) {
	if b.pos < len(b.data) {
		n := copy(p, b.data[b.pos:])
		b.pos += n
		return n, nil
	}
	return 0, b.err
}

func (b *partialErrBody) Close() error { return nil }

type resumeRetryTransport struct {
	mu    sync.Mutex
	calls []download.TransportRequest
	full  string
}

func (t *resumeRetryTransport) Name() string { return "resume-retry-fake" }

func (t *resumeRetryTransport) RoundTrip(_ context.Context, req *download.TransportRequest) (*download.TransportResponse, error) {
	t.mu.Lock()
	callNo := len(t.calls)
	cp := *req
	if req.Range != nil {
		r := *req.Range
		cp.Range = &r
	}
	if req.Headers != nil {
		cp.Headers = make(map[string]string, len(req.Headers))
		maps.Copy(cp.Headers, req.Headers)
	}
	t.calls = append(t.calls, cp)
	t.mu.Unlock()

	if callNo == 0 {
		// 续传响应写入 5 字节后连接中断（Content-Range 合法）。
		return &download.TransportResponse{
			StatusCode: 206,
			Headers: map[string]string{
				"ETag":          `"v1"`,
				"Content-Range": "bytes 5-14/15",
			},
			Body: &partialErrBody{data: []byte(t.full[5:10]), err: io.ErrUnexpectedEOF},
		}, nil
	}

	offset := int64(0)
	if req.Range != nil {
		offset = req.Range.Offset
	}
	return &download.TransportResponse{
		StatusCode: 206,
		Headers: map[string]string{
			"ETag":          `"v1"`,
			"Content-Range": fmt.Sprintf("bytes %d-14/15", offset),
		},
		Body: io.NopCloser(strings.NewReader(t.full[offset:])),
	}, nil
}

func (t *resumeRetryTransport) snapshot() []download.TransportRequest {
	t.mu.Lock()
	defer t.mu.Unlock()
	out := make([]download.TransportRequest, len(t.calls))
	copy(out, t.calls)
	return out
}

// TestHTTPExtractorResumeRetryAfterPartialError 验证：续传写盘中途失败后，重试从
// 最新文件大小继续（而非旧 startOffset 重复追加），并在首次响应后立即持久化 ETag
// 供下一次 If-Range 校验。
func TestHTTPExtractorResumeRetryAfterPartialError(t *testing.T) {
	const full = "abcdefghijklmno" // 15 bytes
	dir := t.TempDir()
	dest := filepath.Join(dir, "resume_retry.txt")
	if err := os.WriteFile(dest, []byte(full[:5]), 0o644); err != nil {
		t.Fatal(err)
	}

	tr := &resumeRetryTransport{full: full}
	ext := download.NewHTTPExtractorWithConfig(5, "", "", "")
	ext.SetTransport(tr)

	var savedETag string
	req := &download.Request{
		URL:      "https://example.com/resume_retry.bin",
		SavePath: dest,
		OnMetadata: func(key, value string) {
			if key == "etag" {
				savedETag = value
			}
		},
	}
	if err := ext.Extract(t.Context(), req); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != full {
		t.Fatalf("file = %q, want %q", string(data), full)
	}

	if savedETag != `"v1"` {
		t.Fatalf("ETag not persisted before body write: got %q", savedETag)
	}
	calls := tr.snapshot()
	if len(calls) != 2 {
		t.Fatalf("attempts = %d, want 2", len(calls))
	}
	if calls[0].Range == nil || calls[0].Range.Offset != 5 {
		t.Fatalf("first Range = %+v, want offset 5", calls[0].Range)
	}
	if calls[1].Range == nil || calls[1].Range.Offset != 10 {
		t.Fatalf("retry Range = %+v, want offset 10 (latest file size)", calls[1].Range)
	}
	if got := calls[1].Headers["If-Range"]; got != `"v1"` {
		t.Fatalf("retry If-Range = %q, want %q", got, `"v1"`)
	}
}
