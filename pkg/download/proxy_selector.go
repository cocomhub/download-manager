// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package download

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/pkg/logutil"
	"github.com/cocomhub/download-manager/pkg/statefile"
	"github.com/cocomhub/sproxy/pkg/httpc"
)

const (
	// defaultMaxBandwidth 是代理探测失败时的默认带宽值（数值越大表示越差）。
	defaultMaxBandwidth = math.MaxFloat64

	// proxyFailThreshold 是代理连续失败达到该次数后进入冷却的阈值。
	proxyFailThreshold = 2

	// proxyCooldown 是代理故障后的冷却时长。
	proxyCooldown = 30 * time.Second

	// defaultDecisionCacheTTL 是域名决策缓存默认 TTL（秒）。
	// 1 小时：缓存命中后直接走记忆通道（直连/代理），避免反复探测；
	// 缓存类型不通时自动降级换另一方式，成功则回写立即切换。
	defaultDecisionCacheTTL = 3600

	// probeDecisionCacheTTL 是探测式决策缓存 TTL（秒）。
	// 探测结果（checkDirect / 带宽选择）只代表当下可达性，易过期，
	// 用短 TTL（60s）避免长期固化错误结论；真实下载结果（ReportResult）才用长 TTL。
	probeDecisionCacheTTL = 60

	// probeCacheSuffix 是探测式决策缓存文件后缀，
	// 与真实结果缓存（长 TTL）区分，使同一域名可分别按不同 TTL 失效。
	probeCacheSuffix = ".probe"
)

// proxyHealth 记录单个代理的健康状态。
type proxyHealth struct {
	failures int64        // 连续失败计数
	cooldown atomic.Int64 // 冷却截止 unix 纳秒（0 = 不在冷却）
}

// StaticProxySelector 是静态代理列表的选择器实现。
// 它使用文件缓存 + 直连探测 + 带宽评分来选择最佳代理。
type StaticProxySelector struct {
	proxies          []string
	forceProxy       atomic.Bool
	cacheDir         atomic.Value // string
	decisionCacheTTL atomic.Int64 // seconds
	probeTimeout     atomic.Int64 // seconds
	bandwidthSuffix  atomic.Value // string
	probeMu          sync.Mutex   // 保护带宽探测，防止惊群效应

	healthMu   sync.Mutex
	health     map[string]*proxyHealth // proxyURL -> 健康状态
	nextRotate atomic.Uint64           // 轮换游标（下次从哪个代理开始尝试）
}

// NewStaticProxySelector 创建基于静态代理列表的选择器。
// 默认值：
//   - 决策缓存 TTL：1 小时（3600 秒）
//   - 探测超时：3 秒
//   - 带宽路径后缀："/bandwidth"
func NewStaticProxySelector(proxies []string) *StaticProxySelector {
	s := &StaticProxySelector{
		proxies: proxies,
		health:  make(map[string]*proxyHealth, len(proxies)),
	}
	s.decisionCacheTTL.Store(defaultDecisionCacheTTL)
	s.probeTimeout.Store(3)
	s.bandwidthSuffix.Store(config.DefaultBandwidthPath)
	s.cacheDir.Store("")
	return s
}

// WithForceProxy 设置是否强制使用代理（跳过直连探测）。
func (s *StaticProxySelector) WithForceProxy(v bool) *StaticProxySelector {
	s.forceProxy.Store(v)
	return s
}

// WithCache 设置代理决策缓存目录和 TTL（秒）。
func (s *StaticProxySelector) WithCache(dir string, ttl int) *StaticProxySelector {
	s.cacheDir.Store(dir)
	s.decisionCacheTTL.Store(int64(ttl))
	return s
}

// WithProbe 设置直连探测超时（秒）。
func (s *StaticProxySelector) WithProbe(timeout int) *StaticProxySelector {
	s.probeTimeout.Store(int64(timeout))
	return s
}

// WithBandwidthSuffix 设置代理带宽探测路径后缀。默认为 "/bandwidth"。
func (s *StaticProxySelector) WithBandwidthSuffix(suffix string) *StaticProxySelector {
	if suffix != "" {
		s.bandwidthSuffix.Store(suffix)
	}
	return s
}

// cachePathForDomain 返回指定域名的缓存文件路径。
func (s *StaticProxySelector) cachePathForDomain(domain string) string {
	cacheBase, _ := s.cacheDir.Load().(string)
	if cacheBase == "" {
		cacheDir, err := os.UserCacheDir()
		if err != nil {
			cacheDir = os.TempDir()
		}
		cacheBase = filepath.Join(cacheDir, "dm-proxy-cache")
	}
	return filepath.Join(cacheBase, sanitizeCacheDomain(domain))
}

