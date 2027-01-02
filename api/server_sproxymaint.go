// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"

	"github.com/cocomhub/download-manager/pkg/sproxymaint"
	"github.com/cocomhub/sproxy/pkg/errtext"
	"github.com/gorilla/mux"
)

const (
	errCodeSproxyUnavailable = "sproxy_unavailable"
	errCodeSproxyUnsupported = "sproxy_unsupported"
	errCodeSproxyCallFailed  = "sproxy_error"
	maxSproxyMaintBodyBytes  = 1 << 20
)

// sproxyMaintService 是 sproxy 通用运维能力面（*sproxymaint.Service 实现；测试可注入 fake）。
type sproxyMaintService interface {
	ListIssues(ctx context.Context, q sproxymaint.IssueListQuery) (*sproxymaint.IssueListResponse, error)
	ResolveIssue(ctx context.Context, id, note string) error
	ReopenIssue(ctx context.Context, id string, force bool) error
	MetaAudit(ctx context.Context, volume string, refresh bool) (sproxymaint.RawResult, error)
	Orphans(ctx context.Context, volume string, refresh bool) (sproxymaint.RawResult, error)
	RepairChunks(ctx context.Context, volume string, req sproxymaint.ChunkRepairRequest) (sproxymaint.ChunkRepairReport, error)
}

func (s *Server) sproxyMaintService() (sproxyMaintService, error) {
	if s.sproxyMaintFactory != nil {
		return s.sproxyMaintFactory()
	}
	cfg := s.mgr.GetConfig()
	if cfg == nil || strings.TrimSpace(cfg.Sproxy.APIURL) == "" {
		return nil, fmt.Errorf("sproxy.api_url 未配置")
	}
	svc, err := sproxymaint.New(sproxymaint.Config{
		APIURL:          cfg.Sproxy.APIURL,
		APIToken:        cfg.Sproxy.APIToken,
		AccessKey:       cfg.Sproxy.AccessKey,
		AccessKeySecret: cfg.Sproxy.AccessKeySecret,
		AccessKeyID:     cfg.Sproxy.AccessKeyID,
		InsecureTLS:     cfg.Sproxy.InsecureTLS,
	})
	if err != nil {
		return nil, err
	}
	return svc, nil
}

// sproxyMaintForRequest 取运维服务；配置/凭据不完整按 503 返回（不暴露任何 secret）。
func (s *Server) sproxyMaintForRequest(w http.ResponseWriter) (sproxyMaintService, bool) {
	svc, err := s.sproxyMaintService()
	if err != nil {
		writeJSONError(w, http.StatusServiceUnavailable, errCodeSproxyUnavailable, errtext.StringOrUnknown(err))
		return nil, false
	}
	return svc, true
}

func writeSproxyMaintCallError(w http.ResponseWriter, err error) {
	if errors.Is(err, sproxymaint.ErrUnsupported) {
		writeJSONError(w, http.StatusNotImplemented, errCodeSproxyUnsupported, errtext.StringOrUnknown(err))
		return
	}
	writeJSONError(w, http.StatusBadGateway, errCodeSproxyCallFailed, errtext.StringOrUnknown(err))
}

func decodeSproxyMaintJSON(w http.ResponseWriter, r *http.Request, dst any) error {
	defer func() { _ = r.Body.Close() }()
	r.Body = http.MaxBytesReader(w, r.Body, maxSproxyMaintBodyBytes)
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		return err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		if err == nil {
			return fmt.Errorf("请求体包含多余内容")
		}
		return fmt.Errorf("请求体包含多余内容: %w", err)
	}
	return nil
}

func parseSproxyMaintBoolQuery(r *http.Request, name string) (bool, bool) {
	raw := strings.TrimSpace(r.URL.Query().Get(name))
	switch strings.ToLower(raw) {
	case "", "0", "false":
		return false, true
	case "1", "true":
		return true, true
	default:
		return false, false
	}
}

func writeSproxyMaintRaw(w http.ResponseWriter, res sproxymaint.RawResult) {
	w.Header().Set(hdrContentType, "application/json")
	w.Header().Set(hdrCacheControl, hdrNoCache)
	status := res.StatusCode
	if status == 0 {
		status = http.StatusOK
	}
	body := []byte(res.Body)
	if len(body) == 0 {
		body = []byte("null")
	}
	w.WriteHeader(status)
	_, _ = w.Write(body)
}

