// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"net/http"
	"testing"
)

func TestStdlibTransportUsesNetutilBase(t *testing.T) {
	tr := NewStdlibTransport()
	ht, ok := tr.client.Transport.(*http.Transport)
	if !ok {
		t.Fatalf("transport type = %T, want *http.Transport", tr.client.Transport)
	}
	if ht.TLSHandshakeTimeout <= 0 {
		t.Fatal("TLSHandshakeTimeout must be set from netutil base")
	}
	if !ht.ForceAttemptHTTP2 {
		t.Fatal("ForceAttemptHTTP2 must inherit netutil base")
	}
	if ht.Proxy != nil {
		t.Fatal("default direct transport must not read environment proxy")
	}
}
