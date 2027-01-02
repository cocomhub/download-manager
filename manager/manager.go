// Copyright 2026 The Cocomhub Authors. All rights reserved.
// SPDX-License-Identifier: Apache-2.0

package manager

import (
	"context"
	"fmt"
	"log/slog"
	"maps"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/cocomhub/download-manager/config"
	"github.com/cocomhub/download-manager/core"
	"github.com/cocomhub/download-manager/downloader"
	"github.com/cocomhub/download-manager/model"
	"github.com/cocomhub/download-manager/pkg/logutil"
	"github.com/cocomhub/download-manager/pkg/scrape"
	"github.com/cocomhub/download-manager/remotesave"
	"github.com/cocomhub/download-manager/storage"
	"github.com/cocomhub/sproxy/pkg/jobreg"
)

// FailureRecord 描述单次下载失败记录，存储在环形缓冲区中供查询
type FailureRecord struct {
	TaskID    string `json:"task_id"`
	URL       string `json:"url"`
	Error     string `json:"error"`
	Attempt   int    `json:"attempt"`
	Timestamp int64  `json:"timestamp"`
	Permanent bool   `json:"permanent"`
}

type downloadRequest struct {
	task core.Task
	obj  *model.DownloadObject
}

// taskProcessing 报告 taskID 的 processTask 是否仍在进行。
func (m *Manager) taskProcessing(taskID string) bool {
	v, ok := m.processingJobs.Get(taskID)
	if !ok {
		return false
	}
	guard, ok := v.(*taskGuard)
	return ok && guard.running.Load()
}

// taskGuard 是任务级单飞守卫：同一 taskID 的 scrape/process 不重叠。
type taskGuard struct {
	running atomic.Bool
}

type Manager struct {
	cfg             *config.Config
	cfgVal          atomic.Value
	configSvc       *ConfigService
	aggSvc          *AggregationService
	objectCtrl      *ObjectController
	schedSvc        *SchedulerService
	tasks           sync.Map
	downloader      core.Downloader
	cloudDownloader core.Downloader // sproxy 云端下载器（未配置 sproxy_cloud 时为 nil）
	remoteSave      *remotesave.Service
	downloaderMu    sync.Mutex
	stopChan        chan struct{}
	workerStop      chan struct{}
	workerCount     atomic.Int64
	taskQueues      sync.Map
	schedulerStop   chan struct{}
	schedulerSignal chan struct{} // buffered(1): enqueue -> wake scheduler. Fixed channel, initialized once in NewManager, not rebuilt on restart.

	// Concurrency control
	activeDownloads map[string]int // TaskID -> Active Count (Just for stats/per-task limit if needed)
	mu              sync.Mutex
	downloadingObj  sync.Map // URL -> *model.DownloadObject (Active downloads)
	// inflight 精确跟踪「真正在执行 download() 的对象」（worker 取出后开始下载即登记，
	// 下载结束移除）。与 downloadingObj 不同——后者在入队时就登记，含排队项；
	// inflight 只含 worker 正在 Download 的，用于排空(shutdown-by-drain)判据。
	inflight       sync.Map        // URL -> struct{}
	processingJobs jobreg.Registry // taskID -> *taskGuard（processTask 单飞作业槽）
	scrapingJobs   jobreg.Registry // taskID -> *taskGuard（Scrape 单飞作业槽）
	failedCount    sync.Map        // URL -> int (Failed download attempts)
	metrics        sync.Map        // TaskID -> *taskMetrics

	// Event Bus
	subscribers map[<-chan core.Event]chan core.Event
	eventMu     sync.RWMutex

	// Progress Deduplication
	lastProgress sync.Map // URL -> int

	// Global Rate Limiting
	downloadQueue chan *downloadRequest
	workerWg      sync.WaitGroup

	// Global shared URL state registry
	urlRegistry *URLStateRegistry

	// Scrape driver for full/incremental scan management
	scrapeDriver *scrape.Driver

	schedulerEnabled atomic.Bool
	workersEnabled   atomic.Bool
	scanRunning      atomic.Bool

	// Shutdown tracking for force-download goroutines
	forceWg sync.WaitGroup

	// Heartbeat / uptime
	startedAt          time.Time    // 进程启动时间, set in NewManager
	totalDownloads     atomic.Int64 // 历史总下载次数
	schedulerHeartbeat atomic.Value // time.Time — 调度器最后心跳
	workerHeartbeat    atomic.Value // time.Time — worker 最后心跳

	// Failure records (ring buffer)
	failureRecords  []FailureRecord
	failureMu       sync.Mutex
	failureWriteIdx int // 环形缓冲区写入索引
	maxFailures     int // 环形容量（默认 1000）

	// Composite resolve retry tracking
	compositeResolveCount sync.Map // URL -> *atomic.Int64 (retry count, max 10)

	// Async resolve pool
	resolveCache  *ResolveCache
	resolveQueue  chan resolveRequest
	resolveCtx    context.Context
	resolveCancel context.CancelFunc
	resolveWg     sync.WaitGroup

	// Small-object pool
	soQueue   chan smallObjectRequest
	soCtx     context.Context
	soCancel  context.CancelFunc
	soWg      sync.WaitGroup
	soTracker sync.Map // map[objKey]*objectTracker
	// soInflight 在途小对象去重（key: taskID + NUL + SavePath，SavePath 为空用 URL）。
	// soPending 队列满被丢弃的小对象，待补下载（自愈机制，见 small_object.go）。
	soInflight sync.Map
	soPending  sync.Map

	initializedCh chan struct{} // closed when Start() initialization completes

	// Drain-to-exit 支持：API POST /api/system/shutdown 触发「完成当前下载后退出」。
	// drainMode 置位后：调度器不再入队新任务、worker 不再取新请求，仅等在途下载完成。
	// drainDone 在等待结束后关闭（由 main 的排空退出路径消费）。
	drainMode        atomic.Bool
	drainDone        chan struct{}
	drainOnce        sync.Once
	drainOnceStarted atomic.Bool
}

