// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import "testing"

func TestMd5SkipPatternsIgnoreInvalidKeepsValid(t *testing.T) {
	ex := NewHTTPExtractorWithConfig(1, "TestUA", t.TempDir(), "")
	ex.SetMd5SkipPatterns([]string{`[invalid`, `cover\.jpg$`})
	if !ex.matchMd5Skip("http://example.com/cover.jpg") {
		t.Fatal("valid pattern should still match after skipping invalid one")
	}
	if ex.matchMd5Skip("http://example.com/other.png") {
		t.Fatal("unmatched URL must not match")
	}
}
