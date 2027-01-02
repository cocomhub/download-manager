// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestParseBandwidthLimit(t *testing.T) {
	cases := []struct {
		in   string
		want int64
	}{
		{"", 0},
		{"5MiB/s", 5 << 20},
		{"500KB/s", 500 * 1000},
		{"2MB", 2 * 1000 * 1000},
	}
	for _, tc := range cases {
		got, err := ParseBandwidthLimit(tc.in)
		if err != nil {
			t.Fatalf("ParseBandwidthLimit(%q): %v", tc.in, err)
		}
		if got != tc.want {
			t.Fatalf("ParseBandwidthLimit(%q) = %d, want %d", tc.in, got, tc.want)
		}
	}
	if _, err := ParseBandwidthLimit("not-a-size"); err == nil {
		t.Fatal("invalid bandwidth_limit must error")
	}
}

func TestStdlibTransportBandwidthLimitDelaysBody(t *testing.T) {
	body := bytes.Repeat([]byte("x"), 12000)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write(body)
	}))
	defer srv.Close()

	tr := NewStdlibTransport()
	tr.SetBandwidthLimit(10000) // 初始 10KB 令牌；读 12KB 需额外等待约 0.2s
	resp, err := tr.RoundTrip(context.Background(), &TransportRequest{URL: srv.URL})
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()
	start := time.Now()
	got, err := io.ReadAll(resp.Body)
	if err != nil {
		t.Fatalf("ReadAll: %v", err)
	}
	if !bytes.Equal(got, body) {
		t.Fatalf("body mismatch: got %d bytes", len(got))
	}
	if elapsed := time.Since(start); elapsed < 80*time.Millisecond {
		t.Fatalf("bandwidth limit did not delay read: elapsed=%v", elapsed)
	}
}
