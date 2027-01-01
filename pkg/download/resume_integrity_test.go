// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download_test

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"

	"github.com/cocomhub/download-manager/pkg/download"
)

func TestHTTPExtractorResumeWrongRangeStartRestartsFull(t *testing.T) {
	const full = "0123456789"
	var rangeRequested, fullRequested atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			rangeRequested.Store(true)
			// 忽略 Range 起点（错误返回 start=1），若直接追加会拼出损坏文件。
			w.Header().Set("Content-Range", "bytes 1-9/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("123456789"))
			return
		}
		fullRequested.Store(true)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(full))
	}))
	defer ts.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "resume_bad_range.txt")
	if err := os.WriteFile(dest, []byte(full[:5]), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := newHTTPExtractor(t).Extract(t.Context(), &download.Request{URL: ts.URL, SavePath: dest}); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != full {
		t.Fatalf("file = %q, want %q", string(data), full)
	}
	if !rangeRequested.Load() || !fullRequested.Load() {
		t.Fatalf("range=%v full=%v, want both true", rangeRequested.Load(), fullRequested.Load())
	}
}

func TestHTTPExtractorResumeSendsIfRangeNotIfNoneMatch(t *testing.T) {
	const full = "abcdefghij"
	const etag = `"etag-1"`
	var rangeSeen, ifRangeOK, ifNoneMatchSeen atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") == "" {
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write([]byte(full))
			return
		}
		rangeSeen.Store(true)
		if r.Header.Get("If-Range") == etag {
			ifRangeOK.Store(true)
		}
		if r.Header.Get("If-None-Match") != "" {
			ifNoneMatchSeen.Store(true)
		}
		w.Header().Set("ETag", etag)
		w.Header().Set("Content-Range", "bytes 5-9/10")
		w.WriteHeader(http.StatusPartialContent)
		_, _ = w.Write([]byte(full[5:]))
	}))
	defer ts.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "resume_ifrange.txt")
	if err := os.WriteFile(dest, []byte(full[:5]), 0o644); err != nil {
		t.Fatal(err)
	}
	req := &download.Request{
		URL:      ts.URL,
		SavePath: dest,
		Metadata: map[string]string{"etag": etag},
	}
	if err := newHTTPExtractor(t).Extract(t.Context(), req); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != full {
		t.Fatalf("file = %q, want %q", string(data), full)
	}
	if !rangeSeen.Load() || !ifRangeOK.Load() {
		t.Fatalf("range=%v ifRangeOK=%v, want both true", rangeSeen.Load(), ifRangeOK.Load())
	}
	if ifNoneMatchSeen.Load() {
		t.Fatal("resume must not send If-None-Match (can 304 on partial file)")
	}
}

func TestHTTPExtractorResumeETagMismatchRestartsFull(t *testing.T) {
	const full = "abcdefghij"
	const oldETag = `"etag-old"`
	var fullRequested atomic.Bool
	ts := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Range") != "" {
			// 服务端忽略 If-Range，返回 206 但内容已变（新 ETag），必须回退全量。
			w.Header().Set("ETag", `"etag-new"`)
			w.Header().Set("Content-Range", "bytes 5-9/10")
			w.WriteHeader(http.StatusPartialContent)
			_, _ = w.Write([]byte("VWXYZ"))
			return
		}
		fullRequested.Store(true)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(full))
	}))
	defer ts.Close()

	dir := t.TempDir()
	dest := filepath.Join(dir, "resume_etag_mismatch.txt")
	if err := os.WriteFile(dest, []byte(full[:5]), 0o644); err != nil {
		t.Fatal(err)
	}
	req := &download.Request{
		URL:      ts.URL,
		SavePath: dest,
		Metadata: map[string]string{"etag": oldETag},
	}
	if err := newHTTPExtractor(t).Extract(t.Context(), req); err != nil {
		t.Fatalf("Extract: %v", err)
	}
	data, err := os.ReadFile(dest)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != full {
		t.Fatalf("file = %q, want %q", string(data), full)
	}
	if !fullRequested.Load() {
		t.Fatal("expected full download after ETag mismatch")
	}
}
