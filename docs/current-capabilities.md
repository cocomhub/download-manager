当前功能特性总览

## 产品定位

- 面向多源任务的下载管理器，覆盖采集、排队、下载、状态追踪、聚合浏览与基础配置治理
- 既可运行完整下载服务，也支持仅启动管理界面的 UI 模式，适合本机或内网环境下的轻量使用

## 当前能力边界

- 运行模式
  - full：启动任务、调度、下载与 Web 管理接口
  - ui：仅提供管理界面与只读浏览场景
- 任务类型
  - url_list：通用 URL 列表下载
  - booksite：模板验证站点（xkcd 漫画站，PagingScanner + SiteAdapter 参考实现）
  - mock：测试用模拟任务（fixture/Playwright e2e）
  - 其余站点任务（tktube/hanime/vikacg/njavtv/mxs）已外迁至 **sdserver**（`github.com/cocomhub/sdserver`）
- 下载执行
  - 支持原生 HTTP、wget、gopeed、sproxy_cloud 下载器切换
  - **下载项级「云端下载」选项**（`DownloadObject.cloud_download`）：任务自行管理或经 API/UI 设置，
    置位的对象由 Manager 路由到 sproxy 云端下载（转存到后端卷 + 可选下载本地）；未配置
    `downloader.sproxy_cloud.api_url` 时回落默认下载器并在 `/api/runtime` 能力位置灰
  - 支持域名限流、进度回调、取消、重试、复合文件下载
  - native HTTP 生效 `downloader.http.*` 连接池参数；`timeout_seconds` 作为响应体读取
    空闲超时（对齐 sproxy HTTPDownloader IdleTimeout 语义，防连接半途卡死占满 worker）
  - 支持 m3u8/HLS 与 ffmpeg 处理链路
- 状态管理
  - 支持对象 pending/downloading/completed/failed/canceled 生命周期
  - 支持对象取消、撤销取消、批量取消、失败重试、对象重排
  - 支持基于 URL 的共享状态对齐
- 数据持久化
  - 支持 memory、file、mongo 三种存储后端
  - 文件存储支持延迟落盘与显式 flush
- 管理与浏览
  - 支持任务列表、活动下载、聚合视图、分页、搜索、筛选、排序
  - 支持内容分组视图与组内对象展开
  - 支持 SSE 实时事件推送
- 配置治理
  - 支持配置默认值、兼容迁移、在线更新、备份、回滚、diff、标签与备注
  - 支持运行时调整全局 worker、任务并发、刷新间隔
- sproxy 通用运维桥（`/api/sproxymaint/*`，文档 `docs/sproxy-maintenance.md`）
  - 事项列表/人工闭环（resolve）/重排（reopen）
  - 卷元数据审计（meta-audit）与孤儿审计（orphans）原样透传（200/202/501 语义）
  - 缺失分块修复（repair-chunks，返回 sproxy 报告）
