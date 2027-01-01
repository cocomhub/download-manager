// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package m3u8d

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/cocomhub/download-manager/pkg/download"
	"github.com/cocomhub/sproxy/pkg/httpc"
	"github.com/cocomhub/sproxy/pkg/pipe"
)

var ErrNotEnoughFiles = errors.New("m3u8文件中包含的资源数量不足")

const maxRecursionDepth = 10

// defaultCRF 是未显式配置 DefaultCRF 时的兜底转码质量值（SVT-AV1/常见编码的合理默认）。
// 与 extractor.HLSExtractor 的默认 CRF 保持一致，避免直接构造 DownloadConfig 的用户
// 因 DefaultCRF=0 产生 "-crf 0"（接近无损、码率爆炸）的意外结果。
const defaultCRF = 33

var reKeyURL = regexp.MustCompile(`URI="([^"]+)"`)

// reResolution 匹配主列表档位的分辨率声明（RESOLUTION=WxH），提取 H 供按分辨率选 CRF。
var reResolution = regexp.MustCompile(`RESOLUTION=(\d+)x(\d+)`)

// M3U8DEngine 是 m3u8 下载引擎，支持 http.Client 注入。
// 单文件下载（m3u8 解析、密钥下载等）使用注入的 client；
// 并发 TS 分片下载仍使用 grab 的独立 client。
// Deprecated: M3U8DEngine is not currently used by HLSExtractor.
// Use HLSExtractor in pkg/download/extractor/hls.go instead.
// Retained as a standalone API for future reference.
type M3U8DEngine struct {
	Config        *DownloadConfig
	client        *http.Client
	downloaded    map[string]bool
	mu            sync.RWMutex
	concurrencyMu sync.Mutex
	// verifyMD5 记录某 URL 最近一次下载内容的 MD5（url → hex）。
	// 用于“重下选一致”闭环：两次下载内容相同即视为可靠终文件（见 grab.go verifyPicked）。
	verifyMD5  sync.Map
	totalFiles int
	// resolutionHeight 主列表最高档位分辨率高度（如 720/1080/2160）。
	// 由 parseM3U8 从 #EXT-X-STREAM-INF:RESOLUTION=WxH 提取；无档位时 0。
	// 供 ConvertToMP4 按分辨率选择转码 CRF。
	resolutionHeight int
}

// NewM3U8DEngine 创建 M3U8DEngine 实例。
// httpClient 为可选的 HTTP 客户端；传 nil 时使用默认 client（超时由 cfg.Timeout 决定）。
func NewM3U8DEngine(cfg *DownloadConfig, httpClient *http.Client) (*M3U8DEngine, error) {
	cfgCopy := *cfg
	cfg = &cfgCopy

	parsedURL, err := url.Parse(cfg.InputURL)
	if err != nil {
		return nil, fmt.Errorf("无效的URL: %v", err)
	}

	hashBytes := sha256.Sum256([]byte(parsedURL.String()))

	if cfg.WorkDir == "" {
		cfg.WorkDir = fmt.Sprintf("download_%s", hex.EncodeToString(hashBytes[:])[:16])
	}

	if cfg.MinFiles <= 0 {
		cfg.MinFiles = 10
	}
	if cfg.Concurrency <= 0 {
		cfg.Concurrency = 4
	}
	if cfg.MaxRetries <= 0 {
		cfg.MaxRetries = 3
	}

	if err := os.MkdirAll(cfg.WorkDir, 0755); err != nil {
		return nil, fmt.Errorf("无法创建工作目录: %v", err)
	}

	if httpClient == nil {
		httpClient = httpc.NewHTTPClient(httpc.Options{ClientTimeout: cfg.Timeout})
	}

	return &M3U8DEngine{
		Config:     cfg,
		client:     httpClient,
		downloaded: make(map[string]bool),
	}, nil
}

