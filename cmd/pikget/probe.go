// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"time"

	"github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/media"
)

// runProbe 实现 probe 子命令：调用 sproxy pkg/downloader.FFProbe 探测本地文件/URL 的分辨率。
func runProbe(args []string, stdout, stderr io.Writer) int {
	return runProbeWith(downloader.NewFFProbe(""), args, stdout, stderr)
}

// runProbeWith 接受可注入 MediaProber（测试用假实现，避免测试依赖 ffprobe 可执行文件）。
func runProbeWith(prober downloader.MediaProber, args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pikget probe", flag.ContinueOnError)
	fs.SetOutput(stderr)
	timeoutSec := fs.Int("timeout", 30, "ffprobe 超时(秒)")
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
	return exitOK
}
