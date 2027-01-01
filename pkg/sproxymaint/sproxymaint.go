// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

// Package sproxymaint 封装 sproxy 的通用存储运维能力（事项、元数据/孤儿审计、分块修复），
// 供 download-manager 通用 API 与上层应用（如 sdserver）复用，避免各应用各自拼装 sproxy 客户端。
package sproxymaint

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	sproxyclient "github.com/cocomhub/sproxy/pkg/client"
)

const (
	defaultTimeout = 2 * time.Minute
	repairTimeout  = 10 * time.Minute
)

// ErrUnsupported 表示 sproxy 卷不支持该能力（HTTP 501）——调用方不得当作「无异常/空结果」。
var ErrUnsupported = errors.New("sproxy 不支持该能力")

// Config 是 sproxy 运维客户端连接/认证配置（复用 download-manager 顶层 sproxy 配置）。
type Config struct {
	APIURL          string
	APIToken        string
	AccessKey       string
	AccessKeySecret string
	AccessKeyID     string
	InsecureTLS     bool
	Timeout         time.Duration
}

// IssueListQuery 是事项查询条件（与 sproxy pkg/client 同契约）。
type IssueListQuery = sproxyclient.IssueListQuery

// IssueListResponse 是事项列表响应（与 sproxy pkg/client 同契约）。
type IssueListResponse = sproxyclient.IssueListResponse

// IssueItem 是单条待处理事项（与 sproxy pkg/client 同契约）。
type IssueItem = sproxyclient.IssueItem

// ChunkRepairRequest 是只修复缺失分块的请求（与 sproxy pkg/client 同契约）。
type ChunkRepairRequest = sproxyclient.ChunkRepairRequest

// ChunkRepairReport 是分块修复报告（与 sproxy pkg/client 同契约）。
type ChunkRepairReport = sproxyclient.ChunkRepairReport

// RawResult 是异步审计端点的原始 JSON 响应与上游状态码（200 完成 / 202 进行中）。
type RawResult struct {
	StatusCode int
	Body       json.RawMessage
}

type client interface {
	ListIssues(ctx context.Context, q sproxyclient.IssueListQuery) (*sproxyclient.IssueListResponse, error)
	ResolveIssue(ctx context.Context, id, note string) error
	ReopenIssue(ctx context.Context, id string, force bool) error
	VolumeMetaAudit(ctx context.Context, volume string, refresh bool) ([]byte, int, error)
	VolumeOrphans(ctx context.Context, volume string, refresh bool) ([]byte, int, error)
	RepairChunks(ctx context.Context, volName string, req sproxyclient.ChunkRepairRequest) (sproxyclient.ChunkRepairReport, error)
}

// Service 是 sproxy 通用运维能力门面。
type Service struct {
	client  client
	timeout time.Duration
}

// New 按配置构造真实 sproxy 客户端（SproxySig 三件套优先，否则 Bearer token）。
func New(cfg Config) (*Service, error) {
	base := strings.TrimRight(strings.TrimSpace(cfg.APIURL), "/")
	base = strings.TrimSuffix(base, "/api/cloud/download")
	base = strings.TrimRight(base, "/")
	if base == "" {
		return nil, fmt.Errorf("sproxy.api_url 未配置")
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	opts := []sproxyclient.Option{
		sproxyclient.WithTimeout(repairTimeout),
	}
	switch {
	case cfg.AccessKey != "" && cfg.AccessKeySecret != "" && cfg.AccessKeyID != "":
		opts = append(opts, sproxyclient.WithAccessKey(cfg.AccessKey, cfg.AccessKeySecret), sproxyclient.WithAccessKeyID(cfg.AccessKeyID))
	case cfg.AccessKey != "" || cfg.AccessKeySecret != "" || cfg.AccessKeyID != "":
		return nil, fmt.Errorf("sproxy SproxySig 三件套必须同时配置（access_key/access_key_secret/access_key_id）")
	case cfg.APIToken != "":
		opts = append(opts, sproxyclient.WithBearerToken(cfg.APIToken))
	default:
		return nil, fmt.Errorf("sproxy 未配置任何认证凭据")
	}
	if cfg.InsecureTLS {
		opts = append(opts, sproxyclient.WithInsecureTLS())
	}
	return &Service{client: sproxyclient.NewFileClient(base, opts...), timeout: timeout}, nil
}

// newWithClient 供单测注入 fake 客户端（不触网）。
func newWithClient(c client, timeout time.Duration) *Service {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return &Service{client: c, timeout: timeout}
}

func (s *Service) callContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	return context.WithTimeout(ctx, timeout)
}

// ListIssues 列出来自 sproxy 的待处理事项（按 status/kind/volume 过滤）。
func (s *Service) ListIssues(ctx context.Context, q IssueListQuery) (*IssueListResponse, error) {
	if s == nil || s.client == nil {
		return nil, fmt.Errorf("sproxy 运维客户端未装配")
	}
	callCtx, cancel := s.callContext(ctx, s.timeout)
	defer cancel()
	res, err := s.client.ListIssues(callCtx, q)
	if err != nil {
		return nil, fmt.Errorf("查询 sproxy 事项失败: %w", err)
	}
	if res == nil {
		return nil, fmt.Errorf("查询 sproxy 事项返回空结果")
	}
	return res, nil
}

