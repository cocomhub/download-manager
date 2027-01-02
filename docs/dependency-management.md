# 依赖治理

本文档说明本项目的 Go 依赖管理策略，包括固定版本、本地开发 replace、私有 module 访问配置与升级流程。

## 固定版本策略

**所有直接依赖必须在 `go.mod` 中声明显式版本号，禁止使用未固定的 pseudo-version 作为常态。**

- 优先使用上游正式 release tag（`v1.2.3` 形态）。
- 上游没有发布任何 tag、且确有依赖需求时，才允许 `v0.0.0-<timestamp>-<commit>` 形态的 pseudo-version（例如 `github.com/dop251/goja`），并在升级流程中持续跟踪上游是否发布了正式版本。
- 禁止依赖浮动的 `master`/`main` 分支引用。

当前状态：

- `github.com/cocomhub/sproxy`（根 module）与 `github.com/cocomhub/sproxy/pkg/volume/ext/pikpak`（子 module）
  当前 pin 在 **pseudo-version**（`v0.0.0-<timestamp>-<commit>` 形态）。
- 原因（2026-10 现状，sproxy_cloud 功能依赖）：该功能需要 sproxy master 尚未发版的接口
  （SproxySig v2 + `ErrUnauthorized` 哨兵 + `CloudDownload` 三行为 transfer/save/download_local +
  `DownloadKindCloudTask` 拉回），而最近正式 tag 不含这些能力，故按上条“上游未发布所需 tag、
  确有依赖需求”的例外一采用固定 commit 的 pseudo-version（非浮动分支，可复现）。
- 待 sproxy 发布包含上述能力的正式版本后，应升级为正式 tag（对齐上条首选策略）。
- 两个 module（根 + pikpak 子 module）需 pin 到相容提交：子 module 自身 go.mod 已声明其对根
  module 的 require（当前指向同一提交），升级时一并核对。
- 依赖变更后运行 `go mod tidy`（根 module 与 `cmd/playwright-server` 子 module 均需）并提交
  `go.mod` + `go.sum`。

## sproxy pkg 复用约定

download-manager 可把 sproxy 已抽好的公共 `pkg/` 当作基础库直接复用，避免在本仓重新
 实现相同机制（提高稳定性/可维护性/数据完整性）：

- `pkg/httpc`：HTTP 客户端构造统一入口（`NewHTTPClient`/`New`）；共享池不要调用
  `CloseIdleConnections`，需要显式关闭的实例用 `Isolated: true`。
- `pkg/matchrule`：路径正则（+体积区间/优先级）规则匹配用 `matchrule.Compile` 预编译；
  非法规则在装配/设置期告警处理，不要静默忽略。
- `pkg/iostream`：拷贝流到可能短写的 Writer 用 `CopyFull`（*os.File 仍走 ReaderFrom 快路径）；
  不要用裸 `io.Copy` 后忽略返回值。
- `pkg/pipe`：退避/重试等待用 `pipe.Sleep(ctx, d)` 或 `pipe.Retry`，保证可被 ctx/Stop 取消；
  禁止用不可中断的 `time.Sleep` 做长退避；带重试策略的循环优先 `pipe.Retry`（统一
  Attempts/Backoff/Retryable/OnRetry 语义）。
- `pkg/checksum`：SHA-256 摘要计算用 `checksum.Reader`，校验和比较用 `checksum.Equal`
  （大小写归一由调用方显式处理）；小对象哈希也优先复用 `checksum.Reader(bytes.NewReader(...))`。
- `pkg/errtext`：错误转日志/API 文案用 `errtext.String(err)`（nil ⇒ 空串）或
  `errtext.StringOrUnknown(err)`（nil ⇒ "unknown"，响应体/结果字段用）；`pkg/opjobs` Job.Error 已统一。
- `pkg/units/sizex`：字节大小解析/展示统一入口（`ParseSize`/`FormatHuman`/`ByteSize.String`）；
  展示口径不要在本仓另写一套循环，仅按需映射单位文案。
