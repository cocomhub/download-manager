// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"io/fs"
	"log"
	"net/http"
	"sync"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/manager"
	"github.com/cocomhub/download-manager/web"

	"github.com/gorilla/mux"
)

// Server wraps a manager.Manager and exposes HTTP API routes.
type Server struct {
	mgr *manager.Manager
	// filesAllowSymlink 允许 /files/ 服务解析符号链接逃逸 root（macOS 系统
	// symlink 如 /tmp→/private/tmp 场景）。默认 false = 保持逃逸防护。
	filesAllowSymlink bool
	// drainTrigger 由 main 注入：API 触发排空退出时回调（触发 main 走排空退出路径）。
	// 为 nil 时（测试环境）仅触发 Manager.StartDrain，不涉及进程退出。
	drainTrigger func()
	// extMu/extRoutes/routerBuilt 支撑 AddRoute：扩展路由在 Router() 构建时注册于
	// 内置 API 路由之后、静态资源兜底之前，共享同一组鉴权/写保护中间件。
	extMu       sync.Mutex
	extRoutes   []extRoute
	routerBuilt bool
	// sproxyMaintFactory 是 sproxy 通用运维服务构造器（nil=按全局 sproxy 配置构造；测试可注入）。
	sproxyMaintFactory func() (sproxyMaintService, error)
}

// SetFilesAllowSymlink 设置 /files/ 服务是否放行符号链接逃逸。
// 默认 false（防护开启）；mac 等系统 symlink 导致合法文件 403 时置 true。
func (s *Server) SetFilesAllowSymlink(v bool) { s.filesAllowSymlink = v }

// SetDrainTrigger 注入排空退出触发回调（main.go 使用）。
func (s *Server) SetDrainTrigger(fn func()) { s.drainTrigger = fn }

// NewServer creates a new API server wrapping the given manager.
func NewServer(mgr *manager.Manager) *Server {
	return &Server{mgr: mgr}
}

// writeDisabled returns true when write operations are disabled.
func (s *Server) writeDisabled() bool {
	cfg := s.mgr.GetConfig()
	if cfg != nil {
		if cfg.Runtime.Mode == config.RunModeUI {
			return true
		}
		// RunModeFull: blocked only when both features are disabled
		return !cfg.Runtime.Download.Enabled && !cfg.Runtime.Scheduler.Enabled
	}
	st := s.mgr.FeaturesStatus()
	return !st.Scheduler && !st.Workers
}

// writeMiddleware is a global middleware that blocks non-GET/HEAD requests
// when write operations are disabled (UI-only mode or both features disabled).
func (s *Server) writeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet || r.Method == http.MethodHead {
			next.ServeHTTP(w, r)
			return
		}
		if s.writeDisabled() {
			writeJSONError(w, http.StatusMethodNotAllowed, "write_disabled",
				"write operations are disabled in the current mode")
			return
		}
		next.ServeHTTP(w, r)
	})
}

