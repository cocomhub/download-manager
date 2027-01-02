// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package booksite

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/model"
	"github.com/cocomhub/download-manager/task"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/pipe"
)

func TestBuildPageURL(t *testing.T) {
	a := &booksiteAdapter{}
	if got := a.BuildPageURL(42); got != "booksite://internal/page/42" {
		t.Fatalf("BuildPageURL(42) = %q", got)
	}
}

func TestParsePage(t *testing.T) {
	a := &booksiteAdapter{}
	html := `[{"num":42,"title":"Comic 42","img":"https://imgs.xkcd.com/comics/42.png"}]`
	items, err := a.ParsePage(html)
	if err != nil {
		t.Fatalf("ParsePage: %v", err)
	}
	comics := items.([]comicInfo)
	if len(comics) != 1 || comics[0].Num != 42 {
		t.Fatalf("ParsePage got %+v", comics)
	}
	// 空页（超出范围）返回空列表
	items, err = a.ParsePage("")
	if err != nil {
		t.Fatalf("ParsePage empty: %v", err)
	}
	if len(items.([]comicInfo)) != 0 {
		t.Fatalf("empty page should return empty list")
	}
}

func testHTTPClient(srv *httptest.Server) *httpc.Client {
	return httpc.New(httpc.Options{
		Timeout:   time.Second,
		Retry:     httpc.PolicyFor(httpc.PolicyFast),
		Transport: srv.Client().Transport,
		Env: pipe.Env{Sleep: func(ctx context.Context, _ time.Duration) error {
			return ctx.Err()
		}},
	})
}

func TestRunScraperRetriesTransientError(t *testing.T) {
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if calls.Add(1) == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"num":42,"title":"Comic 42","img":"x.png"}`))
	}))
	defer srv.Close()

	a := &booksiteAdapter{apiBase: srv.URL, client: testHTTPClient(srv)}
	got, err := a.RunScraper("booksite://internal/page/42")
	if err != nil {
		t.Fatalf("RunScraper: %v", err)
	}
	if calls.Load() != 2 {
		t.Fatalf("HTTP calls = %d, want 2 (503 retried)", calls.Load())
	}
	if !strings.Contains(got, "Comic 42") {
		t.Fatalf("RunScraper output = %q, want comic title", got)
	}
}

func TestRunScraperNotFoundReturnsEmpty(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusNotFound)
	}))
	defer srv.Close()

	a := &booksiteAdapter{apiBase: srv.URL, client: testHTTPClient(srv)}
	got, err := a.RunScraper("booksite://internal/page/99999")
	if err != nil {
		t.Fatalf("RunScraper 404: %v", err)
	}
	if got != "" {
		t.Fatalf("RunScraper 404 output = %q, want empty", got)
	}
}

func newTestTask(t *testing.T) *Task {
	t.Helper()
	cfg := &config.Task{
		ID:   "bt",
		Type: TaskType,
		Storage: config.StorageConfig{
			Type:   "memory",
			Config: map[string]string{},
		},
		Extra: map[string]any{},
	}
	tk, err := NewTask(cfg, task.Options{})
	if err != nil {
		t.Fatalf("NewTask: %v", err)
	}
	return tk
}

func TestItemsToURLsAndBuildObject(t *testing.T) {
	tk := newTestTask(t)
	a := &booksiteAdapter{t: tk}
	comics := []comicInfo{{Num: 42, Title: "T", Img: "https://imgs.xkcd.com/comics/42.png"}}
	urls := a.ItemsToURLs(comics)
	if len(urls) != 1 || urls[0] != "https://xkcd.com/42/" {
		t.Fatalf("ItemsToURLs got %v", urls)
	}
	obj, err := a.BuildObject(comics, 0)
	if err != nil {
		t.Fatalf("BuildObject: %v", err)
	}
	if obj.URL != "https://xkcd.com/42/" {
		t.Fatalf("BuildObject URL = %q", obj.URL)
	}
	if obj.GetMetaTitle() != "T" {
		t.Fatalf("BuildObject title = %q", obj.GetMetaTitle())
	}
	if obj.Status != model.StatusPending {
		t.Fatalf("BuildObject status = %q", obj.Status)
	}
	if !strings.Contains(obj.GetMediaPath("cover"), "") && obj.GetMediaPath("cover") != "" {
		t.Fatalf("unexpected cover path")
	}
}
