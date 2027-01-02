// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package downloader

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/url"
	"os"
	pathpkg "path"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/core"
	"github.com/cocomhub/download-manager/model"
	"github.com/cocomhub/download-manager/pkg/download"
	"github.com/cocomhub/download-manager/pkg/logutil"

	"github.com/cocomhub/sproxy/pkg/checksum"
	sproxyclient "github.com/cocomhub/sproxy/pkg/client"
	sproxyfilename "github.com/cocomhub/sproxy/pkg/cloudfilename"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/pipe"
)

// SproxyCloudDownloader 经 sproxy cloud download API 提交 URL 到云端下载/转存。
//
// 定位（用户要求）：download-manager 只做「原始任务解析和装配」——不实现云端下载策略
// （分享签名/转存/账号池/分片）——而是把 URL 交给 sproxy 的 POST /api/cloud/download
// （sproxy 侧 downloaderFor 按 URL 自动发现后端）。**通用**：任意 URL 均可提交，PikPak
// 分享链接（keepshare/mypikpak）为特化优先来源（sproxy 侧走 hybrid 分片并行）。
// dm 侧只负责：选择 URL → 提交任务 → 轮询完成 → 转存/下载到本地（cloud_only 控制）。
//
// 认证（item6 SproxySig 接入）：优先 SproxySig 签名认证（AccessKey/SK/skey-id，
// 复用 sproxy pkg/client.FileClient——同 sclient 同一库，自带 v2 签名 + SK 轮换）；
// 未配 SproxySig 三件套时回落旧 Bearer 直连（APIToken，向后兼容零回归）。
type SproxyCloudDownloader struct {
	apiURL       string        // sproxy 云下载 API（如 http://127.0.0.1:8080/api/cloud/download）
	apiToken     string        // sproxy API 认证 token（可空；SproxySig 配置后忽略）
	pollEvery    time.Duration // 任务轮询间隔
	timeout      time.Duration // 总超时
	httpClient   *http.Client
	sig          *sproxyclient.FileClient // SproxySig 凭据客户端（nil = Bearer 路径）；自带签名+轮换
	sigEnabled   bool
	ak           string // SproxySig AccessKey（启动验证 ListAccessKeys 用）
	sk           string // SproxySig Secret（仅用于按 volume 构造临时 FileClient）
	skid         string // SproxySig SK 条目 ID（启动验证取过期时间用）
	insecureTLS  bool
	transferVol  string // 转存目标卷（非空 → 提交带 transfer；默认留 cloud 桶）
	transferPath string // 转存目标路径（卷内相对路径，可含子目录，如 xxx/xxxx.mp4）
	cloudOnly    bool   // true=仅云端不下载本地；默认 false=下载到本地 SavePath
	// 主动 SK 轮换调度（提前 24h 每小时直到成功）：
	now         func() time.Time // 时钟注入（测试可控）
	rotateMu    sync.Mutex
	expireAt    time.Time   // 当前 SK 过期时间（RenewAccessKey/启动验证 记录）
	lastRotate  time.Time   // 上次轮换时刻（每小时限频）
	verified    atomic.Bool // 启动验证通过（签名链路有效才启用 SproxySig 路径；否则 degraded）
	apiURLSet   bool        // api_url 是否显式配置（未配则拒绝投递，避免发往缺省地址）
	partialCred bool        // SproxySig 三件套是否部分配置（非全有/全空→配置错误）
	// 启动验证懒重验限频（sproxy 晚于 dm 启动 / 瞬时不可用后自愈）。
	verifyMu      sync.Mutex
	lastVerifyTry time.Time
	// verifyInflight 非 nil 表示有验证在途：并发 tryReverify 等待其结束后读最新结果。
	verifyInflight chan struct{}
	// 下载上下文（manager 经 ContextInjecter 注入；用于取消/停止传播）。
	ctxMu sync.Mutex
	dlCtx context.Context
	// urlCtx 按 URL 注入的下载上下文（core.ContextInjecterFor）：共享单实例并发
	// 下载时避免单字段 dlCtx 被兄弟下载覆盖导致的误取消。
	urlCtx map[string]context.Context
	// per-URL 取消注册表（manager 单对象取消/删除经 Cancel 触发）。
	cancelMu sync.Mutex
	cancels  map[string]context.CancelFunc
	// taskIDs 记录 url→sproxy 任务 id，供 Cancel 连带取消服务端任务（best-effort）。
	taskIDs map[string]string
}

// sproxy API 路径常量（避免同文件重复字面量）。
const (
	cloudDownloadPath  = "/api/cloud/download"
	cloudTasksPath     = "/api/cloud/tasks/"
	cloudTaskCancelSfx = "/cancel"
)

// apiBase 返回 sproxy 服务基地址（apiURL 去掉 /api/cloud/download 后缀）。
func (d *SproxyCloudDownloader) apiBase() string {
	return strings.TrimSuffix(strings.TrimRight(d.apiURL, "/"), cloudDownloadPath)
}

// Extra 键名常量（避免同文件重复字面量）。
const extraKeyCloudTaskID = "cloud_task_id"

// extraKeyTargetFile 是分享内目标文件名（分卷 A/B/C 全套：每文件一次提交，Extra 标目标）。
// extraKeyMetaExtra 是转存产物自定义元数据（业务写入，透传 sproxy 合并进目标卷 meta）。
// 回归修复（2026-10-28）：PR #174 的 squash 基于旧分支，丢失了该常量与透传逻辑。
const extraKeyMetaExtra = "meta_extra"

const extraKeyTargetFile = "target_file"

// extraKeyTransferPath 是「按对象覆盖转存卷内路径」（分卷全套每个文件不同路径）。
const extraKeyTransferPath = "transfer_path"

// extraKeyTransferVolume 是「按对象覆盖转存卷」（任务级 remote_save.volume；优先于静态配置）。
const extraKeyTransferVolume = "transfer_volume"

// NewSproxyCloudDownloader 创建 sproxy 云端下载器。
// 配置了 access_key/access_key_secret → 用 FileClient（SproxySig 签名认证）；否则旧 Bearer。
func NewSproxyCloudDownloader(cfg config.SproxyCloudConfig) *SproxyCloudDownloader {
	apiURL := cfg.APIURL
	if apiURL == "" {
		apiURL = "http://127.0.0.1:8080" + cloudDownloadPath
	}
	pollEvery := cfg.PollEvery
	if pollEvery <= 0 {
		pollEvery = 5 * time.Second
	}
	timeout := cfg.Timeout
	if timeout <= 0 {
		timeout = 3 * time.Hour
	}
	headerOK := strings.TrimRight(apiURL, "/")
	// 评审 P0-1：SproxySig 需三件套齐（AK/SK/ID）才启用——缺 access_key_id 时 v2 签名
	// 必被服务端 401，半启用会造成「看似配好、实则全任务失败」静默失效。
	sigEnabled := cfg.AccessKey != "" && cfg.AccessKeySecret != "" && cfg.AccessKeyID != ""
	var sig *sproxyclient.FileClient
	if sigEnabled {
		baseURL := strings.TrimSuffix(headerOK, cloudDownloadPath)
		if baseURL == "" {
			baseURL = "http://127.0.0.1:8080"
		}
		opts := []sproxyclient.Option{
			sproxyclient.WithAccessKey(cfg.AccessKey, cfg.AccessKeySecret),
			sproxyclient.WithAccessKeyID(cfg.AccessKeyID),
		}
		// 不默认压缩 HTTP 超时：sproxy FileClient 默认 300s；pullback 的分块
		// （4~64MiB）在限速下需远超 30s，压到 30s 会使多 GB 拉回必失败
		// （对抗性评审 P1-3）。仅当显式配置 client_timeout 时覆盖。
		if cfg.ClientTimeout > 0 {
			opts = append(opts, sproxyclient.WithTimeout(cfg.ClientTimeout))
		}
		if cfg.InsecureTLS {
			// 仅自签测试环境：跳过证书校验（生产保持 false）。
			opts = append(opts, sproxyclient.WithInsecureTLS())
		}
		sig = sproxyclient.NewFileClient(baseURL, opts...)
	}
	d := &SproxyCloudDownloader{
		apiURL:       strings.TrimRight(apiURL, "/"),
		apiToken:     cfg.APIToken,
		pollEvery:    pollEvery,
		timeout:      timeout,
		httpClient:   httpc.NewHTTPClient(httpc.Options{ClientTimeout: clientTimeout(cfg.ClientTimeout), Isolated: true}),
		sig:          sig,
		sigEnabled:   sigEnabled,
		ak:           cfg.AccessKey,
		sk:           cfg.AccessKeySecret,
		skid:         cfg.AccessKeyID,
		insecureTLS:  cfg.InsecureTLS,
		transferVol:  cfg.TransferVolume,
		transferPath: cfg.TransferPath,
		cloudOnly:    cfg.CloudOnly,
		now:          time.Now,
		apiURLSet:    cfg.APIURL != "",
		partialCred:  (cfg.AccessKey != "" || cfg.AccessKeySecret != "" || cfg.AccessKeyID != "") && !sigEnabled,
	}
	// 用户要求：启动时立刻确认签名链路有效才启用——同步带外验证（ListAccessKeys 200），
	// 失败仅 Warn + 标记 degraded（Download 显式报错，不静默降级）；成功则预热 expireAt
	// 使「过期前 24h 每小时轮换」调度立即生效。
	if sigEnabled {
		d.verifyOnStart()
	}
	return d
}

