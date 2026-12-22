# API 扩展路由与异步操作任务（供上层应用复用）

download-manager 提供两组通用能力，供 sdserver 等上层应用在同一 API Server / Web UI 上挂载自有接口和长耗时操作，避免重复复制鉴权、写保护和任务队列。

## 1. `api.Server.AddRoute`

```go
srv := api.NewServer(mgr)
if err := srv.AddRoute([]string{"GET", "POST"}, "/api/myapp/jobs", handler); err != nil {
    return err
}
router := srv.Router()
```

- **必须**在 `Router()` 之前调用；`Router()` 之后调用返回错误。
- 扩展路由注册在内置 API 路由之后、静态资源兜底 `PathPrefix("/")` 之前，不会被静态文件处理器抢占。
- 共享路由级中间件：
  - `authMiddleware`：`/api/` 前缀按 `server.auth`（basic/token）鉴权（环境变量覆盖同主 UI）；
  - `writeMiddleware`：非 GET/HEAD 在写保护开启时返回 405。
- 非 `/api/` 路径（如扩展 Web 页面 `/sdserver/`）按主 UI 规则公开加载，不得包含凭据。
- 路径与方法校验在注册时完成；错误不改变 Server 状态。

## 2. `pkg/opjobs`

进程内异步任务管理器（线程安全，供 Web/API 长耗时操作使用）：

```go
jobs := opjobs.NewManager(100) // 保留最近 100 条
snap := jobs.Submit(ctx, "upload", map[string]any{"state_base": "/data/state"}, func(ctx context.Context) (any, error) {
    return runSomething(ctx)
})
job, ok := jobs.Get(snap.ID)
all := jobs.List() // 最新在前
```

- 任务状态：`running → succeeded | failed`；`failed` 时 `Error` 为错误文本，成功时 `Result` 保存返回结果。
- `Meta` 浅拷贝保存（调用方后续修改原 map 不影响快照）；`Result` 按引用保存，调用方不应再修改。
- 超过 `maxKeep` 自动裁掉最旧任务；运行中被裁掉的任务仍继续执行完毕，只是不再可查询。
- JSON 字段：`id/action/status/started_at/finished_at/error/meta/result`，可直接返回给 Web UI 轮询。
- 任务仅存于进程内存；需要跨重启保留的产物由操作自身落盘（如 `.uploaded.jsonl` / `.status.json` / `.conflicts.jsonl`）。
