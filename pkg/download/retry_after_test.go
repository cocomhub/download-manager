// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"errors"
	"net/http"
	"testing"
	"time"

	sproxydownloader "github.com/cocomhub/sproxy/pkg/downloader"
)

func TestRetryAfterFromHeaders(t *testing.T) {
	if got := retryAfterFromHeaders(map[string]string{"Retry-After": "7"}); got != 7*time.Second {
		t.Fatalf("seconds Retry-After = %v, want 7s", got)
	}
	date := time.Now().Add(5 * time.Second).UTC().Format(http.TimeFormat)
	if got := retryAfterFromHeaders(map[string]string{"retry-after": date}); got <= 0 || got > 6*time.Second {
		t.Fatalf("date Retry-After = %v, want (0,6s]", got)
	}
	if got := retryAfterFromHeaders(map[string]string{"Retry-After": "not-a-date"}); got != 0 {
		t.Fatalf("invalid Retry-After = %v, want 0", got)
	}
	if got := retryAfterFromHeaders(nil); got != 0 {
		t.Fatalf("nil headers Retry-After = %v, want 0", got)
	}
}

func TestHandleHTTPResponseStatusRetryAfterClassification(t *testing.T) {
	cases := []struct {
		name       string
		status     int
		headers    map[string]string
		wantRetry  time.Duration
		wantNoTry  bool
		wantErrMsg bool
	}{
		{name: "429", status: http.StatusTooManyRequests, headers: map[string]string{"Retry-After": "3"}, wantRetry: 3 * time.Second, wantErrMsg: true},
		{name: "503", status: http.StatusServiceUnavailable, headers: map[string]string{"Retry-After": "5"}, wantRetry: 5 * time.Second, wantErrMsg: true},
		{name: "400", status: http.StatusBadRequest, wantErrMsg: true},
		{name: "404", status: http.StatusNotFound, wantNoTry: true, wantErrMsg: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := &Request{}
			handled, success, err := handleHTTPResponseStatus(&TransportResponse{StatusCode: tc.status, Headers: tc.headers}, nil, req, "")
			if !handled || success {
				t.Fatalf("handled=%v success=%v, want handled=true success=false", handled, success)
			}
			if err == nil {
				t.Fatal("expected error")
			}
			if errors.Is(err, ErrNoTry) != tc.wantNoTry {
				t.Fatalf("IsNoTry=%v, want %v (err=%v)", errors.Is(err, ErrNoTry), tc.wantNoTry, err)
			}
			if got := sproxydownloader.RetryAfterOf(err); got != tc.wantRetry {
				t.Fatalf("RetryAfterOf=%v, want %v", got, tc.wantRetry)
			}
			if tc.wantErrMsg && !errors.Is(err, errHTTPStatus) && !tc.wantNoTry {
				t.Fatalf("err should wrap errHTTPStatus: %v", err)
			}
		})
	}
}

func TestRetryDelayHonorsRetryAfterAndCap(t *testing.T) {
	if got := retryDelay(2, nil); got != 2*time.Second {
		t.Fatalf("default retryDelay = %v, want 2s", got)
	}
	re := &sproxydownloader.RetryableError{Err: errors.New("busy"), RetryAfter: 7 * time.Second}
	if got := retryDelay(2, re); got != 7*time.Second {
		t.Fatalf("Retry-After retryDelay = %v, want 7s", got)
	}
	re.RetryAfter = time.Hour
	if got := retryDelay(1, re); got != maxRetryAfterWait {
		t.Fatalf("capped retryDelay = %v, want %v", got, maxRetryAfterWait)
	}
}

func TestValidatePartialContentRange(t *testing.T) {
	cases := []struct {
		name    string
		headers map[string]string
		start   int64
		wantErr bool
	}{
		{name: "valid", headers: map[string]string{"Content-Range": "bytes 5-9/10"}, start: 5},
		{name: "valid wildcard total", headers: map[string]string{"Content-Range": "bytes 5-9/*"}, start: 5},
		{name: "wrong start", headers: map[string]string{"Content-Range": "bytes 1-9/10"}, start: 5, wantErr: true},
		{name: "missing", headers: map[string]string{}, start: 5, wantErr: true},
		{name: "bad total", headers: map[string]string{"Content-Range": "bytes 5-9/9"}, start: 5, wantErr: true},
		{name: "bad range order", headers: map[string]string{"Content-Range": "bytes 9-5/10"}, start: 5, wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := validatePartialContentRange(tc.headers, tc.start)
			if (err != nil) != tc.wantErr {
				t.Fatalf("err=%v, wantErr=%v", err, tc.wantErr)
			}
		})
	}
}
