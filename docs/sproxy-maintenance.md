# sproxy 通用运维桥（download-manager 框架能力）

> 定位：把 sproxy 的**事项（issues）、卷元数据/孤儿审计、缺失分块修复**封装成 download-manager
> 的通用 API，供 download-manager Web/运维脚本与上层应用（如 sdserver 归档控制台）复用；
> 上层应用只做具体任务集成，不重复实现 sproxy 客户端/鉴权/错误语义。

## 1. 代码与依赖

- 客户端/语义封装：`pkg/sproxymaint`（L1，单一实现）
  - `New(Config)` 按全局 `config.Sproxy` 构造 sproxy `pkg/client.FileClient`：
    - `APIURL` 支持带 `/api/cloud/download` 后缀（自动归一为基址）；
    - 认证优先 SproxySig 三件套（`access_key` + `access_key_secret` + `access_key_id`，
      缺一即报错），否则 `api_token` Bearer；均未配置 → 报错；
    - `timeout` 默认 2m（修复分块操作至少 10m）；单次调用均带 context 超时。
  - 语义映射：
    - 卷审计/孤儿审计返回 `RawResult{StatusCode, Body}`（上游 200 完成 / 202 进行中）并校验 JSON；
    - 上游 HTTP **501** → `ErrUnsupported`（**不得**当作「无异常/空结果」）；
    - 其它非 200/202/501 → 错误；
    - `RepairChunks` 客户端 `ErrUnsupported` 同样映射为 `ErrUnsupported`。
- API 路由（`api/server.go` 内置，继承下载器全局鉴权 `authMiddleware` 与写保护 `writeMiddleware`）：
  `api/server_sproxymaint.go`。

## 2. HTTP API

所有接口基于全局 `config.Sproxy` 连接配置（`sproxy.api_url` / 凭据）；未配置或配置非法返回
`503 {error:"sproxy_unavailable",message}`。sproxy 上游能力不支持返回
`501 {error:"sproxy_unsupported"}`；上游调用失败返回 `502 {error:"sproxy_error"}`。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/sproxymaint/issues?status=&kind=&volume=` | 列出待处理事项（透传 sproxy `/api/issues` 响应 `total/stats/items`；过滤条件为空 = 不过滤） |
| POST | `/api/sproxymaint/issues/resolve` | body `{"id":"...","note":"..."}`：人工标记已解决（`note` 必填，用于审计） |
| POST | `/api/sproxymaint/issues/reopen` | body `{"id":"...","force":false}`：事项重新排队（`force=true` 清过期 retryable=false 标记） |
| GET | `/api/sproxymaint/volumes/{volume}/meta-audit?refresh=0\|1` | 卷元数据审计（异步：上游 202 进行中 / 200 完成；501 不支持）；原样透传 JSON 与状态码 |
| GET | `/api/sproxymaint/volumes/{volume}/orphans?refresh=0\|1` | 卷孤儿分块审计（同上） |
| POST | `/api/sproxymaint/volumes/{volume}/repair-chunks` | 只修复缺失数据分块；body 即 sproxy `ChunkRepairRequest`（`path/source/from_parity/from_volume_copy/source_url/backup_dir/dry_run`），返回 `{success:true,report}` |

### 请求校验语义

- POST body 使用 `MaxBytesReader`（1 MiB）+ `DisallowUnknownFields` + 尾部必须 EOF ⇒ 未知字段/
  尾部多余内容返回 `400 invalid_request`；
- `resolve` 的 `id/note`、`reopen` 的 `id`、`repair-chunks` 的 `path` 必填（空/空白 ⇒ 400）；
- `refresh` 只接受空/`0`/`1`/`true`/`false`，其它值 ⇒ 400；
- 所有写操作受 download-manager 全局写保护约束（UI-only / 下载与调度均禁用时返回 405）。

## 3. sproxy 语义提醒（运维）

- **元数据审计**（`meta-audit`）先读缓存结果，重跑需 `refresh=1`；`missing_chunks > 0` 表示存活
  文件缺块，**禁止做清理**。首次/刷新为异步任务（202），轮询至 200；失败/不支持需区别处理。
- **孤儿审计**（`orphans`）结果可人工评审；回收请走 sproxy 回收端点（本桥未暴露，防误删）。
- **repair-chunks** 写入前 sproxy 会要求非 dry-run 的 `backup_dir` 并先备份；`dry_run=true`
  仅报告计划；卷不支持 ⇒ 501；`source`/`source_url`/`from_parity`/`from_volume_copy` 互斥由
  sproxy 校验。高危操作建议先 dry-run，并在调用方保留人工确认。
- **事项**：`resolve` 只改事项状态不改存储数据；`reopen` 用于能力补齐后重排自动修复；
  事项 `needs_human` 需人工按 `detail/last_error` 处置后 resolve。

## 4. 上层应用接入

- `sdserver` 归档控制台通过同源 `/api/sproxymaint/*` 提供「存储可用性（sproxy 事项/审计）」
  面板：展示当前卷事项并可 resolve/reopen、触发 meta-audit/orphans 刷新；不在 sdserver 侧
  重写 sproxy 运维客户端。
- 其它任务/应用可在同一 download-manager API Server 上复用这些端点；业务特化逻辑仍放各自应用。