// tryReverify 限频（1min）重试启动验证；返回当前 verified 状态。
// 用于 sproxy 晚于 dm 启动或瞬时不可用后的自愈（对抗性评审 P2-5）。
func (d *SproxyCloudDownloader) tryReverify() bool {
	d.verifyMu.Lock()
	// 已有验证在途：等待其结束再读结果（否则并发调用会拿到陈旧 false，
	// 使 validateConfig 以 ErrNoTry 永久失败该任务）。等待上限由 verifyTimeout 保证。
	if inflight := d.verifyInflight; inflight != nil {
		d.verifyMu.Unlock()
		<-inflight
		return d.verified.Load()
	}
	if time.Since(d.lastVerifyTry) < time.Minute {
		v := d.verified.Load()
		d.verifyMu.Unlock()
		return v
	}
	d.lastVerifyTry = time.Now()
	done := make(chan struct{})
	d.verifyInflight = done
	d.verifyMu.Unlock()

	d.verifyOnStart()

	d.verifyMu.Lock()
	d.verifyInflight = nil
	close(done)
	d.verifyMu.Unlock()
	return d.verified.Load()
}

// verifyTimeout 是启动验证（verifyOnStart）的超时：独立且较短，避免 sproxy
// 不可达时阻塞 manager 构造/配置热更新（对抗性评审 P2-6）。
const verifyTimeout = 5 * time.Second

// verifyOnStart 启动时验证 SproxySig 签名链路有效：ListAccessKeys 返回 200 即凭据
// 有效（服务端真实鉴权）；成功时从 SK 列表取当前条目过期时间预热 expireAt（供提前
// 24h 每小时轮换调度）。失败 → verified=false（Download 显式报错，不静默降级）。
func (d *SproxyCloudDownloader) verifyOnStart() {
	ctx, cancel := context.WithTimeout(context.Background(), verifyTimeout)
	defer cancel()
	infos, err := d.sig.ListAccessKeys(ctx, d.ak)
	if err != nil {
		slog.Error("sproxy sig verify-on-start failed: 签名链路不可用，SproxySig 路径停用（任务将显式失败）",
			"err", err, "ak", d.ak)
		d.verifyMu.Lock()
		d.verified.Store(false)
		d.verifyMu.Unlock()
		return
	}
	d.verifyMu.Lock()
	d.verified.Store(true)
	d.verifyMu.Unlock()
	// 预热 expireAt：找当前 skeyID 条目过期；找不到取最晚过期（服务端多 SK 共存）。
	// expireAt 由 rotateMu 保护（与 rotateOnce/ensureRotatedBeforeSubmit 对称）。
	var expireAt, latest time.Time
	for _, info := range infos {
		if info.SKID == d.skid {
			expireAt = info.Expires
			break
		}
		if info.Expires.After(latest) {
			latest = info.Expires
		}
	}
	if expireAt.IsZero() {
		expireAt = latest
	}
	d.rotateMu.Lock()
	d.expireAt = expireAt
	d.rotateMu.Unlock()
	// 注意：不设 lastRotate——verifyOnStart 并未真正轮换 SK；若设了，会使紧接着
	// 的 401 应急轮换被“1h 限频”误判为已轮换而跳过（真实缺陷）。
	slog.Info("sproxy sig verified on start", "ak", d.ak, "expire_at", expireAt.Format(time.RFC3339))
}

// 主动 SK 轮换调度（用户确认策略：拿到凭证记录过期时间，提前 24h 开始每小时轮换直到成功）。
const (
	rotateAhead       = 24 * time.Hour // 到期前 24h 进入轮换窗口
	rotateIntervalGap = time.Hour      // 相邻两次轮换的最小间隔（每小时限频）
)

// clientTimeout 返回单请求超时：0 或负用默认 30s（可由 ClientTimeout 放宽）。
func clientTimeout(ct time.Duration) time.Duration {
	if ct <= 0 {
		return 30 * time.Second
	}
	return ct
}

// Name 返回下载器名称。
func (d *SproxyCloudDownloader) Name() string { return "sproxy_cloud" }

// statusURL 构造任务详情 URL（<base>/api/cloud/tasks/<id>）。
// 用 url.Parse 取 scheme+host 后拼固定路径，避免 api_url 的主机名/路径含 “download”
// 时 strings.Replace 误切 URL（对抗性评审 P2-1）。
func (d *SproxyCloudDownloader) statusURL(taskID string) string {
	if u, err := url.Parse(d.apiURL); err == nil && u.Host != "" {
		// 保留反代路径前缀（api_url 可能形如 https://host/sproxy/api/cloud/download）
		prefix := strings.TrimSuffix(u.Path, cloudDownloadPath)
		return u.Scheme + "://" + u.Host + prefix + cloudTasksPath + url.PathEscape(taskID)
	}
	base := d.apiBase()
	return base + cloudTasksPath + url.PathEscape(taskID)
}

// isHTTPURL 判断 URL 是否为 http/https（sproxy 云端下载仅接受这两类 scheme）。
func isHTTPURL(raw string) bool {
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return u.Scheme == "http" || u.Scheme == "https"
}

// applyProducePolicy 在提交体里显式声明产出策略，避免依赖服务端默认值：
//   - save=!cloudOnly：cloud_only=true 时转存即完成、客户端**不会**拉回本地 ⇒ save=false，
//     服务端完成后即删 cloud 桶副本（否则整份视频残留在服务端磁盘直到 24h TTL 过期——
//     实测 1.9GB 泄漏）；需要本地副本时（cloudOnly=false）才 save=true；
//   - download_local=!cloudOnly：告知服务端客户端是否会链式拉回本地（影响服务端清理决策）。
//
// 两者必须同源（save 与 download_local 同为 !cloudOnly）：save=true + download_local=false
// 会让服务端保留一份永远不会被读取的副本。
func (d *SproxyCloudDownloader) applyProducePolicy(body map[string]any) {
	keepLocal := !d.cloudOnly
	body["save"] = keepLocal
	body["download_local"] = keepLocal
}

// validateSaveName 校验提交给服务端的文件名：直接复用 sproxy 的 cloudfilename.Safe
// 规则（服务端要求 Safe(name)==name，否则 400）。此前 dm 自实现的校验比服务端宽松
// （未覆盖 ? : < > | " * 	、首尾空白/点、Windows 设备名、254B 截断）→ 双端规则漂移。
// 空名 = 由服务端按 URL 推导。
func validateSaveName(name string) error {
	if name == "" {
		return nil
	}
	if name != sproxyfilename.Safe(name) {
		return fmt.Errorf("filename 不符合 sproxy cloudfilename.Safe 规则（含非法字符/首尾点空白/设备名/超长）: %q", name)
	}
	return nil
}

// SetMetadataFlusher 实现 manager 的可选接口：本下载器不产 ETag/checksum 元数据，
// 空实现以避免 manager 对每个对象打“Metadata flush not supported”误导 Warn
// （对抗性评审 P2-6）。
func (d *SproxyCloudDownloader) SetMetadataFlusher(_ func()) {}

// CloseIdleConnections 关闭底层 HTTP 客户端的空闲连接（停机 / 配置热更新时调用）。
// 注：SproxySig 的 FileClient（d.sig）未暴露关闭接口（上游无 CloseIdleConnections），
// 其连接池依赖 IdleConnTimeout 自然回收。
func (d *SproxyCloudDownloader) CloseIdleConnections() {
	if d.httpClient != nil {
		d.httpClient.CloseIdleConnections()
	}
}

// Ensure SproxyCloudDownloader implements core.Downloader
var _ core.Downloader = &SproxyCloudDownloader{}

// Ensure SproxyCloudDownloader implements core.ContextInjecterFor（按 URL 隔离的取消/停止传播）。
var _ core.ContextInjecterFor = &SproxyCloudDownloader{}

// Ensure SproxyCloudDownloader implements core.ContextInjecter（取消/停止传播）。
var _ core.ContextInjecter = &SproxyCloudDownloader{}

