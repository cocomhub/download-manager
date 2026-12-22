// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"fmt"
	"net/http"
	"strings"
)

// extRoute 是通过 Server.AddRoute 注册的外部/站点扩展路由。
type extRoute struct {
	methods []string
	path    string
	handler http.HandlerFunc
}

// AddRoute 注册一条扩展路由（供 sdserver 等上层应用在同一 API Server 上挂载自有
// Web UI / API，无需复制鉴权、写保护或静态资源顺序逻辑）。
//
// 约束：
//   - 必须在 Router() 之前调用（Router 会把扩展路由注册在内置 API 路由之后、静态兜底
//     PathPrefix("/") 之前，保证不会被静态处理器抢占）；
//   - 路由与内置 API 共享同一组 mux 中间件：`authMiddleware` 对 `/api/` 生效（扩展 API
//     建议使用 `/api/<app>/...` 前缀）；`writeMiddleware` 对非 GET/HEAD 生效；
//   - 非 `/api/` 路径（如扩展静态页 `/sdserver/`）按既有规则公开加载，不含凭据。
//
// 返回错误时不会修改 Server 状态。
func (s *Server) AddRoute(methods []string, path string, handler http.HandlerFunc) error {
	if s == nil {
		return fmt.Errorf("api: server 不能为空")
	}
	if handler == nil {
		return fmt.Errorf("api: 路由处理器不能为空")
	}
	path = strings.TrimSpace(path)
	if path == "" || !strings.HasPrefix(path, "/") {
		return fmt.Errorf("api: 路由路径必须以 / 开头: %q", path)
	}
	cleanMethods := make([]string, 0, len(methods))
	seen := make(map[string]bool, len(methods))
	for _, m := range methods {
		mu := strings.ToUpper(strings.TrimSpace(m))
		if mu == "" {
			continue
		}
		if seen[mu] {
			continue
		}
		seen[mu] = true
		cleanMethods = append(cleanMethods, mu)
	}
	if len(cleanMethods) == 0 {
		return fmt.Errorf("api: 路由必须至少指定一个 HTTP 方法: %s", path)
	}
	s.extMu.Lock()
	defer s.extMu.Unlock()
	if s.routerBuilt {
		return fmt.Errorf("api: Router() 已构建，AddRoute 必须在 Router() 之前调用: %s", path)
	}
	s.extRoutes = append(s.extRoutes, extRoute{methods: cleanMethods, path: path, handler: handler})
	return nil
}