// sanitizeCacheDomain 把域名/Host 转成跨平台安全文件名：
// 保留字母数字、'.'、'-'、'_'，其它字符（如 host 的 ':'、IPv6 的 '[]'）
// 替换为 '_'；拒绝 '.'/'..' 与空串，防止路径穿越与 Windows 非法文件名。
func sanitizeCacheDomain(domain string) string {
	safe := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9':
			return r
		case r == '.', r == '-', r == '_':
			return r
		default:
			return '_'
		}
	}, domain)
	if safe == "" || safe == "." || safe == ".." {
		return "_"
	}
	return safe
}

// readCachedDecision 读取并验证缓存中的代理决策。
// 返回决策值（"direct"/"proxy"）和是否命中有效缓存。
//
// 优先级与 TTL（P1 修复）：
//   - 真实下载结果缓存（ReportResult 写入，长 TTL）优先；
//   - 探测式缓存（checkDirect/带宽选择写入，短 TTL）次之。
func (s *StaticProxySelector) readCachedDecision(cachePath string) (string, bool) {
	// 真实下载结果缓存（长 TTL）优先
	if decision, ok := s.readDecisionFile(cachePath, s.decisionCacheTTL.Load()); ok {
		return decision, true
	}
	// 探测式缓存（短 TTL）次之
	if decision, ok := s.readDecisionFile(cachePath+probeCacheSuffix, probeDecisionCacheTTL); ok {
		return decision, true
	}
	return "", false
}

// readDecisionFile 读取单个决策缓存文件，按给定 TTL 判断是否有效。
func (s *StaticProxySelector) readDecisionFile(cachePath string, ttl int64) (string, bool) {
	info, err := os.Stat(cachePath)
	if err != nil {
		return "", false
	}
	if ttl <= 0 {
		ttl = 1
	}
	if time.Since(info.ModTime()) >= time.Duration(ttl)*time.Second {
		return "", false
	}
	content, err := os.ReadFile(cachePath)
	if err != nil {
		return "", false
	}
	return strings.TrimSpace(string(content)), true
}

// writeCacheDecision 将代理决策写入缓存文件（真实下载结果，长 TTL）。
func (s *StaticProxySelector) writeCacheDecision(cachePath string, decision string) {
	if err := os.MkdirAll(filepath.Dir(cachePath), 0755); err != nil {
		slog.Warn("Failed to create cache directory for proxy decision", "path", cachePath, logutil.LogKeyError, err)
		return
	}
	if err := statefile.New(cachePath).Write(context.Background(), []byte(decision)); err != nil {
		slog.Warn("Failed to write proxy decision cache", "path", cachePath, logutil.LogKeyError, err)
	}
}

// writeProbeDecision 将探测式代理决策写入缓存文件（短 TTL）。
func (s *StaticProxySelector) writeProbeDecision(cachePath, decision string) {
	s.writeCacheDecision(cachePath+probeCacheSuffix, decision)
}

// Select 实现 ProxySelector 接口。
// 返回空字符串表示直连（不使用代理）。
//
// 域名决策缓存（P7-6）语义：
//   - 缓存命中直连（direct）→ 直接返回直连（跳过探测）
//   - 缓存命中代理（proxy）→ 直接走代理选择（跳过直连探测）
//   - 无缓存 → 优先直连探测，失败才走代理
func (s *StaticProxySelector) Select(ctx context.Context, targetURL string, hint *DownloadHint) (string, error) {
	// 快照所有原子值，后续 Select 热路径使用局部变量（无锁读）
	forceProxy := s.forceProxy.Load()
	probeTimeout := int(s.probeTimeout.Load())

	u, err := url.Parse(targetURL)
	if err != nil {
		return "", err
	}

	cachePath := s.cachePathForDomain(u.Host)

	// 缓存命中：直接走记忆通道（不探测）。
	// 未配置代理时该项同样生效（无代理也记录直连缓存）。
	if decision, ok := s.readCachedDecision(cachePath); ok {
		if decision == "direct" {
			if forceProxy {
				// forceProxy=true 时忽略直连缓存，继续走代理选择
				goto skipCache
			}
			return "", nil
		}
		return s.selectBestProxy(ctx, cachePath, probeTimeout)
	}

skipCache:
	// 无代理配置：默认直连（不探测、不写缓存——由真实下载结果回写）
	if len(s.proxies) == 0 {
		return "", nil
	}

	// 直连探测
	if !forceProxy && checkDirect(ctx, targetURL, probeTimeout) {
		s.writeProbeDecision(cachePath, "direct")
		return "", nil
	}

	return s.selectBestProxy(ctx, cachePath, probeTimeout)
}

