// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"path/filepath"
	"testing"
)

func TestStaticProxySelector_CachePathSanitizesDomain(t *testing.T) {
	s := NewStaticProxySelector(nil)
	dir := t.TempDir()
	s.WithCache(dir, 3600)

	cases := map[string]string{
		"example.com":    "example.com",
		"127.0.0.1:8080": "127.0.0.1_8080",
		"..":             "_",
		".":              "_",
		"":               "_",
	}
	for domain, wantBase := range cases {
		got := s.cachePathForDomain(domain)
		if filepath.Dir(got) != dir {
			t.Fatalf("domain %q: cache path %q escaped cache dir %q", domain, got, dir)
		}
		if base := filepath.Base(got); base != wantBase {
			t.Fatalf("domain %q: cache file base = %q, want %q", domain, base, wantBase)
		}
	}
}
