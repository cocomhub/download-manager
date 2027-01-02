// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

func TestSetHTTPOptionsAppliesToTransport(t *testing.T) {
	tr := NewStdlibTransport()
	tr.SetHTTPOptions(HTTPOptions{
		IdleConnTimeout:     45 * time.Second,
		MaxIdleConns:        77,
		MaxIdleConnsPerHost: 9,
		IdleBodyTimeout:     2 * time.Second,
	})
	httpTr, ok := tr.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", tr.client.Transport)
	}
	if httpTr.IdleConnTimeout != 45*time.Second || httpTr.MaxIdleConns != 77 || httpTr.MaxIdleConnsPerHost != 9 {
		t.Fatalf("options not applied: idle=%v max=%d perHost=%d",
			httpTr.IdleConnTimeout, httpTr.MaxIdleConns, httpTr.MaxIdleConnsPerHost)
	}
	if got := time.Duration(tr.idleBodyTimeout.Load()); got != 2*time.Second {
		t.Fatalf("idleBodyTimeout = %v, want 2s", got)
	}
}

func TestIdleBodyTimeoutAbortsStalledRead(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		if f, ok := w.(http.Flusher); ok {
			f.Flush()
		}
		select {
		case <-r.Context().Done():
		case <-time.After(500 * time.Millisecond):
		}
	}))
	defer srv.Close()

	tr := NewStdlibTransport()
	tr.SetHTTPOptions(HTTPOptions{IdleBodyTimeout: 80 * time.Millisecond})
	resp, err := tr.RoundTrip(t.Context(), &TransportRequest{URL: srv.URL, Method: http.MethodGet})
	if err != nil {
		t.Fatalf("RoundTrip: %v", err)
	}
	defer resp.Body.Close()

	start := time.Now()
	if _, err := io.ReadAll(resp.Body); err == nil {
		t.Fatal("expected stalled body read to fail by idle timeout")
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("idle timeout took %s, want < 2s", elapsed)
	}
}