type taskMetrics struct {
	avgLatencyMs atomic.Int64
	failures     atomic.Int64
	completed    atomic.Int64
	// 新增
	retried    atomic.Int64 // 重试次数
	lastActive atomic.Int64 // 最近活跃 unix 秒
}

type RuntimeFeatures struct {
	Scheduler bool `json:"scheduler"`
	Workers   bool `json:"workers"`
	// CloudDownload 是否配置了 sproxy 云端下载后端（未配置时下载项级「云端下载」开关
	// 会被路由回落为默认下载器，UI 据此置灰以避免「假成功」）。
	CloudDownload bool `json:"cloud_download"`
}

// getDownloader returns the current downloader under read lock.
func (m *Manager) getDownloader() core.Downloader {
	m.downloaderMu.Lock()
	defer m.downloaderMu.Unlock()
	return m.downloader
}

// setDownloader replaces the downloader under write lock.
func (m *Manager) setDownloader(dl core.Downloader) {
	m.downloaderMu.Lock()
	// 关闭旧 Transport 的空闲连接
	if old, ok := m.downloader.(interface{ CloseIdleConnections() }); ok {
		old.CloseIdleConnections()
	}
	m.downloader = dl
	m.downloaderMu.Unlock()
}

// getCloudDownloader 返回云端下载器（未配置时为 nil）。
func (m *Manager) getCloudDownloader() core.Downloader {
	m.downloaderMu.Lock()
	defer m.downloaderMu.Unlock()
	return m.cloudDownloader
}

// setCloudDownloader 替换云端下载器（nil = 未配置）。
func (m *Manager) setCloudDownloader(dl core.Downloader) {
	m.downloaderMu.Lock()
	if old, ok := m.cloudDownloader.(interface{ CloseIdleConnections() }); ok {
		old.CloseIdleConnections()
	}
	m.cloudDownloader = dl
	m.downloaderMu.Unlock()
}

// setDownloaders 单次持锁原子替换默认与云端下载器：避免热更新时「默认已换、云端仍旧」
// 的窗口内出现能力位/取消路由短暂不一致（窗口内启动的下载会落到即将被替换的实例）。
// snapshotDownloaders 单锁返回「默认 + 云端」下载器对：热更新期间读取方不会看到
// 「默认已换、云端仍旧」的撕裂状态。
func (m *Manager) snapshotDownloaders() (core.Downloader, core.Downloader) {
	m.downloaderMu.Lock()
	defer m.downloaderMu.Unlock()
	return m.downloader, m.cloudDownloader
}

func (m *Manager) setDownloaders(def, cloud core.Downloader) {
	m.downloaderMu.Lock()
	if old, ok := m.downloader.(interface{ CloseIdleConnections() }); ok {
		old.CloseIdleConnections()
	}
	if old, ok := m.cloudDownloader.(interface{ CloseIdleConnections() }); ok {
		old.CloseIdleConnections()
	}
	m.downloader = def
	m.cloudDownloader = cloud
	m.downloaderMu.Unlock()
}

