// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package config

import (
	"log/slog"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/cocomhub/download-manager/pkg/logutil"
)

const defaultUserAgent = "Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/145.0.0.0 Safari/537.36"

// Gopeed 后端默认值（ValidateAndClamp 与 NewGopeedDownloader 兜底共用）。
const (
	// DefaultGopeedRPCURL 是 Gopeed 后端默认 REST API 地址。
	DefaultGopeedRPCURL = "http://127.0.0.1:9999"
	// DefaultPollIntervalSecs 是 Gopeed 任务状态轮询间隔（秒）。
	DefaultPollIntervalSecs = 3
	// DefaultTimeoutSecs 是 Gopeed 任务下载总超时（秒）。
	DefaultTimeoutSecs = 600
)

// DefaultBandwidthPath is the default URL path suffix for proxy bandwidth probing.
const DefaultBandwidthPath = "/bandwidth"

type Config struct {
	Server           Server                     `yaml:"server" json:"server"`
	Log              logutil.LogConfig          `yaml:"log" json:"log"`
	Mongo            []MongoSource              `yaml:"mongo" json:"mongo"`
	Downloader       Downloader                 `yaml:"downloader" json:"downloader"`
	Sproxy           Sproxy                     `yaml:"sproxy" json:"sproxy"`
	RemoteSave       RemoteSaveSettings         `yaml:"remote_save" json:"remote_save"`
	TaskScan         TaskScan                   `yaml:"task_scan" json:"task_scan"`
	Runtime          Runtime                    `yaml:"runtime" json:"runtime"`
	Contexts         map[string]Context         `yaml:"contexts" json:"contexts"`
	Tasks            []Task                     `yaml:"tasks" json:"tasks"`
	TaskTypeDefaults map[string]TaskTypeDefault `yaml:"task_type_defaults" json:"task_type_defaults"`
}

type RunMode string

const (
	RunModeFull RunMode = "full"
	RunModeUI   RunMode = "ui"
)

type Runtime struct {
	LogLevel string  `yaml:"log_level" json:"log_level"` // frontend log level: trace|debug|info|warn|error|"" (off)
	Mode     RunMode `yaml:"mode" json:"mode"`
	Download struct {
		Enabled bool `yaml:"enabled" json:"enabled"`
	} `yaml:"download" json:"download"`
	Scheduler struct {
		Enabled bool `yaml:"enabled" json:"enabled"`
	} `yaml:"scheduler" json:"scheduler"`
}

type Server struct {
	HTTPPort          int        `yaml:"http_port" json:"http_port"`                     // Add port for web UI
	UIOnlyPort        int        `yaml:"ui_only_port" json:"ui_only_port"`               // Port for UI only mode
	WorkDir           string     `yaml:"work_dir" json:"work_dir"`                       // Working directory for cache etc
	LockFile          string     `yaml:"lock_file" json:"lock_file"`                     // Lock file for full mode
	UIOnlyLockFile    string     `yaml:"ui_only_lock_file" json:"ui_only_lock_file"`     // Run UI only mode, lock file for UI only mode
	DownloadRootDir   string     `yaml:"download_root_dir" json:"download_root_dir"`     // Root directory for downloads
	FilesDir          string     `yaml:"files_dir" json:"files_dir"`                     // Root directory for HTTP /files/ serving
	FilesAllowSymlink bool       `yaml:"files_allow_symlink" json:"files_allow_symlink"` // /files/ 放行符号链接逃逸（mac 系统 symlink）
	Auth              AuthConfig `yaml:"auth" json:"auth"`
	UIDefaults        UIDefaults `yaml:"ui_defaults" json:"ui_defaults"`
}

type MongoSource struct {
	Name string `yaml:"name" json:"name"`
	URI  string `yaml:"uri" json:"uri"`
}

type DcFilesystem struct {
	RootDir        string   `yaml:"root_dir" json:"root_dir"`
	LogDir         string   `yaml:"log_dir" json:"log_dir"`
	CacheDir       string   `yaml:"cache_dir" json:"cache_dir"`
	AllowPaths     []string `yaml:"allow_paths" json:"allow_paths"`
	FollowSymlinks *bool    `yaml:"follow_symlinks,omitempty" json:"follow_symlinks,omitempty"`
}

type DcHTTP struct {
	TimeoutSeconds                  int      `yaml:"timeout_seconds" json:"timeout_seconds"`
	IdleConnTimeoutSeconds          int      `yaml:"idle_conn_timeout_seconds" json:"idle_conn_timeout_seconds"`
	MaxIdleConns                    int      `yaml:"max_idle_conns" json:"max_idle_conns"`
	MaxIdleConnsPerHost             int      `yaml:"max_idle_conns_per_host" json:"max_idle_conns_per_host"`
	DefaultUserAgent                string   `yaml:"default_user_agent" json:"default_user_agent"`
	DisableInjectBrowserLikeHeaders bool     `yaml:"disable_inject_browser_like_headers" json:"disable_inject_browser_like_headers"`
	Md5SkipPatterns                 []string `yaml:"md5_skip_patterns" json:"md5_skip_patterns"` // 跳过 MD5 校验的 URL 正则白名单（源站 Content-MD5 错误时）
	// BlockPrivateIPs 为 true 时 native HTTP 下载拒绝环回/私有/保留 IP（含重定向目标），
	// 复用 sproxy pkg/downloader.ValidateURLHost 做 SSRF 防护；默认 false 保持本地/内网可用。
	BlockPrivateIPs bool `yaml:"block_private_ips,omitempty" json:"block_private_ips,omitempty"`
	// BandwidthLimit 下载带宽上限（ByteSize/s，如 "5MiB/s"；空 = 不限速）。
	BandwidthLimit string `yaml:"bandwidth_limit,omitempty" json:"bandwidth_limit,omitempty"`
}

type DcProxy struct {
	Force                  bool     `yaml:"force" json:"force"`
	List                   []string `yaml:"list" json:"list"`
	DecisionCacheTTLSecs   int      `yaml:"decision_cache_ttl_secs" json:"decision_cache_ttl_secs"`
	DirectProbeTimeoutSecs int      `yaml:"direct_probe_timeout_secs" json:"direct_probe_timeout_secs"`
	BandwidthPathSuffix    string   `yaml:"bandwidth_path_suffix" json:"bandwidth_path_suffix"`
}

