// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/manager"
	"github.com/cocomhub/download-manager/pkg/sproxymaint"
)

type fakeSproxyMaint struct {
	issuesQuery sproxymaint.IssueListQuery
	issuesRes   *sproxymaint.IssueListResponse
	issuesErr   error

	resolveID, resolveNote string
	resolveErr             error

	reopenID    string
	reopenForce bool
	reopenErr   error

	metaVolume  string
	metaRefresh bool
	metaRes     sproxymaint.RawResult
	metaErr     error

	orphansVolume  string
	orphansRefresh bool
	orphansRes     sproxymaint.RawResult
	orphansErr     error

	repairVolume string
	repairReq    sproxymaint.ChunkRepairRequest
	repairRep    sproxymaint.ChunkRepairReport
	repairErr    error
}

func (f *fakeSproxyMaint) ListIssues(_ context.Context, q sproxymaint.IssueListQuery) (*sproxymaint.IssueListResponse, error) {
	f.issuesQuery = q
	return f.issuesRes, f.issuesErr
}

func (f *fakeSproxyMaint) ResolveIssue(_ context.Context, id, note string) error {
	f.resolveID, f.resolveNote = id, note
	return f.resolveErr
}

func (f *fakeSproxyMaint) ReopenIssue(_ context.Context, id string, force bool) error {
	f.reopenID, f.reopenForce = id, force
	return f.reopenErr
}

func (f *fakeSproxyMaint) MetaAudit(_ context.Context, volume string, refresh bool) (sproxymaint.RawResult, error) {
	f.metaVolume, f.metaRefresh = volume, refresh
	return f.metaRes, f.metaErr
}

func (f *fakeSproxyMaint) Orphans(_ context.Context, volume string, refresh bool) (sproxymaint.RawResult, error) {
	f.orphansVolume, f.orphansRefresh = volume, refresh
	return f.orphansRes, f.orphansErr
}

func (f *fakeSproxyMaint) RepairChunks(_ context.Context, volume string, req sproxymaint.ChunkRepairRequest) (sproxymaint.ChunkRepairReport, error) {
	f.repairVolume, f.repairReq = volume, req
	return f.repairRep, f.repairErr
}

func newSproxyMaintTestServer(t *testing.T, svc sproxyMaintService, providerErr error) *Server {
	t.Helper()
	cfg := &config.Config{}
	cfg.Runtime.Download.Enabled = true
	srv := NewServer(manager.NewManager(cfg))
	srv.sproxyMaintFactory = func() (sproxyMaintService, error) {
		if providerErr != nil {
			return nil, providerErr
		}
		return svc, nil
	}
	return srv
}

func TestSproxyMaintAPI_ListIssues(t *testing.T) {
	t.Parallel()
	fake := &fakeSproxyMaint{issuesRes: &sproxymaint.IssueListResponse{
		Total: 1, Stats: map[string]int{"needs_human": 1},
		Items: []sproxymaint.IssueItem{{ID: "i1", Kind: "blob_chunk_missing", Volume: "baidu", Path: "a/x.mp4", Status: "needs_human"}},
	}}
	srv := newSproxyMaintTestServer(t, fake, nil)
	rr := doJSONGet(t, srv.Router(), "/api/sproxymaint/issues?status=needs_human&kind=blob_chunk_missing&volume=baidu")
	if rr.Code != http.StatusOK {
		t.Fatalf("issues code=%d body=%s", rr.Code, rr.Body.String())
	}
	if fake.issuesQuery.Volume != "baidu" || fake.issuesQuery.Kind != "blob_chunk_missing" || fake.issuesQuery.Status != "needs_human" {
		t.Fatalf("query 未透传: %+v", fake.issuesQuery)
	}
	var body sproxymaint.IssueListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &body); err != nil || body.Total != 1 || len(body.Items) != 1 || body.Items[0].ID != "i1" {
		t.Fatalf("response 不符: %s err=%v", rr.Body.String(), err)
	}
	fake.issuesErr = errors.New("issues down")
	rr = doJSONGet(t, srv.Router(), "/api/sproxymaint/issues")
	if rr.Code != http.StatusBadGateway {
		t.Fatalf("upstream error code=%d body=%s", rr.Code, rr.Body.String())
	}
}