// DownloadAll 下载 m3u8 及其所有分片，返回本地 m3u8 文件路径。
func (d *M3U8DEngine) DownloadAll(ctx context.Context) (string, error) {
	if d.Config.Verbose {
		fmt.Printf("开始下载: %s\n", d.Config.InputURL)
		fmt.Printf("工作目录: %s\n", d.Config.WorkDir)
	}

	mainM3U8Path := filepath.Join(d.Config.WorkDir, "master.m3u8")
	tasks, err := d.parseM3U8(ctx, d.Config.InputURL, mainM3U8Path, 0)
	if err != nil {
		return "", fmt.Errorf("解析m3u8失败: %v", err)
	}

	d.totalFiles = len(tasks)
	if d.Config.Verbose {
		fmt.Printf("发现 %d 个资源需要下载\n", d.totalFiles)
	}

	if d.totalFiles < d.Config.MinFiles {
		return "", ErrNotEnoughFiles
	}

	// 并发下载（最多重试一次）
	const maxAttempts = 2
	var lastErr error
	for range maxAttempts {
		if err := d.downloadFilesConcurrently(ctx, tasks); err != nil {
			lastErr = err
			continue
		}
		lastErr = nil
		break
	}
	if lastErr != nil {
		return "", fmt.Errorf("下载失败: %v", lastErr)
	}

	return mainM3U8Path, nil
}

// ConvertToMP4 使用 ffmpeg 将本地 m3u8 转换为 MP4。
func (d *M3U8DEngine) ConvertToMP4(ctx context.Context, localM3U8Path string) error {
	if d.Config.Verbose {
		fmt.Printf("开始转码: %s -> %s\n", localM3U8Path, d.Config.OutputFile)
	}

	// Sanitize headers to prevent argv injection
	for k, v := range d.Config.Headers {
		if strings.ContainsAny(k, "\r\n") || strings.ContainsAny(v, "\r\n") {
			return fmt.Errorf("invalid header value contains CR/LF")
		}
	}
	// Sanitize output file to prevent argv injection
	if strings.HasPrefix(d.Config.OutputFile, "-") {
		return fmt.Errorf("invalid output file (starts with '-')")
	}

	args := []string{"-y", "-allowed_extensions", "ALL"}
	// 根据 AllowFileProtocol 开关控制协议白名单是否包含 "file" 协议。
	// 默认排除 file 协议以防止任意文件读取攻击；开启后允许 ffmpeg 读取本地文件。
	protocols := "http,https,tcp,tls,crypto"
	if d.Config.AllowFileProtocol {
		protocols = "file,http,https,tcp,tls,crypto"
	}
	args = append(args, "-protocol_whitelist", protocols)
	args = append(args, "-i", localM3U8Path)
	args = append(args, d.resolveFFmpegArgs()...)
	args = append(args, "--", d.Config.OutputFile)

	ffmpegBin := d.Config.FFmpegPath
	if ffmpegBin == "" {
		ffmpegBin = "ffmpeg"
	}
	cmd := exec.CommandContext(ctx, ffmpegBin, args...) //nolint:gosec // ffmpeg lookup via PATH is standard
	cmd.Stdout = os.Stdout
	cmd.Stderr = os.Stderr

	if d.Config.Verbose {
		fmt.Printf("执行命令: ffmpeg %s\n", strings.Join(args, " "))
	}

	return cmd.Run()
}

// resolveFFmpegArgs 返回转码参数，按主列表分辨率替换 {crf} 占位符。
// 规则：取 ResolutionCRF 中 ≤ 实际分辨高度的最大 key 的 CRF；无匹配用 DefaultCRF。
// FFmpegArgs 不含 {crf} 时原样返回。
func (d *M3U8DEngine) resolveFFmpegArgs() []string {
	args := d.Config.FFmpegArgs
	if !slices.Contains(args, "{crf}") {
		return args
	}
	crf := d.resolveCRF()
	out := make([]string, 0, len(args))
	for _, a := range args {
		if a == "{crf}" {
			out = append(out, strconv.Itoa(crf))
		} else {
			out = append(out, a)
		}
	}
	return out
}