type DcProgress struct {
	MinPercentStep     float64 `yaml:"min_percent_step" json:"min_percent_step"`
	MaxIntervalSeconds int     `yaml:"max_interval_seconds" json:"max_interval_seconds"`
}

type EnabledFlag struct {
	Enabled bool `yaml:"enabled" json:"enabled"`
}

type DcFFmpeg struct {
	Path          string      `yaml:"path" json:"path"`
	ExtraArgs     []string    `yaml:"extra_args" json:"extra_args"`
	ResolutionCRF map[int]int `yaml:"resolution_crf" json:"resolution_crf"` // 按分辨率(像素高度)选转码 CRF：{720:40, 1080:34}
	DefaultCRF    int         `yaml:"default_crf" json:"default_crf"`       // 无匹配分辨率回退 CRF（默认 33，由 setFFmpegDefaults 填充）
	MoveIfExists  struct {
		Enabled bool   `yaml:"enabled" json:"enabled"`
		Dir     string `yaml:"dir" json:"dir"`
	} `yaml:"move_if_exists" json:"move_if_exists"`
	ExternalHLSLog struct {
		Enabled bool   `yaml:"enabled" json:"enabled"`
		Path    string `yaml:"path" json:"path"`
	} `yaml:"external_hls_log" json:"external_hls_log"`
	HLSAutoMarkAsFail bool `yaml:"hls_auto_mark_as_fail" json:"hls_auto_mark_as_fail"`
}

type Downloader struct {
	Type              string            `yaml:"type" json:"type"`
	GlobalConcurrent  int               `yaml:"global_concurrent" json:"global_concurrent"`
	Sequential        bool              `yaml:"sequential" json:"sequential"` // true=每任务同时只下载 1 个对象（按返回顺序逐个串行）
	MaxRetries        int               `yaml:"max_retries" json:"max_retries"`
	LogDir            string            `yaml:"log_dir" json:"log_dir"`
	ForceProxy        bool              `yaml:"force_proxy" json:"force_proxy"`
	Proxies           []string          `yaml:"proxies" json:"proxies"`
	DomainLimits      map[string]int    `yaml:"domain_limits" json:"domain_limits"`
	FfmpegPath        string            `yaml:"ffmpeg_path" json:"ffmpeg_path"`
	HlsAutoMarkAsFail bool              `yaml:"hls_auto_mark_as_fail" json:"hls_auto_mark_as_fail"`
	HLSMode           string            `yaml:"hls_mode" json:"hls_mode"` // ffmpeg（默认）/ m3u8d（纯 Go 无需 ffmpeg）
	Filesystem        DcFilesystem      `yaml:"filesystem" json:"filesystem"`
	HTTP              DcHTTP            `yaml:"http" json:"http"`
	Proxy             DcProxy           `yaml:"proxy" json:"proxy"`
	Progress          DcProgress        `yaml:"progress" json:"progress"`
	FFmpeg            DcFFmpeg          `yaml:"ffmpeg" json:"ffmpeg"`
	Retry             RetryConfig       `yaml:"retry" json:"retry"`
	Gopeed            GopeedConfig      `yaml:"gopeed" json:"gopeed"`
	SproxyCloud       SproxyCloudConfig `yaml:"sproxy_cloud" json:"sproxy_cloud"`
}

// SproxyCloudConfig 配置 sproxy 云端下载后端：把 URL 提交给 sproxy cloud download 服务
// （sproxy 侧完成云端下载/转存），dm 只做任务解析/提交/轮询。
//
// 通用：任意 URL 都可交给 sproxy（其 downloaderFor 按 URL 自动发现后端）；PikPak 分享链接
// （keepshare / mypikpak）是其特化优先来源。产物默认转存到 TransferVolume
// 并下载到本地 SavePath；CloudOnly=true 可只留云端（不下载本地）。
type SproxyCloudConfig struct {
	APIURL          string `yaml:"api_url" json:"api_url"`
	APIToken        string `yaml:"api_token" json:"api_token"`
	AccessKey       string `yaml:"access_key" json:"access_key"`
	AccessKeySecret string `yaml:"access_key_secret" json:"access_key_secret"`
	AccessKeyID     string `yaml:"access_key_id" json:"access_key_id"`
	// TransferVolume 转存目标卷（非空则提交时带 transfer）；留空 = 产物仅留 cloud 桶。
	TransferVolume string `yaml:"transfer_volume" json:"transfer_volume"`
	// TransferPath 转存目标路径（卷内相对路径，可含子目录，如 xxx/xxxx.mp4）；仅 TransferVolume 非空时生效。
	TransferPath string `yaml:"transfer_path" json:"transfer_path"`
	// CloudOnly true = 仅保留云端（不下载到本地）；默认 false = 下载到本地 SavePath。
	// （采用“关闭型”语义，默认 false 即默认下载，符合配置默认值纪律。）
	CloudOnly     bool          `yaml:"cloud_only" json:"cloud_only"`
	PollEvery     time.Duration `yaml:"poll_every" json:"poll_every"`
	Timeout       time.Duration `yaml:"timeout" json:"timeout"`
	ClientTimeout time.Duration `yaml:"client_timeout" json:"client_timeout"`
	// InsecureTLS 跳过 TLS 证书校验（仅自签证书的本地/测试服务；默认 false = 严格校验）。
	// 生产环境必须保持 false。
	InsecureTLS bool `yaml:"insecure_tls" json:"insecure_tls"`
}

