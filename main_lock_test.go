// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"errors"
	"testing"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/sproxy/pkg/leader"
)

func TestAcquireLockSingleInstance(t *testing.T) {
	lockPath := t.TempDir() + "/dm.lock"
	cfg := &config.Config{}
	cfg.Server.LockFile = lockPath

	first, err := acquireLock(cfg)
	if err != nil {
		t.Fatalf("first acquireLock: %v", err)
	}
	second, err := acquireLock(cfg)
	if err == nil {
		_ = second.Release()
		t.Fatal("second acquireLock must fail while first holds lock")
	}
	if !errors.Is(err, leader.ErrFileLockBusy) {
		t.Fatalf("second error = %v, want ErrFileLockBusy", err)
	}
	if err := first.Release(); err != nil {
		t.Fatalf("release first: %v", err)
	}
	third, err := acquireLock(cfg)
	if err != nil {
		t.Fatalf("acquire after release: %v", err)
	}
	_ = third.Release()
}

func TestAcquireLockUsesUILockFileInUIMode(t *testing.T) {
	dir := t.TempDir()
	cfg := &config.Config{}
	cfg.Server.LockFile = dir + "/full.lock"
	cfg.Server.UIOnlyLockFile = dir + "/ui.lock"
	cfg.Runtime.Mode = config.RunModeUI

	fl, err := acquireLock(cfg)
	if err != nil {
		t.Fatalf("acquireLock: %v", err)
	}
	defer fl.Release()
	if fl.Path() != cfg.Server.UIOnlyLockFile {
		t.Fatalf("lock path = %q, want %q", fl.Path(), cfg.Server.UIOnlyLockFile)
	}
}
