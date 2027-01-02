// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestRuntimeFeaturesExposeMediaFFprobe(t *testing.T) {
	srv, _ := newAPIServerWithMock(t, "mock-media", 1, false)
	req := httptest.NewRequest(http.MethodGet, "/api/runtime", nil)
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/runtime = %d: %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Features map[string]bool `json:"features"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode runtime: %v", err)
	}
	if _, ok := body.Features["media_ffprobe"]; !ok {
		t.Fatalf("features missing media_ffprobe: %v", body.Features)
	}
}