// SetContext 注入下载上下文（manager 每任务调用）——把取消/优雅停止传播到
// submit/poll/pullback（否则全程 context.Background() 会让取消与退出失效）。
// 注：downloader 为单例，与既有 adapter 同模式；并发多任务时先后 SetContext 会
// 互相覆盖（接口限制），此处仅保证单任务/进程停止场景的取消语义。
func (d *SproxyCloudDownloader) SetContext(ctx context.Context) {
	d.ctxMu.Lock()
	d.dlCtx = ctx
	d.ctxMu.Unlock()
}

// reqCtx 返回当前注入的下载上下文（未注入时 Background）。
func (d *SproxyCloudDownloader) reqCtx() context.Context {
	d.ctxMu.Lock()
	defer d.ctxMu.Unlock()
	if d.dlCtx != nil {
		return d.dlCtx
	}
	return context.Background()
}

// SetContextFor 按 URL 注入下载上下文（实现 core.ContextInjecterFor）：
// 共享单实例并发下载时，避免单字段 SetContext 被兄弟下载覆盖导致的误取消。
func (d *SproxyCloudDownloader) SetContextFor(url string, ctx context.Context) {
	if url == "" {
		return
	}
	d.ctxMu.Lock()
	if d.urlCtx == nil {
		d.urlCtx = make(map[string]context.Context)
	}
	d.urlCtx[url] = ctx
	d.ctxMu.Unlock()
}

// reqCtxFor 返回该 URL 的下载上下文：优先按 URL 注入，否则回落进程级注入。
func (d *SproxyCloudDownloader) reqCtxFor(url string) context.Context {
	d.ctxMu.Lock()
	defer d.ctxMu.Unlock()
	if c, ok := d.urlCtx[url]; ok && c != nil {
		return c
	}
	if d.dlCtx != nil {
		return d.dlCtx
	}
	return context.Background()
}

// clearContextFor 清理该 URL 的注入上下文（Download 结束时）。
// 依赖不变量「同一 URL 不会并发下载」（由 manager 的 downloadingObj 去重保证）；
// 若同 URL 重叠下载，先结束者会删掉后者的上下文。
func (d *SproxyCloudDownloader) clearContextFor(url string) {
	d.ctxMu.Lock()
	delete(d.urlCtx, url)
	d.ctxMu.Unlock()
}

// cancelRemoteTask 尽力取消 sproxy 侧任务：SproxySig 走 FileClient，Bearer 走 HTTP。
func (d *SproxyCloudDownloader) cancelRemoteTask(taskID string) {
	ctx, cancel := context.WithTimeout(context.Background(), cancelRemoteTimeout)
	defer cancel()
	if d.sig != nil {
		if err := d.sig.CancelCloudTask(ctx, taskID); err != nil {
			slog.Warn("sproxy cloud task cancel failed", "task_id", taskID, "err", err)
		}
		return
	}
	if d.apiToken == "" {
		return
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost,
		d.apiBase()+cloudTasksPath+url.PathEscape(taskID)+cloudTaskCancelSfx, nil)
	if err != nil {
		slog.Warn("sproxy cloud task cancel request build failed", "task_id", taskID, "err", err)
		return
	}
	req.Header.Set("Authorization", "Bearer "+d.apiToken)
	resp, err := d.httpClient.Do(req)
	if err != nil {
		slog.Warn("sproxy cloud task cancel failed", "task_id", taskID, "err", err)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		slog.Warn("sproxy cloud task cancel failed", "task_id", taskID, "status", resp.StatusCode)
	}
}

// registerTaskID / unregisterTaskID / takeTaskID 维护 url→sproxy 任务 id 映射。
func (d *SproxyCloudDownloader) registerTaskID(url, taskID string) {
	if url == "" || taskID == "" {
		return
	}
	d.cancelMu.Lock()
	if d.taskIDs == nil {
		d.taskIDs = make(map[string]string)
	}
	d.taskIDs[url] = taskID
	d.cancelMu.Unlock()
}

func (d *SproxyCloudDownloader) unregisterTaskID(url string) {
	d.cancelMu.Lock()
	delete(d.taskIDs, url)
	d.cancelMu.Unlock()
}

// Cancel 取消指定 URL 的进行中下载（manager 单对象取消/删除时经类型断言调用）。
// 幂等：无在途任务时静默返回 nil。
func (d *SproxyCloudDownloader) Cancel(url string) error {
	d.cancelMu.Lock()
	cf := d.cancels[url]
	taskID := d.taskIDs[url]
	d.cancelMu.Unlock()
	// 连带取消 sproxy 侧任务（best-effort，异步不阻塞调用方；失败仅记日志）——
	// 否则本地已取消但服务端仍会继续下载/转存（占用服务端资源与配额）。
	if taskID != "" {
		go d.cancelRemoteTask(taskID)
	}
	if cf != nil {
		cf()
	}
	return nil
}

// registerCancel 登记某 URL 的取消函数（Download 开始时）。
func (d *SproxyCloudDownloader) registerCancel(url string, cf context.CancelFunc) {
	d.cancelMu.Lock()
	if d.cancels == nil {
		d.cancels = make(map[string]context.CancelFunc)
	}
	d.cancels[url] = cf
	d.cancelMu.Unlock()
}

// unregisterCancel 注销某 URL 的取消函数（Download 结束时）。
func (d *SproxyCloudDownloader) unregisterCancel(url string) {
	d.cancelMu.Lock()
	delete(d.cancels, url)
	d.cancelMu.Unlock()
}

// Download 把 obj 的 URL 提交到 sproxy cloud download，轮询完成后转存/下载产物。
//
// headers 透传给 submit（sproxy 若需 Referer/UA 等下载头，不丢失）。
//
// URL 来源（见 pickURL，按优先级）：
//  1. obj.Extra.magnet_list 里的 keepshare 分享链接（与 gopeed collectPikPakCandidates 对齐）
//  2. obj.Extra.files 里的 keepshare/mypikpak 分享链接
//  3. obj.URL 本身（**通用回落**：任意 URL 均可交给 sproxy，由其按 URL 自动发现后端）
func (d *SproxyCloudDownloader) Download(obj *model.DownloadObject, headers map[string]string) error {
	// 注入的按 URL 上下文在 Download 结束时清理（含所有早退路径）
	if obj != nil {
		defer d.clearContextFor(obj.URL)
	}
	if err := d.validateConfig(); err != nil {
		return err
	}
	shareURL := d.pickURL(obj)
	if shareURL == "" {
		return fmt.Errorf("%w: sproxy_cloud 无可提交的 URL（obj.URL 为空）", download.ErrNoTry)
	}
	// 分享内目标文件（分卷 A/B/C 全套）：Extra[target_file] 非空 → 叠加 spx_target 到 URL。
	// sproxy 侧按名选文件下载（见 sproxy feat/cloud-dl-target-file）；不同 target 不同 URL
	// ⇒ 云端任务去重不误吸收。
	shareURL = withTargetFileParam(shareURL, extraString(obj, extraKeyTargetFile))
	if !isHTTPURL(shareURL) {
		// 服务端 ValidateEntry 只接受 http/https（纯 magnet:/bt: 会被 400）→ 早退为永久失败
		return fmt.Errorf("%w: sproxy_cloud 仅支持 http(s) URL: %s", download.ErrNoTry, truncate(shareURL, 80))
	}
	// 提交前：SproxySig 凭证到期前 24h 窗口内先主动轮换（每小时限频，失败不阻塞提交）
	if d.sigEnabled {
		_ = d.ensureRotatedBeforeSubmit()
	}
	// 派生 per-URL 下载上下文：使 manager 的单对象取消（Cancel(url)）与
	// 停机（SetContext/SetContextFor 注入的 ctx）都能中断 submit/poll/pullback。
	ctx, cancel := context.WithCancel(d.reqCtxFor(obj.URL))
	defer cancel()
	d.registerCancel(obj.URL, cancel)
	defer d.unregisterCancel(obj.URL)

	// 分卷全套 / 多文件（video + 字幕）：Extra.files 有多条 → 逐文件独立提交
	// （各自 spx_target + transfer_path；同一分享不同 target ⇒ URL 不同，云端任务去重
	// 不会误吸收）。单文件/无 files 时走既有单条路径（零回归）。
	if targets := cloudTargets(obj); len(targets) > 1 {
		return d.downloadTargets(ctx, obj, headers, targets)
	}

	taskID, err := d.submitOrReuse(ctx, obj, shareURL, headers)
	if err != nil {
		return err
	}
	// 记录 url→taskID，供 Cancel 时连带取消 sproxy 侧任务（best-effort）
	d.registerTaskID(obj.URL, taskID)
	defer d.unregisterTaskID(obj.URL)

	// 轮询直到完成（SproxySig 路径返回 CloudTask 供转存 URL 记录/本地下载）
	task, err := d.pollResult(ctx, taskID)
	if err != nil {
		// cloud_only + transfer 时 sproxy 会在转存完成后立即 auto-clean（save=false）；
		// 任务消失但目标文件已落盘属于成功，不能把已完成转存当成失败重试。
		if recovered, rerr := d.recoverAutoCleanedTask(ctx, obj, taskID); rerr == nil && recovered != nil {
			slog.Info("Sproxy cloud task auto-cleaned after transfer; recovered from target", "task_id", taskID, "url", shareURL)
			task = recovered
		} else {
			d.clearStaleTaskID(obj, err)
			return fmt.Errorf("sproxy_cloud task %s: %w", taskID, err)
		}
	}
	if task != nil && strings.EqualFold(task.IntegrityStatus, "damaged") {
		// 服务端默认放行并标记 damaged：completed+damaged 不是可靠成功（拉回会拿到损坏文件）。
		// 清坐标以便重试换源重新提交。
		clearExtra(obj, extraKeyCloudTaskID)
		return fmt.Errorf("sproxy_cloud: 源文件完整性校验未通过（integrity_status=damaged）")
	}
	d.recordArtifacts(obj, task)
	if err := d.localDownload(ctx, obj, task); err != nil {
		return err
	}
	// 全部成功才置进度 100（否则 SSE/UI 恒 0%，对抗性评审 P2-7）；
	// 失败路径不置 100，避免 UI 显示「满进度 + failed」。
	obj.SetProgress(100)
	return nil
}

