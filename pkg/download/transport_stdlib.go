// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	sproxydownloader "github.com/cocomhub/sproxy/pkg/downloader"
	"github.com/cocomhub/sproxy/pkg/files"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/netutil"
)

// StdlibTransport 是基于标准库 net/http 的 Transport 实现。
// 支持两种代理类型（见 ParseProxyKind）：
//   - ProxyKindStandard（无前缀，默认）：标准 HTTP 代理语义——http 目标发绝对 URI
//     （GET http://host/path），https 目标走 CONNECT 隧道（TLS 端到端）。与 curl /
//     http.Transport.Proxy 一致，兼容 sproxy http-proxy 与常见代理服务器。
//   - ProxyKindGateway（"gateway:" 前缀）：网关式转发（旧行为）——把目标域名拼进
//     代理 URL 路径（http://proxy/<host>/<path>），适用于旧式网关代理。
type StdlibTransport struct {
	client   *http.Client
	dLimiter *DomainLimiter
	// proxyClients 缓存带标准代理的 http.Client（key = 剥离前缀后的代理 URL），
	// 供 ProxyKindStandard 路径使用（连接池复用，HLS 分片场景友好）。
	proxyMu      sync.Mutex
	proxyClients map[string]*http.Client
	// blockPrivateIPs 为 true 时禁止访问私网/环回/保留 IP（SSRF 防护）。
	blockPrivateIPs atomic.Bool
	// idleBodyTimeout 是响应体读取空闲超时（0 = 不限制）；超时无数据则关闭 body。
	idleBodyTimeout atomic.Int64
	// bandwidthLimit 是下载带宽令牌桶（nil = 不限速）。
	bandwidthLimit atomic.Pointer[files.TokenBucket]
}

// HTTPOptions 是 StdlibTransport 的 HTTP 行为选项；零值字段保持默认/不修改。
type HTTPOptions struct {
	IdleConnTimeout     time.Duration
	MaxIdleConns        int
	MaxIdleConnsPerHost int
	// IdleBodyTimeout > 0 时启用响应体空闲超时（每收到数据重置；超时无数据则中断读取）。
	IdleBodyTimeout time.Duration
}

// SetHTTPOptions 应用配置的 HTTP 选项；关联的代理客户端缓存会清空以重新按新配置构建。
func (t *StdlibTransport) SetHTTPOptions(o HTTPOptions) {
	t.proxyMu.Lock()
	if tr, ok := t.client.Transport.(*http.Transport); ok {
		if o.IdleConnTimeout > 0 {
			tr.IdleConnTimeout = o.IdleConnTimeout
		}
		if o.MaxIdleConns > 0 {
			tr.MaxIdleConns = o.MaxIdleConns
		}
		if o.MaxIdleConnsPerHost > 0 {
			tr.MaxIdleConnsPerHost = o.MaxIdleConnsPerHost
		}
	}
	if o.IdleBodyTimeout > 0 {
		t.idleBodyTimeout.Store(int64(o.IdleBodyTimeout))
	}
	t.proxyClients = make(map[string]*http.Client)
	t.proxyMu.Unlock()
}

// NewStdlibTransport 创建并返回一个 StdlibTransport 实例。
func NewStdlibTransport() *StdlibTransport {
	t := &StdlibTransport{
		dLimiter:     NewDomainLimiter(),
		proxyClients: make(map[string]*http.Client),
	}
	// 以 sproxy netutil.IsolatedTransport 为基座：继承 TLSHandshakeTimeout(10s)、
	// ForceAttemptHTTP2、ExpectContinueTimeout 等默认调校；显式 Proxy=nil 保持
	// 原有「仅使用任务选择的代理、不读环境代理」语义。
	tr := netutil.IsolatedTransport()
	tr.Proxy = nil
	tr.MaxIdleConns = 100
	tr.MaxIdleConnsPerHost = 10
	tr.IdleConnTimeout = 30 * time.Second
	tr.ResponseHeaderTimeout = 30 * time.Second
	tr.DialContext = (&net.Dialer{
		Timeout:   30 * time.Second,
		KeepAlive: 30 * time.Second,
	}).DialContext
	t.client = httpc.NewHTTPClient(httpc.Options{
		Transport:     tr,
		CheckRedirect: t.checkRedirect,
	})
	return t
}