// newCloudDownloader 返回云端下载器；未启用时为 nil（避免无谓的启动验证开销）。
// 当 cfg.Type 已是 sproxy_cloud 时，默认下载器本身就是云端实例 → 复用同一实例，
// 避免同进程构造两个 SproxyCloudDownloader（双份 verifyOnStart/轮换/取消表）。
func newCloudDownloader(cfg config.Downloader, def core.Downloader) core.Downloader {
	if cfg.SproxyCloud.APIURL == "" {
		// 未配 api_url：无论 type 为何都不算「云端可用」（否则能力位谎报、UI 可点但投递必被拒）
		return nil
	}
	if downloader.IsCloudType(cfg.Type) {
		return def
	}
	return downloader.NewSproxyCloudDownloader(cfg.SproxyCloud)
}

// selectDownloader 依据下载项选项选择下载器：对象标记云端下载（obj.SetCloudDownload(true)，
// 由任务自行管理）且云端下载器已配置时用云端下载器，否则用默认下载器。
func (m *Manager) selectDownloader(obj *model.DownloadObject) core.Downloader {
	def, cloud := m.snapshotDownloaders()
	if obj.IsCloudDownload() {
		if cloud != nil {
			return cloud
		}
		slog.Warn("cloud download requested but sproxy_cloud not configured; falling back to default downloader",
			logutil.LogKeyURL, obj.URL)
	}
	return def
}

// cancelObjectDownload 向可能正在处理该 URL 的下载器传播取消。
// 按项路由后同一 URL 可能由默认下载器或云端下载器处理；对不持有该 URL 的实例
// 调 Cancel 是安全 no-op（各自的 per-URL 取消表互不影响）。
func (m *Manager) cancelObjectDownload(url string) {
	if url == "" {
		return
	}
	def, cloud := m.snapshotDownloaders()
	seen := make(map[core.Downloader]struct{}, 2)
	for _, dl := range []core.Downloader{def, cloud} {
		if dl == nil {
			continue
		}
		if _, dup := seen[dl]; dup {
			continue // type=sproxy_cloud 时两者是同一实例，避免重复取消/关连接
		}
		seen[dl] = struct{}{}
		if c, ok := dl.(interface{ Cancel(url string) error }); ok {
			_ = c.Cancel(url)
		}
	}
}

// cancelActiveDownloads 取消当前所有在途下载（停机时调用）：对云端对象而言，
// Cancel 会连带取消 sproxy 侧任务，避免进程退出后服务端继续下载/转存。
func (m *Manager) cancelActiveDownloads() {
	var urls []string
	m.downloadingObj.Range(func(k, _ any) bool {
		if u, ok := k.(string); ok && u != "" {
			urls = append(urls, u)
		}
		return true
	})
	for _, u := range urls {
		m.cancelObjectDownload(u)
	}
}

// closeIdleConnections 关闭默认与云端下载器的空闲连接（停机/热更新）。
func (m *Manager) closeIdleConnections() {
	def, cloud := m.snapshotDownloaders()
	seen := make(map[core.Downloader]struct{}, 2)
	for _, dl := range []core.Downloader{def, cloud} {
		if dl == nil {
			continue
		}
		if _, dup := seen[dl]; dup {
			continue // 同一实例不重复关闭
		}
		seen[dl] = struct{}{}
		if c, ok := dl.(interface{ CloseIdleConnections() }); ok {
			c.CloseIdleConnections()
		}
	}
}