func (s *Server) sproxyMaintListIssues(w http.ResponseWriter, r *http.Request) {
	svc, ok := s.sproxyMaintForRequest(w)
	if !ok {
		return
	}
	q := sproxymaint.IssueListQuery{
		Status: strings.TrimSpace(r.URL.Query().Get("status")),
		Kind:   strings.TrimSpace(r.URL.Query().Get("kind")),
		Volume: strings.TrimSpace(r.URL.Query().Get("volume")),
	}
	res, err := svc.ListIssues(r.Context(), q)
	if err != nil {
		writeSproxyMaintCallError(w, err)
		return
	}
	w.Header().Set(hdrContentType, "application/json")
	w.Header().Set(hdrCacheControl, hdrNoCache)
	_ = json.NewEncoder(w).Encode(res)
}

func (s *Server) sproxyMaintResolveIssue(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID   string `json:"id"`
		Note string `json:"note"`
	}
	if err := decodeSproxyMaintJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, fmt.Sprintf(errFmtInvalidBody, err))
		return
	}
	if strings.TrimSpace(req.ID) == "" || strings.TrimSpace(req.Note) == "" {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "id 与 note 必填")
		return
	}
	svc, ok := s.sproxyMaintForRequest(w)
	if !ok {
		return
	}
	if err := svc.ResolveIssue(r.Context(), req.ID, req.Note); err != nil {
		writeSproxyMaintCallError(w, err)
		return
	}
	w.Header().Set(hdrContentType, "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
}

func (s *Server) sproxyMaintReopenIssue(w http.ResponseWriter, r *http.Request) {
	var req struct {
		ID    string `json:"id"`
		Force bool   `json:"force"`
	}
	if err := decodeSproxyMaintJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, fmt.Sprintf(errFmtInvalidBody, err))
		return
	}
	if strings.TrimSpace(req.ID) == "" {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "id 必填")
		return
	}
	svc, ok := s.sproxyMaintForRequest(w)
	if !ok {
		return
	}
	if err := svc.ReopenIssue(r.Context(), req.ID, req.Force); err != nil {
		writeSproxyMaintCallError(w, err)
		return
	}
	w.Header().Set(hdrContentType, "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true})
}

func (s *Server) sproxyMaintMetaAudit(w http.ResponseWriter, r *http.Request) {
	volume := strings.TrimSpace(mux.Vars(r)["volume"])
	if volume == "" {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "volume 必填")
		return
	}
	refresh, ok := parseSproxyMaintBoolQuery(r, "refresh")
	if !ok {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "refresh 仅支持 0/1/true/false")
		return
	}
	svc, ok := s.sproxyMaintForRequest(w)
	if !ok {
		return
	}
	res, err := svc.MetaAudit(r.Context(), volume, refresh)
	if err != nil {
		writeSproxyMaintCallError(w, err)
		return
	}
	writeSproxyMaintRaw(w, res)
}

func (s *Server) sproxyMaintOrphans(w http.ResponseWriter, r *http.Request) {
	volume := strings.TrimSpace(mux.Vars(r)["volume"])
	if volume == "" {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "volume 必填")
		return
	}
	refresh, ok := parseSproxyMaintBoolQuery(r, "refresh")
	if !ok {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "refresh 仅支持 0/1/true/false")
		return
	}
	svc, ok := s.sproxyMaintForRequest(w)
	if !ok {
		return
	}
	res, err := svc.Orphans(r.Context(), volume, refresh)
	if err != nil {
		writeSproxyMaintCallError(w, err)
		return
	}
	writeSproxyMaintRaw(w, res)
}

func (s *Server) sproxyMaintRepairChunks(w http.ResponseWriter, r *http.Request) {
	volume := strings.TrimSpace(mux.Vars(r)["volume"])
	if volume == "" {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "volume 必填")
		return
	}
	var req sproxymaint.ChunkRepairRequest
	if err := decodeSproxyMaintJSON(w, r, &req); err != nil {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, fmt.Sprintf(errFmtInvalidBody, err))
		return
	}
	if strings.TrimSpace(req.Path) == "" {
		writeJSONError(w, http.StatusBadRequest, errCodeInvalidRequest, "path 必填")
		return
	}
	svc, ok := s.sproxyMaintForRequest(w)
	if !ok {
		return
	}
	report, err := svc.RepairChunks(r.Context(), volume, req)
	if err != nil {
		writeSproxyMaintCallError(w, err)
		return
	}
	w.Header().Set(hdrContentType, "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"success": true, "report": report})
}
