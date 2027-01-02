// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestStdlibTransportBlockPrivateIPs(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte("ok"))
	}))
	defer srv.Close()

	tr := NewStdlibTransport()
	ctx := t.Context()
	do := func() error {
		resp, err := tr.RoundTrip(ctx, &TransportRequest{URL: srv.URL, Method: http.MethodGet})
		if err != nil {
			return err
		}
		_, _ = io.Copy(io.Discard, resp.Body)
		return resp.Body.Close()
	}

	// 默认关闭：本地/内网下载可用。
	if err := do(); err != nil {
		t.Fatalf("default RoundTrip to localhost failed: %v", err)
	}

	tr.SetBlockPrivateIPs(true)
	if err := do(); err == nil || !strings.Contains(err.Error(), "ssrf protection") {
		t.Fatalf("blocked RoundTrip err = %v, want ssrf protection error", err)
	}
	req, err := http.NewRequest(http.MethodGet, "http://127.0.0.1/redirected", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tr.checkRedirect(req, nil); err == nil || !strings.Contains(err.Error(), "redirect blocked") {
		t.Fatalf("checkRedirect err = %v, want redirect blocked error", err)
	}

	tr.SetBlockPrivateIPs(false)
	if err := do(); err != nil {
		t.Fatalf("RoundTrip after disabling block failed: %v", err)
	}
}
