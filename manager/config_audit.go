// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"errors"
	"log/slog"
	"os"
	"path/filepath"
	"time"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/sproxy/pkg/audit"
	"github.com/cocomhub/sproxy/pkg/checksum"
)

const (
	configAuditScope    = audit.ScopeID("dm.config")
	configAuditFileName = "config.audit.log"
)

type configAuditEntry struct {
	Action string
	Actor  string
	Object string
	Detail string
	Meta   map[string]any
}

func configAuditDir() string {
	return filepath.Join(config.GetWorkDir(), "audit")
}

// fileSHA256 计算文件 SHA-256（失败返回空串）。用于配置备份审计摘要。
func fileSHA256(path string) string {
	f, err := os.Open(path)
	if err != nil {
		return ""
	}
	defer f.Close()
	sum, err := checksum.Reader(f)
	if err != nil {
		return ""
	}
	return sum
}

func newConfigAuditJournal(dir string) (*audit.FileJournal, error) {
	return audit.NewFileJournal(audit.FileJournalConfig{
		Dir:           dir,
		Layout:        audit.LayoutGlobal,
		Scope:         configAuditScope,
		SyncMode:      audit.SyncAlways,
		MaxSize:       4 << 20,
		MaxArchives:   3,
		MaxTotalBytes: 16 << 20,
		GlobalName:    configAuditFileName,
		Logger:        slog.Default(),
	})
}

// appendConfigAudit 把一次配置变更写入 sproxy pkg/audit 文件日志（best-effort）。
func appendConfigAudit(dir string, e configAuditEntry) error {
	j, err := newConfigAuditJournal(dir)
	if err != nil {
		return err
	}
	defer j.Close()
	if e.Action == "" {
		e.Action = "config.update"
	}
	if e.Actor == "" {
		e.Actor = "system"
	}
	return j.Append(audit.Entry{
		Scope:   configAuditScope,
		Seq:     uint64(time.Now().UnixNano()),
		Kind:    audit.KindEvent,
		Action:  e.Action,
		Actor:   e.Actor,
		ObjType: "config",
		Object:  e.Object,
		Result:  audit.ResultSuccess,
		Detail:  e.Detail,
		TS:      time.Now().UTC(),
		Meta:    e.Meta,
	})
}

// readConfigAudit 读取配置变更审计（目录不存在视为无记录，不创建目录）。
func readConfigAudit(dir string, filter audit.EntryFilter) ([]audit.Entry, error) {
	if _, err := os.Stat(dir); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return []audit.Entry{}, nil
		}
		return nil, err
	}
	j, err := newConfigAuditJournal(dir)
	if err != nil {
		return nil, err
	}
	defer j.Close()
	if filter.Scope == "" {
		filter.Scope = configAuditScope
	}
	return j.Read(filter)
}

// ListConfigAudit 返回最近的配置变更审计条目。
func (m *Manager) ListConfigAudit(action string, limit int) ([]audit.Entry, error) {
	if limit <= 0 {
		limit = 100
	}
	if limit > 500 {
		limit = 500
	}
	entries, err := readConfigAudit(configAuditDir(), audit.EntryFilter{
		Scope:  configAuditScope,
		Action: action,
		Limit:  limit,
	})
	if err != nil {
		return nil, err
	}
	return entries, nil
}