func NewManager(cfg *config.Config) *Manager {
	// Initialize Mongo Clients if configured
	var mongoConfigs []struct{ Name, URI string }
	for _, m := range cfg.Mongo {
		mongoConfigs = append(mongoConfigs, struct{ Name, URI string }{m.Name, m.URI})
	}
	if len(mongoConfigs) > 0 {
		if err := storage.InitMongoClients(mongoConfigs); err != nil {
			slog.Warn("Failed to init mongo clients", logutil.LogKeyError, err)
		}
	}

	globalLimit := cfg.Downloader.GlobalConcurrent
	if globalLimit <= 0 {
		globalLimit = 5 // Default
	}

	defDownloader := downloader.New(cfg.Downloader)
	mgr := &Manager{
		cfg:             cfg,
		configSvc:       NewConfigService(cfg),
		aggSvc:          NewAggregationService(nil, nil, nil, nil),
		downloader:      defDownloader,
		cloudDownloader: newCloudDownloader(cfg.Downloader, defDownloader),
		stopChan:        make(chan struct{}),
		workerStop:      make(chan struct{}, 256),
		schedulerSignal: make(chan struct{}, 1),
		activeDownloads: make(map[string]int),
		downloadQueue:   make(chan *downloadRequest, max(globalLimit*8, 64)), // Buffer size
		subscribers:     make(map[<-chan core.Event]chan core.Event),
		urlRegistry:     NewURLStateRegistry(),
		resolveCache:    NewResolveCache(time.Hour, 10000),
		resolveQueue:    make(chan resolveRequest, 128),
		soQueue:         make(chan smallObjectRequest, 128),
		initializedCh:   make(chan struct{}),
		drainDone:       make(chan struct{}),
	}
	mgr.objectCtrl = newObjectController(mgr)
	mgr.schedSvc = newSchedulerService(mgr)
	mgr.resolveCtx, mgr.resolveCancel = context.WithCancel(context.Background())
	mgr.soCtx, mgr.soCancel = context.WithCancel(context.Background())
	mgr.cfgVal.Store(cfg)
	tracker := scrape.NewFileTracker(filepath.Join(cfg.Server.WorkDir, "cache", "task"))
	mgr.scrapeDriver = scrape.NewDriver(tracker, scrape.NewDefaultPager())
	if nd, ok := mgr.getDownloader().(core.DomainLimiter); ok {
		nd.ApplyDomainLimits(cfg.Downloader.DomainLimits)
	}
	// Wire up AggregationService with real callbacks
	mgr.aggSvc = NewAggregationService(
		mgr.getAllTasks,
		mgr.searchTaskObjects,
		mgr.countTaskObjects,
		mgr.collectTaskObjects,
	)
	mgr.remoteSave = remotesave.New(remotesave.Options{
		Cfg:     mgr.currentCfg,
		Tasks:   mgr.getAllTasks,
		WorkDir: cfg.Server.WorkDir,
		ClientFor: func(sp config.Sproxy, volume string) (remotesave.Client, error) {
			return remotesave.NewSproxyClient(sp, volume, sp.InsecureTLS)
		},
		Persist: func(t core.Task, obj *model.DownloadObject) {
			if f, ok := t.(interface{ FlushObject(*model.DownloadObject) }); ok {
				f.FlushObject(obj)
				return
			}
			if st := t.Storage(); st != nil {
				_ = st.Update(obj)
			}
		},
		IsObjectGone: mgr.isObjectGone,
		Requeue:      mgr.forceDownload,
		Logger:       slog.Default(),
	})
	mgr.startedAt = time.Now()
	mgr.maxFailures = 1000
	mgr.failureRecords = make([]FailureRecord, mgr.maxFailures)
	return mgr
}

func (m *Manager) FeaturesStatus() RuntimeFeatures {
	return RuntimeFeatures{
		Scheduler:     m.schedulerEnabled.Load(),
		Workers:       m.workersEnabled.Load(),
		CloudDownload: m.getCloudDownloader() != nil,
	}
}

// getAllTasks returns all registered tasks as a flat slice.
func (m *Manager) getAllTasks() []core.Task {
	var tasks []core.Task
	m.tasks.Range(func(_, value any) bool {
		tasks = append(tasks, value.(core.Task))
		return true
	})
	return tasks
}

func (m *Manager) GetDownloadRootDir() string {
	cfg := m.currentCfg()
	if cfg != nil {
		return cfg.FileRoot()
	}
	// Fallback for test / nil config
	wd := config.GetWorkDir()
	return filepath.Join(wd, "downloads")
}

func (m *Manager) currentCfg() *config.Config {
	return m.configSvc.GetConfig()
}

// findTaskConfig looks up the Task config entry by ID.
func (m *Manager) findTaskConfig(id string) *config.Task {
	cfg := m.currentCfg()
	if cfg == nil {
		return nil
	}
	for i := range cfg.Tasks {
		if cfg.Tasks[i].ID == id {
			return &cfg.Tasks[i]
		}
	}
	return nil
}

// Initialized returns a channel that is closed when Start() completes initial setup.
// Tests should wait on this before interacting with the manager.
func (m *Manager) Initialized() <-chan struct{} {
	return m.initializedCh
}

func cloneStorageQuery(query *core.StorageQuery) *core.StorageQuery {
	if query == nil {
		return &core.StorageQuery{}
	}
	cloned := *query
	cloned.Filter.TaskIDs = append([]string(nil), query.Filter.TaskIDs...)
	cloned.Filter.URLs = append([]string(nil), query.Filter.URLs...)
	cloned.Filter.Statuses = append([]string(nil), query.Filter.Statuses...)
	cloned.Filter.Tags = append([]string(nil), query.Filter.Tags...)
	cloned.Filter.ExcludeIDs = append([]int64(nil), query.Filter.ExcludeIDs...)
	cloned.Filter.IDs = append([]int64(nil), query.Filter.IDs...)
	if query.Filter.Metadata != nil {
		cloned.Filter.Metadata = make(map[string]string, len(query.Filter.Metadata))
		maps.Copy(cloned.Filter.Metadata, query.Filter.Metadata)
	}
	cloned.Sort = append([]core.StorageSort(nil), query.Sort...)
	return &cloned
}