// ResolveIssue 人工标记事项已解决（note 必填，供审计追溯）。
func (s *Service) ResolveIssue(ctx context.Context, id, note string) error {
	id = strings.TrimSpace(id)
	note = strings.TrimSpace(note)
	if id == "" {
		return fmt.Errorf("缺少事项 id")
	}
	if note == "" {
		return fmt.Errorf("缺少 note（需填写人工处置说明供审计）")
	}
	if s == nil || s.client == nil {
		return fmt.Errorf("sproxy 运维客户端未装配")
	}
	callCtx, cancel := s.callContext(ctx, s.timeout)
	defer cancel()
	if err := s.client.ResolveIssue(callCtx, id, note); err != nil {
		return fmt.Errorf("标记 sproxy 事项已解决失败: %w", err)
	}
	return nil
}

// ReopenIssue 将事项重新排队（force=true 清除过期 retryable=false 标记）。
func (s *Service) ReopenIssue(ctx context.Context, id string, force bool) error {
	id = strings.TrimSpace(id)
	if id == "" {
		return fmt.Errorf("缺少事项 id")
	}
	if s == nil || s.client == nil {
		return fmt.Errorf("sproxy 运维客户端未装配")
	}
	callCtx, cancel := s.callContext(ctx, s.timeout)
	defer cancel()
	if err := s.client.ReopenIssue(callCtx, id, force); err != nil {
		return fmt.Errorf("重排 sproxy 事项失败: %w", err)
	}
	return nil
}

func (s *Service) audit(ctx context.Context, volume, label string, refresh bool, call func(context.Context, string, bool) ([]byte, int, error)) (RawResult, error) {
	volume = strings.TrimSpace(volume)
	if volume == "" {
		return RawResult{}, fmt.Errorf("缺少卷名 volume")
	}
	if s == nil || s.client == nil {
		return RawResult{}, fmt.Errorf("sproxy 运维客户端未装配")
	}
	callCtx, cancel := s.callContext(ctx, s.timeout)
	defer cancel()
	body, code, err := call(callCtx, volume, refresh)
	if err != nil {
		return RawResult{StatusCode: code}, fmt.Errorf("%s失败: %w", label, err)
	}
	if code == http.StatusNotImplemented {
		return RawResult{StatusCode: code}, ErrUnsupported
	}
	if code != http.StatusOK && code != http.StatusAccepted {
		return RawResult{StatusCode: code}, fmt.Errorf("%s失败（HTTP %d）", label, code)
	}
	if len(body) == 0 {
		body = []byte("null")
	}
	if !json.Valid(body) {
		return RawResult{StatusCode: code}, fmt.Errorf("%s响应不是有效 JSON", label)
	}
	return RawResult{StatusCode: code, Body: json.RawMessage(append([]byte(nil), body...))}, nil
}

// MetaAudit 触发/查询卷元数据审计（refresh=true 强制重跑；202=进行中，200=完成，501=不支持）。
func (s *Service) MetaAudit(ctx context.Context, volume string, refresh bool) (RawResult, error) {
	return s.audit(ctx, volume, "sproxy 元数据审计", refresh, func(ctx context.Context, v string, r bool) ([]byte, int, error) {
		return s.client.VolumeMetaAudit(ctx, v, r)
	})
}

// Orphans 触发/查询卷孤儿分块审计（refresh=true 强制重跑；202=进行中，200=完成，501=不支持）。
func (s *Service) Orphans(ctx context.Context, volume string, refresh bool) (RawResult, error) {
	return s.audit(ctx, volume, "sproxy 孤儿审计", refresh, func(ctx context.Context, v string, r bool) ([]byte, int, error) {
		return s.client.VolumeOrphans(ctx, v, r)
	})
}

// RepairChunks 只修复缺失数据分块（支持源文件/parity/卷内副本等 sproxy 侧策略；dry_run 仅预演）。
func (s *Service) RepairChunks(ctx context.Context, volume string, req ChunkRepairRequest) (ChunkRepairReport, error) {
	volume = strings.TrimSpace(volume)
	if volume == "" {
		return ChunkRepairReport{}, fmt.Errorf("缺少卷名 volume")
	}
	if s == nil || s.client == nil {
		return ChunkRepairReport{}, fmt.Errorf("sproxy 运维客户端未装配")
	}
	timeout := max(s.timeout, repairTimeout)
	callCtx, cancel := s.callContext(ctx, timeout)
	defer cancel()
	rep, err := s.client.RepairChunks(callCtx, volume, req)
	if err != nil {
		if errors.Is(err, sproxyclient.ErrUnsupported) {
			return ChunkRepairReport{}, ErrUnsupported
		}
		return ChunkRepairReport{}, fmt.Errorf("修复 sproxy 缺失分块失败: %w", err)
	}
	return rep, nil
}
