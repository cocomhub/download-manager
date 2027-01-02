// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestLastDeepUsesAtomicJSONAndReadsLegacyState(t *testing.T) {
	workDir := t.TempDir()
	s := &Service{opts: Options{WorkDir: workDir}}
	want := time.Unix(1700000000, 0)
	s.saveLastDeep(want)
	if got := s.loadLastDeep(); !got.Equal(want) {
		t.Fatalf("loadLastDeep after save = %v, want %v", got, want)
	}
	newPath := filepath.Join(workDir, "remote_save", "deep.json")
	if _, err := os.Stat(newPath); err != nil {
		t.Fatalf("expected deep.json written: %v", err)
	}

	// 旧文件兼容：deep.json 不存在时读取 deep.state。
	if err := os.Remove(newPath); err != nil {
		t.Fatal(err)
	}
	legacy := filepath.Join(workDir, "remote_save", "deep.state")
	if err := os.WriteFile(legacy, []byte("1600000000"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got, wantLegacy := s.loadLastDeep(), time.Unix(1600000000, 0); !got.Equal(wantLegacy) {
		t.Fatalf("loadLastDeep legacy = %v, want %v", got, wantLegacy)
	}
}