// resolveCRF 根据主列表档位分辨率选择 CRF。
// 规则：取 ResolutionCRF 中 ≤ resolutionHeight 的最大 key 的 CRF；无匹配时用 DefaultCRF
// （未显式配置时回退到包级默认 defaultCRF，避免 -crf 0 导致码率爆炸）。
func (d *M3U8DEngine) resolveCRF() int {
	fb := d.Config.DefaultCRF
	if fb <= 0 {
		fb = defaultCRF
	}
	if d.Config.ResolutionCRF == nil {
		return fb
	}
	best := 0
	found := false
	for h := range d.Config.ResolutionCRF {
		if h <= d.resolutionHeight && h > best {
			best = h
			found = true
		}
	}
	if !found {
		return fb
	}
	return d.Config.ResolutionCRF[best]
}

// Cleanup 清理工作目录。若 KeepFiles 为 true 则不删除。
func (d *M3U8DEngine) Cleanup() error {
	if d.Config.KeepFiles {
		fmt.Printf("文件保留在: %s\n", d.Config.WorkDir)
		return nil
	}
	if d.Config.WorkDir == "" || d.Config.WorkDir == "." || d.Config.WorkDir == ".." {
		return fmt.Errorf("m3u8d: refusing to cleanup unsafe workdir %q", d.Config.WorkDir)
	}
	abs, err := filepath.Abs(d.Config.WorkDir)
	if err != nil {
		return fmt.Errorf("m3u8d: failed to resolve absolute workdir: %w", err)
	}
	// 拒绝根目录或仅含盘符根部的路径，防止误删整个文件系统
	if abs == "/" || abs == `\` || len(abs) == 3 && abs[1] == ':' && abs[2] == '\\' {
		return fmt.Errorf("m3u8d: refusing to cleanup root workdir %q", abs)
	}
	return os.RemoveAll(abs)
}

// downloadFile 下载单个文件，使用注入的 http.Client。
// 支持两致对接：校验不匹配时重下并选“两份相同”为终文件（见 DownloadFileReliable）。
func (d *M3U8DEngine) downloadFile(ctx context.Context, fileURL, localPath string) error {
	return d.downloadFileReliable(ctx, fileURL, localPath)
}

// DownloadFileReliable 可靠下载单文件（m3u8 清单/密钥等）：
//   - 先走两致对接（下载 → 若校验不匹配再下载 → 两份相同则接受）。
//   - 不适用（ETag 缺失/非 MD5/命中白名单）时退化为普通下载。
func (d *M3U8DEngine) DownloadFileReliable(ctx context.Context, fileURL, localPath string) error {
	return d.downloadFileReliable(ctx, fileURL, localPath)
}

func (d *M3U8DEngine) downloadFileReliable(ctx context.Context, fileURL, localPath string) error {
	if d.isAlreadyDownloaded(fileURL) {
		if d.Config.Verbose {
			fmt.Printf("文件已存在: %s\n", filepath.Base(localPath))
		}
		return nil
	}

	// 两致对接：最多 MaxRetries+1 次（至少 2 次以拿到“两份相同”），
	// 每次下载后按 ETag 校验；不匹配时对比 verifyMD5，出现两份相同则接受。
	maxAttempts := max(d.Config.MaxRetries+1, 2)
	for range maxAttempts {
		if err := d.downloadFileOnce(ctx, fileURL, localPath); err != nil {
			return err
		}
		if d.Config.DisableVerifyETag {
			d.markAsDownloaded(fileURL)
			return nil
		}

		etag := d.fetchETag(ctx, fileURL)
		want := download.TryGetMd5(map[string]string{"Etag": etag})
		hexMD5, err := d.computeSegmentMD5(localPath)
		if err != nil {
			return err
		}
		if want != "" && download.MD5HexEqual(hexMD5, want) {
			d.rememberVerifyMD5(fileURL, hexMD5)
			d.markAsDownloaded(fileURL)
			return nil
		}
		// ETag 缺失/非 MD5/与内容不符：一律走两致对接重下比较保证可靠。
		if retry, _ := d.verifyPicked(fileURL, hexMD5, want, localPath); !retry {
			d.markAsDownloaded(fileURL)
			return nil
		}
	}
	return fmt.Errorf("m3u8d: verify failed after %d attempts: %s", maxAttempts, fileURL)
}

// fetchETag 对目标 URL 发起 HEAD 获取 ETag 头（失败返回空）。
func (d *M3U8DEngine) fetchETag(ctx context.Context, fileURL string) string {
	req, err := http.NewRequestWithContext(ctx, "HEAD", fileURL, nil)
	if err != nil {
		return ""
	}
	if d.Config != nil {
		if d.Config.UserAgent != "" {
			req.Header.Set("User-Agent", d.Config.UserAgent)
		}
		for k, v := range d.Config.Headers {
			req.Header.Set(k, v)
		}
	}
	resp, err := d.client.Do(req)
	if err != nil {
		return ""
	}
	defer resp.Body.Close()
	return resp.Header.Get("ETag")
}

// downloadFileOnce 执行一次单文件下载（不重试、不校验）。
func (d *M3U8DEngine) downloadFileOnce(ctx context.Context, fileURL, localPath string) error {
	req, err := http.NewRequestWithContext(ctx, "GET", fileURL, nil)
	if err != nil {
		return err
	}

	req.Header.Set("User-Agent", d.Config.UserAgent)
	for k, v := range d.Config.Headers {
		req.Header.Set(k, v)
	}

	resp, err := d.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d: %s", resp.StatusCode, fileURL)
	}

	file, err := os.Create(localPath)
	if err != nil {
		return err
	}

	if _, err := io.Copy(file, resp.Body); err != nil {
		file.Close()
		os.Remove(localPath)
		return err
	}

	if err := file.Close(); err != nil {
		os.Remove(localPath)
		return err
	}
	return nil
}

// downloadFileWithRetry 下载单个文件，支持指数退避重试。
func (d *M3U8DEngine) downloadFileWithRetry(ctx context.Context, fileURL, localPath string) error {
	var lastErr error

	for i := 0; i <= d.Config.MaxRetries; i++ {
		select {
		case <-ctx.Done():
			return ctx.Err()
		default:
		}

		if i > 0 {
			if d.Config.Verbose {
				fmt.Printf("重试 %d/%d: %s\n", i, d.Config.MaxRetries, filepath.Base(localPath))
			}
			wait := min(i*i, 30)
			if err := pipe.Sleep(ctx, time.Duration(wait)*time.Second); err != nil {
				return err
			}
		}

		if err := d.downloadFile(ctx, fileURL, localPath); err != nil {
			lastErr = err
			continue
		}

		return nil
	}

	return fmt.Errorf("下载失败: %v", lastErr)
}

// parseM3U8 递归解析 m3u8 文件，收集所有下载任务。
// 主列表解析时同时提取最高档位分辨率（#EXT-X-STREAM-INF:RESOLUTION=WxH）。
func (d *M3U8DEngine) parseM3U8(ctx context.Context, m3u8URL, localPath string, level int) ([]DownloadTask, error) {
	if level > maxRecursionDepth {
		return nil, fmt.Errorf("m3u8: max recursion depth exceeded (%d)", maxRecursionDepth)
	}

	if d.Config.Verbose {
		fmt.Printf("[L%d] 解析: %s\n", level, m3u8URL)
	}

	if err := d.downloadFileWithRetry(ctx, m3u8URL, localPath); err != nil {
		return nil, fmt.Errorf("无法下载m3u8: %v", err)
	}

	content, err := os.ReadFile(localPath)
	if err != nil {
		return nil, err
	}

	base, err := url.Parse(m3u8URL)
	if err != nil {
		return nil, err
	}

	lines := strings.Split(string(content), "\n")
	var tasks []DownloadTask
	var modifiedLines []string

	// 主列表检测：含 STREAM-INF 档位 → 只递归最后一个（最高清晰度）子列表，
	// 避免下载所有档位浪费带宽（如 njavtv/surrit 3 档共 5301 分片）。
	hasStreamInf := strings.Contains(string(content), "#EXT-X-STREAM-INF")
	var lastSubList string
	if hasStreamInf {
		// 记录主列表最高档位分辨率（RESOLUTION=WxH 的 H）供转码按分辨率选 CRF。
		// 取所有档位的最大高度而非依赖"最后一个即最高"的排序假设（乱序档位也正确）。
		for _, l := range lines {
			l = strings.TrimSpace(l)
			if m := reResolution.FindStringSubmatch(l); len(m) == 3 {
				h, _ := strconv.Atoi(m[2])
				if h > d.resolutionHeight {
					d.resolutionHeight = h
				}
			}
			if l == "" || strings.HasPrefix(l, "#") {
				continue
			}
			if strings.Contains(strings.ToLower(l), ".m3u8") {
				lastSubList = l
			}
		}
	}

	for _, rawLine := range lines {
		line := strings.TrimSpace(rawLine)

		// 主列表：跳过非最高档子列表行（保留行内容，不解析）
		if hasStreamInf && lastSubList != "" && line != "" && !strings.HasPrefix(line, "#") &&
			strings.Contains(strings.ToLower(line), ".m3u8") && line != lastSubList {
			modifiedLines = append(modifiedLines, line)
			continue
		}

		modifiedLine, lineTasks, err := d.processM3U8Line(ctx, base, line, level)
		if err != nil {
			return nil, err
		}
		modifiedLines = append(modifiedLines, modifiedLine)
		tasks = append(tasks, lineTasks...)
	}

	updatedContent := strings.Join(modifiedLines, "\n")

	// 写临时文件，再原子替换原文件，避免 .bak 重命名失败
	tmpPath := localPath + ".tmp"
	if err := os.WriteFile(tmpPath, []byte(updatedContent), 0644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmpPath, localPath); err != nil {
		os.Remove(tmpPath) // 清理残留的临时文件
		return nil, err
	}

	return tasks, nil
}

// processM3U8Line 处理 m3u8 文件中的一行，返回修改后内容及下载任务。
func (d *M3U8DEngine) processM3U8Line(ctx context.Context, base *url.URL, line string, level int) (string, []DownloadTask, error) {
	if line == "" {
		return line, nil, nil
	}

	cleanLine := cleanResourceLine(line)

	normalized := strings.ReplaceAll(cleanLine, "\\", "/")
	cleaned := filepath.Clean(normalized)
	// Windows 上 filepath.Clean 会将 / 转换为 \, 统一回正斜杠再检测
	cleaned = strings.ReplaceAll(cleaned, "\\", "/")
	if cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.Contains(cleaned, "/../") {
		return "", nil, fmt.Errorf("path traversal detected: %s", line)
	}

	if strings.Contains(line, "\x00") {
		return "", nil, fmt.Errorf("invalid resource path in m3u8: %s", line)
	}

	if strings.HasPrefix(line, "#") {
		return d.processDirectiveLine(base, line)
	}

	return d.processResourceLine(ctx, base, line, level)
}

// processDirectiveLine 处理 m3u8 指令行（以 # 开头）。
func (d *M3U8DEngine) processDirectiveLine(base *url.URL, line string) (string, []DownloadTask, error) {
	if !strings.Contains(line, "#EXT-X-KEY") {
		return line, nil, nil
	}

	keyURL, ok := extractKeyURL(line)
	if !ok {
		return line, nil, nil
	}

	keyParsed, err := url.Parse(keyURL)
	if err != nil || !validScheme(keyParsed.Scheme) {
		return "", nil, fmt.Errorf("invalid key URL scheme in m3u8: %s", keyURL)
	}

	absKeyURL, err := resolveURL(base, keyURL)
	if err != nil {
		return "", nil, fmt.Errorf("resolve key URL: %w", err)
	}
	keyHash := fmt.Sprintf("key_%x", sha256.Sum256([]byte(keyURL)))[:20]
	keyLocalPath := filepath.Join(d.Config.WorkDir, keyHash)

	line = strings.Replace(line, keyURL, fmt.Sprintf("file://%s", keyLocalPath), 1)

	return line, []DownloadTask{{
		URL:       absKeyURL,
		LocalPath: keyLocalPath,
		Type:      "key",
	}}, nil
}

// processResourceLine 处理 m3u8 文件中的资源行（非指令行）。
func (d *M3U8DEngine) processResourceLine(ctx context.Context, base *url.URL, line string, level int) (string, []DownloadTask, error) {
	absURL, err := resolveURL(base, line)
	if err != nil {
		return "", nil, fmt.Errorf("resolve resource URL: %w", err)
	}
	// 用绝对 URL 哈希命名本地文件——不同子列表同名相对分片（如 video0.jpeg）URL 不同，避免互踩
	fileHash := fmt.Sprintf("%x", sha256.Sum256([]byte(absURL)))[:20]
	cleanLine := cleanResourceLine(line)

	switch {
	case strings.HasSuffix(strings.ToLower(cleanLine), ".m3u8"):
		subM3U8Path := filepath.Join(d.Config.WorkDir, fileHash+".m3u8")
		subTasks, err := d.parseM3U8(ctx, absURL, subM3U8Path, level+1)
		if err != nil {
			return "", nil, err
		}
		return filepath.Base(subM3U8Path), subTasks, nil

	case strings.HasSuffix(strings.ToLower(cleanLine), ".ts") ||
		strings.HasSuffix(strings.ToLower(cleanLine), ".jpeg") ||
		strings.HasSuffix(strings.ToLower(cleanLine), ".jpg"):
		// .jpeg/.jpg 伪装分片（如 njavtv/surrit CDN 的 video0.jpeg 实际是 TS 流）
		tsLocalPath := filepath.Join(d.Config.WorkDir, fileHash+".ts")
		return filepath.Base(tsLocalPath), []DownloadTask{{
			URL:       absURL,
			LocalPath: tsLocalPath,
			Type:      "ts",
		}}, nil

	case strings.HasSuffix(strings.ToLower(cleanLine), ".key") || strings.HasSuffix(strings.ToLower(cleanLine), ".bin"):
		keyLocalPath := filepath.Join(d.Config.WorkDir, fileHash)
		return filepath.Base(keyLocalPath), []DownloadTask{{
			URL:       absURL,
			LocalPath: keyLocalPath,
			Type:      "key",
		}}, nil

	default:
		return line, nil, nil
	}
}

// validScheme 检查 URL scheme 是否为 http 或 https。
func validScheme(scheme string) bool {
	return scheme == "http" || scheme == "https"
}

// 辅助函数

func (d *M3U8DEngine) isAlreadyDownloaded(url string) bool {
	d.mu.RLock()
	defer d.mu.RUnlock()
	return d.downloaded[url]
}

func (d *M3U8DEngine) markAsDownloaded(url string) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.downloaded[url] = true
}

// extractKeyURL 从 EXT-X-KEY 行中提取密钥 URL。
func extractKeyURL(line string) (string, bool) {
	matches := reKeyURL.FindStringSubmatch(line)
	if len(matches) > 1 {
		return matches[1], true
	}
	return "", false
}

// resolveURL 将相对 URL 解析为绝对 URL。
func resolveURL(base *url.URL, ref string) (string, error) {
	if ref == "" {
		return "", nil
	}
	refURL, err := url.Parse(ref)
	if err != nil {
		return "", fmt.Errorf("failed to parse reference URL %q: %w", ref, err)
	}
	return base.ResolveReference(refURL).String(), nil
}

// cleanResourceLine 剥离查询参数，仅用于类型/路径检测。
func cleanResourceLine(line string) string {
	if before, _, ok := strings.Cut(line, "?"); ok {
		return before
	}
	return line
}
