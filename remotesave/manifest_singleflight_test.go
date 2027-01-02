// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"log/slog"
	"sync"
	"testing"
)

func TestServiceManifestConcurrentSingleSlot(t *testing.T) {
	s := &Service{opts: Options{WorkDir: t.TempDir(), Logger: slog.Default()}}
	const n = 16
	ptrs := make([]*Manifest, n)
	var wg sync.WaitGroup
	for i := range n {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			ptrs[i] = s.manifest("task-1")
		}(i)
	}
	wg.Wait()
	for i := 1; i < n; i++ {
		if ptrs[i] != ptrs[0] {
			t.Fatalf("concurrent manifest() returned different instances")
		}
	}
	if _, ok := s.manifestIDs.Load("task-1"); !ok {
		t.Fatal("manifestIDs not recorded")
	}
}
