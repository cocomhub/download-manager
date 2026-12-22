# 远程保存（download-manager → sproxy）

> 状态：A/B/C 与 UI 冲突面板已实现；包含云端冲突、镜像清理、重试上限与重启恢复。

## 目标

把下载管理器**已完成**对象的文件幂等同步到 sproxy 卷目录；同一对象的视频、封面、
缩略图、预览视频归入同一目录。云端下载对象直接转存到对应目录，并能生成有有效期的
sproxy 播放链接。

## 配置

### 全局 sproxy（唯一账号/连接配置）

```yaml
sproxy:
  api_url: https://sproxy.example.com
  access_key: ak-...
  access_key_secret: ...
  access_key_id: skey-...
  insecure_tls: false
  play_base_url: https://sproxy.example.com
  play_ttl: 1h
```

`downloader.sproxy_cloud` 的 `api_url/api_token/access_key*/insecure_tls` 是兼容别名：
顶层 `sproxy` 为空时自动回填；两者都配置时顶层优先。任务级不允许配置这些字段。

### 全局 remote_save 引擎默认值

```yaml
remote_save:
  concurrency: 2
  reconcile_interval: 10m
  deep_reconcile_interval: 24h
  settle_seconds: 30
  max_retries: 3
  max_files_per_object: 1000
  verify_checksum: false
```

- `reconcile_interval`：快速对账（manifest 命中时只核对远端 `Stat` 是否存在且 checksum 未变，
  不重算本地 sha256）。
- `deep_reconcile_interval`：深度对账（忽略 manifest，重算 sha256 + 校验远端）；上次执行时间
  持久化在 `remote_save/deep.state`，进程重启不会把 24h 计时清零。
- `max_retries`：失败对象自动重试上限；达到上限后自动对账停止重试，需人工触发/处理。
- 失败重试带指数退避：默认 `1m → 2m → 4m …`，最高 `1h`；可通过
  `retry_backoff_base` / `retry_backoff_max` 调整，`force=true` 绕过退避。
- `file_concurrency`：单对象内文件并发（默认 1，最大 8）；用于多文件/小对象，不影响对象级 worker 数。
- `settle_seconds`：跳过刚写入/可能仍在下载的文件。
- `verify_checksum=true`：每次快速对账也重算本地 sha256。
- `batch_stat=true`：快速对账按远端目录一次列举批量核对 checksum，减少逐文件 `Stat`（失败时回退 `Stat`）。

### 任务级（只配路径）

```yaml
tasks:
  - id: hanime-2.5d
    type: hanime
    save_dir: /opt/download-manager/downloads/hanime/2.5D
    extra:
      remote_save:
        enabled: true
        volume: baidu
        dir: hanime/2.5D
        object_dirs: true    # B：远端按系列/番号分目录（如 jav/makers/natural-high/NHDTC/NHDTC-263/<文件名>）
        mirror_delete: false # 可选：镜像删除 manifest 记录过、且已不属于 completed 对象的远端文件
        delete_local: false  # 可选（默认 false）：上传校验成功后自动删本地主视频；默认保留供人工确认
        prefer_remote: false # 可选（默认 false）：上传后播放优先远端签名链接（需配置 sproxy.play_base_url/播放凭据）
        disable_auto: false  # 可选（默认 false）：true=禁止自动上传/自动对账，仅允许手动触发（先手动测试再开自动）
        exclude: []          # 可选 glob（相对 save_dir）
```

任务级策略开关（均为 bool，默认 false；符合配置默认值纪律）：

| 开关 | 默认 | 作用 |
|---|---|---|
| `delete_local` | false | 上传+校验成功后自动删除本地**主视频**（`obj.SavePath`）。默认保留本地供人工确认；删除前重算本地 sha256 并回源 `Stat` 核验远端 checksum，任一不符/已变化则保留并告警；封面/缩略图/预览/字幕等小文件不删。删除后 `RemoteSave.LocalDeleted=true`。 |
| `prefer_remote` | false | 上传后客户端播放优先使用远端签名 `play_url`（需配置 `sproxy.play_base_url` 与 SproxySig 凭据）；无 `play_url` 时回落本地文件。`LocalDeleted=true` 时自动走远端。用于灰度观察远端读取效果。 |
| `disable_auto` | false | `true` 时：下载完成/云端完成回调与周期/深度对账均跳过；**手动触发仍可用**（API `POST /api/tasks/{id}/remote_save` / 对象级 `url`、UI 对账按钮）。用于先用文件/单对象手动上传验证通过，再设回 `false` 开启自动上传。 |