func queryForTask(taskID string, query *core.StorageQuery) *core.StorageQuery {
	cloned := cloneStorageQuery(query)
	cloned.Filter.TaskIDs = []string{strings.TrimSpace(taskID)}
	return cloned
}

func sortRules(sortBy string) []core.StorageSort {
	switch sortBy {
	case "date_asc":
		return []core.StorageSort{{Field: "date"}, {Field: "url"}}
	case "date_desc":
		return []core.StorageSort{{Field: "date", Desc: true}, {Field: "url"}}
	case "name_asc":
		return []core.StorageSort{{Field: "name"}, {Field: "url"}}
	case "duration_desc":
		return []core.StorageSort{{Field: "duration", Desc: true}, {Field: "url"}}
	case "random":
		return []core.StorageSort{{Field: "random"}}
	case "tag_match_desc":
		return []core.StorageSort{{Field: "tag_match_desc", Desc: true}, {Field: "date", Desc: true}, {Field: "url"}}
	default:
		return []core.StorageSort{{Field: "date", Desc: true}, {Field: "url"}}
	}
}

func (m *Manager) searchTaskObjects(t core.Task, query *core.StorageQuery) ([]*model.DownloadObject, error) {
	taskQuery := queryForTask(t.ID(), query)
	if st := t.Storage(); st != nil {
		return st.Search(taskQuery)
	}
	if accessor, ok := t.(interface {
		GetAllObjects(lock bool) []*model.DownloadObject
	}); ok {
		return storage.ApplyQueryToObjects(accessor.GetAllObjects(true), taskQuery), nil
	}
	return []*model.DownloadObject{}, nil
}

// forEachObjectBatch 以固定批大小（默认 200）流式遍历任务对象，逐批执行 fn，
// 不一次性收集全量（避免大任务启动/查询内存峰值）。
//
// 分页策略：始终取第 0 页（而非递增 offset）。调用方（ID 回填 / 版本升级）的谓词随处理
// 收敛——处理过的对象离开结果集，递增 offset 会因结果集左移而**跳过**未处理对象；
// 恒取第 0 页则自然收敛。用 seen 集合兜底：某轮无新对象（谓词未收敛，如升级失败）即退出，
// 避免死循环。
func (m *Manager) forEachObjectBatch(t core.Task, query *core.StorageQuery, batchSize int64, fn func(*model.DownloadObject) error) error {
	if batchSize <= 0 {
		batchSize = 200
	}
	seen := make(map[string]struct{})
	for {
		// 找一页含未处理对象的批次：从第 0 页起（谓词收敛时第 0 页即有新对象）；
		// 若整页皆已见（未收敛对象连片），继续向后翻页，避免提前收口漏处理。
		chunk, err := m.nextBatchWithFresh(t, query, batchSize, seen)
		if err != nil {
			return err
		}
		if len(chunk) == 0 {
			return nil
		}
		progressed := false
		for _, o := range chunk {
			if _, ok := seen[o.URL]; ok {
				continue
			}
			seen[o.URL] = struct{}{}
			progressed = true
			if err := fn(o); err != nil {
				return err
			}
		}
		if !progressed {
			// 结果集未收敛且无新对象可推进 → 结束，避免无限循环
			return nil
		}
	}
}

// nextBatchWithFresh 从第 0 页起按确定性顺序（url 升序）翻页，返回第一个含未处理对象的批次；
// 全部页都已被处理过则返回空。
func (m *Manager) nextBatchWithFresh(t core.Task, query *core.StorageQuery, batchSize int64, seen map[string]struct{}) ([]*model.DownloadObject, error) {
	for offset := int64(0); ; offset += batchSize {
		pageQuery := cloneStorageQuery(query)
		// 确定性排序：无排序时 file/memory 的 map 遍历顺序不定、mongo 用自然序，
		// 翻页结果可能重复/漂移（见 AGENTS「MemoryStorage.Search 不保证有序」）。
		pageQuery.Sort = []core.StorageSort{{Field: "url"}}
		pageQuery.Offset = offset
		pageQuery.Limit = batchSize
		chunk, err := m.searchTaskObjects(t, pageQuery)
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			return nil, nil
		}
		for _, o := range chunk {
			if _, ok := seen[o.URL]; !ok {
				return chunk, nil
			}
		}
		if int64(len(chunk)) < batchSize {
			return nil, nil // 已到最后一页且全为已见
		}
	}
}

