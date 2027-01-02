// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"io"
	"net/http"
	"strings"

	"github.com/cocomhub/sproxy/pkg/compressx"
)

// gzipMiddleware 对 GET /api/* 的 JSON 响应按 Accept-Encoding: gzip 压缩。
// 仅压缩 2xx 且 Content-Type 为 application/json 的响应；SSE/事件流与其它路径
// 直接透传，保持流式语义与 /files/ 的 ServeContent 行为不变。
func gzipMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || !strings.HasPrefix(r.URL.Path, "/api/") ||
			strings.Contains(r.URL.Path, "/events") || !acceptsGzip(r.Header.Get("Accept-Encoding")) {
			next.ServeHTTP(w, r)
			return
		}
		gw := &gzipResponseWriter{ResponseWriter: w}
		next.ServeHTTP(gw, r)
		if gw.zw != nil {
			_ = gw.zw.Close()
		}
	})
}

func acceptsGzip(header string) bool {
	for part := range strings.SplitSeq(header, ",") {
		p := strings.TrimSpace(strings.ToLower(part))
		if p == "" {
			continue
		}
		name, params, _ := strings.Cut(p, ";")
		if strings.TrimSpace(name) != "gzip" {
			continue
		}
		if strings.Contains(params, "q=0") && !strings.Contains(params, "q=0.") {
			return false
		}
		return true
	}
	return false
}

type gzipResponseWriter struct {
	http.ResponseWriter
	zw       io.WriteCloser
	wrote    bool
	compress bool
}

func (g *gzipResponseWriter) WriteHeader(status int) {
	if g.wrote {
		return
	}
	g.wrote = true
	ct := g.Header().Get("Content-Type")
	if status >= 200 && status < 300 && status != http.StatusNoContent && status != http.StatusPartialContent &&
		strings.HasPrefix(ct, "application/json") && g.Header().Get("Content-Encoding") == "" {
		if zw, err := compressx.NewWriter(compressx.Gzip, g.ResponseWriter, 0); err == nil {
			g.zw = zw
			g.compress = true
			g.Header().Del("Content-Length")
			g.Header().Set("Content-Encoding", "gzip")
			g.Header().Add("Vary", "Accept-Encoding")
		}
	}
	g.ResponseWriter.WriteHeader(status)
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wrote {
		g.WriteHeader(http.StatusOK)
	}
	if g.compress && g.zw != nil {
		return g.zw.Write(p)
	}
	return g.ResponseWriter.Write(p)
}

func (g *gzipResponseWriter) Flush() {
	if g.compress && g.zw != nil {
		if f, ok := g.zw.(interface{ Flush() error }); ok {
			_ = f.Flush()
		}
	}
	if f, ok := g.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}
