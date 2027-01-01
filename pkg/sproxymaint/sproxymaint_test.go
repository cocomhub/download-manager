// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package sproxymaint

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	sproxyclient "github.com/cocomhub/sproxy/pkg/client"
)

type fakeClient struct {
	issuesQuery sproxyclient.IssueListQuery
	issuesRes   *sproxyclient.IssueListResponse
	issuesErr   error

	resolveID, resolveNote string
	resolveErr             error

	reopenID    string
	reopenForce bool
	reopenErr   error

	metaVolume  string
	metaRefresh bool
	metaBody    []byte
	metaCode    int
	metaErr     error

	orphansVolume  string
	orphansRefresh bool
	orphansBody    []byte
	orphansCode    int
	orphansErr     error

	repairVolume string
	repairReq    sproxyclient.ChunkRepairRequest
	repairReport sproxyclient.ChunkRepairReport
	repairErr    error
}

func (f *fakeClient) ListIssues(_ context.Context, q sproxyclient.IssueListQuery) (*sproxyclient.IssueListResponse, error) {
	f.issuesQuery = q
	return f.issuesRes, f.issuesErr
}

func (f *fakeClient) ResolveIssue(_ context.Context, id, note string) error {
	f.resolveID, f.resolveNote = id, note
	return f.resolveErr
}

func (f *fakeClient) ReopenIssue(_ context.Context, id string, force bool) error {
	f.reopenID, f.reopenForce = id, force
	return f.reopenErr
}

func (f *fakeClient) VolumeMetaAudit(_ context.Context, volume string, refresh bool) ([]byte, int, error) {
	f.metaVolume, f.metaRefresh = volume, refresh
	return f.metaBody, f.metaCode, f.metaErr
}

func (f *fakeClient) VolumeOrphans(_ context.Context, volume string, refresh bool) ([]byte, int, error) {
	f.orphansVolume, f.orphansRefresh = volume, refresh
	return f.orphansBody, f.orphansCode, f.orphansErr
}

func (f *fakeClient) RepairChunks(_ context.Context, volName string, req sproxyclient.ChunkRepairRequest) (sproxyclient.ChunkRepairReport, error) {
	f.repairVolume, f.repairReq = volName, req
	return f.repairReport, f.repairErr
}

func TestNewConfigValidation(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name string
		cfg  Config
	}{
		{"missing url", Config{APIToken: "tok"}},
		{"missing auth", Config{APIURL: "http://127.0.0.1:18084"}},
		{"partial sig", Config{APIURL: "http://127.0.0.1:18084", AccessKey: "ak"}},
	}
	for _, tc := range cases {
		if _, err := New(tc.cfg); err == nil {
			t.Fatalf("%s: expected error", tc.name)
		}
	}
	// Bearer / SproxySig 均可构造；URL 带 /api/cloud/download 后缀可归一。
	if _, err := New(Config{APIURL: "http://127.0.0.1:18084/api/cloud/download/", APIToken: "tok"}); err != nil {
		t.Fatalf("bearer 配置应可构造: %v", err)
	}
	if _, err := New(Config{APIURL: "http://127.0.0.1:18084", AccessKey: "ak", AccessKeySecret: "sk", AccessKeyID: "id"}); err != nil {
		t.Fatalf("sig 配置应可构造: %v", err)
	}
}

