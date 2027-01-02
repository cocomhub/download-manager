// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/cocomhub/download-manager/model"
)

func TestFileStorageUsesStateStoreForJSONPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	fs, err := NewFileStorage(map[string]string{"path": path})
	if err != nil {
		t.Fatalf("NewFileStorage: %v", err)
	}
	if fs.stateStore == nil {
		t.Fatal("expected sproxy state.LocalStateStore to be enabled for .json path")
	}
	if fs.stateKey != filepath.Base(filepath.Dir(path))+"/status" {
		t.Fatalf("stateKey = %q", fs.stateKey)
	}

	obj := &model.DownloadObject{URL: "https://example.com/a.mp4", Status: model.StatusCompleted}
	if err := fs.Update(obj); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := fs.ForceFlush(); err != nil {
		t.Fatalf("ForceFlush: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected file at configured path: %v", err)
	}

	fs2, err := NewFileStorage(map[string]string{"path": path})
	if err != nil {
		t.Fatalf("reload NewFileStorage: %v", err)
	}
	got, err := fs2.Get("https://example.com/a.mp4")
	if err != nil || got == nil {
		t.Fatalf("reload Get = (%v, %v), want object", got, err)
	}
}

func TestFileStorageNonJSONPathFallsBack(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.data")
	fs, err := NewFileStorage(map[string]string{"path": path})
	if err != nil {
		t.Fatalf("NewFileStorage: %v", err)
	}
	if fs.stateStore != nil {
		t.Fatal("expected fallback writer for non-.json path")
	}
	if err := fs.Update(&model.DownloadObject{URL: "https://example.com/b.mp4", Status: model.StatusPending}); err != nil {
		t.Fatalf("Update: %v", err)
	}
	if err := fs.ForceFlush(); err != nil {
		t.Fatalf("ForceFlush: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected fallback file at configured path: %v", err)
	}
	fs2, err := NewFileStorage(map[string]string{"path": path})
	if err != nil {
		t.Fatalf("reload NewFileStorage: %v", err)
	}
	got, err := fs2.Get("https://example.com/b.mp4")
	if err != nil || got == nil {
		t.Fatalf("reload Get = (%v, %v), want object", got, err)
	}
}
