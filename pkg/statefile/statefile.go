// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package statefile 把任意 JSON 状态文件路径映射到 sproxy pkg/state 的 LocalStateStore，
// 在保持原文件路径/格式不变的前提下复用其原子落盘实现（同目录 tmp + fsync + close +
// 有界 rename 重试 + 失败清理）。路径不满足映射条件时回退内置的同类原子写实现。
package statefile

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/cocomhub/sproxy/pkg/pipe"
	"github.com/cocomhub/sproxy/pkg/state"
)

const (
	renameAttempts = 5
	renameBackoff  = 20 * time.Millisecond
)

// Store 绑定一个 JSON 状态文件路径。
type Store struct {
	path  string
	local *state.LocalStateStore
	key   string
}

// New 构造 Store；若路径可映射为 <root>/<type>/<name>.json 且 key 校验通过则启用
// sproxy state.LocalStateStore，否则仅使用原子文件写回退。
func New(path string) *Store {
	s := &Store{path: path}
	if local, key, ok := mapPath(path); ok {
		s.local, s.key = local, key
	}
	return s
}

// Atomic 报告是否使用 sproxy pkg/state 实现（用于测试/诊断）。
func (s *Store) Atomic() bool { return s != nil && s.local != nil }

// Path 返回绑定的文件路径。
func (s *Store) Path() string {
	if s == nil {
		return ""
	}
	return s.path
}

// Read 读取文件内容；不存在返回 os.ErrNotExist（兼容 os.IsNotExist）。
func (s *Store) Read(ctx context.Context) ([]byte, error) {
	if s == nil {
		return nil, os.ErrNotExist
	}
	if s.local != nil {
		data, err := s.local.Get(ctx, s.key)
		if err != nil {
			if errors.Is(err, state.ErrKeyNotFound) {
				return nil, os.ErrNotExist
			}
			return nil, err
		}
		return data, nil
	}
	return os.ReadFile(s.path)
}

// Write 原子写入文件；路径符合映射时委托 LocalStateStore.Put，否则用本地
// tmp+fsync+close+rename 重试实现（失败清理临时文件，目标保持原样）。
func (s *Store) Write(ctx context.Context, data []byte) error {
	if s == nil {
		return fmt.Errorf("statefile: nil store")
	}
	if s.local != nil {
		return s.local.Put(ctx, s.key, data)
	}
	return writeAtomicFallback(ctx, s.path, data)
}

func mapPath(path string) (*state.LocalStateStore, string, bool) {
	if path == "" {
		return nil, "", false
	}
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, "", false
	}
	base := filepath.Base(abs)
	if filepath.Ext(base) != ".json" {
		return nil, "", false
	}
	dir := filepath.Dir(abs)
	root := filepath.Dir(dir)
	typeSeg := filepath.Base(dir)
	name := strings.TrimSuffix(base, ".json")
	if typeSeg == "" || typeSeg == "." || typeSeg == string(filepath.Separator) || name == "" {
		return nil, "", false
	}
	key := typeSeg + "/" + name
	if err := state.ValidateKey(key); err != nil {
		return nil, "", false
	}
	return state.NewLocalStateStore(root, nil), key, true
}

func writeAtomicFallback(ctx context.Context, path string, data []byte) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("statefile: 创建目录失败: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "."+filepath.Base(path)+".tmp*")
	if err != nil {
		return fmt.Errorf("statefile: 创建临时文件失败: %w", err)
	}
	tmpName := tmp.Name()
	defer func() { _ = os.Remove(tmpName) }()
	if err := tmp.Chmod(0o644); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("statefile: 设置权限失败: %w", err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("statefile: 写临时文件失败: %w", err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("statefile: fsync 失败: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("statefile: 关闭临时文件失败: %w", err)
	}
	var lastErr error
	for i := range renameAttempts {
		if lastErr = os.Rename(tmpName, path); lastErr == nil {
			return nil
		}
		if i < renameAttempts-1 {
			if ctx != nil {
				if werr := pipe.Sleep(ctx, renameBackoff); werr != nil {
					return werr
				}
			} else {
				time.Sleep(renameBackoff)
			}
		}
	}
	return fmt.Errorf("statefile: 原子替换失败(%d 次): %w", renameAttempts, lastErr)
}