func (m *Manager) countTaskObjects(t core.Task, query *core.StorageQuery) (int64, error) {
	taskQuery := queryForTask(t.ID(), query)
	if st := t.Storage(); st != nil {
		return st.Count(taskQuery)
	}
	if accessor, ok := t.(interface {
		GetAllObjects(lock bool) []*model.DownloadObject
	}); ok {
		return storage.CountObjects(accessor.GetAllObjects(true), taskQuery), nil
	}
	return 0, nil
}

func (m *Manager) collectTaskObjects(t core.Task, query *core.StorageQuery, batchSize int64) ([]*model.DownloadObject, error) {
	if query != nil && query.Limit > 0 {
		return m.searchTaskObjects(t, query)
	}
	if batchSize <= 0 {
		batchSize = 200
	}
	collected := make([]*model.DownloadObject, 0, batchSize)
	var offset int64
	for {
		pageQuery := cloneStorageQuery(query)
		pageQuery.Offset = offset
		pageQuery.Limit = batchSize
		chunk, err := m.searchTaskObjects(t, pageQuery)
		if err != nil {
			return nil, err
		}
		if len(chunk) == 0 {
			break
		}
		collected = append(collected, chunk...)
		if int64(len(chunk)) < batchSize {
			break
		}
		offset += int64(len(chunk))
	}
	return collected, nil
}

func (m *Manager) flushAllStorages() {
	m.tasks.Range(func(key, value any) bool {
		t := value.(core.Task)
		if flusher, ok := t.Storage().(interface{ ForceFlush() error }); ok {
			if err := flusher.ForceFlush(); err != nil {
				slog.Error("Failed to flush storage", logutil.LogKeyTaskID, t.ID(), logutil.LogKeyError, err)
			}
		}
		return true
	})
	slog.Info("All storages flushed")
}

// New API methods

// New API methods
func (m *Manager) GetActiveDownloads() []map[string]any {
	actives := make([]map[string]any, 0)
	m.downloadingObj.Range(func(key, value any) bool {
		obj := value.(*model.DownloadObject)
		obj.RLock()
		title := obj.Metadata[model.MetadataKeyTitle]
		obj.RUnlock()
		actives = append(actives, map[string]any{
			"task_id":  obj.TaskID,
			"url":      obj.URL,
			"title":    title,
			"progress": obj.GetProgress(),
			"status":   obj.GetStatus(), // Should be 'downloading'
			"owners":   m.urlRegistry.Owners(obj.URL),
		})
		return true
	})
	return actives
}

func (m *Manager) GetTaskSummaries() []map[string]any {
	var summaries []map[string]any
	// Iterate using config order to maintain consistency
	for _, tCfg := range m.currentCfg().Tasks {
		id := tCfg.ID
		t, ok := m.getTask(id)
		if !ok {
			continue
		}

		summary := map[string]any{
			"id":   id,
			"type": t.Type(),
		}

		if total, err := m.countTaskObjects(t, nil); err == nil {
			summary["total"] = total
		}
		if completed, err := m.countTaskObjects(t, &core.StorageQuery{
			Filter: core.StorageFilter{
				Statuses: []string{model.StatusCompleted},
			},
		}); err == nil {
			summary["completed"] = completed
		}

		summaries = append(summaries, summary)
	}
	sort.Slice(summaries, func(i, j int) bool {
		return summaries[i]["id"].(string) < summaries[j]["id"].(string)
	})
	return summaries
}