// Sproxy 是 sproxy 的唯一账号/连接配置（remote_save、sproxy_cloud、播放链接共用）。
// 任务级 remote_save 只允许配卷与目录，不得重复配置账号。
type Sproxy struct {
	APIURL          string `yaml:"api_url" json:"api_url"`
	APIToken        string `yaml:"api_token" json:"api_token"`
	AccessKey       string `yaml:"access_key" json:"access_key"`
	AccessKeySecret string `yaml:"access_key_secret" json:"access_key_secret"`
	AccessKeyID     string `yaml:"access_key_id" json:"access_key_id"`
	// InsecureTLS 跳过 TLS 证书校验（仅自签测试环境；默认 false）。
	InsecureTLS bool `yaml:"insecure_tls" json:"insecure_tls"`
	// PlayBaseURL 是播放链接的公开基址（如 https://sproxy.example.com）；空 = 不生成播放链接。
	PlayBaseURL string `yaml:"play_base_url" json:"play_base_url"`
	// PlayTTL 是签名播放 URL 的有效期（默认 1h；必须 <= 服务端 download_token_ttl）。
	PlayTTL time.Duration `yaml:"play_ttl" json:"play_ttl"`
}

// RemoteSaveSettings 是远程保存引擎的全局默认值（不涉及账号；任务级只配路径）。
type RemoteSaveSettings struct {
	Concurrency           int           `yaml:"concurrency" json:"concurrency"`
	FileConcurrency       int           `yaml:"file_concurrency" json:"file_concurrency"`
	ReconcileInterval     time.Duration `yaml:"reconcile_interval" json:"reconcile_interval"`
	DeepReconcileInterval time.Duration `yaml:"deep_reconcile_interval" json:"deep_reconcile_interval"`
	SettleSeconds         int           `yaml:"settle_seconds" json:"settle_seconds"`
	MaxRetries            int           `yaml:"max_retries" json:"max_retries"`
	RetryBackoffBase      time.Duration `yaml:"retry_backoff_base" json:"retry_backoff_base"`
	RetryBackoffMax       time.Duration `yaml:"retry_backoff_max" json:"retry_backoff_max"`
	MaxFilesPerObject     int           `yaml:"max_files_per_object" json:"max_files_per_object"`
	VerifyChecksum        bool          `yaml:"verify_checksum" json:"verify_checksum"`
	BatchStat             bool          `yaml:"batch_stat" json:"batch_stat"`
}

// GopeedConfig 配置 Gopeed 下载器后端（磁力/直链，经 Gopeed REST API 下发与轮询）。
type GopeedConfig struct {
	RPCURL           string `yaml:"rpc_url" json:"rpc_url"`                       // Gopeed REST API 地址，默认 http://127.0.0.1:9999
	DownloadDir      string `yaml:"download_dir" json:"download_dir"`             // Gopeed 落盘目录（可空，由 Gopeed 决定）
	PollIntervalSecs int    `yaml:"poll_interval_secs" json:"poll_interval_secs"` // 轮询任务状态间隔，默认 3
	TimeoutSecs      int    `yaml:"timeout_secs" json:"timeout_secs"`             // 总超时，默认 600
	StatusFile       string `yaml:"status_file" json:"status_file"`               // 下载状态持久化文件（JSON，可空=不落盘，避免静默）
	TempSuffix       string `yaml:"temp_suffix" json:"temp_suffix"`               // Gopeed 落盘中间文件名后缀（默认 .download），成功后改名为最终名
}

// RetryConfig 配置 failed_permanent 对象的限流自动重试。
// 每小时选「失败次数最少」的一批重试（限流避免再次触发源站拦截），批大小可配置。
type RetryConfig struct {
	Enabled       bool `yaml:"enabled" json:"enabled"`
	IntervalHours int  `yaml:"interval_hours" json:"interval_hours"` // 重试周期（小时），默认 1
	BatchSize     int  `yaml:"batch_size" json:"batch_size"`         // 每批重试数量，默认 10
}

type TaskScan struct {
	Disable  bool `yaml:"disable" json:"disable"`
	Interval int  `yaml:"interval" json:"interval"` // seconds
}

type UIDefaults struct {
	DefaultSaveDir    string `yaml:"default_save_dir" json:"default_save_dir"`
	WindowWidth       int    `yaml:"window_width" json:"window_width"`
	WindowHeight      int    `yaml:"window_height" json:"window_height"`
	DiffSideBySide    bool   `yaml:"diff_side_by_side" json:"diff_side_by_side"`
	DiffIgnoreWS      bool   `yaml:"diff_ignore_ws" json:"diff_ignore_ws"`
	DiffIgnoreComment bool   `yaml:"diff_ignore_comment" json:"diff_ignore_comment"`
	StatusStyle       string `yaml:"status_style" json:"status_style"` // pill | dot | overlay
}

type Task struct {
	ID              string         `yaml:"id" json:"id"`
	Type            string         `yaml:"type" json:"type"`
	SaveDir         string         `yaml:"save_dir,omitempty" json:"save_dir,omitempty"`
	SaveSubDir      string         `yaml:"save_sub_dir,omitempty" json:"save_sub_dir,omitempty"`
	Storage         StorageConfig  `yaml:"storage,omitempty" json:"storage"`
	StorageContext  string         `yaml:"storage_context" json:"storage_context"`
	ScrapeEnabled   *bool          `yaml:"scrape_enabled,omitempty" json:"scrape_enabled,omitempty"`
	DownloadEnabled *bool          `yaml:"download_enabled,omitempty" json:"download_enabled,omitempty"`
	Extra           map[string]any `yaml:"extra" json:"extra"`
}

type StorageConfig struct {
	Type   string            `yaml:"type" json:"type"`
	Config map[string]string `yaml:"config" json:"config"`
}

// Context defines a named set of common task settings that tasks can reference
// by name via Task.StorageContext. Designed to be extensible for future settings
// (e.g., proxy, downloader overrides) beyond storage.
type Context struct {
	Storage StorageConfig `yaml:"storage" json:"storage"`
}

// AuthConfig defines HTTP authentication settings.
type AuthConfig struct {
	Type      string `yaml:"type" json:"type"`             // "none" | "basic" | "token"
	Username  string `yaml:"username" json:"username"`     // basic auth username, default "admin"
	Password  string `yaml:"password" json:"password"`     // environment variable DM_AUTH_PASSWORD takes precedence
	Token     string `yaml:"token" json:"token"`           // environment variable DM_AUTH_TOKEN takes precedence
	ExpiresAt string `yaml:"expires_at" json:"expires_at"` // RFC3339; empty = never expires (DM_AUTH_TOKEN_EXPIRES takes precedence)
}

