// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package downloader

import (
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/cocomhub/sproxy/pkg/httpc"
)

func TestResolvePikPakShareURLUsesPreparedRequest(t *testing.T) {
	var gotUA string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotUA = r.Header.Get("User-Agent")
		if r.URL.Path == "/s/start" {
			http.Redirect(w, r, "/s/final", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	d := &GopeedDownloader{httpClient: httpc.NewHTTPClient(httpc.Options{})}
	got, err := d.resolvePikPakShareURL(srv.URL + "/s/start")
	if err != nil {
		t.Fatalf("resolvePikPakShareURL: %v", err)
	}
	if want := srv.URL + "/s/final"; got != want {
		t.Fatalf("resolved = %q, want %q", got, want)
	}
	if gotUA != "Mozilla/5.0" {
		t.Fatalf("User-Agent = %q, want Mozilla/5.0 (prepared request must be used)", gotUA)
	}
}