// validateConfig 提交前的 fail-closed 校验（对抗性评审 P2-2/P2-3）：避免把 URL 投递给
// 缺省地址，或半配置凭据造成「看似配好、实则全任务失败」的静默失效。
func (d *SproxyCloudDownloader) validateConfig() error {
	if !d.apiURLSet {
		return fmt.Errorf("%w: sproxy_cloud api_url 未配置（拒绝投递到缺省地址）", download.ErrNoTry)
	}
	if d.partialCred {
		return fmt.Errorf("%w: sproxy_cloud SproxySig 三件套需同时配置（access_key/access_key_secret/access_key_id 部分缺失）", download.ErrNoTry)
	}
	// Bearer 模式无 FileClient，无法拉回本地：提前拒绝，避免服务端白跑一次下载/转存。
	if !d.cloudOnly && d.sig == nil {
		return fmt.Errorf("%w: sproxy_cloud Bearer 模式不支持本地下载（cloud_only=false）；请配置 SproxySig 三件套，或设 cloud_only: true", download.ErrNoTry)
	}
	// 启动验证失败（且懒重验仍失败）→ 显式拒绝任务，不静默降级；
	// 但允许限频重验（sproxy 晚于 dm 启动/瞬时抖动可自愈）。
	if d.sigEnabled && !d.verified.Load() && !d.tryReverify() {
		return fmt.Errorf("%w: sproxy_cloud SproxySig 启动验证失败（签名链路不可用）；请检查 access_key/access_key_secret/access_key_id 配置", download.ErrNoTry)
	}
	return nil
}

// submitOrReuse 提交任务；Extra 已有 cloud_task_id 时复用，避免重试（如本地下载失败）时
// 重复 submit 造成重复下载/转存（对抗性评审 P2-9：服务端仅对在途任务去重）。
func (d *SproxyCloudDownloader) submitOrReuse(ctx context.Context, obj *model.DownloadObject, shareURL string, headers map[string]string) (string, error) {
	if taskID := extraString(obj, extraKeyCloudTaskID); taskID != "" {
		slog.Info("Sproxy cloud reuse existing task", "task_id", taskID, logutil.LogKeyURL, shareURL)
		return taskID, nil
	}
	tid, err := d.submit(ctx, shareURL, obj.SavePath, headers, obj)
	if err != nil {
		return "", fmt.Errorf("sproxy_cloud submit %s: %w", shareURL, err)
	}
	slog.Info("Sproxy cloud task submitted", "task_id", tid, logutil.LogKeyURL, shareURL)
	setExtra(obj, extraKeyCloudTaskID, tid) // 提交即落坐标，供重试复用
	return tid, nil
}

// clearStaleTaskID 清除已失效的任务坐标（终态失败 / 任务不存在），使重试重新提交
// （否则重试永远复用死任务直到永久失败）。
func (d *SproxyCloudDownloader) clearStaleTaskID(obj *model.DownloadObject, err error) {
	if isStaleTaskErr(err) {
		clearExtra(obj, extraKeyCloudTaskID)
	}
}

// isStaleTaskErr 判断任务坐标是否已失效（终态失败/任务不存在/超时）——单目标与多目标
// 共用同一判据，避免两处语义漂移。
func isStaleTaskErr(err error) bool {
	// SproxySig 路径的 404 由 sproxy 客户端映射为 ErrNotFound（非本地 errCloudTaskGone），
	// 两者都要清，否则「重试永远复用死任务」在推荐路径上依然存在。
	// 含超时：复用同一任务再轮询只会再等一个 timeout（放大 worker 占用），故一并清坐标。
	return errors.Is(err, errCloudTaskTerminal) || errors.Is(err, errCloudTaskGone) ||
		errors.Is(err, sproxyclient.ErrNotFound) || errors.Is(err, context.DeadlineExceeded)
}

// recordArtifacts 记录产物取用坐标（转存 URL + cloud 桶任务坐标）：无论走哪条路径，
// 都让上层/人工有据可取（对抗性评审 P1-2：默认无产物时也要有线索）。
func (d *SproxyCloudDownloader) recordArtifacts(obj *model.DownloadObject, task *sproxyclient.CloudTask) {
	if task == nil {
		return
	}
	if task.TransferURL != "" {
		setExtra(obj, "transfer_url", task.TransferURL)
	}
	if task.ID != "" {
		setExtra(obj, extraKeyCloudTaskID, task.ID)
	}
	if task.Filename != "" {
		setExtra(obj, "cloud_task_filename", task.Filename)
	}
}

// cloudTarget 是一条待提交目标（Extra.files 元素）。
type cloudTarget struct {
	URL    string         // 分享 URL（可提交）
	Path   string         // 转存卷内路径
	Target string         // 分享内文件名（spx_target）
	Meta   map[string]any // 该文件独立的业务 meta（share_file_name/share_hash/role 等）
}

// cloudTargets 从 obj.Extra["files"] 解析多目标（>1 才有意义）。
// 兼容内存形态（[]map[string]string）与 mongo 往返形态（[]any + map），
// 键名 url/path/target（见 sdserver buildSproxyTargets 的唯一构造）。
func cloudTargets(obj *model.DownloadObject) []cloudTarget {
	if obj == nil {
		return nil
	}
	obj.RLock()
	raw := obj.Extra["files"]
	obj.RUnlock()
	raw = normalizeExtra(raw) // bson.A/bson.D → []any/map[string]any
	var out []cloudTarget
	switch list := raw.(type) {
	case []map[string]string:
		for _, m := range list {
			out = append(out, cloudTarget{URL: m["url"], Path: m["path"], Target: m["target"]})
		}
	case []map[string]any:
		for _, m := range list {
			tg := cloudTarget{URL: asString(m["url"]), Path: asString(m["path"]), Target: asString(m["target"])}
			if meta, ok := m["meta"].(map[string]any); ok {
				tg.Meta = meta
			}
			out = append(out, tg)
		}
	case []any:
		for _, it := range list {
			m, ok := it.(map[string]any)
			if !ok {
				continue
			}
			tg := cloudTarget{
				URL: asString(m["url"]), Path: asString(m["path"]), Target: asString(m["target"]),
			}
			if meta, ok := m["meta"].(map[string]any); ok {
				tg.Meta = meta
			}
			out = append(out, tg)
		}
	}
	// 过滤空 URL（脏数据不参与提交）
	clean := out[:0]
	for _, tg := range out {
		if strings.TrimSpace(tg.URL) != "" {
			clean = append(clean, tg)
		}
	}
	return clean
}

// asString 宽松取字符串（BSON/JSON 解码值）。
func asString(v any) string {
	s, _ := v.(string)
	return s
}