// SetBlockPrivateIPs 开关 SSRF 防护（默认 false 保持本地/内网下载可用）。
func (t *StdlibTransport) SetBlockPrivateIPs(v bool) { t.blockPrivateIPs.Store(v) }

// SetBandwidthLimit 设置下载带宽上限（字节/秒；<=0 表示不限速）。
func (t *StdlibTransport) SetBandwidthLimit(bytesPerSec int64) {
	if bytesPerSec <= 0 {
		t.bandwidthLimit.Store(nil)
		return
	}
	t.bandwidthLimit.Store(files.NewTokenBucket(bytesPerSec, bytesPerSec))
}

// checkRedirect 校验重定向目标（启用 SSRF 防护时），并保持标准库 10 跳上限。
func (t *StdlibTransport) checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 10 {
		return fmt.Errorf("stopped after 10 redirects")
	}
	if t.blockPrivateIPs.Load() {
		if err := sproxydownloader.ValidateURLHost(req.URL.String()); err != nil {
			return fmt.Errorf("ssrf protection: redirect blocked: %w", err)
		}
	}
	return nil
}

// Name 返回传输层的名称。
func (t *StdlibTransport) Name() string { return "stdlib" }

// proxyClientFor 返回使用指定标准代理的 http.Client（连接池按代理 URL 缓存）。
// proxyURL 必须已剥离类型前缀。
func (t *StdlibTransport) proxyClientFor(proxyURL string) *http.Client {
	t.proxyMu.Lock()
	defer t.proxyMu.Unlock()
	if c, ok := t.proxyClients[proxyURL]; ok {
		return c
	}
	pu, err := url.Parse(proxyURL)
	if err != nil {
		return nil
	}
	// 基座克隆：保留超时/连接池配置，仅覆写 Proxy。
	base := t.client.Transport.(*http.Transport).Clone()
	base.Proxy = http.ProxyURL(pu)
	c := httpc.NewHTTPClient(httpc.Options{Transport: base, CheckRedirect: t.checkRedirect})
	t.proxyClients[proxyURL] = c
	return c
}

// RoundTrip 实现 Transport 接口，执行一次 HTTP 往返。
// treq 参数不能为 nil，否则返回错误。
func (t *StdlibTransport) RoundTrip(ctx context.Context, treq *TransportRequest) (*TransportResponse, error) {
	if treq == nil {
		return nil, fmt.Errorf("stdlib: nil TransportRequest")
	}
	if t.blockPrivateIPs.Load() {
		if err := sproxydownloader.ValidateURLHost(treq.URL); err != nil {
			return nil, fmt.Errorf("ssrf protection: %w", err)
		}
	}
	kind, rawProxy := ParseProxyKind(treq.ProxyURL)

	var (
		targetURL  = treq.URL
		targetHost string
		useClient  = t.client
	)

	if rawProxy != "" {
		switch kind {
		case ProxyKindGateway:
			// 网关式（旧行为）：把目标域名拼进代理 URL 路径。
			u, err := url.Parse(treq.URL)
			if err != nil {
				return nil, fmt.Errorf("failed to parse target URL: %w", err)
			}
			proxyURL, err := url.Parse(rawProxy)
			if err != nil {
				return nil, fmt.Errorf("failed to parse proxy URL: %w", err)
			}
			p := *proxyURL
			basePath := strings.TrimRight(proxyURL.Path, "/")
			p.Path = basePath + "/" + u.Host + u.Path
			p.RawQuery = u.RawQuery
			targetHost = u.Host
			targetURL = p.String()
		default:
			// 标准代理：原样目标 URL，http.Transport.Proxy 自动发绝对 URI / CONNECT。
			if pc := t.proxyClientFor(rawProxy); pc != nil {
				useClient = pc
			}
		}
	}

	if err := t.dLimiter.Acquire(ctx, treq.URL); err != nil {
		return nil, fmt.Errorf("domain limiter acquire: %w", err)
	}
	defer t.dLimiter.Release(treq.URL)

	method := treq.Method
	if method == "" {
		method = "GET"
	}

	var body io.Reader
	if len(treq.Body) > 0 {
		body = bytes.NewReader(treq.Body)
	}
	hreq, err := http.NewRequestWithContext(ctx, method, targetURL, body)
	if err != nil {
		return nil, fmt.Errorf("failed to create request: %w", err)
	}
	for k, v := range treq.Headers {
		hreq.Header.Set(k, v)
	}
	if treq.Range != nil && treq.Range.Offset > 0 {
		hreq.Header.Set("Range", fmt.Sprintf("bytes=%d-", treq.Range.Offset))
	}

	// 网关式时显式设置 Host header 为目标主机，
	// 防止 http.NewRequestWithContext 将 Host 设为代理服务器地址。
	// 标准代理路径由 Transport.Proxy 处理，无需覆盖。
	if targetHost != "" {
		hreq.Host = targetHost
	}

	resp, err := useClient.Do(hreq)
	if err != nil {
		return nil, fmt.Errorf("HTTP request failed: %w", err)
	}
	if t.blockPrivateIPs.Load() && rawProxy == "" && resp.Request != nil && resp.Request.URL != nil {
		if err := sproxydownloader.ValidateURLHost(resp.Request.URL.String()); err != nil {
			_ = resp.Body.Close()
			return nil, fmt.Errorf("ssrf protection: %w", err)
		}
	}

	respBody := resp.Body
	if idle := time.Duration(t.idleBodyTimeout.Load()); idle > 0 {
		respBody = newIdleTimeoutBody(resp.Body, idle)
	}
	if bucket := t.bandwidthLimit.Load(); bucket != nil {
		respBody = newRateLimitedBody(ctx, respBody, bucket)
	}

	headers := make(map[string]string)
	for k := range resp.Header {
		headers[k] = strings.Join(resp.Header.Values(k), ", ")
	}

	return &TransportResponse{
		Body:          respBody,
		StatusCode:    resp.StatusCode,
		ContentLength: resp.ContentLength,
		Headers:       headers,
		ProxyURL:      treq.ProxyURL,
	}, nil
}