// TaskTypeDefault defines default configuration for a task type.
type TaskTypeDefault struct {
	Storage         *StorageConfig `yaml:"storage,omitempty" json:"storage,omitempty"`
	SaveRootDir     string         `yaml:"save_root_dir,omitempty" json:"save_root_dir,omitempty"`
	ScrapeEnabled   *bool          `yaml:"scrape_enabled,omitempty" json:"scrape_enabled,omitempty"`
	DownloadEnabled *bool          `yaml:"download_enabled,omitempty" json:"download_enabled,omitempty"`
	Extra           map[string]any `yaml:"extra,omitempty" json:"extra,omitempty"`
}

// FileRoot returns the root directory for HTTP /files/ serving.
// Prefer FilesDir if set, otherwise fall back to Server.DownloadRootDir,
// then Downloader.Filesystem.RootDir.
func (c *Config) FileRoot() string {
	if c.Server.FilesDir != "" {
		return c.Server.FilesDir
	}
	if c.Server.DownloadRootDir != "" {
		return c.Server.DownloadRootDir
	}
	return c.Downloader.Filesystem.RootDir
}

func clampInt(v, min, max int) int {
	if min != 0 && v < min {
		return min
	}
	if max != 0 && v > max {
		return max
	}
	return v
}

// Clone returns a deep copy of the Config, including all map and slice fields.

// setSproxyDefaults 归一 sproxy 账号配置：新顶层 sproxy 优先，其次从旧
// downloader.sproxy_cloud 连接字段回填；随后把结果写回旧字段，保证云端下载器与
// remote-save 使用同一份账号（唯一事实源）。
func (c *Config) setSproxyDefaults() {
	sp := &c.Sproxy
	legacy := &c.Downloader.SproxyCloud
	if sp.APIURL == "" {
		sp.APIURL = legacy.APIURL
		sp.APIToken = legacy.APIToken
		sp.AccessKey = legacy.AccessKey
		sp.AccessKeySecret = legacy.AccessKeySecret
		sp.AccessKeyID = legacy.AccessKeyID
		sp.InsecureTLS = legacy.InsecureTLS
	} else {
		// 已启用顶层块：空字符串字段仍可从旧字段回填，避免「迁移一半」丢凭据。
		if sp.APIToken == "" {
			sp.APIToken = legacy.APIToken
		}
		if sp.AccessKey == "" {
			sp.AccessKey = legacy.AccessKey
		}
		if sp.AccessKeySecret == "" {
			sp.AccessKeySecret = legacy.AccessKeySecret
		}
		if sp.AccessKeyID == "" {
			sp.AccessKeyID = legacy.AccessKeyID
		}
	}
	if sp.APIURL != "" {
		legacy.APIURL = sp.APIURL
		legacy.APIToken = sp.APIToken
		legacy.AccessKey = sp.AccessKey
		legacy.AccessKeySecret = sp.AccessKeySecret
		legacy.AccessKeyID = sp.AccessKeyID
		legacy.InsecureTLS = sp.InsecureTLS
	}
	if sp.PlayTTL <= 0 {
		sp.PlayTTL = time.Hour
	}
}

// setRemoteSaveDefaults 填充远程保存引擎默认值（配置默认值纪律：bool 默认 false）。
func (c *Config) setRemoteSaveDefaults() {
	rs := &c.RemoteSave
	if rs.FileConcurrency <= 0 {
		rs.FileConcurrency = 1
	}
	if rs.FileConcurrency > 8 {
		rs.FileConcurrency = 8
	}
	if rs.Concurrency <= 0 {
		rs.Concurrency = 2
	}
	if rs.Concurrency > 8 {
		rs.Concurrency = 8
	}
	if rs.ReconcileInterval <= 0 {
		rs.ReconcileInterval = 10 * time.Minute
	}
	if rs.DeepReconcileInterval <= 0 {
		rs.DeepReconcileInterval = 24 * time.Hour
	}
	if rs.SettleSeconds <= 0 {
		rs.SettleSeconds = 30
	}
	if rs.MaxRetries <= 0 {
		rs.MaxRetries = 3
	}
	if rs.RetryBackoffBase <= 0 {
		rs.RetryBackoffBase = time.Minute
	}
	if rs.RetryBackoffMax <= 0 {
		rs.RetryBackoffMax = time.Hour
	}
	if rs.RetryBackoffMax < rs.RetryBackoffBase {
		rs.RetryBackoffMax = rs.RetryBackoffBase
	}
	if rs.MaxFilesPerObject <= 0 {
		rs.MaxFilesPerObject = 1000
	}
}

func (c *Config) Clone() *Config {
	if c == nil {
		return nil
	}
	cc := *c // shallow copy value
	cc.cloneTasks(c.Tasks)
	cc.cloneContexts(c.Contexts)
	cc.cloneDownloader(c.Downloader)
	cc.cloneMongo(c.Mongo)
	cc.cloneTaskTypeDefaults(c.TaskTypeDefaults)
	return &cc
}

func (c *Config) cloneTasks(src []Task) {
	c.Tasks = make([]Task, len(src))
	for i, t := range src {
		tc := t
		if t.Extra != nil {
			tc.Extra = make(map[string]any, len(t.Extra))
			maps.Copy(tc.Extra, t.Extra)
		}
		if t.Storage.Config != nil {
			tc.Storage.Config = make(map[string]string, len(t.Storage.Config))
			maps.Copy(tc.Storage.Config, t.Storage.Config)
		}
		if t.ScrapeEnabled != nil {
			v := *t.ScrapeEnabled
			tc.ScrapeEnabled = &v
		}
		if t.DownloadEnabled != nil {
			v := *t.DownloadEnabled
			tc.DownloadEnabled = &v
		}
		c.Tasks[i] = tc
	}
}