// downloadTargets 逐文件提交 + 轮询 + 落产物（分卷全套/字幕）。
//
// 顺序执行：同一分享的直链 CDN 对并发有限速，串行简单可靠；每个目标的云端任务
// 独立（不同 URL），失败整体返回错误（已成功的产物坐标已记录，重试按 target 复用）。
func (d *SproxyCloudDownloader) downloadTargets(ctx context.Context, obj *model.DownloadObject, headers map[string]string, targets []cloudTarget) error {
	for i, tg := range targets {
		if err := ctx.Err(); err != nil {
			return err
		}
		shareURL := withTargetFileParam(tg.URL, tg.Target)
		if !isHTTPURL(shareURL) {
			return fmt.Errorf("%w: sproxy_cloud 仅支持 http(s) URL: %s", download.ErrNoTry, truncate(shareURL, 80))
		}
		taskID, err := d.submitTarget(ctx, obj, shareURL, tg, headers)
		if err != nil {
			return fmt.Errorf("sproxy_cloud submit[%d/%d] %s: %w", i+1, len(targets), truncate(tg.Target, 60), err)
		}
		task, err := d.pollResult(ctx, taskID)
		if err != nil {
			// cloud_only 转存完成后 sproxy auto-clean 的同一兼容路径（逐目标）。
			if recovered, rerr := d.recoverAutoCleanedTarget(ctx, obj, taskID, tg); rerr == nil && recovered != nil {
				slog.Info("Sproxy cloud target auto-cleaned after transfer; recovered", "task_id", taskID, "target", tg.Target)
				task = recovered
			} else {
				if isStaleTaskErr(err) {
					clearTargetTaskID(obj, tg)
				}
				return fmt.Errorf("sproxy_cloud task %s: %w", taskID, err)
			}
		}
		if task != nil && strings.EqualFold(task.IntegrityStatus, "damaged") {
			clearTargetTaskID(obj, tg)
			return fmt.Errorf("sproxy_cloud: 源文件完整性校验未通过（integrity_status=damaged）: %s", tg.Target)
		}
		d.recordTargetArtifacts(obj, tg, task)
		// 本地拉回：多目标时 SavePath 是目录语义 → 追加文件名（避免互相覆盖）。
		if err := d.localDownloadTarget(ctx, obj, task, tg); err != nil {
			return err
		}
	}
	obj.SetProgress(100)
	return nil
}

// submitTarget 提交单目标（按 target 复用云端任务坐标；重试不重复建任务）。
func (d *SproxyCloudDownloader) submitTarget(ctx context.Context, obj *model.DownloadObject, shareURL string, tg cloudTarget, headers map[string]string) (string, error) {
	if tid := targetTaskID(obj, tg); tid != "" {
		slog.Info("Sproxy cloud reuse existing task", "task_id", tid, "target", tg.Target)
		return tid, nil
	}
	tid, err := d.submitWithOpts(ctx, shareURL, obj.SavePath, submitOpts{pathOverride: tg.Path, metaExtra: tg.Meta}, headers, obj)
	if err != nil {
		return "", err
	}
	setTargetTaskID(obj, tg, tid)
	return tid, nil
}

// extraKeyCloudTaskIDs 是多目标任务的坐标表（target 文件名 → cloud task id）。
const extraKeyCloudTaskIDs = "cloud_task_ids"

// targetTaskID 读某目标的已提交任务坐标。
func targetTaskID(obj *model.DownloadObject, tg cloudTarget) string {
	m := extraMap(obj, extraKeyCloudTaskIDs)
	if m == nil {
		return ""
	}
	s, _ := m[targetKey(tg)].(string)
	return s
}

// setTargetTaskID 记录某目标的云端任务坐标（供重试复用）。
func setTargetTaskID(obj *model.DownloadObject, tg cloudTarget, id string) {
	obj.Lock()
	if obj.Extra == nil {
		obj.Extra = make(map[string]any)
	}
	m, _ := obj.Extra[extraKeyCloudTaskIDs].(map[string]any)
	if m == nil {
		m = make(map[string]any)
		obj.Extra[extraKeyCloudTaskIDs] = m
	}
	m[targetKey(tg)] = id
	obj.Unlock()
}

// clearTargetTaskID 清除失效目标坐标（重试时重新提交）。
func clearTargetTaskID(obj *model.DownloadObject, tg cloudTarget) {
	obj.Lock()
	if m, _ := obj.Extra[extraKeyCloudTaskIDs].(map[string]any); m != nil {
		delete(m, targetKey(tg))
	}
	obj.Unlock()
}

// targetKey 是坐标表的键：优先 spx_target（文件级唯一），退化用 URL。
func targetKey(tg cloudTarget) string {
	if s := strings.TrimSpace(tg.Target); s != "" {
		return s
	}
	return tg.URL
}

// recordTargetArtifacts 记录单目标产物坐标（transfer_url 列表 + 任务 id）。
func (d *SproxyCloudDownloader) recordTargetArtifacts(obj *model.DownloadObject, tg cloudTarget, task *sproxyclient.CloudTask) {
	if task == nil {
		return
	}
	if task.ID != "" {
		setTargetTaskID(obj, tg, task.ID)
	}
	if task.TransferURL == "" {
		return
	}
	obj.Lock()
	if obj.Extra == nil {
		obj.Extra = make(map[string]any)
	}
	list, _ := obj.Extra["transfer_urls"].([]any)
	// 幂等：重试/复用同一目标时替换既有条目（否则重试会累积重复产物坐标）。
	entry := map[string]any{"target": tg.Target, "path": tg.Path, "url": task.TransferURL}
	replaced := false
	for i, it := range list {
		if m, ok := it.(map[string]any); ok && asString(m["target"]) == tg.Target {
			list[i] = entry
			replaced = true
			break
		}
	}
	if !replaced {
		list = append(list, entry)
	}
	obj.Extra["transfer_urls"] = list
	// 首条同时写单值键（兼容既有消费方/UI）。
	if _, ok := obj.Extra["transfer_url"]; !ok {
		obj.Extra["transfer_url"] = task.TransferURL
	}
	obj.Unlock()
}

// localDownloadTarget 多目标本地拉回：SavePath 视为目录（追加文件名），
// 单文件语义由 localDownload 保持（零回归）。
func (d *SproxyCloudDownloader) localDownloadTarget(ctx context.Context, obj *model.DownloadObject, task *sproxyclient.CloudTask, tg cloudTarget) error {
	if d.cloudOnly || task == nil {
		return nil
	}
	name := strings.TrimSpace(tg.Target)
	if name == "" {
		name = task.Filename
	}
	if name == "" {
		return d.localDownload(ctx, obj, task)
	}
	if d.sig == nil {
		return fmt.Errorf("sproxy_cloud: 本地下载需要 SproxySig 凭据；或设 cloud_only: true 只留云端")
	}
	savePath := strings.TrimSpace(obj.SavePath)
	if savePath == "" {
		return d.localDownload(ctx, obj, task)
	}
	// 多目标：SavePath 视为目录（取父目录 + 文件名），避免互相覆盖。
	dest := filepath.Join(filepath.Dir(savePath), filepath.Base(name))
	if err := d.pullBackToSavePath(ctx, task, dest); err != nil {
		return fmt.Errorf("sproxy_cloud pullback %s: %w", task.ID, err)
	}
	return nil
}

// localDownload 默认路径：cloud_only=false 时用 kind=cloud_task 把原始文件拉到本地
// SavePath。无法执行时显式报错（静默跳过会让对象标 completed 但本地无产物）。
func (d *SproxyCloudDownloader) localDownload(ctx context.Context, obj *model.DownloadObject, task *sproxyclient.CloudTask) error {
	if d.cloudOnly {
		return nil
	}
	if d.sig == nil {
		return fmt.Errorf("sproxy_cloud: 本地下载需要 SproxySig 凭据（access_key/access_key_secret/access_key_id）；或设 cloud_only: true 只留云端")
	}
	if obj.SavePath == "" {
		return fmt.Errorf("sproxy_cloud: 本地下载需要对象 SavePath（为空无法落盘）；或设 cloud_only: true 只留云端")
	}
	if task == nil || task.Filename == "" {
		return fmt.Errorf("sproxy_cloud: pullback 缺少任务产物坐标（task/filename 为空）")
	}
	if err := d.pullBackToSavePath(ctx, task, obj.SavePath); err != nil {
		return fmt.Errorf("sproxy_cloud pullback %s: %w", task.ID, err)
	}
	return nil
}

// ctxFileReader 在每次 Read 前检查 context，让 checksum.Reader 可被取消。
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

// verifyLocalFileChecksum 用 sproxy pkg/checksum 复算本地文件 SHA-256 并与期望值比较；
// want 为空时跳过（兼容无 checksum 的旧服务端/下载器）。
func verifyLocalFileChecksum(ctx context.Context, path, want string) error {
	want = strings.ToLower(strings.TrimSpace(want))
	if want == "" {
		return nil
	}
	if ctx == nil {
		ctx = context.Background()
	}
	f, err := os.Open(path)
	if err != nil {
		return fmt.Errorf("open 校验文件: %w", err)
	}
	defer f.Close()
	got, err := checksum.Reader(ctxFileReader{ctx: ctx, r: f})
	if err != nil {
		return fmt.Errorf("本地 sha256 计算失败: %w", err)
	}
	if !checksum.Equal(got, want) {
		return fmt.Errorf("本地 sha256 不一致: want=%s got=%s", want, got)
	}
	return nil
}

