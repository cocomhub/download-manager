// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestStopAwareContextCancelsOnStop(t *testing.T) {
	m := &Manager{stopChan: make(chan struct{})}
	ctx, cancel := m.stopAwareContext(context.Background())
	defer cancel()

	close(m.stopChan)
	select {
	case <-ctx.Done():
		if !errors.Is(ctx.Err(), context.Canceled) {
			t.Fatalf("ctx.Err() = %v, want context.Canceled", ctx.Err())
		}
	case <-time.After(time.Second):
		t.Fatal("stopAwareContext did not cancel after stopChan closed")
	}
}

func TestStopAwareContextParentCancelAndNilChannel(t *testing.T) {
	m := &Manager{}
	ctx, cancel := m.stopAwareContext(context.Background())
	if err := ctx.Err(); err != nil {
		t.Fatalf("new ctx already canceled: %v", err)
	}
	cancel()
	if !errors.Is(ctx.Err(), context.Canceled) {
		t.Fatalf("ctx.Err() after cancel = %v, want context.Canceled", ctx.Err())
	}

	parent, parentCancel := context.WithCancel(context.Background())
	child, childCancel := (&Manager{stopChan: make(chan struct{})}).stopAwareContext(parent)
	defer childCancel()
	parentCancel()
	select {
	case <-child.Done():
	case <-time.After(time.Second):
		t.Fatal("stopAwareContext did not propagate parent cancel")
	}
}