- sproxy pkg 基础能力复用（直接依赖 `github.com/cocomhub/sproxy/pkg/*`，不再各处重写）
  - `pkg/httpc`：统一 HTTP 客户端构造（共享/隔离连接池、明确超时、状态码错误语义）——
    覆盖 native transport、gopeed、sproxy_cloud、代理/带宽探测、booksite、m3u8d；
    booksite 抓取使用 `httpc.New` + `PolicyFast` 重试（`pkg/netutil.DefaultTransport` 共享传输）
  - `pkg/files.TokenBucket`：新增 `downloader.http.bandwidth_limit`（如 `5MiB/s`，空=不限速）；StdlibTransport 用共享字节令牌桶包装响应体读取（ctx 取消立即返回；非 ReaderFrom 目标同样限速）
  - `pkg/netutil`：共享池用 `DefaultTransport`；需要自定义字段的 transport（native
    StdlibTransport、scraper_get）以 `IsolatedTransport` 为基座继承 TLSHandshakeTimeout/
    HTTP2 默认调校，再显式覆盖连接池与代理语义
  - `pkg/matchrule`：HTTP 下载 MD5 跳过白名单（md5_skip_patterns）改用 `matchrule.Compile` 预编译/匹配，非法正则告警并跳过、保留合法项；匹配读取加 RLock（避免配置热更新竞态）
  - `pkg/errtext`：`pkg/opjobs` Job.Error 统一 `errtext.StringOrUnknown(err)`
  - `pkg/pipe`：可取消退避等待/重试（composite 重解退避、小对象重试、m3u8d 重试、分页重试、
    sproxy_cloud 轮询/401 提交重试、HTTP 下载重试、m3u8d 分片批次退避；Stop 可中断长退避避免拖住退出）；小对象下载与
    分页抓取使用 `pipe.Retry` 统一退避/取消/日志回调语义
  - `pkg/iostream`：文件/响应体落盘拷贝（Gopeed 跨设备 copyFile、HLS 分片拼接、HTTP 响应写盘、m3u8d 分片下载）改用 `iostream.CopyFull`，避免目标 Writer 短写导致静默截断
  - `pkg/checksum`：SHA-256 流式摘要与常量时间比较（remotesave 上传/删除前校验、
    MD5 hex 大小写不敏感比较统一收口、sproxy_cloud 拉回本地前按任务 checksum 复算校验、
    remotesave MetaHash 与 pikget 文件 SHA-256 复用 `checksum.Reader`）
  - `pkg/downloader`：`RetryableError`/`RetryAfterOf` 接入 429/5xx 重试等待（遵循
    `Retry-After` 并封顶 10 分钟）；`ValidateURLHost` 提供可选 SSRF 防护（`downloader.http.block_private_ips=true`
    时拒绝环回/私有/保留 IP 及重定向目标，默认 false）；URL 列表与 Gopeed 回退文件名也使用 `pkg/cloudfilename`
  - 下载续传完整性：带 `If-Range`（不再对 partial 发 `If-None-Match`），校验 206
    `Content-Range` 起点/总长与响应 `ETag`，不一致回退全量重下，避免拼接损坏文件；
    响应 ETag 在写盘前先持久化，失败重试时从最新文件大小继续（不再从旧偏移重复追加）
  - `pkg/cloudfilename`：保存名推导/校验与服务端 `Safe` 规则同源（url_list、gopeed 回退与
    Gopeed 返回产物名清洗、sproxy cloud、pikget resolveDest、task/path_strategy 标题生成文件名
    （修复 `..`/`\` 路径穿越与 Windows 非法名））
  - `pkg/pathguard`：`/files/` 相对路径清洗与 `..`/绝对路径穿越拦截
  - `pkg/storage`：`ValidSegmentName` 用于 remotesave 卷名/远端目录/路径段校验（与 sproxy
    存储同口径，提前 fail-closed 避免到服务端才 400）
  - `pkg/state`：`pkg/statefile` 封装任意 JSON 路径到 `LocalStateStore`（保持原路径/格式）；
    `storage.FileStorage`、`remotesave` manifest（`*.json`）与 `deep.json`、配置备份/活跃配置
    保存（`.yaml` 回退原子写）、scrape tracker/m3u8 产物、代理决策缓存均使用原子落盘
    （同目录 tmp + fsync + close + 有界 rename 重试）；代理缓存文件名同时清洗 host 的
    `:`/`[]` 并拒绝 `.`/`..`（避免 Windows 非法文件名与路径穿越）
  - `pkg/leader`：单实例锁复用 `leader.AcquireFileLockNonBlocking`（Unix flock / Windows LockFileEx；自动建锁目录 0700、锁文件 0600；`ErrFileLockBusy` 区分已占用与其它失败），替代 gofrs/flock
  - `pkg/tempclean`：进程启动立即清理 + 每小时清理 sproxy/baidupcs 遗留临时项（6h 超龄阈值；
    失败 best-effort 只记日志）
  - `pkg/media`：Gopeed 兜底视频目标选择与 HTTP Content-Type 扩展名校验统一用
    `media.IsVideoName`（扩展名单一事实源，含 mkv/webm/ts/avi/rmvb 等，避免与 sproxy 口径漂移）；
    `/api/runtime` features 暴露 `media_ffprobe`（`media.FFprobeAvailable()`）供前端/脚本探测媒体能力
  - `pkg/waitq`：域名并发限流等待队列复用 waitq（FIFO/无惊群/取消/统计），
    `DomainLimiter` 暴露 `Waiting()` / `Stats()` 可观测性
  - `pkg/errtext`：API 错误响应/批量结果统一用 `errtext.StringOrUnknown(err)` 转文案
    （nil 安全，避免空错误文本与 nil panic 语义分裂）
  - `pkg/audit`：配置变更（更新/回滚）在写入备份备注/标签后追加 `sproxy/pkg/audit.FileJournal`
    事件日志（`<work_dir>/audit/config.audit.log`，SyncAlways/4MiB 轮转/16MiB 上限）；
    `GET /api/config/audit?action=&limit=` 读取条目（缺省 scope=dm.config，limit 100 上限 500）；
    事件 Meta 附备份文件 `sha256`（`checksum.Reader` 计算）
  - `pkg/units/sizex`：pikget 进度/汇总的字节展示复用 `sizex.FormatHuman`（单位映射为 KB/MB/GB
    保持既有文案）；分块大小展示复用 `sizex.ByteSize.String`；配置/CLI 解析复用 `ParseSize`
  - pikget 直链下载新增 `--limit-rate`（`downloader.http.limit_rate`）复用 `ParseBandwidthLimit` + StdlibTransport.SetBandwidthLimit
  - `pkg/downloader` 媒体探测：新增 `pikget probe [--timeout N] <本地文件|URL>`，调用
    `downloader.NewFFProbe("").Probe` 并用 `downloader.ResolutionLabel` 输出 分辨率（如 1920x1080 (1080p)）；
    用 `media.IsPlayableVideoName` 标注「浏览器可原生播放」；`--keyframes` 对本地 MP4 复用
    `media/ffprobe.KeyframeOffsets` 输出关键帧数量与首帧偏移
  - `pkg/compressx`：GET `/api/*` 的 JSON 响应按 `Accept-Encoding: gzip` 压缩
    （仅 2xx application/json；SSE/事件流与 `/files/` 透传，带 Vary: Accept-Encoding）
  - `pkg/jobreg`：`remotesave.Service` 的 manifest 按 taskID 单飞加载（`jobreg.GetOrCreate`
    + `sync.Once` 槽位，并发只加载一次且共享同一实例；`manifestIDs` 记录已加载任务供 flush）；
    Manager 的 scrape/processTask 任务级去重改用 `jobreg.Registry` 槽位 `*taskGuard{running atomic.Bool}`

## 核心模块映射

- 启动与运行模式
  - `main.go`：参数解析、配置加载、单实例锁、Manager 与 HTTP 服务启动
- 配置模型
  - `config/`：配置结构、默认值、兼容旧字段、运行模式与下载器配置
- 任务抽象与工厂
  - `core/interfaces.go`：Task、Storage、Downloader 核心接口
  - `task/factory.go`：任务注册、能力注入、实例化
  - `task/base_task.go`：通用状态回填、关闭流程与能力组合
- 下载编排
  - `manager/manager.go`：扫描、入队、调度、worker、对象控制、聚合查询、事件广播
  - `manager/runtime_mgr.go`：运行时并发与刷新间隔更新
  - `manager/task_loader.go`：任务与存储装载、共享注册表与下载器注入
- 下载执行
  - `downloader/`：原生下载器、wget 下载器、抓取辅助、`sproxy_cloud.go`（sproxy 云端下载适配器）
  - `pkg/dlcore/`：HTTP 下载、HLS/ffmpeg、文件系统封装
- 存储
  - `storage/`：memory/file/mongo 三类实现
- Web 与 API
  - `api/server.go`：REST API、SSE、文件访问
  - `web/static/index.html`：内嵌前端页面
  - `web/embed.go`：静态资源嵌入

## 用户可见功能

- 任务管理
  - 创建、更新、查看、取消、重试任务
  - 查看任务下载对象与当前运行状态
- 对象管理
  - 查看对象状态、下载路径、附加信息与失败情况
  - 手动取消、恢复、重试、重排对象
- 聚合浏览
  - 跨任务统一查看对象
  - 按状态、类型、搜索词、排序方式过滤
  - 按内容组聚合并查看组内对象
- 配置运维
  - 查看与修改服务配置
  - 查看配置历史、差异、标签与备注
  - 进行配置回滚与运行时参数调整

## 当前优势

- 主干闭环完整：采集、下载、持久化、UI、配置治理均已具备
- 扩展基础已具备：任务工厂、通用分页器、刷新器、路径策略可复用
- 实用性较强：支持 UI 模式、SSE 推送、配置回滚、内容分组等较成熟能力

## 当前约束

- `manager` 职责较重，编排、聚合、对象操作、配置治理耦合明显
- 聚合与查询逻辑偏向先全量拉取再处理，大数据量下扩展性有限
- 前端集中在单个大型 HTML 文件中，后续迭代与测试成本较高
- 安全边界偏弱，更适合本机或受控内网环境使用
