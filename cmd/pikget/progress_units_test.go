// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import "testing"

func TestHumanizeUsesSizexFormat(t *testing.T) {
	cases := []struct {
		v    float64
		want string
	}{
		{0, "0 B"},
		{512, "512 B"},
		{1024, "1.0 KB"},
		{1.7 * 1024 * 1024 * 1024, "1.7 GB"},
		{1024 * 1024 * 1024 * 1024, "1.0 TB"},
	}
	for _, tc := range cases {
		if got := humanize(tc.v); got != tc.want {
			t.Fatalf("humanize(%v) = %q, want %q", tc.v, got, tc.want)
		}
	}
}

func TestHumanBlockUsesSizexByteSize(t *testing.T) {
	if got := humanBlock(1 << 20); got != "1MiB" {
		t.Fatalf("humanBlock(1MiB) = %q", got)
	}
	if got := humanBlock(512 << 10); got != "512KiB" {
		t.Fatalf("humanBlock(512KiB) = %q", got)
	}
	if got := humanBlock(1234); got != "1234" {
		t.Fatalf("humanBlock(1234) = %q", got)
	}
}