func (c *Config) cloneContexts(src map[string]Context) {
	if src == nil {
		return
	}
	c.Contexts = make(map[string]Context, len(src))
	for k, ctx := range src {
		ctxc := ctx
		if ctx.Storage.Config != nil {
			ctxc.Storage.Config = make(map[string]string, len(ctx.Storage.Config))
			maps.Copy(ctxc.Storage.Config, ctx.Storage.Config)
		}
		c.Contexts[k] = ctxc
	}
}

func (c *Config) cloneDownloader(src Downloader) {
	if src.Proxies != nil {
		c.Downloader.Proxies = make([]string, len(src.Proxies))
		copy(c.Downloader.Proxies, src.Proxies)
	}
	if src.DomainLimits != nil {
		c.Downloader.DomainLimits = make(map[string]int, len(src.DomainLimits))
		maps.Copy(c.Downloader.DomainLimits, src.DomainLimits)
	}
	if src.Proxy.List != nil {
		c.Downloader.Proxy.List = make([]string, len(src.Proxy.List))
		copy(c.Downloader.Proxy.List, src.Proxy.List)
	}
	if src.FFmpeg.ExtraArgs != nil {
		c.Downloader.FFmpeg.ExtraArgs = make([]string, len(src.FFmpeg.ExtraArgs))
		copy(c.Downloader.FFmpeg.ExtraArgs, src.FFmpeg.ExtraArgs)
	}
	if src.FFmpeg.ResolutionCRF != nil {
		c.Downloader.FFmpeg.ResolutionCRF = make(map[int]int, len(src.FFmpeg.ResolutionCRF))
		maps.Copy(c.Downloader.FFmpeg.ResolutionCRF, src.FFmpeg.ResolutionCRF)
	}
	if src.Filesystem.AllowPaths != nil {
		c.Downloader.Filesystem.AllowPaths = make([]string, len(src.Filesystem.AllowPaths))
		copy(c.Downloader.Filesystem.AllowPaths, src.Filesystem.AllowPaths)
	}
}

func (c *Config) cloneMongo(src []MongoSource) {
	if src == nil {
		return
	}
	c.Mongo = make([]MongoSource, len(src))
	copy(c.Mongo, src)
}

func isFSConfigured(fs DcFilesystem) bool {
	return fs.RootDir != "" || fs.LogDir != "" || fs.CacheDir != ""
}

func isHTTPConfigured(h DcHTTP) bool {
	return h.TimeoutSeconds != 0 || h.IdleConnTimeoutSeconds != 0 ||
		h.MaxIdleConns != 0 || h.MaxIdleConnsPerHost != 0 ||
		h.DefaultUserAgent != "" || h.DisableInjectBrowserLikeHeaders ||
		h.BlockPrivateIPs || len(h.Md5SkipPatterns) > 0 || h.BandwidthLimit != ""
}

func isProxyConfigured(p DcProxy) bool {
	return p.Force || len(p.List) > 0 || p.DecisionCacheTTLSecs != 0 ||
		p.DirectProbeTimeoutSecs != 0 || p.BandwidthPathSuffix != ""
}

func isFFmpegConfigured(f DcFFmpeg) bool {
	return f.Path != "" || len(f.ExtraArgs) > 0 || f.MoveIfExists.Enabled ||
		f.ExternalHLSLog.Enabled || f.HLSAutoMarkAsFail
}

func (c *Config) ValidateAndClamp() {
	if c == nil {
		return
	}
	c.applyAuthEnv()
	c.applyMongoEnv()
	c.validateRuntimeMode()
	c.validateTaskScan()
	c.migrateDownloaderType()
	c.clampDownloaderParams()
	c.validateLogConfig()
	c.validateTaskExtras()
	c.validateServerDefaults()
	c.migrateOldDownloaderFields()
	c.setFilesystemDefaults()
	c.setHTTPDefaults()
	c.setProxyDefaults()
	c.setProgressDefaults()
	c.setFFmpegDefaults()
	c.setRetryDefaults()
	c.setGopeedDefaults()
	c.setSproxyDefaults()
	c.setRemoteSaveDefaults()
	c.resolveTaskContexts()
	c.validateTaskTypeDefaults()
	c.resolveTaskSaveDirs()
	c.resolveTaskStorages()
	c.resolveTaskExtras()
}

// isTruthy reports whether s is a truthy boolean-like value:
// "1", "true", "yes" (case-insensitive).
func isTruthy(s string) bool {
	switch strings.ToLower(s) {
	case "1", "true", "yes":
		return true
	}
	return false
}

// applyAuthEnv applies DM_AUTH_* environment variable overrides.
//   - DM_AUTH_ENABLED truthy + auth.type unset/none → default to basic (username "admin",
//     password from DM_AUTH_PASSWORD or "admin" with a warning). Only Docker/public-facing
//     deployments set this; local binaries keep auth.type=none.
//   - DM_AUTH_PASSWORD / DM_AUTH_TOKEN / DM_AUTH_TOKEN_EXPIRES override their fields
//     when non-empty.
func (c *Config) applyAuthEnv() {
	auth := &c.Server.Auth
	if isTruthy(os.Getenv("DM_AUTH_ENABLED")) && (auth.Type == "" || auth.Type == "none") {
		auth.Type = "basic"
		if auth.Username == "" {
			auth.Username = "admin"
		}
		if p := os.Getenv("DM_AUTH_PASSWORD"); p != "" {
			auth.Password = p
		} else if auth.Password == "" {
			auth.Password = "admin"
			slog.Warn("DM_AUTH_ENABLED=1 but DM_AUTH_PASSWORD not set, using default password 'admin'; set DM_AUTH_PASSWORD for production")
		}
	}
	if p := os.Getenv("DM_AUTH_PASSWORD"); p != "" {
		auth.Password = p
	}
	if t := os.Getenv("DM_AUTH_TOKEN"); t != "" {
		auth.Token = t
	}
	if e := os.Getenv("DM_AUTH_TOKEN_EXPIRES"); e != "" {
		auth.ExpiresAt = e
	}
}