- `pkg/audit`：需要持久化操作审计时复用 `FileJournal`（LayoutGlobal + Scope + SyncMode；
  `SyncAlways` 保证每条落盘；`Dir` 由 `ensurePrivateDir` 建 0700；写后记得 `Close`）。
- `pkg/files.TokenBucket`：字节级带宽限速复用 sproxy 令牌桶（`NewTokenBucket(rate,burst)` + `WaitN(ctx,n)`）；不要自写 sleep 限速。
- `pkg/compressx`：HTTP 响应/归档压缩算法（gzip/zstd/brotli）统一入口；需要压缩流式响应时
  用 `NewWriter(algo, w, level)` 并在结束时 Close（gzip/zstd/brotli 的尾部在 Close 写出）。
- `pkg/jobreg`：按 key 惰性创建/复用单飞作业对象（`GetOrCreate` mk 必须轻量，不能做 IO；
  IO 放槽位内 `sync.Once` 执行）；`remotesave` manifest 加载与 Manager 任务级 scrape/process
  单飞去重复用该注册表。
- `pkg/cloudfilename` / `pkg/pathguard`：文件名与相对路径规则直接复用，保持与 sproxy 服务端同口径；
  从用户标题/URL 生成落盘文件名必须经 `cloudfilename.Safe` / `DefaultFromURL`（禁止只做 `/`→`_`）。
- `/files/` 本地文件服务：`pathguard.ValidateFilePath` 校验后默认经 `os.OpenRoot` 相对打开（消除
  EvalSymlinks→os.Open 间 symlink 交换 TOCTOU；`files_allow_symlink=true` 保持旧语义）。
- `pkg/storage`：`ValidSegmentName` 可用作卷名/远端路径段的本地预检，与服务端规则同源。
- `pkg/state`：需要原子持久化的 JSON 状态文件可复用 `LocalStateStore`（tmp+fsync+rename 重试），
  dm 统一经 `pkg/statefile` 封装（自动映射原路径，非 `.json` 路径回退同类原子写）。
- `pkg/media/ffprobe`：本地 MP4 关键帧解析复用 `KeyframeOffsets(readerAt,size)`；解析错误视为文件损坏/非 MP4。
- `pkg/media`：视频扩展名判定（`IsVideoName` / `IsPlayableVideoName`）为全仓事实源，
  不得在 dm 内另建扩展名白名单（HTTP Content-Type 校验也走 `IsVideoName`）；`FFprobeAvailable()` 可用于能力探测（`/api/runtime`
  features.media_ffprobe）。
- `pkg/leader`：进程级排他文件锁用 `AcquireFileLockNonBlocking`（`ErrFileLockBusy` 表示已占用；
  `Release` 幂等关闭 fd），不再引入第二套 flock 实现。
- `pkg/tempclean`：进程级遗留临时目录清理入口（启动扫一次 + 周期）；只清理命中 sproxy
  已知前缀且超龄的项。
- `pkg/waitq`：通用资源等待队列（FIFO/优先级老化/取消/无惊群/统计）；`DomainLimiter`
  用其替换自写 waiter 队列（释放侧持共用锁 Release + Notify 避免丢唤醒）。
- `pkg/downloader`：`RetryableError` / `RetryAfterOf` 用于 HTTP 429/5xx；重试循环优先遵循
  `Retry-After`（并经 `pkg/httpc.RetryAfter` 解析秒数/HTTP-date）；`ValidateURLHost` 用于
  `downloader.http.block_private_ips` 可选 SSRF 防护（预检 URL、重定向、最终响应地址）。
- `pkg/netutil`：共享传输池用 `DefaultTransport()`（site 抓取等长期复用）；需要显式关闭
  空闲连接的实例仍用隔离连接池；自定义 `http.Transport` 建议以 `IsolatedTransport()` 为基座
  再覆盖字段，保留 TLS 握手超时/HTTP2 默认调校。

