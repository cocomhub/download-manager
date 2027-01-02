// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/cocomhub/sproxy/pkg/downloader"
)

type fakeMediaProber struct {
	res   downloader.ProbeResult
	err   error
	calls int
}

func (f *fakeMediaProber) Probe(_ context.Context, _ string) (downloader.ProbeResult, error) {
	f.calls++
	return f.res, f.err
}

func TestRunProbeSuccess(t *testing.T) {
	var out, errb bytes.Buffer
	p := &fakeMediaProber{res: downloader.ProbeResult{Width: 1920, Height: 1080}}
	code := runProbeWith(p, nil, []string{"movie.mp4"}, &out, &errb)
	if code != exitOK {
		t.Fatalf("code = %d, stderr=%s", code, errb.String())
	}
	if p.calls != 1 {
		t.Fatalf("probe calls = %d, want 1", p.calls)
	}
	s := out.String()
	if !strings.Contains(s, "1920x1080") || !strings.Contains(s, "1080p") {
		t.Fatalf("output missing resolution: %q", s)
	}
	if !strings.Contains(s, "浏览器可原生播放: 是") {
		t.Fatalf("output missing playable hint: %q", s)
	}
}

func TestRunProbeFailure(t *testing.T) {
	var out, errb bytes.Buffer
	p := &fakeMediaProber{err: errors.New("ffprobe: no video stream")}
	code := runProbeWith(p, nil, []string{"movie.mp4"}, &out, &errb)
	if code != exitFail {
		t.Fatalf("code = %d, want %d", code, exitFail)
	}
	if !strings.Contains(errb.String(), "no video stream") {
		t.Fatalf("stderr = %q", errb.String())
	}
}

func TestRunProbeUsage(t *testing.T) {
	var out, errb bytes.Buffer
	if code := runProbeWith(&fakeMediaProber{}, nil, nil, &out, &errb); code != exitUsage {
		t.Fatalf("no args code = %d, want %d", code, exitUsage)
	}
	if code := runProbeWith(&fakeMediaProber{}, nil, []string{"a.mp4", "b.mp4"}, &out, &errb); code != exitUsage {
		t.Fatalf("two args code = %d, want %d", code, exitUsage)
	}
}

func TestRunProbeKeyframes(t *testing.T) {
	var out, errb bytes.Buffer
	p := &fakeMediaProber{res: downloader.ProbeResult{Width: 1280, Height: 720}}
	kf := func(string) ([]int64, error) { return []int64{0, 4096, 8192}, nil }
	code := runProbeWith(p, kf, []string{"--keyframes", "movie.mp4"}, &out, &errb)
	if code != exitOK {
		t.Fatalf("code = %d, stderr=%s", code, errb.String())
	}
	s := out.String()
	if !strings.Contains(s, "关键帧: 3 个") || !strings.Contains(s, "首帧 offset 0") {
		t.Fatalf("output missing keyframes: %q", s)
	}
}

func TestRunProbeKeyframesFailure(t *testing.T) {
	var out, errb bytes.Buffer
	p := &fakeMediaProber{res: downloader.ProbeResult{Width: 1280, Height: 720}}
	kf := func(string) ([]int64, error) { return nil, errors.New("not mp4") }
	code := runProbeWith(p, kf, []string{"--keyframes", "movie.mp4"}, &out, &errb)
	if code != exitFail {
		t.Fatalf("code = %d, want %d", code, exitFail)
	}
	if !strings.Contains(errb.String(), "not mp4") {
		t.Fatalf("stderr = %q", errb.String())
	}
}