// applyMongoEnv applies DM_MONGO_URI environment variable override.
// 容器部署（docker-compose）通过该变量指向 mongo 服务（如 mongodb://mongo:27017/...）。
func (c *Config) applyMongoEnv() {
	if uri := os.Getenv("DM_MONGO_URI"); uri != "" {
		// 覆盖第一个 MongoSource（若存在）或创建默认源。
		if len(c.Mongo) > 0 {
			c.Mongo[0].URI = uri
		} else {
			c.Mongo = []MongoSource{{
				Name: "default",
				URI:  uri,
			}}
		}
	}
}

func (c *Config) validateRuntimeMode() {
	if c.Runtime.Mode == "" {
		c.Runtime.Mode = RunModeFull
	}
	if c.Runtime.Mode != RunModeFull && c.Runtime.Mode != RunModeUI {
		slog.Warn("invalid runtime mode, fallback to full", "mode", string(c.Runtime.Mode))
		c.Runtime.Mode = RunModeFull
	}
	// Validate log_level: only accept known levels or empty (off)
	validLevels := map[string]bool{"trace": true, "debug": true, "info": true, "warn": true, "error": true, "": true}
	if !validLevels[c.Runtime.LogLevel] {
		slog.Warn("invalid runtime log_level, fallback to empty (off)", "log_level", c.Runtime.LogLevel)
		c.Runtime.LogLevel = ""
	}
}

func (c *Config) validateTaskScan() {
	if c.TaskScan.Interval <= 0 {
		c.TaskScan.Interval = 10
	}
}

func (c *Config) migrateDownloaderType() {
	// native_http / native_old 均为旧 pkg/dlcore 时代的类型名，已退役（v0.1.0 后）。
	// 统一迁移到新实现 native。
	if c.Downloader.Type == "native_http" || c.Downloader.Type == "native_old" {
		slog.Warn("config: downloader type is deprecated, migrating to 'native' (pkg/download path).", "type", c.Downloader.Type)
		c.Downloader.Type = "native"
	}
}

func (c *Config) clampDownloaderParams() {
	c.Downloader.GlobalConcurrent = clampInt(c.Downloader.GlobalConcurrent, 1, 100)
	if c.Downloader.MaxRetries <= 0 {
		c.Downloader.MaxRetries = 5
	}
}

func (c *Config) validateLogConfig() {
	if c.Log.MaxSize <= 0 {
		c.Log.MaxSize = 1
	}
	if c.Log.MaxBackups < 0 {
		c.Log.MaxBackups = 0
	}
	if c.Log.MaxAge < 0 {
		c.Log.MaxAge = 0
	}
}

func (c *Config) validateTaskExtras() {
	for i := range c.Tasks {
		t := &c.Tasks[i]
		if t.Extra == nil {
			continue
		}
		if v, ok := t.Extra["max_concurrent"]; ok {
			switch vv := v.(type) {
			case int:
				t.Extra["max_concurrent"] = clampInt(vv, 0, 100)
			case float64:
				t.Extra["max_concurrent"] = clampInt(int(vv), 0, 100)
			}
		}
		if v, ok := t.Extra["refresh_interval"]; ok {
			switch vv := v.(type) {
			case int:
				t.Extra["refresh_interval"] = clampInt(vv, 10, 86400)
			case float64:
				t.Extra["refresh_interval"] = clampInt(int(vv), 10, 86400)
			}
		}
		if rs, ok := t.Extra["remote_save"].(map[string]any); ok {
			for _, k := range []string{"api_url", "api_token", "access_key", "access_key_secret", "access_key_id", "insecure_tls", "play_base_url", "play_ttl"} {
				if _, exists := rs[k]; exists {
					slog.Error("remote_save 不允许任务级账号/连接字段，请集中配置到顶层 sproxy",
						"task_id", t.ID, "field", k)
				}
			}
		}
	}
}

func (c *Config) validateServerDefaults() {
	if c.Server.HTTPPort <= 0 {
		c.Server.HTTPPort = 8080
	}
	if c.Server.UIOnlyPort <= 0 {
		c.Server.UIOnlyPort = 8091
	}
	if c.Server.DownloadRootDir == "" {
		c.Server.DownloadRootDir = filepath.Join(c.Server.WorkDir, "downloads")
	}
	if c.Server.UIDefaults.WindowWidth < 480 {
		c.Server.UIDefaults.WindowWidth = 480
	}
	if c.Server.UIDefaults.WindowHeight < 320 {
		c.Server.UIDefaults.WindowHeight = 320
	}
	if c.Server.UIDefaults.DefaultSaveDir == "" {
		c.Server.UIDefaults.DefaultSaveDir = "./downloads"
	}
	if c.Server.UIDefaults.StatusStyle == "" {
		c.Server.UIDefaults.StatusStyle = "pill"
	}
}

func (c *Config) migrateOldDownloaderFields() {
	if !isFSConfigured(c.Downloader.Filesystem) && c.Downloader.LogDir != "" {
		c.Downloader.Filesystem.LogDir = c.Downloader.LogDir
	}
	if !isProxyConfigured(c.Downloader.Proxy) {
		if len(c.Downloader.Proxies) > 0 {
			c.Downloader.Proxy.List = append([]string(nil), c.Downloader.Proxies...)
		}
		if c.Downloader.ForceProxy {
			c.Downloader.Proxy.Force = true
		}
	}
	if !isFFmpegConfigured(c.Downloader.FFmpeg) {
		if c.Downloader.FfmpegPath != "" {
			c.Downloader.FFmpeg.Path = c.Downloader.FfmpegPath
		}
		if c.Downloader.HlsAutoMarkAsFail {
			c.Downloader.FFmpeg.HLSAutoMarkAsFail = true
		}
	}
}

func (c *Config) setFilesystemDefaults() {
	if c.Downloader.Filesystem.RootDir == "" {
		wd := c.Server.WorkDir
		if wd == "" {
			wd = "."
		}
		c.Downloader.Filesystem.RootDir = filepath.Join(wd, "downloads")
	}
	if c.Downloader.Filesystem.LogDir == "" {
		c.Downloader.Filesystem.LogDir = "logs"
	}
	if c.Downloader.Filesystem.CacheDir == "" {
		c.Downloader.Filesystem.CacheDir = ".cache"
	}
}