// selectBestProxy 执行带宽扫描，选出最佳代理并写入缓存。
// 跳过处于冷却期的代理（故障切换），从轮换游标处开始尝试实现轮换。
func (s *StaticProxySelector) selectBestProxy(ctx context.Context, cachePath string, probeTimeout int) (string, error) {
	s.probeMu.Lock()
	defer s.probeMu.Unlock()

	// 二次检查缓存（可能其他 goroutine 已经探测过了）
	if decision, ok := s.readCachedDecision(cachePath); ok {
		if decision == "direct" {
			return "", nil
		}
		// 缓存只存 "direct"/"proxy" 标记，不存具体代理 URL，
		// 所以即使缓存命中 "proxy" 也需要带宽扫描来选出最佳代理。
	}

	available := s.proxyAvailable()
	if len(available) == 0 {
		// 全部代理在冷却（或为空）——为保持「降级直连」语义，
		// forceProxy 时返回错误，否则返回空字符串让调用方直连。
		if s.forceProxy.Load() {
			return "", fmt.Errorf("no suitable proxy found (all proxies in cooldown)")
		}
		slog.Warn("All proxies in cooldown, falling back to direct", "proxies", len(s.proxies))
		return "", nil
	}

	// 轮换：从上次游标处旋转，让后续请求优先尝试下一个可用代理。
	rot := int(s.nextRotate.Load() % uint64(len(available)))
	rotated := append(append([]string(nil), available[rot:]...), available[:rot]...)
	s.nextRotate.Store(uint64(rot+1) % uint64(len(available)))

	bandwidthSuffix, _ := s.bandwidthSuffix.Load().(string)

	// 轮换选择：从游标起点开始，选第一个带宽探测成功（< MaxFloat64）的代理。
	// 这样游标决定「轮到谁」（负载分散/故障切换），带宽失败则跳过（故障隔离）。
	bestProxy := ""
	for _, p := range rotated {
		bw := getProxyBandwidth(ctx, p, bandwidthSuffix, probeTimeout)
		if bw < defaultMaxBandwidth {
			bestProxy = p
			break
		}
	}
	if bestProxy != "" {
		s.writeProbeDecision(cachePath, "proxy")
		return bestProxy, nil
	}
	if s.forceProxy.Load() {
		return "", fmt.Errorf("no suitable proxy found")
	}
	slog.Warn("No proxy responded to bandwidth probe, falling back to direct", "proxies", len(available))
	return "", nil
}

// ReportProxyFailure 实现 ProxyFailureReporter：标记代理一次失败。
// 连续失败达到阈值后进入冷却（冷却期内 Select 会跳过该代理，实现故障切换）。
func (s *StaticProxySelector) ReportProxyFailure(proxyURL string) {
	if proxyURL == "" {
		return
	}
	s.healthMu.Lock()
	h := s.healthForLocked(proxyURL)
	h.failures++
	if h.failures >= proxyFailThreshold {
		h.cooldown.Store(time.Now().Add(proxyCooldown).UnixNano())
		slog.Warn("Proxy marked unhealthy, entering cooldown", "proxy", redactProxyURL(proxyURL), "failures", h.failures, "cooldown", proxyCooldown.String())
	}
	s.healthMu.Unlock()
}

// ReportResult 记录某域名一次真实下载结果并回写决策缓存（P7-6）。
// channel 取值 "direct"（直连成功）或 "proxy"（代理成功）。
// 与探测式缓存不同，这里回写的是真实下载结果——直连成功记 direct、
// 代理成功记 proxy，缓存命中后直接优先对应通道（跳过探测/带宽扫描）。
// 无代理配置时同样生效（记录直连成功，避免对已知可达域名反复探测）。
func (s *StaticProxySelector) ReportResult(domain, channel string) {
	if domain == "" {
		return
	}
	switch channel {
	case "direct", "proxy":
	default:
		slog.Warn("ReportResult: unknown channel, ignored", "domain", domain, "channel", channel)
		return
	}
	s.writeCacheDecision(s.cachePathForDomain(domain), channel)
}

// ReportDomainFailure 实现 DomainFailureReporter：某域名真实下载全部重试失败后，
// 删除该域名的决策缓存（真实 + 探测），使下次 Select 重新探测或回落其它通道
// （P1 修复：direct 命中后直连持续失败不再长期沿用陈旧缓存硬阻断降级）。
func (s *StaticProxySelector) ReportDomainFailure(domain, channel string) {
	if domain == "" {
		return
	}
	// 当前统一失效（删除）该域名缓存，不区分 direct/proxy 通道，
	// 下次 Select 重新走探测/带宽扫描决定通道。
	cachePath := s.cachePathForDomain(domain)
	for _, p := range []string{cachePath, cachePath + probeCacheSuffix} {
		if err := os.Remove(p); err != nil && !os.IsNotExist(err) {
			slog.Warn("Failed to remove proxy decision cache after domain failure",
				"domain", domain, "channel", channel, "path", p, logutil.LogKeyError, err)
		}
	}
}