// pullBackToSavePath 用 FileClient 以 kind=cloud_task 下载任务原始文件到本地 SavePath。
func (d *SproxyCloudDownloader) pullBackToSavePath(ctx context.Context, task *sproxyclient.CloudTask, savePath string) error {
	// 原子落盘：先写 .partial，成功后 rename 到 savePath。直接写 savePath 时，进程被强杀/
	// 中断会留下“尺寸像完成、内容却是零/混合”的假完成文件（对抗性评审 P2-5）。
	tmp := savePath + ".partial"
	// 服务端 cloud_task 下载 filename=<taskID>/<file>（resolveCloudTaskPath 契约）
	if err := d.sig.ChunkedDownload(ctx, task.ID+"/"+task.Filename, tmp,
		sproxyclient.WithChunkedKind(sproxyclient.DownloadKindCloudTask)); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	// 数据完整性：服务端任务提供了 SHA-256 checksum 时，先本地复算比对再改名，
	// 防止下载链路静默损坏被当成 completed 产物。
	if err := verifyLocalFileChecksum(ctx, tmp, task.Checksum); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("pullback verify %s: %w", savePath, err)
	}
	if err := os.Rename(tmp, savePath); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("pullback rename %s: %w", savePath, err)
	}
	return nil
}

// pickURL 选择提交给 sproxy 云端下载的 URL：
//  1. PikPak 分享链接优先（magnet_list[].keepshare → files[].url → obj.URL 若为分享链接）
//  2. 否则回落到 obj.URL——**通用**：任意 URL 都可交给 sproxy cloud download，
//     由其 downloaderFor 按 URL 自动发现后端（非只做 PikPak）。
//
// 注：magnet_list 里的纯 magnet（`magnet:`/`bt:`）走 Gopeed P2P 分支，云端下载解析不回
// 分享直链 → 不采集（正确忽略），此时回落 obj.URL。
func (d *SproxyCloudDownloader) pickURL(obj *model.DownloadObject) string {
	if obj == nil {
		return ""
	}
	obj.RLock()
	defer obj.RUnlock()
	// ① magnet_list[].keepshare（与 gopeed 同源解析）
	if u := d.shareFromMagnetList(obj); u != "" {
		return u
	}
	// ② files[] 分享链接
	if u := d.shareFromFiles(obj); u != "" {
		return u
	}
	// ③ 通用回落：obj.URL（任意 URL 交 sproxy 云端下载）
	return strings.TrimSpace(obj.URL)
}

// shareFromMagnetList 从 magnet_list 取第一个 keepshare 分享直链（keepshare.org/<id>/magnet: 形态）。
func (d *SproxyCloudDownloader) shareFromMagnetList(obj *model.DownloadObject) string {
	raw, ok := obj.Extra["magnet_list"].([]map[string]string)
	if ok {
		for _, m := range raw {
			if u := strings.TrimSpace(m["keepshare"]); u != "" && isShareURL(u) {
				return u
			}
		}
		return ""
	}
	if fa, ok := obj.Extra["magnet_list"].([]any); ok {
		for _, it := range fa {
			if m, ok2 := it.(map[string]any); ok2 {
				if u, _ := m["keepshare"].(string); u != "" && isShareURL(u) {
					return u
				}
			}
		}
	}
	return ""
}

// shareFromFiles 从 obj.Extra.files 取第一个分享链接（keepshare/mypikpak）。
func (d *SproxyCloudDownloader) shareFromFiles(obj *model.DownloadObject) string {
	if raw, ok := obj.Extra["files"].([]map[string]string); ok {
		for _, f := range raw {
			if u := strings.TrimSpace(f["url"]); u != "" && isShareURL(u) {
				return u
			}
		}
	}
	if fa, ok := obj.Extra["files"].([]any); ok {
		for _, it := range fa {
			if fm, ok := it.(map[string]any); ok {
				if u, _ := fm["url"].(string); u != "" && isShareURL(u) {
					return u
				}
			}
		}
	}
	return ""
}

// isShareURL 判断是否为 PikPak 分享 URL（keepshare / mypikpak / mypikpak.net）。
func isShareURL(u string) bool {
	low := strings.ToLower(u)
	return strings.Contains(low, "keepshare.org/") ||
		strings.Contains(low, "keepshare.cc/") ||
		strings.Contains(low, "mypikpak.com/s/") ||
		strings.Contains(low, "mypikpak.net/s/")
}

// submit POST 到 sproxy cloud download，返回 task id。
// headers 只加在**调用 sproxy 的 API 请求**上（便于前置网关鉴权/追踪）；
// 注意：pinned 版 sproxy 的 POST /api/cloud/download 请求体**不含**下载头字段，
// 服务端不消费这些头，因此它们不会传给源站（此处不做能力声明）。
// SproxySig 路径用 FileClient（RequestRaw 透传 headers + 签名）；Bearer 路径走 HTTP 直连。
func (d *SproxyCloudDownloader) submit(ctx context.Context, shareURL, savePath string, headers map[string]string, obj *model.DownloadObject) (string, error) {
	return d.submitWithOpts(ctx, shareURL, savePath, submitOpts{}, headers, obj)
}

// submitOpts 是单次提交的可选覆盖（分卷全套逐文件：独立转存路径 + 独立业务 meta）。
type submitOpts struct {
	pathOverride string         // 转存卷内路径（空 = 按对象/静态配置）
	metaExtra    map[string]any // 覆盖/追加的业务 meta（与对象级 meta_extra 合并，后者优先）
}

// submitWithOpts 同 submit，但可覆盖转存路径与业务 meta。
func (d *SproxyCloudDownloader) submitWithOpts(ctx context.Context, shareURL, savePath string, opts submitOpts, headers map[string]string, obj *model.DownloadObject) (string, error) {
	if d.sigEnabled && d.sig != nil {
		return d.submitSig(ctx, shareURL, savePath, opts, headers, obj)
	}
	body := map[string]any{"url": shareURL}
	d.applyProducePolicy(body) // save / download_local 显式声明
	if savePath != "" {
		name := baseName(savePath)
		if err := validateSaveName(name); err != nil {
			return "", err
		}
		body["filename"] = name
	}
	if tr := d.transferSpecWithPath(obj, opts.pathOverride); tr != nil {
		body["transfer"] = tr
	}
	if me := d.mergedMetaExtra(obj, opts.metaExtra); len(me) > 0 {
		// 业务元数据透传（sproxy 合并进目标卷 meta）。**回归修复**：PR #174 的 squash
		// 基于旧分支，丢失了该透传 ⇒ 转存产物 meta 缺 code/title 等业务键
		// （2026-10-28 恢复；多目标时逐文件覆盖 share_file_name/share_hash）。
		body[extraKeyMetaExtra] = me
	}
	b, _ := json.Marshal(body)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, d.apiURL, strings.NewReader(string(b)))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range headers {
		if k == "" || v == "" {
			continue
		}
		req.Header.Set(k, v)
	}
	if d.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiToken)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	respBody, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(respBody), 200))
	}
	var out struct {
		ID string `json:"id"`
	}
	if err := json.Unmarshal(respBody, &out); err != nil {
		return "", fmt.Errorf("decode submit response: %w", err)
	}
	if out.ID == "" {
		return "", fmt.Errorf("submit response missing task id")
	}
	return out.ID, nil
}

// errSubmitUnauthorized 仅用于 pipe.Retry 内部触发 401 轮换后的有限重试（不对外暴露）。
var errSubmitUnauthorized = errors.New("submit unauthorized")