func (c *Config) setHTTPDefaults() {
	if !isHTTPConfigured(c.Downloader.HTTP) {
		c.Downloader.HTTP.TimeoutSeconds = 600
		c.Downloader.HTTP.IdleConnTimeoutSeconds = 30
		c.Downloader.HTTP.MaxIdleConns = 100
		c.Downloader.HTTP.MaxIdleConnsPerHost = 10
		c.Downloader.HTTP.DefaultUserAgent = defaultUserAgent
		return
	}
	if c.Downloader.HTTP.TimeoutSeconds == 0 {
		c.Downloader.HTTP.TimeoutSeconds = 600
	}
	if c.Downloader.HTTP.IdleConnTimeoutSeconds == 0 {
		c.Downloader.HTTP.IdleConnTimeoutSeconds = 30
	}
	if c.Downloader.HTTP.MaxIdleConns == 0 {
		c.Downloader.HTTP.MaxIdleConns = 100
	}
	if c.Downloader.HTTP.MaxIdleConnsPerHost == 0 {
		c.Downloader.HTTP.MaxIdleConnsPerHost = 10
	}
	if c.Downloader.HTTP.DefaultUserAgent == "" {
		c.Downloader.HTTP.DefaultUserAgent = defaultUserAgent
	}
}

func (c *Config) setProxyDefaults() {
	if c.Downloader.Proxy.DecisionCacheTTLSecs == 0 {
		// 默认 1 小时：域名决策缓存（直连/代理）长记忆，命中后直接优先对应通道；
		// 缓存类型不通时自动降级换另一方式，成功则回写缓存立即切换。
		c.Downloader.Proxy.DecisionCacheTTLSecs = 3600
	}
	if c.Downloader.Proxy.DirectProbeTimeoutSecs == 0 {
		c.Downloader.Proxy.DirectProbeTimeoutSecs = 3
	}
	if c.Downloader.Proxy.BandwidthPathSuffix == "" {
		c.Downloader.Proxy.BandwidthPathSuffix = DefaultBandwidthPath
	}
}

func (c *Config) setProgressDefaults() {
	if c.Downloader.Progress.MinPercentStep <= 0 {
		c.Downloader.Progress.MinPercentStep = 0.5
	}
	if c.Downloader.Progress.MaxIntervalSeconds <= 0 {
		c.Downloader.Progress.MaxIntervalSeconds = 10
	}
}

func (c *Config) setFFmpegDefaults() {
	if c.Downloader.FFmpeg.Path == "" {
		c.Downloader.FFmpeg.Path = "ffmpeg"
	}
	if c.Downloader.FFmpeg.DefaultCRF == 0 {
		c.Downloader.FFmpeg.DefaultCRF = 33
	}
}

func (c *Config) setGopeedDefaults() {
	if c.Downloader.Gopeed.RPCURL == "" {
		c.Downloader.Gopeed.RPCURL = DefaultGopeedRPCURL
	}
	if c.Downloader.Gopeed.PollIntervalSecs <= 0 {
		c.Downloader.Gopeed.PollIntervalSecs = DefaultPollIntervalSecs
	}
	if c.Downloader.Gopeed.TimeoutSecs <= 0 {
		c.Downloader.Gopeed.TimeoutSecs = DefaultTimeoutSecs
	}
}

func (c *Config) setRetryDefaults() {
	if c.Downloader.Retry.IntervalHours <= 0 {
		c.Downloader.Retry.IntervalHours = 1
	}
	if c.Downloader.Retry.BatchSize <= 0 {
		c.Downloader.Retry.BatchSize = 10
	}
}

func (c *Config) resolveTaskContexts() {
	for i := range c.Tasks {
		t := &c.Tasks[i]
		if t.StorageContext == "" {
			continue
		}
		if t.Storage.Type != "" {
			continue
		}
		if len(c.Contexts) == 0 {
			slog.Warn("task references context but no contexts defined",
				logutil.LogKeyTaskID, t.ID, "context", t.StorageContext)
			continue
		}
		ctx, ok := c.Contexts[t.StorageContext]
		if !ok {
			slog.Warn("task references unknown context",
				logutil.LogKeyTaskID, t.ID, "context", t.StorageContext)
			continue
		}
		t.Storage = ctx.Storage
	}
}

// resolveTaskSaveDirs resolves SaveDir for tasks that don't have one set,
// using the type-level default's save_root_dir + save_sub_dir.
func (c *Config) resolveTaskSaveDirs() {
	for i := range c.Tasks {
		t := &c.Tasks[i]
		// 显式 save_dir 与类型级 save_root_dir 同时配置 → 真冲突警告（save_dir 优先）。
		// 注意：此处 SaveDir 尚未被派生填充，非空 = 用户显式配置。
		if t.SaveDir != "" {
			if def := t.GetTypeDefault(c); def != nil && def.SaveRootDir != "" {
				slog.Warn("both save_dir and save_root_dir configured, save_dir takes precedence",
					"task_id", t.ID, "save_dir", t.SaveDir, "save_root_dir", def.SaveRootDir)
			}
			continue
		}
		effective := t.GetEffectiveSaveDir(c)
		if effective != "" {
			t.SaveDir = effective
		}
	}
}

// GetTypeDefault returns the TaskTypeDefault for the task's type from the given config.
func (t *Task) GetTypeDefault(cfg *Config) *TaskTypeDefault {
	if cfg == nil || cfg.TaskTypeDefaults == nil {
		return nil
	}
	def, ok := cfg.TaskTypeDefaults[t.Type]
	if !ok {
		return nil
	}
	return &def
}

// GetEffectiveSaveDir returns the effective save directory for the task.
// Priority: save_dir > save_root_dir + save_sub_dir > save_root_dir.
func (t *Task) GetEffectiveSaveDir(cfg *Config) string {
	if t.SaveDir != "" {
		return t.SaveDir
	}
	def := t.GetTypeDefault(cfg)
	if def == nil {
		return ""
	}
	if t.SaveSubDir != "" {
		return filepath.Join(def.SaveRootDir, t.SaveSubDir)
	}
	return def.SaveRootDir
}

