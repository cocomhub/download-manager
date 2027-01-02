// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/media"
	"github.com/cocomhub/sproxy/pkg/media/ffprobe"
)

// runProbe 实现 probe 子命令：调用 sproxy pkg/downloader.FFProbe 探测本地文件/URL 的分辨率。
func runProbe(args []string, stdout, stderr io.Writer) int {
	return runProbeWith(downloader.NewFFProbe(""), probeLocalKeyframes, args, stdout, stderr)
}

// keyframeProbe 探测本地 MP4 关键帧偏移（默认 sproxy pkg/media/ffprobe.KeyframeOffsets）。
type keyframeProbe func(path string) ([]int64, error)

func probeLocalKeyframes(path string) ([]int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	fi, err := f.Stat()
	if err != nil {
		return nil, err
	}
	return ffprobe.KeyframeOffsets(f, fi.Size())
}

// runProbeWith 接受可注入 MediaProber/keyframeProbe（测试用假实现，避免依赖外部 ffprobe）。
func runProbeWith(prober downloader.MediaProber, keyframes keyframeProbe, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pikget probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	timeoutSec := fs.Int("timeout", 30, "ffprobe 超时(秒)")
	keyframeFlag := fs.Bool("keyframes", false, "额外解析本地 MP4 关键帧偏移（sproxy media/ffprobe；仅本地文件）")
	fs.Usage = func() {
		fmt.Fprintf(stderr, "用法: pikget probe [flags] <本地文件|URL>\n\nFlags:\n")
		fs.PrintDefaults()
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return exitOK
		}
		return exitUsage
	}
	if fs.NArg() != 1 {
		fmt.Fprintf(stderr, "pikget probe: 需要恰好一个 <文件|URL> 参数\n")
		fs.Usage()
		return exitUsage
	}
	if prober == nil {
		fmt.Fprintf(stderr, "pikget probe: 媒体探测器不可用\n")
		return exitFail
	}
	timeout := *timeoutSec
	if timeout <= 0 {
		timeout = 30
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Duration(timeout)*time.Second)
	defer cancel()
	target := fs.Arg(0)
	res, err := prober.Probe(ctx, target)
	if err != nil {
		fmt.Fprintf(stderr, "pikget probe: %v\n", err)
		return exitFail
	}
	fmt.Fprintf(stdout, "%s\n", target)
	playable := "否"
	if media.IsPlayableVideoName(target) {
		playable = "是"
	}
	fmt.Fprintf(stdout, "  浏览器可原生播放: %s\n", playable)
	if res.Width <= 0 || res.Height <= 0 {
		fmt.Fprintf(stdout, "  分辨率: 未知（探测结果为空）\n")
		return exitOK
	}
	if label := downloader.ResolutionLabel(res.Width, res.Height); label != "" {
		fmt.Fprintf(stdout, "  分辨率: %dx%d (%s)\n", res.Width, res.Height, label)
	} else {
		fmt.Fprintf(stdout, "  分辨率: %dx%d\n", res.Width, res.Height)
	}
	if *keyframeFlag {
		if keyframes == nil {
			fmt.Fprintf(stderr, "pikget probe: 关键帧探测不可用\n")
			return exitFail
		}
		offsets, kerr := keyframes(target)
		if kerr != nil {
			fmt.Fprintf(stderr, "pikget probe: 关键帧解析失败: %v\n", kerr)
			return exitFail
		}
		first := int64(0)
		if len(offsets) > 0 {
			first = offsets[0]
		}
		fmt.Fprintf(stdout, "  关键帧: %d 个（首帧 offset %d）\n", len(offsets), first)
	}
	return exitOK
}