// submitSig 用 SproxySig 客户端提交（RequestRaw 带签名 + 透传自定义 headers）。
// TransferVolume 非空 → 请求体带 transfer（master 新三行为：转存到卷）。
// 401（签名失效）触发轮换后**有限次重试**（评审 P1-1：无界递归 → DoS）；
// 重试次数耗尽后返回显式错误（不静默降级）。
func (d *SproxyCloudDownloader) submitSig(ctx context.Context, shareURL, savePath string, opts submitOpts, headers map[string]string, obj *model.DownloadObject) (string, error) {
	const maxSubmitRetry = 2
	const submitAttempts = maxSubmitRetry + 1
	var outID string
	err := pipe.Retry(ctx, pipe.Env{}, pipe.Policy{
		Attempts:  submitAttempts,
		Retryable: func(err error) bool { return errors.Is(err, errSubmitUnauthorized) },
	}, func(ctx context.Context, attempt int) error {
		body := map[string]any{"url": shareURL}
		d.applyProducePolicy(body) // save / download_local 显式声明
		if savePath != "" {
			name := baseName(savePath)
			if err := validateSaveName(name); err != nil {
				return err
			}
			body["filename"] = name
		}
		if tr := d.transferSpecWithPath(obj, opts.pathOverride); tr != nil {
			body["transfer"] = tr
		}
		if me := d.mergedMetaExtra(obj, opts.metaExtra); len(me) > 0 {
			// 业务元数据透传（sproxy 合并进目标卷 meta）；多目标逐文件覆盖。
			body[extraKeyMetaExtra] = me
		}
		b, _ := json.Marshal(body)
		hdr := make(http.Header)
		for k, v := range headers {
			if k == "" || v == "" {
				continue
			}
			hdr.Set(k, v)
		}
		resp, err := d.sig.RequestRaw(ctx, http.MethodPost, cloudDownloadPath, strings.NewReader(string(b)), hdr)
		if err != nil {
			return err
		}
		respBody, _ := io.ReadAll(resp.Body)
		resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			// 仅 401 触发轮换重试（有限次）；其它错误直接返回
			if resp.StatusCode == http.StatusUnauthorized && attempt < submitAttempts {
				if rerr := d.rotateOnce(); rerr == nil {
					return errSubmitUnauthorized // 换新 SK 后重试
				}
			}
			return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(respBody), 200))
		}
		var out struct {
			ID string `json:"id"`
		}
		if err := json.Unmarshal(respBody, &out); err != nil {
			return fmt.Errorf("decode submit response: %w", err)
		}
		if out.ID == "" {
			return fmt.Errorf("submit response missing task id")
		}
		outID = out.ID
		return nil
	})
	if err != nil {
		return "", err
	}
	return outID, nil
}

// sleepCtx 等待 d 时长或 ctx 结束；返回 false 表示 ctx 已取消（调用方应停止轮询）。
func sleepCtx(ctx context.Context, d time.Duration) bool {
	return pipe.Sleep(ctx, d) == nil
}

// errRotateRateLimited 表示主动轮换被 1h 限频挡住（未真正换 SK）。401 应急路径据此
// 放弃「用旧 SK 继续重试」，避免白耗有限重试次数后仍失败。
var errRotateRateLimited = errors.New("rotate rate limited")

// errCloudTaskTerminal 表示 sproxy 侧任务进入终态失败（failed/error/cancelled）：
// 该 cloud_task_id 已失效，重试必须重新提交而非复用。
var errCloudTaskTerminal = errors.New("cloud task terminal status")

// cancelRemoteTimeout 是 Cancel 连带取消 sproxy 侧任务的超时（best-effort）。
const cancelRemoteTimeout = 10 * time.Second

// errCloudTaskGone 表示 sproxy 侧任务已不存在（404，如服务重启/清理）：
// 该 cloud_task_id 同样已失效，重试必须重新提交。
var errCloudTaskGone = errors.New("cloud task gone")

// clearExtra 删除 obj.Extra 字段（加锁）。
func clearExtra(obj *model.DownloadObject, key string) {
	obj.Lock()
	delete(obj.Extra, key)
	obj.Unlock()
}

// extraString 读 obj.Extra 字符串字段（加锁）。
func extraString(obj *model.DownloadObject, key string) string {
	obj.RLock()
	defer obj.RUnlock()
	s, _ := obj.Extra[key].(string)
	return s
}

// setExtra 写 obj.Extra 字段（加锁，惰性初始化 map）。
func setExtra(obj *model.DownloadObject, key string, value any) {
	obj.Lock()
	if obj.Extra == nil {
		obj.Extra = make(map[string]any)
	}
	obj.Extra[key] = value
	obj.Unlock()
}

// mergedMetaExtra 合并对象级 meta_extra 与目标级覆盖（目标级优先：分卷/字幕各自的
// share_file_name/share_hash/role 必须逐文件正确，不能用首个文件的值）。
func extraMap(obj *model.DownloadObject, key string) map[string]any {
	if obj == nil {
		return nil
	}
	obj.RLock()
	defer obj.RUnlock()
	if m, ok := obj.Extra[key].(map[string]any); ok {
		return m
	}
	// mongo 读回形态：内嵌文档是 bson.D ⇒ 直接断言恒失败（meta_extra 透传静默丢失）。
	if m, ok := normalizeExtra(obj.Extra[key]).(map[string]any); ok {
		return m
	}
	return nil
}

func (d *SproxyCloudDownloader) mergedMetaExtra(obj *model.DownloadObject, override map[string]any) map[string]any {
	base := extraMap(obj, extraKeyMetaExtra)
	if len(override) == 0 {
		return base
	}
	out := make(map[string]any, len(base)+len(override))
	maps.Copy(out, base)
	for k, v := range override {
		if k != "" && v != nil {
			out[k] = v
		}
	}
	return out
}

// transferSpecWithPath 同 transferSpec，但可显式指定卷内路径（分卷全套：每个文件一个路径；
// 空则按对象 Extra[transfer_path] → 静态 TransferPath 回退）。
func (d *SproxyCloudDownloader) transferSpecWithPath(obj *model.DownloadObject, pathOverride string) map[string]any {
	vol := d.transferVol
	if obj != nil {
		if v := strings.TrimSpace(extraString(obj, extraKeyTransferVolume)); v != "" {
			vol = v
		}
	}
	if vol == "" {
		return nil
	}
	tr := map[string]any{"volume": vol}
	// 优先级：显式覆盖（分卷逐文件）> 对象级 Extra[transfer_path] > 静态 TransferPath。
	p := strings.TrimSpace(pathOverride)
	if p == "" && obj != nil {
		p = strings.TrimSpace(extraString(obj, extraKeyTransferPath))
	}
	if p == "" {
		p = strings.TrimSpace(d.transferPath)
	}
	if p != "" {
		tr["path"] = p
	}
	return tr
}

// rotateOnce 调用一次 RenewAccessKey（热替换新 SK；失败 Warn 下轮重试）。
// 成功后记录新 SK 的过期时间（供提前 24h 主动轮换调度）。
//
// single-flight：持锁跨整个 renew——并发调用（多任务同日进入 24h 窗口/同时 401）
// 中先到者真正 renew，其余阻塞到其完成；完成后因 lastRotate 已刷新（<1h）而直接
// 返回成功（此时会话已是新 SK，语义正确），既无并发重复 renew（对抗性评审 P1-4），
// 也不会让等待者拿旧 SK 白消耗重试次数（对抗性评审 P2-4）。
func (d *SproxyCloudDownloader) rotateOnce() error {
	if d.sig == nil {
		return fmt.Errorf("sproxy sig client not initialized")
	}
	d.rotateMu.Lock()
	defer d.rotateMu.Unlock()
	now := d.now()
	// 近期已轮换（1h 内）→ 复用结果，不重复 renew（并发等待者在此路径返回）。
	if !d.lastRotate.IsZero() && now.Sub(d.lastRotate) < rotateIntervalGap {
		return errRotateRateLimited
	}
	res, err := d.sig.RenewAccessKey(d.reqCtx())
	if err != nil {
		slog.Warn("sproxy sig renew failed", "err", err)
		return err
	}
	slog.Info("sproxy sig key rotated", "sk_id", res.SKID, "expires", res.ExpiresAt)
	if !res.ExpiresAt.IsZero() {
		d.expireAt = res.ExpiresAt
	}
	d.lastRotate = now
	return nil
}

// ensureRotatedBeforeSubmit 提交前检查：若凭证进入「到期前 24h 窗口」且距上次轮换
// >1h，触发一次轮换（直到成功；失败仅 Warn，下个任务/下小时重试——不阻塞提交）。
// 用于推进「提前 24h 每小时轮换直到成功」的调度。
func (d *SproxyCloudDownloader) ensureRotatedBeforeSubmit() error {
	if d.sig == nil {
		return nil
	}
	d.rotateMu.Lock()
	expireAt := d.expireAt
	lastRotate := d.lastRotate
	d.rotateMu.Unlock()
	now := d.now()
	// 未记录到期时间（尚未 renew 过）→ 无可调度；等 401 触发
	if expireAt.IsZero() {
		return nil
	}
	// 距到期 >24h → 不轮换
	if now.Add(rotateAhead).Before(expireAt) {
		return nil
	}
	// 距上次轮换 <1h → 限频跳过
	if !lastRotate.IsZero() && now.Sub(lastRotate) < rotateIntervalGap {
		return nil
	}
	// 进窗口：每小时轮换直到成功（失败返错，由调用方决定是否继续）
	return d.rotateOnce()
}