func (m *Manager) GetTaskDetails(id string, page, limit int64, search, sortBy string) (map[string]any, error) {
	t, ok := m.getTask(id)
	// also locate config entry for readonly fields
	var tCfg *config.Task
	cfg := m.currentCfg()
	for i := range cfg.Tasks {
		if cfg.Tasks[i].ID == id {
			tCfg = &cfg.Tasks[i]
			break
		}
	}

	if !ok {
		return nil, fmt.Errorf("%w", errTaskNotFound)
	}

	result := map[string]any{
		"id":   t.ID(),
		"type": t.Type(),
	}
	if tCfg != nil {
		result["save_dir"] = tCfg.SaveDir
		result["storage"] = tCfg.Storage
		result["extra"] = tCfg.Extra
		if tCfg.ScrapeEnabled != nil {
			result["scrape_enabled"] = *tCfg.ScrapeEnabled
		}
		if tCfg.DownloadEnabled != nil {
			result["download_enabled"] = *tCfg.DownloadEnabled
		}
		if tCfg.SaveSubDir != "" {
			result["save_sub_dir"] = tCfg.SaveSubDir
		}
	}

	// Task configuration exposure
	result["concurrency"] = t.Concurrency()
	result["refresh_interval"] = t.RefreshInterval()
	result["supports"] = map[string]bool{
		"concurrency":      true,
		"refresh_interval": true,
	}

	if page < 1 {
		page = 1
	}
	var offset int64
	if limit > 0 {
		offset = (page - 1) * limit
	} else {
		page = 1
	}
	baseQuery := &core.StorageQuery{
		Filter: core.StorageFilter{
			Search: search,
		},
		Sort:   sortRules(sortBy),
		Offset: offset,
		Limit:  limit,
	}
	total, err := m.countTaskObjects(t, &core.StorageQuery{
		Filter: core.StorageFilter{
			Search: search,
		},
	})
	if err != nil {
		return nil, err
	}
	var objs []*model.DownloadObject
	if limit > 0 {
		objs, err = m.searchTaskObjects(t, baseQuery)
	} else {
		objs, err = m.collectTaskObjects(t, baseQuery, 200)
	}
	if err != nil {
		return nil, err
	}
	if objs == nil {
		objs = make([]*model.DownloadObject, 0)
	}
	// Ensure every object has task_type metadata for frontend plugin dispatch
	taskType := t.Type()
	for _, o := range objs {
		o.EnsureTaskType(taskType)
	}
	if limit <= 0 {
		limit = total
	}
	result["objects"] = objs
	result["total"] = total
	result["page"] = page
	result["limit"] = limit

	return result, nil
}

// GetTaskObjectsMeta 轻量查询任务对象（Light 投影排除大数组字段）。
// 用于书库/列表等只依赖 metadata/status 的查询场景，避免传输 extra.files/images/links。
// contentGroup 非空时按 metadata.content_group 精确过滤；search/status 与 GetTaskDetails 同语义。
func (m *Manager) GetTaskObjectsMeta(id, contentGroup, search, status string, limit int64) ([]*model.DownloadObject, error) {
	t, ok := m.getTask(id)
	if !ok {
		return nil, fmt.Errorf("%w", errTaskNotFound)
	}
	st := t.Storage()
	if st == nil {
		return nil, fmt.Errorf("task %s has no storage", id)
	}
	filter := core.StorageFilter{
		Search: search,
	}
	if contentGroup != "" {
		filter.Metadata = map[string]string{model.MetadataKeyContentGroup: contentGroup}
	}
	if status != "" && status != "all" {
		filter.Statuses = []string{status}
	}
	query := &core.StorageQuery{
		Filter: filter,
		Light:  true,
	}
	if limit > 0 {
		query.Limit = limit
	}
	objs, err := st.Search(query)
	if err != nil {
		return nil, err
	}
	if objs == nil {
		objs = make([]*model.DownloadObject, 0)
	}
	taskType := t.Type()
	for _, o := range objs {
		o.EnsureTaskType(taskType)
	}
	return objs, nil
}

// --- Config Management ---

func (m *Manager) UpdateConfig(newCfg *config.Config, audit *AuditInfo) error {
	// Validate before IO — Clone to avoid map race in ValidateAndClamp
	cfgCopy := newCfg.Clone()
	cfgCopy.ValidateAndClamp()
	// Save to file with comment preservation
	if err := m.configSvc.WriteConfigWithComments(newCfg); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	// Write backup and audit
	m.writeBackupAndAudit(audit)
	// Apply in-memory config
	m.configSvc.StoreConfig(cfgCopy)
	// Reload components
	defDownloader := downloader.New(cfgCopy.Downloader)
	m.setDownloaders(defDownloader, newCloudDownloader(cfgCopy.Downloader, defDownloader))
	// Apply domain limits to new downloader (consistent with NewManager)
	// 先清理旧配置中已移除的域名
	cfg := m.currentCfg()
	if nd, ok := m.getDownloader().(core.DomainLimiter); ok {
		for domain := range cfg.Downloader.DomainLimits {
			if _, exists := cfgCopy.Downloader.DomainLimits[domain]; !exists {
				nd.Remove(domain)
			}
		}
		nd.ApplyDomainLimits(cfgCopy.Downloader.DomainLimits)
	}
	logutil.InitLogger(cfgCopy.Log)
	// Runtime adjustments
	m.adjustGlobalWorkers(newCfg.Downloader.GlobalConcurrent)
	m.applyTaskRuntime(newCfg)

	// Reconcile runtime state from the now-active config
	m.reconcileScheduler(cfgCopy)
	m.reconcileWorkers(cfgCopy)

	// Load missing tasks
	m.loadTasks()
	if m.remoteSave != nil {
		m.remoteSave.Reload()
	}
	// Notify
	slog.Info("Configuration updated")
	m.publish(core.Event{Type: core.EventTaskListChange, Payload: nil})
	go m.scan()
	return nil
}