// GetScrapeEnabled returns whether scraping is enabled for this task.
// Priority: task-level ScrapeEnabled > type default ScrapeEnabled > true.
func (t *Task) GetScrapeEnabled(cfg *Config) bool {
	if t.ScrapeEnabled != nil {
		return *t.ScrapeEnabled
	}
	def := t.GetTypeDefault(cfg)
	if def != nil && def.ScrapeEnabled != nil {
		return *def.ScrapeEnabled
	}
	return true
}

// GetDownloadEnabled returns whether downloading is enabled for this task.
// Priority: task-level DownloadEnabled > type default DownloadEnabled > true.
func (t *Task) GetDownloadEnabled(cfg *Config) bool {
	if t.DownloadEnabled != nil {
		return *t.DownloadEnabled
	}
	def := t.GetTypeDefault(cfg)
	if def != nil && def.DownloadEnabled != nil {
		return *def.DownloadEnabled
	}
	return true
}

// validateTaskTypeDefaults initializes default values for known task types.
// Known types: booksite, url_list, mock.
func (c *Config) validateTaskTypeDefaults() {
	if c.TaskTypeDefaults == nil {
		c.TaskTypeDefaults = make(map[string]TaskTypeDefault)
	}
	knownTypes := []string{"booksite", "url_list", "mock"}
	for _, typ := range knownTypes {
		// Each iteration creates a new trueVal to avoid shared pointer
		trueVal := true
		def, ok := c.TaskTypeDefaults[typ]
		if !ok {
			def = TaskTypeDefault{}
		}
		if def.ScrapeEnabled == nil {
			def.ScrapeEnabled = &trueVal
		}
		if def.DownloadEnabled == nil {
			def.DownloadEnabled = &trueVal
		}
		c.TaskTypeDefaults[typ] = def
	}
}

// resolveTaskStorages fills in Storage for tasks that don't have one set,
// using the type-level default's storage config.
func (c *Config) resolveTaskStorages() {
	for i := range c.Tasks {
		t := &c.Tasks[i]
		if t.Storage.Type != "" {
			continue
		}
		def := t.GetTypeDefault(c)
		if def == nil || def.Storage == nil {
			continue
		}
		t.Storage = *def.Storage
	}
}

// resolveTaskExtras merges type-level default extra fields into each task's
// Extra (task-level keys take precedence). This lets site-specific settings
// (site_url / proxy_url / download_proxy etc.) be declared once at the type
// level in task_type_defaults and shared by all tasks of that type.
func (c *Config) resolveTaskExtras() {
	if c.TaskTypeDefaults == nil {
		return
	}
	for i := range c.Tasks {
		t := &c.Tasks[i]
		def, ok := c.TaskTypeDefaults[t.Type]
		if !ok || len(def.Extra) == 0 {
			continue
		}
		if t.Extra == nil {
			t.Extra = make(map[string]any, len(def.Extra))
		}
		for k, v := range def.Extra {
			if _, exists := t.Extra[k]; exists {
				continue // task-level wins
			}
			t.Extra[k] = v
		}
	}
}

// cloneTaskTypeDefaults deep copies the TaskTypeDefaults map.
func (c *Config) cloneTaskTypeDefaults(src map[string]TaskTypeDefault) {
	if src == nil {
		return
	}
	c.TaskTypeDefaults = make(map[string]TaskTypeDefault, len(src))
	for k, v := range src {
		dst := v
		if v.ScrapeEnabled != nil {
			sv := *v.ScrapeEnabled
			dst.ScrapeEnabled = &sv
		}
		if v.DownloadEnabled != nil {
			dv := *v.DownloadEnabled
			dst.DownloadEnabled = &dv
		}
		if v.Storage != nil {
			sc := &StorageConfig{Type: v.Storage.Type}
			if v.Storage.Config != nil {
				sc.Config = make(map[string]string, len(v.Storage.Config))
				maps.Copy(sc.Config, v.Storage.Config)
			}
			dst.Storage = sc
		}
		if v.Extra != nil {
			dst.Extra = make(map[string]any, len(v.Extra))
			maps.Copy(dst.Extra, v.Extra)
		}
		c.TaskTypeDefaults[k] = dst
	}
}

// SanitizeForSave returns a copy of the Config with fields that match TaskTypeDefaults removed.
func (c *Config) SanitizeForSave() *Config {
	if c == nil {
		return nil
	}
	cleaned := c.Clone()
	for i, t := range cleaned.Tasks {
		def := t.GetTypeDefault(cleaned)
		if def == nil {
			continue
		}
		if def.ScrapeEnabled != nil && t.ScrapeEnabled != nil && *def.ScrapeEnabled == *t.ScrapeEnabled {
			cleaned.Tasks[i].ScrapeEnabled = nil
		}
		if def.DownloadEnabled != nil && t.DownloadEnabled != nil && *def.DownloadEnabled == *t.DownloadEnabled {
			cleaned.Tasks[i].DownloadEnabled = nil
		}
		// Remove Storage if it matches the type default
		if def.Storage != nil && reflect.DeepEqual(t.Storage, *def.Storage) {
			cleaned.Tasks[i].Storage = StorageConfig{}
		}
		// Remove SaveDir if it was resolved from type defaults
		if def.SaveRootDir != "" && t.SaveDir != "" {
			effectiveDir := t.GetEffectiveSaveDir(cleaned)
			if t.SaveDir == effectiveDir {
				cleaned.Tasks[i].SaveDir = ""
			}
		}
		// Remove Extra keys that match the type default (task-level overrides type default)
		if def.Extra != nil && t.Extra != nil {
			merged := make(map[string]any, len(t.Extra))
			for k, v := range t.Extra {
				if dv, inDefault := def.Extra[k]; inDefault && reflect.DeepEqual(v, dv) {
					continue
				}
				merged[k] = v
			}
			if len(merged) == 0 {
				cleaned.Tasks[i].Extra = nil
			} else {
				cleaned.Tasks[i].Extra = merged
			}
		}
	}
	return cleaned
}