// poll 轮询 sproxy cloud download 任务状态直到 done/failed/timeout。
// 非 2xx 且非 timeout 的错误（404 任务不存在/服务端异常）连续失败 N 次短路返回，
// 避免无限 sleep 到总超时（默认 3h）空等。
// SproxySig 路径：遇 401（签名失效）触发 RenewAccessKey 轮换后重试（pollWithRotate）。
// pollResult 轮询直到完成，返回最终 CloudTask（含 transfer_url / filename 供转存记录与拉回）。
// SproxySig 路径：遇 401（签名失效）触发 RenewAccessKey 轮换后重试（pollWithRotate）。
// recoverAutoCleanedTask 处理 cloud_only 转存完成后 sproxy auto-clean（save=false）导致
// task GET 404 的窗口：known transfer target 已存在即视为成功，合成 completed task。
func (d *SproxyCloudDownloader) recoverAutoCleanedTask(ctx context.Context, obj *model.DownloadObject, taskID string) (*sproxyclient.CloudTask, error) {
	if !d.cloudOnly || d.sig == nil || obj == nil {
		return nil, nil
	}
	volume := extraString(obj, extraKeyTransferVolume)
	if volume == "" {
		volume = d.transferVol
	}
	target := extraString(obj, extraKeyTransferPath)
	if target == "" {
		target = d.transferPath
	}
	return d.recoverAutoCleanedPath(ctx, taskID, volume, target)
}

func (d *SproxyCloudDownloader) recoverAutoCleanedTarget(ctx context.Context, obj *model.DownloadObject, taskID string, tg cloudTarget) (*sproxyclient.CloudTask, error) {
	if !d.cloudOnly || d.sig == nil || obj == nil {
		return nil, nil
	}
	volume := extraString(obj, extraKeyTransferVolume)
	if volume == "" {
		volume = d.transferVol
	}
	target := tg.Path
	if target == "" {
		target = d.transferPath
	}
	return d.recoverAutoCleanedPath(ctx, taskID, volume, target)
}

func (d *SproxyCloudDownloader) recoverAutoCleanedPath(ctx context.Context, taskID, volume, target string) (*sproxyclient.CloudTask, error) {
	if volume == "" || target == "" {
		return nil, nil
	}
	client := d.sig
	if d.sig.Volume() != volume {
		if d.sk == "" {
			return nil, nil
		}
		opts := []sproxyclient.Option{
			sproxyclient.WithAccessKey(d.ak, d.sk),
			sproxyclient.WithAccessKeyID(d.skid),
			sproxyclient.WithVolume(volume),
		}
		if d.insecureTLS {
			opts = append(opts, sproxyclient.WithInsecureTLS())
		}
		client = sproxyclient.NewFileClient(d.apiBase(), opts...)
	}
	fi, err := client.Stat(ctx, target)
	if err != nil || fi == nil || fi.IsDir {
		return nil, err
	}
	return &sproxyclient.CloudTask{
		ID: taskID, Status: "completed", Filename: pathpkg.Base(target),
		TransferURL: "local://" + volume + "/" + strings.TrimPrefix(target, "/"),
	}, nil
}

func (d *SproxyCloudDownloader) pollResult(ctx context.Context, taskID string) (*sproxyclient.CloudTask, error) {
	if d.sigEnabled && d.sig != nil {
		return d.pollWithRotateResult(ctx, taskID)
	}
	const maxConsecutiveErr = 3
	deadline := time.Now().Add(d.timeout)
	statusURL := d.statusURL(taskID)
	consecErr := 0
	for {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out after %s", d.timeout)
		}
		var out struct {
			Status          string `json:"status"`
			TransferURL     string `json:"transfer_url"`
			Filename        string `json:"filename"`
			IntegrityStatus string `json:"integrity_status"`
		}
		if err := d.getJSON(ctx, statusURL, &out); err != nil {
			// 轮询失败（404 任务不存在/服务端异常）——连续失败 N 次短路返回，避免 3h 空等
			consecErr++
			if consecErr >= maxConsecutiveErr {
				return nil, fmt.Errorf("task %s poll failed %d consecutive times: %w", taskID, consecErr, err)
			}
			if !sleepCtx(ctx, d.pollEvery) {
				return nil, ctx.Err()
			}
			continue
		}
		consecErr = 0
		switch out.Status {
		case "completed", "done":
			return &sproxyclient.CloudTask{
				ID: taskID, Status: out.Status, TransferURL: out.TransferURL,
				Filename: out.Filename, IntegrityStatus: out.IntegrityStatus,
			}, nil
		case "failed", "error", "cancelled":
			return nil, fmt.Errorf("%w: %q", errCloudTaskTerminal, out.Status)
		}
		if !sleepCtx(ctx, d.pollEvery) {
			return nil, ctx.Err()
		}
	}
}

// pollWithRotateResult 用 SproxySig 客户端轮询（GetCloudTask），**仅 401**（签名失效）
// 才触发 RenewAccessKey 轮换（评审 P1-A/P1-2：5xx/网络错误不轮换，防凭据风暴）；
// 轮换成功后用新 SK 继续轮询，连续错误仍计数短路。
func (d *SproxyCloudDownloader) pollWithRotateResult(ctx context.Context, taskID string) (*sproxyclient.CloudTask, error) {
	const maxConsecutiveErr = 3
	const maxPollRotate = 2 // 单次轮询会话的轮换次数上限（防持久 401 → renew 风暴）
	deadline := time.Now().Add(d.timeout)
	consecErr := 0
	rotateTries := 0
	for {
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("timed out after %s", d.timeout)
		}
		task, err := d.sig.GetCloudTask(ctx, taskID)
		if err != nil {
			// 404（任务不存在）→ 连续计数短路；其它（500/网络）同样计数——不轮换
			if !isUnauthorizedErr(err) {
				consecErr++
				if consecErr >= maxConsecutiveErr {
					return nil, fmt.Errorf("task %s poll failed %d consecutive times: %w", taskID, consecErr, err)
				}
				if !sleepCtx(ctx, d.pollEvery) {
					return nil, ctx.Err()
				}
				continue
			}
			// 仅 401：轮换后重试——单次轮询会话有轮换次数上限（对抗性评审
			// P1-3：无上限会在持久 401 下每 pollEvery 触发一次 renew 风暴）。
			if rotateTries < maxPollRotate {
				rotateTries++
				if rerr := d.rotateOnce(); rerr == nil {
					if !sleepCtx(ctx, d.pollEvery) {
						return nil, ctx.Err()
					}
					continue
				}
			}
			consecErr++
			if consecErr >= maxConsecutiveErr {
				return nil, fmt.Errorf("task %s poll failed %d consecutive times: %w", taskID, consecErr, err)
			}
			if !sleepCtx(ctx, d.pollEvery) {
				return nil, ctx.Err()
			}
			continue
		}
		consecErr = 0
		switch task.Status {
		case "completed", "done":
			return task, nil
		case "failed", "error", "cancelled":
			return nil, fmt.Errorf("%w: %q", errCloudTaskTerminal, task.Status)
		}
		if !sleepCtx(ctx, d.pollEvery) {
			return nil, ctx.Err()
		}
	}
}

// isUnauthorizedErr 判断错误是否为 401（签名失效）。
// go.mod pin 的 sproxy 版本已导出 ErrUnauthorized 哨兵（HTTP 401 → errors.Is 精确命中）；
// 保留 401 文案回退以兼容旧版 sproxy。
func isUnauthorizedErr(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, sproxyclient.ErrUnauthorized) {
		return true
	}
	// 回退：旧版 sproxy 无哨兵时按 401 文案判断。
	return strings.Contains(err.Error(), "(HTTP 401)")
}

// getJSON GET 请求并解析 JSON。
func (d *SproxyCloudDownloader) getJSON(ctx context.Context, url string, out any) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return err
	}
	if d.apiToken != "" {
		req.Header.Set("Authorization", "Bearer "+d.apiToken)
	}
	resp, err := d.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		b, _ := io.ReadAll(resp.Body)
		if resp.StatusCode == http.StatusNotFound {
			// 任务已不存在（sproxy 重启/清理）→ 该 cloud_task_id 已失效
			return fmt.Errorf("%w: %s", errCloudTaskGone, truncate(string(b), 200))
		}
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, truncate(string(b), 200))
	}
	return json.NewDecoder(resp.Body).Decode(out)
}

// baseName 返回路径的文件名（不含目录）。
func baseName(p string) string {
	if i := strings.LastIndexAny(p, "/\\"); i >= 0 {
		return p[i+1:]
	}
	return p
}

// withTargetFileParam 把 spx_target 参数叠加到分享 URL（已有则覆盖；target 空 = 原样）。
// 语义对齐 sproxy cloud_download_handler 的 target_file 字段（同键参数）。
func withTargetFileParam(rawURL, target string) string {
	if strings.TrimSpace(target) == "" {
		return rawURL
	}
	u, err := url.Parse(strings.TrimSpace(rawURL))
	if err != nil {
		return rawURL
	}
	q := u.Query()
	q.Set("spx_target", target)
	u.RawQuery = q.Encode()
	return u.String()
}