## 同步口径

- 只处理 `status=completed` 对象；收集主视频 + `Extra["files"]` 复合清单内全部本地子文件（封面原图/字幕等）+ cover/thumb/preview + small objects；
  `object_dirs=true` 时远端路径为 `<dir>/<系列>/<对象键>/<文件名>`（与既有无盘目录命名对齐，如
  `jav/makers/natural-high/NHDTC/NHDTC-263/NHDTC-263 <标题>.mp4`；对象键优先级：
  `metadata.code` → `metadata.content_group` → 数字 ID → title；系列段为 code 的 `-` 前缀，
  `cfg.Dir` 已以该系列段结尾时不重复追加；`Extra["files"]` 中的 `.hls-parts` 临时目录不会进入清单）。
- 逐文件 **sha256** 校验：本地 sha256 == 上传返回 checksum == sproxy `Stat.Checksum`；
  不一致或远端 checksum 不可得 → `conflict`，不自动覆盖。
- sproxy 侧 meta 保存原始 mtime + 完整 mongo `Metadata`/`Extra`/tags（`x_dm_object`）；
  download-manager 读取/展示的是 sproxy sidecar 的 mtime，不使用百度存储时间。
- 逐文件 sha256/远端 sha256 写入 mongo `DownloadObject.RemoteSave.Files`。
- manifest 以 `objectURL + rel` 为 key，同一任务下不同对象的同名文件不会互相覆盖。
- 失败/缺失/冲突结果也会写 manifest；下一次对账不会因为旧的 uploaded 条目而误报 `synced`。
- 远端已存在且 sha256 一致 → `reused`；否则 `conflict`。
- 默认只上传/复用，不删除远端；`mirror_delete=true` 时，任务级对账会删除「manifest 记录过、
  当前 completed 文件集不再包含」的远端文件（未知远端文件永不删除；对象仍存在但非 completed
  时跳过；列目录/数据库错误时 fail-closed；云端对象只保留当前 transfer 目标；用户 rename 的
  保留文件不会被清理）。若同一 volume/dir 还有其它启用 remote_save 的任务，本任务跳过镜像
  删除，避免跨任务误删。

## API

`GET /api/metrics`（如启用）除任务/全局指标外，包含 `remote_save` 累计指标：
`files_uploaded/files_reused/files_failed/files_skipped/conflicts/bytes_uploaded/mirror_deleted/cloud_files/lease_acquire_failures/lease_renew_failures`。

| 方法 | 路径 | 说明 |
|---|---|---|
| GET | `/api/tasks/{id}/remote_save` | 聚合状态（enabled/volume/dir/statuses/conflicts） |
| POST | `/api/tasks/{id}/remote_save` | 手动触发（body `{"force":true,"url":"..."}`；url 空=全任务） |
| GET | `/api/tasks/{id}/remote_save/objects` | 对象级状态摘要（状态/进度/冲突/重试/最近错误） |
| GET | `/api/tasks/{id}/remote_save/migration` | 对象目录键变化迁移报告（只读，不移动文件） |
| POST | `/api/tasks/{id}/remote_save/migration/apply` | 按报告执行远端 rename（body `{limit:100}`；目标存在则拒绝，不删除） |
| GET | `/api/tasks/{id}/remote_save/conflicts?offset=0&limit=50` | 逐文件冲突列表（分页可选） |
| POST | `/api/tasks/{id}/remote_save/conflicts/resolve` | 单条冲突处理：`{object_url,path,action}`；action=`reuse|overwrite|rename|skip` |
| POST | `/api/tasks/{id}/remote_save/conflicts/resolve_batch` | 批量冲突处理：`{action,items:[{object_url,path}]}` |
| GET | `/api/tasks/{id}/object/play_url?url=` | 生成/刷新签名播放 URL（返回 url + expires_at） |

## 云端直存（C）

- `cloud_download` 对象提交前由 `PrepareCloud` 写入 `transfer_volume`/`transfer_path`，
  路径为 `<dir>/<系列>/<对象键>/<目标文件>`（`object_dirs=false` 时保留目标相对路径）。