新增上述能力时优先使用 sproxy pkg，而不是在本仓再写一份；如确需自实现，请在 PR
说明与 `docs/current-capabilities.md` 记录原因。

## 私有 module 访问

本项目依赖同组织的私有 module（`github.com/cocomhub/sproxy`）。Go 默认通过公共 proxy（`proxy.golang.org`）与公共 sum 校验服务拉取依赖，私有仓库需要额外配置。

### CI 配置

CI 的 `test`/`test-no-mongo`/`lint`/`playwright`/`sonar` 五个 job 均包含 `Configure private module access` 步骤（release.yml 的 GoReleaser job 依赖公开 registry，不拉私有 module）：

```yaml
- name: Configure private module access
  env:
    GH_PAT: ${{ secrets.GH_PAT }}
  run: |
    git config --global url."https://x-access-token:${GH_PAT}@github.com/".insteadOf "https://github.com/"
```

- `GH_PAT` 是仓库 secret，需要一个对该组织私有仓库有读权限的 GitHub Personal Access Token。
- `git config ... insteadOf` 让 go 工具链在拉取 `https://github.com/...` 时自动携带 token 认证。
- 测试矩阵的 `Verify dependencies` 步骤（仅 ubuntu）额外设置：

```yaml
env:
  GOPRIVATE: github.com/cocomhub/*
  GONOSUMDB: github.com/cocomhub/*
```

然后执行 `go mod verify`，确保依赖树与 `go.sum` 一致。

### 本地开发配置

本地机器执行：

```bash
go env -w GOPRIVATE=github.com/cocomhub/*
go env -w GONOSUMDB=github.com/cocomhub/*
```

- `GOPRIVATE` 表示这些 module 不走公共 proxy 也不做公共 sum 校验，已隐含设置 `GONOPROXY` 与 `GONOSUMDB`；显式设置 `GONOSUMDB` 仅为与 CI 对齐、语义清晰。
- 拉取私有 module 需要本地 git 已配置对 `github.com/cocomhub` 仓库的访问（SSH key 或 PAT）。
- 如需临时绕过公共 proxy 时可用 `GONOPROXY`，一般无需单独设置。

## 本地开发 replace 策略

本地需要同时调试 download-manager 与 sproxy 时，使用 replace 指向本地 checkout：

```go
// replace github.com/cocomhub/sproxy => ../sproxy
```

- 该行已以**注释形式**预留在 `go.mod` 末尾，防止误提交。
- 使用时：取消注释，并把 `../sproxy` 改成实际本地路径；`go mod tidy` 后本地构建即指向本地代码。
- **提交前必须恢复为注释形式**：replace 会改变构建语义，且相对路径在他人/CI 环境不可用，一旦进入主分支会导致构建失败或静默使用错误代码。

## 升级流程

**不使用 dependabot**（`dependabot.yml` 已删除），依赖升级采用手动批量 PR。

流程：

1. 定期检查依赖更新（或在上游发布新版本后）。
2. 本地执行升级并验证：

   ```bash
   go get github.com/cocomhub/sproxy@v0.19.0   # 单个依赖
   # 或批量：go get -u ./...
   go mod tidy
   make build-ci
   make test-cover
   ```

3. 提交一个集中的依赖升级 PR，提交信息使用 Conventional Commits，例如：

   ```text
   chore(deps): 升级 sproxy 至 v0.19.0
   ```

4. CI 全绿后合并。

注意：

- sproxy 升级优先等其**正式版本发布**；当所需能力仅存在于未发版 master 时，允许按
  「固定版本策略」的例外条款 pin 具体 commit 的 pseudo-version（不得用浮动分支），并在本文件
  “当前状态”记录理由与待转正式的跟踪项。
- 批量升级多个依赖时，如某个依赖引入破坏性变更，拆分为独立 PR 以便回滚定位。
