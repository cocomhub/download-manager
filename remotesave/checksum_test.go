// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestSHA256EqualIgnoresCaseAndSpace(t *testing.T) {
	const lower = "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad"
	if !sha256Equal(lower, "  "+stringsToUpperASCII(lower)+" ") {
		t.Fatal("expected equal checksums with case/space normalized")
	}
	if sha256Equal(lower, lower[:len(lower)-1]+"0") {
		t.Fatal("different checksums must not compare equal")
	}
}

func stringsToUpperASCII(s string) string {
	b := []byte(s)
	for i := range b {
		if b[i] >= 'a' && b[i] <= 'z' {
			b[i] -= 'a' - 'A'
		}
	}
	return string(b)
}

func TestHashFileMatchesSHA256AndHonorsContext(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "hello.txt")
	if err := os.WriteFile(p, []byte("hello"), 0o644); err != nil {
		t.Fatal(err)
	}
	got, err := hashFile(context.Background(), p)
	if err != nil {
		t.Fatalf("hashFile: %v", err)
	}
	const want = "2cf24dba5fb0a30e26e83b2ac5b9e29e1b161e5c1fa7425e73043362938b9824"
	if got != want {
		t.Fatalf("hashFile = %q, want %q", got, want)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := hashFile(ctx, p); !errors.Is(err, context.Canceled) {
		t.Fatalf("hashFile canceled ctx err = %v, want context.Canceled", err)
	}
}
