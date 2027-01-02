// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package downloader

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestVerifyLocalFileChecksum(t *testing.T) {
	p := filepath.Join(t.TempDir(), "artifact.bin")
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	const sha = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"

	// 空 want = 无 checksum 元信息：跳过校验（不要求文件存在）。
	if err := verifyLocalFileChecksum(context.Background(), filepath.Join(t.TempDir(), "missing"), ""); err != nil {
		t.Fatalf("empty checksum should skip: %v", err)
	}
	// 大小写不敏感。
	if err := verifyLocalFileChecksum(context.Background(), p, " "+stringsUpper(sha)+" "); err != nil {
		t.Fatalf("verify matching checksum: %v", err)
	}
	if err := verifyLocalFileChecksum(context.Background(), p, "deadbeef"); err == nil {
		t.Fatal("mismatched checksum should error")
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := verifyLocalFileChecksum(ctx, p, sha); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled ctx err = %v, want context.Canceled wrapped", err)
	}
}

func stringsUpper(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'a' && b[i] <= 'z' {
			b[i] -= 'a' - 'A'
		}
	}
	return string(b)
}