// writeBackupAndAudit writes a config backup and records audit annotations (note, tag)
// plus the sproxy pkg/audit journal entry.
func (m *Manager) writeBackupAndAudit(auditInfo *AuditInfo) {
	name, err := m.configSvc.writeConfigBackup()
	if err != nil {
		slog.Warn("Failed to write config backup", logutil.LogKeyError, err)
		return
	}
	msg := "config update"
	action := "config.update"
	author := "system"
	source := ""
	if auditInfo != nil {
		if auditInfo.Message != "" {
			msg = auditInfo.Message
		}
		if auditInfo.Action != "" {
			action = auditInfo.Action
		}
		if auditInfo.Author != "" {
			author = auditInfo.Author
		}
		source = auditInfo.Source
		if err := m.configSvc.AddConfigNote(name, msg, auditInfo.Author); err != nil {
			slog.Warn("Failed to add config note", logutil.LogKeyError, err, "filename", name, "message", msg)
		}
		if auditInfo.Source != "" {
			if err := m.configSvc.AddConfigTag(name, auditInfo.Source); err != nil {
				slog.Warn("Failed to add config tag", logutil.LogKeyError, err, "filename", name, "tag", auditInfo.Source)
			}
		}
	}
	meta := map[string]any{"backup": name}
	if source != "" {
		meta["source"] = source
	}
	if sum := fileSHA256(filepath.Join(config.GetWorkDir(), "config_backups", name)); sum != "" {
		meta["sha256"] = sum
	}
	if err := appendConfigAudit(configAuditDir(), configAuditEntry{
		Action: action,
		Actor:  author,
		Object: name,
		Detail: msg,
		Meta:   meta,
	}); err != nil {
		slog.Warn("Failed to append config audit", logutil.LogKeyError, err)
	}
}

// reconcileScheduler starts or stops the scheduler goroutine based on config.
func (m *Manager) reconcileScheduler(cfg *config.Config) {
	schedulerWanted := cfg.Runtime.Mode != config.RunModeUI && cfg.Runtime.Scheduler.Enabled
	if schedulerWanted && !m.schedulerEnabled.Load() {
		m.schedulerEnabled.Store(true)
		m.mu.Lock()
		m.schedulerStop = make(chan struct{})
		m.mu.Unlock()
		go m.scheduler()
		slog.Info("Scheduler started via config update")
	} else if !schedulerWanted && m.schedulerEnabled.Load() {
		m.mu.Lock()
		stop := m.schedulerStop
		m.mu.Unlock()
		if stop != nil {
			close(stop)
		}
		m.schedulerEnabled.Store(false)
		slog.Info("Scheduler stopped via config update")
	}
}

// reconcileWorkers starts or stops download workers based on config.
func (m *Manager) reconcileWorkers(cfg *config.Config) {
	workersWanted := cfg.Runtime.Mode != config.RunModeUI && cfg.Runtime.Download.Enabled
	if workersWanted && !m.workersEnabled.Load() {
		m.workersEnabled.Store(true)
		m.adjustGlobalWorkers(cfg.Downloader.GlobalConcurrent)
		slog.Info("Workers enabled via config update")
	} else if !workersWanted && m.workersEnabled.Load() {
		m.workersEnabled.Store(false)
		wc := m.workerCount.Load()
		for range wc {
			m.workerStop <- struct{}{}
		}
		slog.Info("Workers disabled via config update")
	}
}

func (m *Manager) UpdateLogConfig(newLog logutil.LogConfig) error {
	cur := m.GetConfig()
	// Clone to avoid map race in ValidateAndClamp.
	// ValidateAndClamp modifies t.Extra maps in-place, but the original
	// config's task Extra maps may be concurrently read by other goroutines.
	cfgCopy := cur.Clone()
	cfgCopy.Log = newLog
	cfgCopy.ValidateAndClamp()
	if err := config.Save(config.GetConfigFilePath(), cfgCopy); err != nil {
		return fmt.Errorf("failed to save config: %w", err)
	}
	logutil.InitLogger(newLog)
	m.configSvc.StoreConfig(cfgCopy)
	return nil
}