- `cloud_only=true` 时 sproxy 转存完成后会立即 auto-clean 云端 task；download-manager 在
  task 404 时会用已知 `transfer_volume/transfer_path` 回读目标文件，存在即按完成处理，
  避免把成功转存误判为失败。
- 目标已存在 → **fail-closed**，对象 `failed_permanent` + `RemoteSave=conflict`；冲突仍会出现在
  `/remote_save/conflicts`，可直接 reuse/overwrite/rename/skip。
- 云端内容 checksum 与本地/记录不一致时进入 conflict（不是无限 failed 重试），可人工处理。
- 转存完成后 `NotifyCloudCompleted` 回读 sproxy 的 sha256/mtime，写入 mongo 与播放链接；
  非 cloud_only 对象本地文件走正常对账（manifest 记录 origin=cloud，避免重复上传）。
- 云端冲突动作：
  - `reuse`：接受远端（不重新下载）；
  - `overwrite`：本地有文件则覆盖远端；cloud-only 则删除远端、清 cloud 坐标并重新入队下载；
  - `rename`：本地有文件则上传到新路径；cloud-only 则先把既有远端改名保留，再重新入队下载到
    原目标；
  - `skip`：保持跳过。

## UI 冲突处理

任务详情「远程保存」按钮打开冲突面板，逐文件可选 `复用 / 覆盖 / 改名 / 跳过`；
覆盖/改名有二次确认。对象状态表展示进度/冲突/重试/最近错误，并提供逐对象「对账」、全局「立即对账」与播放链接；
弹窗顶部显示 remote-save 累计指标（上传/复用/失败/冲突/字节/mirror/云端文件）；
存在对象目录迁移建议时展示旧/新路径，可确认「执行迁移」。冲突列表支持全部复用/覆盖/改名/跳过。UI 通过真实 API 读取/处理，Playwright 用例：
`test/playwright/specs/remote-save.spec.ts`。

主播放器（`web/static/app/ui/videoPlayer.js`）在对象 `remote_save.prefer_remote=true`（或 `local_deleted=true`）且存在 `play_url` 时优先播放远端签名链接，否则回落本地 `/files/...`；JS 单测：`web/static/app/ui/videoPlayer.test.js`。

## 真实端到端

`test/e2e/remote_save_e2e_test.go`（`-tags=e2e`）启动独立 in-process download-manager
（临时端口，不影响运行中的实例），连接真实 sproxy（不重启），覆盖：completed-only、
sha256、meta mtime/tags、冲突覆盖、签名播放 URL、mirror_delete。

```bash
SPROXY_E2E_URL=http://127.0.0.1:18085 SPROXY_E2E_AK=... SPROXY_E2E_SK=... SPROXY_E2E_SKID=...   go test -tags=e2e -run 'TestRemoteSaveRealE2E|TestSproxyCloudOnlyAutoCleanRealE2E' -v ./test/e2e
```

## 运行手册

上线、冲突处理、故障恢复、mirror_delete 与 cloud-only auto-clean 操作见
[`remote-save-runbook.md`](remote-save-runbook.md)；生产参数/告警/部署策略见
[`remote-save-production.md`](remote-save-production.md)；真实浏览器全链路验收见
[`remote-save-real-ui-e2e.md`](remote-save-real-ui-e2e.md)。

## 已知限制

- Mongo 存储实现任务级租约（集合 `<collection>_leases`，TTL 5m，自动续租）；memory 等无租约存储仍按单实例语义运行。多主机部署请使用支持租约的共享 Mongo 存储。
- 覆盖动作删除远端后、上传前进程崩溃时，需要再次执行动作；删除/改名本身是幂等的。
- 外部卷（百度）列举/Stat 最终一致；快速对账会核对远端存在与 checksum，但本地内容变化且
  size+mtime 不变需开 `verify_checksum` 或等待深度对账。
- 云端多文件转存目前按 sproxy `transfer_url` + `files[]` 逐个记录；若 sproxy 只返回单个
  transfer_url，状态以该主文件为准。
- 覆盖/改名执行中途崩溃的恢复：删除已幂等（NotFound 视为成功）、改名目标已存在且 checksum
  相同会复用；但 overwrite 删除后、上传前崩溃仍需重新执行一次动作。
