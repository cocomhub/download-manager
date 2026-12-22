// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/manager"
)

func newExtTestServer(cfg *config.Config) *Server {
	return NewServer(manager.NewManager(cfg))
}

func TestServer_AddRoute_Validation(t *testing.T) {
	t.Parallel()
	srv := newExtTestServer(&config.Config{})
	if err := srv.AddRoute([]string{"GET"}, "/api/x", nil); err == nil {
		t.Fatal("nil handler 应报错")
	}
	if err := srv.AddRoute([]string{"GET"}, "no-slash", func(http.ResponseWriter, *http.Request) {}); err == nil {
		t.Fatal("非 / 开头路径应报错")
	}
	if err := srv.AddRoute([]string{" ", ""}, "/api/x", func(http.ResponseWriter, *http.Request) {}); err == nil {
		t.Fatal("空方法应报错")
	}
	if err := srv.AddRoute([]string{"GET"}, "/api/x", func(http.ResponseWriter, *http.Request) {}); err != nil {
		t.Fatalf("合法路由注册失败: %v", err)
	}
	_ = srv.Router()
	if err := srv.AddRoute([]string{"GET"}, "/api/y", func(http.ResponseWriter, *http.Request) {}); err == nil {
		t.Fatal("Router() 之后 AddRoute 应报错")
	}
}

func TestServer_AddRoute_MountedBeforeStaticAndAuth(t *testing.T) {
	t.Parallel()
	cfg := &config.Config{}
	cfg.Runtime.Download.Enabled = true
	cfg.Server.Auth = config.AuthConfig{Type: "token", Token: "secret"}
	srv := newExtTestServer(cfg)

	if err := srv.AddRoute([]string{"GET", "POST"}, "/api/ext/echo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"method": r.Method})
	}); err != nil {
		t.Fatal(err)
	}
	if err := srv.AddRoute([]string{"GET"}, "/ext/page", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ext-page"))
	}); err != nil {
		t.Fatal(err)
	}
	router := srv.Router()

	// 静态扩展页：非 /api/ 不走鉴权，且优先于 PathPrefix("/") 静态兜底。
	w := httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/ext/page", nil))
	if w.Code != http.StatusOK || w.Body.String() != "ext-page" {
		t.Fatalf("扩展静态路由被兜底抢占或鉴权拦截: code=%d body=%q", w.Code, w.Body.String())
	}

	// /api/ext/... 走内置鉴权：无 token 401，带 token 200。
	w = httptest.NewRecorder()
	router.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/api/ext/echo", nil))
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("无凭据访问扩展 API 应 401: %d", w.Code)
	}
	for _, method := range []string{http.MethodGet, http.MethodPost} {
		req := httptest.NewRequest(method, "/api/ext/echo", nil)
		req.Header.Set("Authorization", "Bearer secret")
		w = httptest.NewRecorder()
		router.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("%s 带 token 应 200: code=%d body=%s", method, w.Code, w.Body.String())
		}
	}
	// 写保护：未启用 download/scheduler 时 POST 被全局 writeMiddleware 拒绝。
	cfg2 := &config.Config{}
	cfg2.Server.Auth = config.AuthConfig{Type: "none"}
	srv2 := newExtTestServer(cfg2)
	if err := srv2.AddRoute([]string{"GET", "POST"}, "/api/ext/write", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	}); err != nil {
		t.Fatal(err)
	}
	router2 := srv2.Router()
	w = httptest.NewRecorder()
	router2.ServeHTTP(w, httptest.NewRequest(http.MethodPost, "/api/ext/write", nil))
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("写保护生效时扩展 POST 应 405: code=%d body=%s", w.Code, w.Body.String())
	}
}
