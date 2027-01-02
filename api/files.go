// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"github.com/cocomhub/sproxy/pkg/pathguard"
)

// filesHandler serves files under the configured download root in a
// read-only, traversal-safe manner:
//   - only GET/HEAD are allowed
//   - ".." segments and path traversal are rejected with 403
//   - MIME types that can smuggle active content (html/js/svg) are blocked
//   - responses always carry X-Content-Type-Options: nosniff
func (s *Server) filesHandler() http.Handler {
	root := filepath.Clean(s.mgr.GetDownloadRootDir())
	// root 自身可能经 symlink（如 macOS /var/folders → /private/var/folders）：
	// 先解析为真实路径，后续比较统一用 realRoot，避免合法文件被误判为穿越。
	realRoot := root
	if rr, err := filepath.EvalSymlinks(root); err == nil {
		realRoot = filepath.Clean(rr)
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			writeJSONError(w, http.StatusMethodNotAllowed, "method_not_allowed", "read-only files")
			return
		}
		upath := r.URL.Path
		cleanedRel := ""
		if rel := strings.TrimPrefix(upath, "/"); rel != "" {
			var verr error
			cleanedRel, verr = pathguard.ValidateFilePath(rel)
			if verr != nil {
				writeJSONError(w, http.StatusForbidden, "forbidden", "invalid path")
				return
			}
			upath = "/" + cleanedRel
		}
		clean := filepath.Clean(filepath.Join(root, filepath.FromSlash(upath)))
		// 前缀边界：clean 必须等于 root 或位于 root/ 之下（防止 root=/data 时 /data2 误放行）。
		if clean != root && !strings.HasPrefix(clean, root+string(os.PathSeparator)) {
			writeJSONError(w, http.StatusForbidden, "path_traversal", "path traversal")
			return
		}
		// symlink 逃逸防护：解析后真实路径必须仍在 realRoot 内。
		// SetFilesAllowSymlink(true) 时跳过（macOS 系统 symlink 导致合法文件 403 场景）。
		if !s.filesAllowSymlink {
			if real, err := filepath.EvalSymlinks(clean); err == nil {
				real = filepath.Clean(real)
				if real != realRoot && !strings.HasPrefix(real, realRoot+string(os.PathSeparator)) {
					writeJSONError(w, http.StatusForbidden, "symlink_escape", "symlink escape")
					return
				}
			}
		}
		var (
			f   *os.File
			err error
		)
		// 默认安全路径：经 os.Root 相对打开（openat 语义），消除 EvalSymlinks → os.Open
		// 之间的 symlink 交换 TOCTOU；filesAllowSymlink=true 时保持旧行为放行符号链接。
		if cleanedRel != "" && !s.filesAllowSymlink {
			if rootFS, rerr := os.OpenRoot(root); rerr == nil {
				defer rootFS.Close()
				f, err = rootFS.Open(filepath.FromSlash(cleanedRel))
			}
		}
		if f == nil && err == nil {
			f, err = os.Open(clean)
		}
		if err != nil {
			writeJSONError(w, http.StatusNotFound, "not_found", "file not found")
			return
		}
		defer f.Close()
		stat, err := f.Stat()
		if err != nil || stat.IsDir() {
			writeJSONError(w, http.StatusNotFound, "not_found", "not a file")
			return
		}
		buf := make([]byte, 512)
		n, _ := f.Read(buf)
		ct := http.DetectContentType(buf[:n])
		if isBlockedMIME(ct) {
			writeJSONError(w, http.StatusForbidden, "forbidden", "content type blocked")
			return
		}
		_, _ = f.Seek(0, io.SeekStart)
		w.Header().Set("Content-Type", ct)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Content-Length", fmt.Sprintf("%d", stat.Size()))
		if r.Method == http.MethodHead {
			return
		}
		http.ServeContent(w, r, filepath.Base(clean), stat.ModTime(), f)
	})
}

// isBlockedMIME reports whether the detected content type may carry active
// content that must not be served from the same origin as the UI.
func isBlockedMIME(ct string) bool {
	switch {
	case strings.HasPrefix(ct, "text/html"), strings.HasPrefix(ct, "text/javascript"),
		ct == "application/javascript", strings.HasPrefix(ct, "image/svg+xml"):
		return true
	}
	return false
}
