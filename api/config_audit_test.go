// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestConfigAuditEndpoint(t *testing.T) {
	srv, _ := newAPIServerWithMock(t, "mock-audit", 1, false)
	req := httptest.NewRequest(http.MethodGet, "/api/config/audit?limit=10", nil)
	rr := httptest.NewRecorder()
	srv.Router().ServeHTTP(rr, req)
	if rr.Code != http.StatusOK {
		t.Fatalf("GET /api/config/audit = %d: %s", rr.Code, rr.Body.String())
	}
	var body struct {
		Entries []json.RawMessage `json:"entries"`
	}
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil {
		t.Fatalf("decode audit response: %v", err)
	}
	if body.Entries == nil {
		t.Fatal("entries must be an array, got null")
	}
}