// Router returns the configured mux.Router with all API routes registered.
func (s *Server) Router() *mux.Router {
	// 固定快照：扩展路由必须在 Router() 之前注册，之后 AddRoute 报错。
	s.extMu.Lock()
	s.routerBuilt = true
	extRoutes := append([]extRoute(nil), s.extRoutes...)
	s.extMu.Unlock()

	r := mux.NewRouter()

	// Auth middleware runs before writeMiddleware so that auth failures
	// return 401 before write-protection checks.
	r.Use(s.authMiddleware())

	// Global write middleware: blocks non-GET/HEAD requests when writes are disabled.
	// Individual route .Methods() still restrict to specific HTTP methods on top of this.
	r.Use(s.writeMiddleware)
	// JSON API 响应压缩（GET /api/*，仅 Accept-Encoding: gzip）。
	r.Use(gzipMiddleware)

	// Custom NotFoundHandler: return JSON for unmatched routes.
	r.NotFoundHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusNotFound, "not_found", "page not found")
	})
	// Custom MethodNotAllowedHandler: return JSON for method mismatches.
	r.MethodNotAllowedHandler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "method not allowed")
	})

	// API Routes
	r.HandleFunc("/api/runtime", s.getRuntime).Methods("GET")
	r.HandleFunc("/api/healthz", s.healthHandler).Methods("GET")
	r.HandleFunc("/api/auth/verify", s.authVerifyHandler).Methods("GET")
	r.HandleFunc("/api/tasks", s.listTasks).Methods("GET")
	r.HandleFunc("/api/tasks", s.createTaskPersistent).Methods("POST")
	r.HandleFunc("/api/tasks/{id}", s.getTask).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/objects/meta", s.taskObjectsMetaHandler).Methods("GET")
	r.HandleFunc("/api/groups/{group}/objects", s.getGroupObjects).Methods("GET")
	r.HandleFunc("/api/objects/{type}/{id}", s.getObjectByTypeAndID).Methods("GET")
	r.HandleFunc("/api/objects/{type}/{id}/collection", s.getCollection).Methods("GET")
	r.HandleFunc("/api/objects/{type}/{id}/tags", s.updateObjectTags).Methods("POST")
	r.HandleFunc("/api/tasks/{id}", s.updateTaskPersistent).Methods("PUT")
	r.HandleFunc("/api/tasks/{id}/retry", s.retryTask).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/cancel", s.cancelTask).Methods("POST")
	r.HandleFunc("/api/tasks/cancel_batch", s.cancelTasksBatch).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/cancel", s.cancelObject).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/undo_cancel", s.undoCancelObject).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/cancel_batch", s.cancelObjectsBatch).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/undo_cancel_batch", s.undoCancelObjectsBatch).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/retry_batch", s.retryObjectsBatch).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/delete_batch", s.deleteObjectsBatch).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/cloud_download", s.setObjectCloudDownload).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/remote_save", s.getRemoteSaveStatus).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/remote_save", s.triggerRemoteSave).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/remote_save/objects", s.getRemoteSaveObjects).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/remote_save/metrics", s.getRemoteSaveMetrics).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/remote_save/migration", s.getRemoteSaveMigration).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/remote_save/migration/apply", s.applyRemoteSaveMigration).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/remote_save/migration/audit", s.getRemoteSaveMigrationAudit).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/remote_save/conflicts", s.getRemoteSaveConflicts).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/remote_save/conflicts/resolve", s.resolveRemoteSaveConflict).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/remote_save/conflicts/resolve_batch", s.resolveRemoteSaveConflicts).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/object/play_url", s.getRemotePlayURL).Methods("GET")
	r.HandleFunc("/api/tasks/{id}/object/reorder_batch", s.reorderObjectsBatch).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/reorder", s.reorderTask).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/config", s.updateTaskConfig).Methods("POST")
	r.HandleFunc("/api/tasks/{id}/runtime", s.patchTaskRuntime).Methods("PATCH")
	r.HandleFunc("/api/config/server", s.getServerConfig).Methods("GET")
	r.HandleFunc("/api/config/server", s.updateServerConfig).Methods("POST")
	r.HandleFunc("/api/config/log", s.getLogConfig).Methods("GET")
	r.HandleFunc("/api/config/log", s.updateLogConfig).Methods("POST")
	r.HandleFunc("/api/config/history", s.listConfigHistory).Methods("GET")
	r.HandleFunc("/api/config/audit", s.listConfigAudit).Methods("GET")
	r.HandleFunc("/api/config/rollback", s.rollbackConfig).Methods("POST")
	r.HandleFunc("/api/config/diff", s.diffConfig).Methods("GET")
	r.HandleFunc("/api/config/tag", s.addConfigTag).Methods("POST")
	r.HandleFunc("/api/config/note", s.addConfigNote).Methods("POST")
	r.HandleFunc("/api/config/delete", s.deleteConfigBackup).Methods("POST")
	r.HandleFunc("/api/config/apply", s.applyConfigYAML).Methods("POST")
	r.HandleFunc("/api/config/task-type-defaults", s.getTaskTypeDefaults).Methods("GET")
	r.HandleFunc("/api/config/task-type-defaults", s.updateTaskTypeDefaults).Methods("PUT")
	r.HandleFunc("/api/downloads", s.getActiveDownloads).Methods("GET")
	r.HandleFunc("/api/aggregate", s.aggregateObjects).Methods("GET")
	r.HandleFunc("/api/events", s.handleEvents).Methods("GET")
	r.HandleFunc("/api/metrics", s.metricsHandler).Methods("GET")
	r.HandleFunc("/api/metrics/failures", s.failuresHandler).Methods("GET")
	r.HandleFunc("/api/retry/overview", s.retryOverviewHandler).Methods("GET")
	r.HandleFunc("/api/retry/retry-category", s.retryCategoryHandler).Methods("POST")
	r.HandleFunc("/api/sproxymaint/issues", s.sproxyMaintListIssues).Methods("GET")
	r.HandleFunc("/api/sproxymaint/issues/resolve", s.sproxyMaintResolveIssue).Methods("POST")
	r.HandleFunc("/api/sproxymaint/issues/reopen", s.sproxyMaintReopenIssue).Methods("POST")
	r.HandleFunc("/api/sproxymaint/volumes/{volume}/meta-audit", s.sproxyMaintMetaAudit).Methods("GET")
	r.HandleFunc("/api/sproxymaint/volumes/{volume}/orphans", s.sproxyMaintOrphans).Methods("GET")
	r.HandleFunc("/api/sproxymaint/volumes/{volume}/repair-chunks", s.sproxyMaintRepairChunks).Methods("POST")
	r.HandleFunc("/api/system/shutdown", s.systemShutdownHandler).Methods("POST")

	// Task UI Assets (custom JS/CSS registered by task types)
	r.HandleFunc("/api/ui/types", s.serveUITypes).Methods("GET")
	r.HandleFunc("/api/ui/{type}/config", s.serveUIConfig).Methods("GET")
	r.HandleFunc("/api/ui/{type}/assets/{path:.*}", s.serveUIAsset).Methods("GET")

	// 扩展路由（由上层应用通过 AddRoute 注册）：位于内置 API 之后、静态兑底之前，
	// 共享 router 级鉴权/写保护中间件。
	for _, ext := range extRoutes {
		r.HandleFunc(ext.path, ext.handler).Methods(ext.methods...)
	}

	// File Preview Route
	// Assuming files are in build/test/downloads based on recent config changes
	// In a real app, this path should be configurable or dynamic per task
	r.PathPrefix("/files/").Handler(http.StripPrefix("/files/", s.filesHandler()))

	// Static UI
	subFS, err := fs.Sub(web.StaticFS, "static")
	if err != nil {
		log.Fatal("Failed to embed static files:", err)
	}
	r.PathPrefix("/").Handler(http.FileServer(http.FS(subFS)))

	return r
}

// writeJSONError writes a JSON error response with the given status, code, and message.
func writeJSONError(w http.ResponseWriter, status int, code, msg string) {
	w.Header().Set(hdrContentType, "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{
		"error":   code,
		"message": msg,
	})
}

// coalesce returns s if non-empty, otherwise returns def.
//
//nolint:godre  // single return value, naming adds no value
func coalesce(s string, def string) string {
	if s != "" {
		return s
	}
	return def
}
