// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"context"
	"io"
	"os"
	"strings"

	"github.com/cocomhub/sproxy/pkg/checksum"
)

// sha256Equal 常量时间比较两个 SHA-256 十六进制摘要（忽略首尾空白与大小写）。
// 复用 sproxy pkg/checksum.Equal 作为唯一比较实现，避免各文件各写一份 EqualFold。
func sha256Equal(a, b string) bool {
	return checksum.Equal(strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b)))
}

// ctxFileReader 在每次读取前检查 context，让 checksum.Reader（sproxy pkg/checksum）
// 也能在取消/超时时及时中止。
type ctxFileReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxFileReader) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(p)
}

// hashFile 计算文件 SHA-256（复用 sproxy pkg/checksum.Reader），支持 ctx 取消。
func hashFile(ctx context.Context, p string) (string, error) {
	if ctx == nil {
		ctx = context.Background()
	}
	f, err := os.Open(p)
	if err != nil {
		return "", err
	}
	defer f.Close()
	return checksum.Reader(ctxFileReader{ctx: ctx, r: f})
}
