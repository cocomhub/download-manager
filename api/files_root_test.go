// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"testing"
)

func TestFilesHandler_RootOpenAllowsInRootSymlink(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "ok.txt"), []byte("ok"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(root, "sub"), filepath.Join(root, "link")); err != nil {
		t.Skip("symlink unsupported（Windows 无权限）")
	}
	s := &Server{mgr: newTestManagerWithRoot(t, root)}
	req := httptest.NewRequest(http.MethodGet, "/link/ok.txt", nil)
	w := httptest.NewRecorder()
	s.filesHandler().ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("in-root symlink should be served, got %d: %s", w.Code, w.Body.String())
	}
	if w.Body.String() != "ok" {
		t.Fatalf("body = %q", w.Body.String())
	}
}
