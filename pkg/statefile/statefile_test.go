// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package statefile

import (
	"context"
	"os"
	"path/filepath"
	"testing"
)

func TestStoreJSONPathUsesSproxyStateAndKeepsPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "status.json")
	store := New(path)
	if !store.Atomic() {
		t.Fatal("expected .json path to use sproxy state.LocalStateStore")
	}
	if _, err := store.Read(context.Background()); !os.IsNotExist(err) {
		t.Fatalf("missing file read err = %v, want os.ErrNotExist", err)
	}
	if err := store.Write(context.Background(), []byte("v1")); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatalf("expected original path written: %v", err)
	}
	got, err := New(path).Read(context.Background())
	if err != nil || string(got) != "v1" {
		t.Fatalf("Read = (%q, %v), want v1", got, err)
	}
	if err := store.Write(context.Background(), []byte("v2")); err != nil {
		t.Fatalf("Write update: %v", err)
	}
	got, err = New(path).Read(context.Background())
	if err != nil || string(got) != "v2" {
		t.Fatalf("Read after update = (%q, %v), want v2", got, err)
	}
}

func TestStoreNonJSONFallsBackToAtomicWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "status.data")
	store := New(path)
	if store.Atomic() {
		t.Fatal("expected non-.json path to use fallback writer")
	}
	if _, err := store.Read(context.Background()); !os.IsNotExist(err) {
		t.Fatalf("missing file read err = %v, want os.ErrNotExist", err)
	}
	if err := store.Write(context.Background(), []byte("legacy")); err != nil {
		t.Fatalf("Write fallback: %v", err)
	}
	got, err := store.Read(context.Background())
	if err != nil || string(got) != "legacy" {
		t.Fatalf("Read fallback = (%q, %v), want legacy", got, err)
	}
}
