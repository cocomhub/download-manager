// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package manager

import "testing"

func TestTaskGuardSingleFlight(t *testing.T) {
	m := &Manager{}
	g1 := m.processingJobs.GetOrCreate("task-1", func() any { return &taskGuard{} }).(*taskGuard)
	g2 := m.processingJobs.GetOrCreate("task-1", func() any { return &taskGuard{} }).(*taskGuard)
	if g1 != g2 {
		t.Fatal("jobreg must return the same guard for the same taskID")
	}
	if !g1.running.CompareAndSwap(false, true) {
		t.Fatal("first acquire must succeed")
	}
	if g1.running.CompareAndSwap(false, true) {
		t.Fatal("second acquire must fail while running")
	}
	if !m.taskProcessing("task-1") {
		t.Fatal("taskProcessing must report true while running")
	}
	g1.running.Store(false)
	if m.taskProcessing("task-1") {
		t.Fatal("taskProcessing must report false after release")
	}
}
