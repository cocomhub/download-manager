// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package remotesave

import (
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/cocomhub/download-manager/pkg/statefile"
)

// deepStatePath 保存最近一次 deep reconcile 时间；进程重启后不会把 24h 计时清零。
func (s *Service) deepStatePath() string {
	if s.opts.WorkDir == "" {
		return ""
	}
	return filepath.Join(s.opts.WorkDir, "remote_save", "deep.json")
}

func (s *Service) loadLastDeep() time.Time {
	p := s.deepStatePath()
	if p == "" {
		return time.Time{}
	}
	raw, err := statefile.New(p).Read(context.Background())
	if err != nil {
		// 兼容旧 deep.state 文件（升级前落盘）。
		legacy := filepath.Join(s.opts.WorkDir, "remote_save", "deep.state")
		raw, err = os.ReadFile(legacy)
		if err != nil {
			return time.Time{}
		}
	}
	sec, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
	if err != nil || sec <= 0 {
		return time.Time{}
	}
	return time.Unix(sec, 0)
}

func (s *Service) saveLastDeep(t time.Time) {
	p := s.deepStatePath()
	if p == "" {
		return
	}
	_ = statefile.New(p).Write(context.Background(), []byte(strconv.FormatInt(t.Unix(), 10)))
}