func TestListIssuesPassesQueryAndWrapsError(t *testing.T) {
	t.Parallel()
	fc := &fakeClient{issuesRes: &sproxyclient.IssueListResponse{Total: 2, Stats: map[string]int{"open": 1, "needs_human": 1}}}
	svc := newWithClient(fc, time.Second)
	res, err := svc.ListIssues(context.Background(), IssueListQuery{Status: "needs_human", Kind: "blob_chunk_missing", Volume: "baidu"})
	if err != nil {
		t.Fatalf("ListIssues: %v", err)
	}
	if res.Total != 2 || fc.issuesQuery.Volume != "baidu" || fc.issuesQuery.Kind != "blob_chunk_missing" || fc.issuesQuery.Status != "needs_human" {
		t.Fatalf("query/result 不符: %+v / %+v", fc.issuesQuery, res)
	}
	fc.issuesErr = errors.New("boom")
	if _, err := svc.ListIssues(context.Background(), IssueListQuery{}); err == nil || !strings.Contains(err.Error(), "boom") {
		t.Fatalf("错误应包装返回: %v", err)
	}
	fc.issuesErr = nil
	fc.issuesRes = nil
	if _, err := svc.ListIssues(context.Background(), IssueListQuery{}); err == nil {
		t.Fatal("nil 响应应报错")
	}
	if _, err := (*Service)(nil).ListIssues(context.Background(), IssueListQuery{}); err == nil {
		t.Fatal("nil service 应报错")
	}
}

func TestResolveAndReopenValidation(t *testing.T) {
	t.Parallel()
	fc := &fakeClient{}
	svc := newWithClient(fc, time.Second)
	if err := svc.ResolveIssue(context.Background(), " ", "note"); err == nil {
		t.Fatal("空 id 应拒绝")
	}
	if err := svc.ResolveIssue(context.Background(), "id1", " "); err == nil {
		t.Fatal("空 note 应拒绝")
	}
	if err := svc.ResolveIssue(context.Background(), " id1 ", " 人工修复 "); err != nil {
		t.Fatalf("ResolveIssue: %v", err)
	}
	if fc.resolveID != "id1" || fc.resolveNote != "人工修复" {
		t.Fatalf("参数未 trim 透传: %q / %q", fc.resolveID, fc.resolveNote)
	}
	fc.resolveErr = errors.New("resolve fail")
	if err := svc.ResolveIssue(context.Background(), "id1", "note"); err == nil || !strings.Contains(err.Error(), "resolve fail") {
		t.Fatalf("resolve 错误应包装: %v", err)
	}
	if err := svc.ReopenIssue(context.Background(), "", false); err == nil {
		t.Fatal("空 id 应拒绝")
	}
	if err := svc.ReopenIssue(context.Background(), "id2", true); err != nil {
		t.Fatalf("ReopenIssue: %v", err)
	}
	if fc.reopenID != "id2" || !fc.reopenForce {
		t.Fatalf("reopen 参数不符: %q / %v", fc.reopenID, fc.reopenForce)
	}
	fc.reopenErr = errors.New("reopen fail")
	if err := svc.ReopenIssue(context.Background(), "id2", false); err == nil || !strings.Contains(err.Error(), "reopen fail") {
		t.Fatalf("reopen 错误应包装: %v", err)
	}
	if err := (*Service)(nil).ResolveIssue(context.Background(), "id", "note"); err == nil {
		t.Fatal("未装配 client 应报错")
	}
	if err := (*Service)(nil).ReopenIssue(context.Background(), "id", false); err == nil {
		t.Fatal("未装配 client 应报错")
	}
}