func TestSproxyMaintAPI_IssueActions(t *testing.T) {
	t.Parallel()
	fake := &fakeSproxyMaint{}
	srv := newSproxyMaintTestServer(t, fake, nil)
	router := srv.Router()

	if rr := doJSONPost(t, router, "/api/sproxymaint/issues/resolve", map[string]any{"id": "i1"}); rr.Code != http.StatusBadRequest {
		t.Fatalf("缺 note 应 400: %d %s", rr.Code, rr.Body.String())
	}
	if fake.resolveID != "" {
		t.Fatal("校验失败不应调用 ResolveIssue")
	}
	if rr := doJSONPost(t, router, "/api/sproxymaint/issues/resolve", map[string]any{"id": " i1 ", "note": " 已人工修复 "}); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"success":true`) {
		t.Fatalf("resolve 失败: %d %s", rr.Code, rr.Body.String())
	}
	if fake.resolveID != " i1 " || fake.resolveNote != " 已人工修复 " {
		t.Fatalf("resolve 参数不符: %q / %q", fake.resolveID, fake.resolveNote)
	}
	if rr := doJSONPost(t, router, "/api/sproxymaint/issues/resolve", map[string]any{"id": "i1", "note": "n", "extra": 1}); rr.Code != http.StatusBadRequest {
		t.Fatalf("未知字段应 400: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSONPost(t, router, "/api/sproxymaint/issues/reopen", map[string]any{"id": "i2", "force": true}); rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"success":true`) {
		t.Fatalf("reopen 失败: %d %s", rr.Code, rr.Body.String())
	}
	if fake.reopenID != "i2" || !fake.reopenForce {
		t.Fatalf("reopen 参数不符: %q / %v", fake.reopenID, fake.reopenForce)
	}
	if rr := doJSONPost(t, router, "/api/sproxymaint/issues/reopen", map[string]any{"id": " "}); rr.Code != http.StatusBadRequest {
		t.Fatalf("空 id 应 400: %d %s", rr.Code, rr.Body.String())
	}
	fake.resolveErr = errors.New("resolve boom")
	if rr := doJSONPost(t, router, "/api/sproxymaint/issues/resolve", map[string]any{"id": "i1", "note": "n"}); rr.Code != http.StatusBadGateway {
		t.Fatalf("resolve 上游错误应 502: %d %s", rr.Code, rr.Body.String())
	}
}