// healthForLocked 返回代理的健康状态（调用方须持 healthMu）。
func (s *StaticProxySelector) healthForLocked(proxyURL string) *proxyHealth {
	h, ok := s.health[proxyURL]
	if !ok {
		h = &proxyHealth{}
		s.health[proxyURL] = h
	}
	return h
}

// proxyHealthy 判断代理是否可用（不在冷却期）。
func (s *StaticProxySelector) proxyHealthy(proxyURL string) bool {
	s.healthMu.Lock()
	defer s.healthMu.Unlock()
	h, ok := s.health[proxyURL]
	if !ok {
		return true // 从未失败，健康
	}
	cooldown := h.cooldown.Load()
	if cooldown == 0 {
		return true
	}
	if time.Now().UnixNano() >= cooldown {
		// 冷却结束，重置失败计数
		h.failures = 0
		h.cooldown.Store(0)
		return true
	}
	return false
}

// proxyAvailable 返回可用（未冷却）的代理列表（保持配置顺序）。
func (s *StaticProxySelector) proxyAvailable() []string {
	available := make([]string, 0, len(s.proxies))
	for _, p := range s.proxies {
		if s.proxyHealthy(p) {
			available = append(available, p)
		}
	}
	return available
}

// DefaultUserAgent 是直连/代理探测使用的浏览器 UA（Cloudflare 风控放行标准）。
// 与 config.defaultUserAgent 保持一致；探测请求必须带它，否则 CF 返回 403。
var DefaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"

// checkDirect 检测是否可直接访问目标 URL。返回 true 表示可直连。
// 请求必须带浏览器 UA：Cloudflare 等风控站点对无 UA / Go-http-client UA 的请求
// 返回 403 challenge，会导致直连误判失败 → 走代理 → 代理出口 IP 又被 challenge
// → 请求悬挂/失败（用户实测 njavtv：HEAD 无 UA 403，GET 带浏览器 UA 200）。
func checkDirect(ctx context.Context, targetURL string, timeoutSecs int) bool {
	if timeoutSecs <= 0 {
		timeoutSecs = 3
	}
	client := httpc.NewHTTPClient(httpc.Options{ClientTimeout: time.Duration(timeoutSecs) * time.Second})
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, targetURL, nil)
	if err != nil {
		return false
	}
	req.Header.Set("User-Agent", DefaultUserAgent)
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}
	// HEAD 失败，回退到 GET 小量探测
	getReq, err := http.NewRequestWithContext(ctx, http.MethodGet, targetURL, nil)
	if err != nil {
		return false
	}
	getReq.Header.Set("Range", "bytes=0-0")
	getReq.Header.Set("User-Agent", DefaultUserAgent)
	resp, err = client.Do(getReq)
	if err != nil {
		return false
	}
	resp.Body.Close()
	return resp.StatusCode == http.StatusOK || resp.StatusCode == http.StatusPartialContent
}

// getProxyBandwidth 查询代理的带宽值（数值越小越好），失败时返回 defaultMaxBandwidth。
func getProxyBandwidth(ctx context.Context, proxyURL, suffix string, timeoutSecs int) float64 {
	if strings.TrimSpace(suffix) == "" {
		suffix = "/bandwidth"
	}
	if !strings.HasPrefix(suffix, "/") {
		suffix = "/" + suffix
	}
	// 兼容类型前缀（如 "gateway:http://..."）：剥前缀后探测真实 URL。
	_, real := ParseProxyKind(proxyURL)
	target := fmt.Sprintf("%s%s", strings.TrimRight(real, "/"), suffix)
	if timeoutSecs <= 0 {
		timeoutSecs = 3
	}
	client := httpc.NewHTTPClient(httpc.Options{ClientTimeout: time.Duration(timeoutSecs) * time.Second})
	hreq, err := http.NewRequestWithContext(ctx, "GET", target, nil)
	if err != nil {
		return defaultMaxBandwidth
	}
	resp, err := client.Do(hreq)
	if err != nil {
		return defaultMaxBandwidth
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return defaultMaxBandwidth
	}
	val, err := strconv.ParseFloat(strings.TrimSpace(string(body)), 64)
	if err != nil {
		return defaultMaxBandwidth
	}
	if math.IsNaN(val) || math.IsInf(val, 0) {
		return defaultMaxBandwidth
	}
	return val
}