func TestMetaAuditAndOrphansResultSemantics(t *testing.T) {
	t.Parallel()
	fc := &fakeClient{
		metaBody: []byte(`{"state":"running"}`), metaCode: http.StatusAccepted,
		orphansBody: []byte(`{"state":"done","report":{"containers":1}}`), orphansCode: http.StatusOK,
	}
	svc := newWithClient(fc, time.Second)
	res, err := svc.MetaAudit(context.Background(), " baidu ", true)
	if err != nil || res.StatusCode != http.StatusAccepted || !json.Valid(res.Body) || fc.metaVolume != "baidu" || !fc.metaRefresh {
		t.Fatalf("MetaAudit 结果不符: res=%+v err=%v fc=%+v", res, err, fc)
	}
	res, err = svc.Orphans(context.Background(), "baidu", false)
	if err != nil || res.StatusCode != http.StatusOK || !json.Valid(res.Body) || fc.orphansVolume != "baidu" || fc.orphansRefresh {
		t.Fatalf("Orphans 结果不符: res=%+v err=%v", res, err)
	}
	if _, err := svc.MetaAudit(context.Background(), "  ", false); err == nil {
		t.Fatal("空卷名应拒绝")
	}
	if _, err := svc.Orphans(context.Background(), "  ", false); err == nil {
		t.Fatal("空卷名应拒绝")
	}
	fc.metaCode, fc.metaBody, fc.metaErr = http.StatusNotImplemented, nil, nil
	if _, err := svc.MetaAudit(context.Background(), "baidu", false); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("501 应返回 ErrUnsupported: %v", err)
	}
	fc.orphansCode, fc.orphansBody, fc.orphansErr = http.StatusNotImplemented, nil, nil
	if _, err := svc.Orphans(context.Background(), "baidu", false); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("501 应返回 ErrUnsupported: %v", err)
	}
	fc.metaCode, fc.metaBody = http.StatusOK, []byte("not-json")
	if _, err := svc.MetaAudit(context.Background(), "baidu", false); err == nil {
		t.Fatal("非法 JSON 应报错")
	}
	fc.metaCode, fc.metaBody, fc.metaErr = 0, nil, errors.New("audit down")
	if _, err := svc.MetaAudit(context.Background(), "baidu", false); err == nil || !strings.Contains(err.Error(), "audit down") {
		t.Fatalf("上游错误应包装: %v", err)
	}
	fc.metaCode, fc.metaBody, fc.metaErr = http.StatusInternalServerError, []byte(`{}`), nil
	if _, err := svc.MetaAudit(context.Background(), "baidu", false); err == nil {
		t.Fatal("非 200/202/501 应报错")
	}
	fc.metaCode, fc.metaBody = http.StatusOK, nil
	res, err = svc.MetaAudit(context.Background(), "baidu", false)
	if err != nil || string(res.Body) != "null" {
		t.Fatalf("空响应应归一为 null: res=%+v err=%v", res, err)
	}
	if _, err := (*Service)(nil).MetaAudit(context.Background(), "baidu", false); err == nil {
		t.Fatal("nil service 应报错")
	}
}

func TestRepairChunksDelegatesAndMapsErrors(t *testing.T) {
	t.Parallel()
	fc := &fakeClient{repairReport: sproxyclient.ChunkRepairReport{Rel: "a/x.mp4", Repaired: []int{0, 1}}}
	svc := newWithClient(fc, time.Second)
	req := ChunkRepairRequest{Path: "a/x.mp4", Source: "/tmp/x.mp4", DryRun: true}
	rep, err := svc.RepairChunks(context.Background(), " baidu ", req)
	if err != nil || len(rep.Repaired) != 2 || fc.repairVolume != "baidu" || fc.repairReq.Path != "a/x.mp4" || !fc.repairReq.DryRun {
		t.Fatalf("RepairChunks 不符: rep=%+v err=%v fc=%+v", rep, err, fc)
	}
	if _, err := svc.RepairChunks(context.Background(), " ", req); err == nil {
		t.Fatal("空卷名应拒绝")
	}
	fc.repairErr = sproxyclient.ErrUnsupported
	if _, err := svc.RepairChunks(context.Background(), "baidu", req); !errors.Is(err, ErrUnsupported) {
		t.Fatalf("客户端 ErrUnsupported 应映射为 ErrUnsupported: %v", err)
	}
	fc.repairErr = errors.New("repair failed")
	if _, err := svc.RepairChunks(context.Background(), "baidu", req); err == nil || !strings.Contains(err.Error(), "repair failed") {
		t.Fatalf("修复错误应包装: %v", err)
	}
	if _, err := (*Service)(nil).RepairChunks(context.Background(), "baidu", req); err == nil {
		t.Fatal("nil service 应报错")
	}
}
