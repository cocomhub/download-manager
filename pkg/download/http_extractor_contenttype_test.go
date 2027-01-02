// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"errors"
	"io"
	"testing"
)

func TestValidateContentTypeByExtension_UsesMediaVideoExt(t *testing.T) {
	okResp := &TransportResponse{Headers: map[string]string{"Content-Type": "video/x-matroska"}}
	if err := validateContentTypeByExtension("http://example.com/movie.mkv", okResp, io.Discard); err != nil {
		t.Fatalf("mkv video Content-Type should pass: %v", err)
	}
	badResp := &TransportResponse{Headers: map[string]string{"Content-Type": "text/html"}}
	if err := validateContentTypeByExtension("http://example.com/movie.mkv", badResp, io.Discard); !errors.Is(err, ErrNoTry) {
		t.Fatalf("mkv html Content-Type = %v, want ErrNoTry", err)
	}
	imgResp := &TransportResponse{Headers: map[string]string{"Content-Type": "image/jpeg"}}
	if err := validateContentTypeByExtension("http://example.com/a.jpg", imgResp, io.Discard); err != nil {
		t.Fatalf("jpg image Content-Type should pass: %v", err)
	}
}