func TestSproxyMaintAPI_AuditEndpoints(t *testing.T) {
	t.Parallel()
	fake := &fakeSproxyMaint{
		metaRes:    sproxymaint.RawResult{StatusCode: http.StatusAccepted, Body: json.RawMessage(`{"state":"running"}`)},
		orphansRes: sproxymaint.RawResult{StatusCode: http.StatusOK, Body: json.RawMessage(`{"state":"done","report":{"containers":2}}`)},
	}
	srv := newSproxyMaintTestServer(t, fake, nil)
	router := srv.Router()

	rr := doJSONGet(t, router, "/api/sproxymaint/volumes/baidu/meta-audit?refresh=1")
	if rr.Code != http.StatusAccepted || rr.Body.String() != `{"state":"running"}` || !strings.Contains(rr.Header().Get("Content-Type"), "application/json") {
		t.Fatalf("meta-audit 202 不符: code=%d body=%s ctype=%s", rr.Code, rr.Body.String(), rr.Header().Get("Content-Type"))
	}
	if fake.metaVolume != "baidu" || !fake.metaRefresh {
		t.Fatalf("meta-audit 参数不符: %q / %v", fake.metaVolume, fake.metaRefresh)
	}
	if rr := doJSONGet(t, router, "/api/sproxymaint/volumes/baidu/meta-audit?refresh=maybe"); rr.Code != http.StatusBadRequest {
		t.Fatalf("非法 refresh 应 400: %d %s", rr.Code, rr.Body.String())
	}
	rr = doJSONGet(t, router, "/api/sproxymaint/volumes/baidu/orphans?refresh=true")
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"containers":2`) || !fake.orphansRefresh || fake.orphansVolume != "baidu" {
		t.Fatalf("orphans 结果不符: code=%d body=%s fake=%+v", rr.Code, rr.Body.String(), fake)
	}
	fake.metaErr = sproxymaint.ErrUnsupported
	if rr := doJSONGet(t, router, "/api/sproxymaint/volumes/baidu/meta-audit"); rr.Code != http.StatusNotImplemented || !strings.Contains(rr.Body.String(), "sproxy_unsupported") {
		t.Fatalf("501 映射不符: %d %s", rr.Code, rr.Body.String())
	}
	fake.orphansErr = errors.New("audit boom")
	if rr := doJSONGet(t, router, "/api/sproxymaint/volumes/baidu/orphans"); rr.Code != http.StatusBadGateway {
		t.Fatalf("orphans 上游错误应 502: %d %s", rr.Code, rr.Body.String())
	}
}

func TestSproxyMaintAPI_RepairChunks(t *testing.T) {
	t.Parallel()
	fake := &fakeSproxyMaint{repairRep: sproxymaint.ChunkRepairReport{Rel: "a/x.mp4", Repaired: []int{0}}}
	srv := newSproxyMaintTestServer(t, fake, nil)
	router := srv.Router()

	body := map[string]any{"path": "a/x.mp4", "source": "/tmp/x.mp4", "backup_dir": "/backup", "dry_run": false}
	rr := doJSONPost(t, router, "/api/sproxymaint/volumes/baidu/repair-chunks", body)
	if rr.Code != http.StatusOK || !strings.Contains(rr.Body.String(), `"success":true`) || !strings.Contains(rr.Body.String(), `"a/x.mp4"`) {
		t.Fatalf("repair-chunks 响应不符: %d %s", rr.Code, rr.Body.String())
	}
	if fake.repairVolume != "baidu" || fake.repairReq.Path != "a/x.mp4" || fake.repairReq.Source != "/tmp/x.mp4" || fake.repairReq.BackupDir != "/backup" || fake.repairReq.DryRun {
		t.Fatalf("repair 参数不符: %q %+v", fake.repairVolume, fake.repairReq)
	}
	if rr := doJSONPost(t, router, "/api/sproxymaint/volumes/baidu/repair-chunks", map[string]any{"path": "a/x.mp4", "bogus": 1}); rr.Code != http.StatusBadRequest {
		t.Fatalf("未知字段应 400: %d %s", rr.Code, rr.Body.String())
	}
	if rr := doJSONPost(t, router, "/api/sproxymaint/volumes/baidu/repair-chunks", map[string]any{"source": "/tmp/x.mp4"}); rr.Code != http.StatusBadRequest {
		t.Fatalf("缺 path 应 400: %d %s", rr.Code, rr.Body.String())
	}
	fake.repairErr = sproxymaint.ErrUnsupported
	if rr := doJSONPost(t, router, "/api/sproxymaint/volumes/baidu/repair-chunks", body); rr.Code != http.StatusNotImplemented {
		t.Fatalf("unsupported 应 501: %d %s", rr.Code, rr.Body.String())
	}
	fake.repairErr = errors.New("repair boom")
	if rr := doJSONPost(t, router, "/api/sproxymaint/volumes/baidu/repair-chunks", body); rr.Code != http.StatusBadGateway {
		t.Fatalf("repair 上游错误应 502: %d %s", rr.Code, rr.Body.String())
	}
}

func TestSproxyMaintAPI_ProviderUnavailable(t *testing.T) {
	t.Parallel()
	srv := newSproxyMaintTestServer(t, nil, errors.New("sproxy.api_url 未配置"))
	for _, path := range []string{
		"/api/sproxymaint/issues",
		"/api/sproxymaint/volumes/baidu/meta-audit",
		"/api/sproxymaint/volumes/baidu/orphans",
	} {
		rr := doJSONGet(t, srv.Router(), path)
		if rr.Code != http.StatusServiceUnavailable || !strings.Contains(rr.Body.String(), "sproxy_unavailable") {
			t.Fatalf("%s 应 503: code=%d body=%s", path, rr.Code, rr.Body.String())
		}
	}
	// 未显式配置 sproxy 的默认 provider 也应 fail-closed 返回 503。
	cfg := &config.Config{}
	cfg.Runtime.Download.Enabled = true
	defSrv := NewServer(manager.NewManager(cfg))
	if rr := doJSONGet(t, defSrv.Router(), "/api/sproxymaint/issues"); rr.Code != http.StatusServiceUnavailable {
		t.Fatalf("默认未配置 sproxy 应 503: %d %s", rr.Code, rr.Body.String())
	}
}