// idleTimeoutBody 是响应体读取空闲超时包装：首次 Read 启动定时器，有数据则重置，
// 超时无数据时关闭底层 body 使阻塞中的 Read 返回错误；Close 停止定时器。
// 语义对齐 sproxy pkg/downloader.HTTPDownloader 的 IdleTimeout（防半途卡死占满 worker）。
type idleTimeoutBody struct {
	body  io.ReadCloser
	idle  time.Duration
	mu    sync.Mutex
	timer *time.Timer
}

func newIdleTimeoutBody(body io.ReadCloser, idle time.Duration) io.ReadCloser {
	return &idleTimeoutBody{body: body, idle: idle}
}

func (r *idleTimeoutBody) Read(p []byte) (int, error) {
	r.mu.Lock()
	if r.timer == nil {
		r.timer = time.AfterFunc(r.idle, func() { _ = r.body.Close() })
	}
	r.mu.Unlock()
	n, err := r.body.Read(p)
	if n > 0 && err == nil {
		r.mu.Lock()
		if r.timer != nil {
			r.timer.Reset(r.idle)
		}
		r.mu.Unlock()
	} else if err != nil {
		r.mu.Lock()
		if r.timer != nil {
			r.timer.Stop()
		}
		r.mu.Unlock()
	}
	return n, err
}

func (r *idleTimeoutBody) Close() error {
	r.mu.Lock()
	if r.timer != nil {
		r.timer.Stop()
	}
	r.mu.Unlock()
	return r.body.Close()
}

// SetDomainLimits 设置域名并发限制。
func (t *StdlibTransport) SetDomainLimits(limits map[string]int) {
	for domain, limit := range limits {
		t.dLimiter.Set(domain, limit)
	}
}

// RemoveDomainLimits 删除指定域名的并发限制并唤醒所有等待者。
func (t *StdlibTransport) RemoveDomainLimits(domains []string) {
	for _, domain := range domains {
		t.dLimiter.Remove(domain)
	}
}

// Remove 删除指定域名的并发限制。
func (t *StdlibTransport) Remove(domain string) {
	t.dLimiter.Remove(domain)
}

// CloseIdleConnections 关闭底层 http.Transport 的空闲连接。
func (t *StdlibTransport) CloseIdleConnections() {
	if tr, ok := t.client.Transport.(*http.Transport); ok {
		tr.CloseIdleConnections()
	}
}
