# 工作原理

> 一句话：**手机只在请求经过时取出声明过的字段，其余一切——校验、留档、检测、推送与实时状态分发——都在服务端完成。**

这份文档从组件划分讲到一次回传的完整旅程，再落到核心概念、后端模块与管理界面架构。如需快速上手，见 [上手教程](getting-started.md)；关心安全边界与加密机制，见 [安全模型](security.md)。

## 组件

```mermaid
flowchart LR
  subgraph Phone["本人手机"]
    App["App（本人账号）"]
    Proxy["代理客户端<br/>Surge / Loon / QX / Stash / Egern"]
    Script["通用脚本 ferry.js（ES2015）"]
    App -- "HTTPS 请求（MITM）" --> Proxy
    Proxy -- "命中订阅触发器" --> Script
  end

  subgraph Ferry["Ferry 单二进制（一个端口）"]
    direction TB
    HTTP["HTTP 层 internal/server<br/>路由、认证、限流、审计、统一读模型"]
    UI["管理界面<br/>web/（embed_ui 构建时内嵌）"]
    SSE["SSE 实时事件流<br/>GET /api/v1/events"]
    Sub["订阅生成 internal/sub"]
    Ingest["回传处理 internal/ingest<br/>校验 · 批次状态机 · 有效性检测 · 版本"]
    Bus(["事件总线 internal/events"])
    Push["推送 internal/push<br/>单绑定互斥 · 跨目的地并发 · 重试"]
    Notify["通知 internal/notify"]
    Workers["后台任务 RunWorkers<br/>batchWakeCh / pushWakeCh 即时唤醒 + 定时兜底与维护"]
    DB[("数据库<br/>SQLite / PostgreSQL / MySQL")]
    HTTP --- UI
    HTTP --> Sub
    HTTP --> Ingest
    Ingest --> Bus
    Bus --> Push
    Bus --> Notify
    Bus --> SSE
    Workers --> Ingest
    Workers --> Push
    Ingest --- DB
    Push --- DB
    Notify --- DB
  end

  Proxy -- "GET /sub/{token}/{file}<br/>拉取订阅" --> HTTP
  Script -- "明文：GET /api/v1/rules、POST /api/v1/sync<br/>加密：POST /api/v1/sealed" --> HTTP
  Admin["管理员浏览器"] -- "/ 与 /api/v1/*" --> HTTP
  SSE -. "非敏感元数据事件 + 25s 心跳" .-> Admin
  Ingest -. "有效性检测（回传 / 手动 / 定期）" .-> Target["App 的服务端"]
  Push --> QL["青龙 OpenAPI"]
  Push --> WH["Webhook"]
  Notify --> Ch["Bark / Telegram / Webhook"]
```

一个进程、一个端口，同时承载：管理界面、管理 API（`/api/v1/*`）、SSE 实时事件流（`/api/v1/events`）、订阅文件（`/sub/{token}/{file}`）、通用脚本（`/script/ferry.js`）和健康检查（`/healthz`）。

模块之间不直接互调：回传处理、主动检测与仓库检查只向进程内事件总线 `internal/events` 发布事件，推送、通知与 SSE 广播各自订阅事件总线，新增目的地或通知渠道无需改动回传主链路。

## 一次回传的旅程

```mermaid
sequenceDiagram
  autonumber
  participant P as 手机 ferry.js
  participant S as Ferry HTTP 层
  participant I as ingest
  participant W as RunWorkers
  participant B as 事件总线
  participant D as push / notify / SSE

  Note over P,S: 订阅开启传输加密时，以下请求统一走 POST /api/v1/sealed，<br/>请求与回复整体加密，语义完全一致
  P->>S: GET /api/v1/rules（订阅令牌，If-None-Match）
  S-->>P: 本订阅可见来源的规则，或 304
  Note over P: 按订阅命名空间隔离本地存储<br/>匹配请求、按字段粒度去重与限流后回传
  P->>S: POST /api/v1/sync {source, matcher, fields}
  S->>I: Sync：复核来源、匹配规则与字段声明
  I->>I: 逐字段静态校验（类型、长度、正则、JWT exp）<br/>按目标身份维度 HMAC 去重，写入 collecting 批次
  alt 含有效性检测且字段已到齐
    I-->>W: 经 batchWakeCh 非阻塞即时唤醒
    I-->>P: accepted（已接收 N 个字段，正在检测有效性）
  else 无有效性检测且字段已到齐，或合并窗口待满
    I-->>P: accepted / unchanged / rejected（只含字段名，不含值）
  end
  Note over P: 在手机上弹出可见通知
  W->>I: 收到 batchWakeCh 唤醒或合并窗口到期
  I->>I: 原子认领批次（collecting → processing）<br/>定身份 → 事务外有效性检测 → 事务内切 done 并写结果
  I->>B: value.updated / value.pending_review / value.rejected / identity.new
  B->>D: 广播非敏感 SSE 事件；按通知规则发通知；为推送规则 Enqueue 并经 pushWakeCh 唤醒
  D->>D: 同 binding_id 互斥串行，跨目的地最多 4 路并发；失败指数退避重试，终败发 push.failed
```

几处核心工程设计：

- **双端一致的规则语义与 ES2015 门禁**（[ADR 0002](adr/0002-client-side-extraction.md)）：只有一份通用脚本 `script/ferry.js`（严守 ES2015 语法兼容各代理客户端旧引擎），读取规则在运行时下发，只回传声明过的字段；服务端 `internal/rules` 以同一套语义复核，两边共用 `internal/rules/testdata/extract_cases.json` 回归样例。`internal/rules.ValidateJSRegex` 与 `internal/sourcecheck` 统一拦截 Go RE2 独有语法（如 `(?i)` 内联标志、`(?P<...>)`、`\p{...}`、POSIX 字符类），并对齐 `body_form` 与 `Cookie` 的逐项容错解析。
- **手机端隔离、按字段去重与高效解析**：`script/ferry.js` 为每份订阅按 `fnv1a(base|kid/tokenHash)` 派生独立命名空间，隔离规则缓存、加密状态、nonce 计数器、去重记录与主备熔断状态；去重与 `min_interval` 细化到**字段粒度**（只要任一字段为新出现或值变化且超过最短间隔即放行，避免多匹配规则合并窗口被来源级节流击穿）；内置游标式单遍 O(N) `scanJSON` 并使用 `Object.create(null)`，既保留大整数原文又防范原型污染；主备切换支持 502/503/504 降级与 5 分钟短时熔断记忆。
- **订阅只是触发器**：订阅文件只声明需要调起脚本的请求模式与是否携带正文，具体读取哪些字段由脚本拉取的规则决定。新增或修改字段无需重装订阅，仅当 MITM 域名集合变化时订阅才会标记为待更新（[ADR 0003](adr/0003-dynamic-mitm.md)，触发 `subscription.mitm_changed` 通知并附一键安装链接）。
- **身份维度去重与 `BatchProcessing` 原子状态机**：同一订阅、同一来源在合并窗口（默认 60 秒）内的回传合并为一批，并通过 `Batch.HintIdentityKey` 保护多账号边界——携带身份字段时仅在目标身份下做去重，未携带身份字段的先到请求留待批次合并定身份后再比对目标身份当前值，避免多账号切换跨号覆盖或同设备共享字段丢失。批次采用 `collecting → processing → done` 三态机：关闭前先以条件 `UPDATE batches SET status = 'processing' WHERE id = ? AND status = 'collecting'` 原子认领，阻断有效性检测期间新到达的回传继续并入旧批次（新回传自动开启新 `collecting` 批次）；事务外完成有效性检测后再在事务内切为 `done` 写入结果；若中途出错自动退回 `collecting`，超时卡住的 `processing` 批次由 Worker 自动回收。
- **即时唤醒与优雅停机**：`RunWorkers` 除每 5 秒定时兜底外，监听非阻塞通道 `batchWakeCh` 与 `pushWakeCh`：配置了有效性检测的来源在字段到齐后通过 `batchWakeCh` 毫秒级异步触发处理，不阻塞手机端 3 秒超时；推送任务入队或重置时通过 `pushWakeCh` 立即执行。后台循环同时承担定期维护：每 10 分钟清理过期 nonce、每小时清理过期会话与执行提前 3 天过期预警及可选定期有效性检测、每 24 小时分批（每批 500 条）清理历史版本（每「身份 + 字段」至少保留 50 个版本、180 天内全部保留、当前值永久保留）与超 90 天历史推送记录、以及每 24 小时基于 ETag 检查来源仓库 `index.json` 更新（仅提醒，绝不自动覆盖）。进程退出时先停止接收新 HTTP 请求，再等待在途 Worker 与通知协程完成后关闭数据库。
- **主动有效性检测与定期复检**：除回传批次关闭时执行有效性检测外，`POST /api/v1/identities/{id}/probe` 允许对任意身份当前已生效字段执行一次只读有效性检测并写入审计日志，结果持久化至身份的 `probe_status` / `probe_checked_at` / `probe_message`，判定失效时发布 `value.invalid` 事件；来源也可按需配置 `probe_interval_hours`（默认关闭）由后台低频复检。`probe.Run` 解码响应 JSON 时启用 `UseNumber()` 保留大整数与雪花 ID 精度，并禁止跨主机重定向或 HTTPS 降级。
- **单绑定互斥与跨目的地并发推送**：推送规则将来源输出变量推送至目的地，支持「每个身份一条」（备注 `ferry:<来源>:<身份>`）与「合并为一条」（多个身份以 `&` 拼接，备注 `ferry:<来源>`）；青龙仅管理备注以 `ferry:` 开头的变量。`push.Service` 为每个 `binding_id` 维护内存互斥锁（覆盖 Worker 与手动推送双入口，防止并发写入青龙产生重复环境变量），同时在不同目的地之间以最多 4 路有界并发执行，避免单个慢目的地拖累全局。复用排队中任务时会重置重试计数与立即执行时间；失败从 30 秒起指数退避，最多尝试 5 次。青龙令牌缓存键纳入 Client Secret 哈希，遇到 401 时自动刷新令牌并重试一次。
- **统一快照读模型与 SSE 实时推送**：
  - `GET /api/v1/flow` 单次读取核心表构建内存快照，一次返回设备、来源、目的地、连线、待处理汇总计数与收件箱条目；`GET /api/v1/overview` 直接复用同一快照构造器作为轻量视图，消除重复查库与口径漂移。
  - `GET /api/v1/sources/{id}/lane` 按单个 `source_id` 定向加载来源详情、身份当前值、推送状态、关联订阅、活跃批次、待处理与最近记录，避免全表扫描与 N+1 查询；`GET /api/v1/identities/{id}` 内嵌推送状态数组。
  - `GET /api/v1/activity` 直接查询结构化业务表，支持按事件类型（回传 / 审核 / 推送 / 通知）、来源、目的地与仅看异常筛选，并采用 `(time, kind, id)` 复合游标（`next_cursor`）翻页，避免同时间戳漏条。
  - `GET /api/v1/events` 由管理员会话鉴权，订阅 `events.Bus` 向浏览器推送非敏感元数据事件（`type`、`source_id`、`identity_id`、`subscription_id`、`destination_id`、`time`）及 25 秒心跳注释。事件、SSE、通知、审计记录与回传响应中均不包含登录态原文。

## 核心概念

| 术语 | 含义 | 例子 |
|---|---|---|
| 来源 Source | 一个需要同步登录态的 App 或站点（本人账号） | 九号出行 |
| 匹配规则 Matcher | 来源下的一条请求匹配：域名、路径正则、请求方法 | `cn-cbu-gateway.ninebot.com` + `^/portal/api/` |
| 字段 Field | 从请求中读取的一个值：位置、路径、类型、是否敏感、校验约束 | `authorization` ← 请求头 `Authorization`（JWT） |
| 输出变量 Output | 推送至目的地的变量，由字段经 Go 模板拼装而成 | `NINEBOT_AUTHORIZATION = {{.authorization}}` |
| 有效性检测 Probe | 用字段值请求目标服务并以 expr 表达式判定登录态是否有效（回传校验、手动复检、可选定期检测） | 查询签到状态，判定 `status == 200 && json.code == 0` |
| 身份 Identity | 同一来源下的不同账号，由身份标识字段或检测表达式区分，支持备注名 | 账号 A / 主力号 |
| 版本 Version | 某个身份某个字段的一次取值记录；状态包括待处理、待审核、有效、驳回 | — |
| 订阅 Subscription | 为某台设备、某个客户端生成的代理配置，携带独立令牌或传输密钥 | iPhone · Surge |
| 访问地址 Endpoint | 手机访问 Ferry 使用的地址，可配置多个并设主备地址 | 局域网地址 / 公网域名 |
| 目的地 Destination | 接收输出变量的下游自动化目标 | 青龙、Webhook |
| 推送规则 Binding | 将来源的输出变量映射并推送至目的地，可重命名变量 | 九号出行 → 青龙 |
| 通知渠道 / 通知规则 | 通知发送目标 / 触发通知的事件类型与来源范围 | Bark；「推送失败、登录态失效 → Bark」 |

## 后端模块

| 包 | 职责 |
|---|---|
| `cmd/ferry` | 程序入口，子命令 `serve`、`source check`、`hub index`、`healthcheck`、`version`，以及优雅停机协调 |
| `internal/config` | 读写 `ferry.yaml` 并叠加 `FERRY_*` 环境变量（含 `trusted_proxies` 与三库 DSN 解析） |
| `internal/ghnet` | 面向 GitHub 域名的出站客户端（直连 / 镜像前缀 / HTTP 或 SOCKS5 代理，复用连接池） |
| `internal/store` | GORM 模型、三库连接与迁移、UTF-8 安全截断，SQLite / PostgreSQL / MySQL 共用 |
| `internal/secret` | 主密钥：AES-256-GCM 静态加密（绑定行 AAD）与 HMAC 去重摘要 |
| `internal/transport` | NaCl secretbox 传输层加解密、子密钥派生与防重放报文校验 |
| `internal/auth` | 密码哈希（bcrypt）、令牌生成与 SHA-256 哈希 |
| `internal/source` | 来源文档：校验、存取、JSON 外壳导入导出、删字段同事务版本清理、级联引用维护与规则下发 |
| `internal/sourcecheck` | 来源安全规则与 ES2015 正则兼容性检查、仓库样例校验与 `index.json` 生成（供新建/更新、导入预览、导出自检与 CLI 共用） |
| `internal/rules` | 请求匹配、取值引擎与 `ValidateJSRegex` 门禁（Go 版，服务端复核用） |
| `internal/validate` | 字段静态校验：长度、正则、类型检查与 JWT 过期时间解析 |
| `internal/probe` | 有效性检测：模板渲染请求、禁跨主机重定向、大整数保精度 JSON 解析与 expr 判定 |
| `internal/sub` | 各客户端订阅文件生成、URL 正则构造、脚本地址与一键安装链接 |
| `internal/ingest` | 回传处理、身份维度去重、`BatchProcessing` 状态机、审核与恢复、手动/定期有效性检测、过期预警与分批清理 |
| `internal/events` | 进程内事件总线，事件仅携带类型、ID、key 与字段名 |
| `internal/dest` | 目的地适配器：青龙 OpenAPI（含密钥隔离令牌缓存与 401 自动刷新）、Webhook（可选 HMAC 签名与模板草稿测试） |
| `internal/push` | 推送任务：按推送规则渲染变量、单绑定互斥、跨目的地有界并发、`pushWakeCh` 即时唤醒、重试与历史裁剪 |
| `internal/notify` | 通知渠道（Bark、Telegram、Webhook）、草稿测试、通知直达链接拼接与事件规则分发 |
| `internal/server` | HTTP 路由、初始化向导、会话与令牌认证、`trusted_proxies` 解析、限流、审计、统一 `/flow` 与 `/lane` 读模型、SSE `/api/v1/events`、后台任务 `RunWorkers` |
| `internal/buildinfo` | 版本号与构建信息 |
| `script/ferry.js` | 手机端通用脚本（ES2015）：订阅命名空间隔离、按字段去重、游标 `scanJSON`、NaCl 传输加密与主备熔断 |
| `web/` | 管理界面：Vue 3 + Vite + shadcn-vue，`embed_ui` 构建标签控制是否内嵌 |

## 管理界面

管理界面是 Vue 3 + shadcn-vue 构建的单页应用，在 `embed_ui` 构建标签下内嵌进 Go 二进制。整体采用 **6 项扁平主导航（总览 / 来源 / 订阅 / 推送 / 记录 / 设置）**，路由层级不超过两层：

- **实时事件层（`stores/live.ts`）**：全局维护单一 `EventSource('/api/v1/events')` 连接，具备指数退避重连与切回前台静默补拉能力，收到服务端事件后防抖局部刷新流向图、聚焦详情、时间线与安装引导，替代分散轮询。
- **总览与智能收件箱**：三列节点（设备 → 来源 → 目的地）加 SVG 贝塞尔连线，数据一次取自 `GET /api/v1/flow`；无待处理事项时收件箱自动收起为状态胶囊以释放画布宽度，悬停失败连线可直接诊断与重试，空状态优先引导从官方仓库 `ferry-hub` 导入。
- **聚焦与就地闭环**：`/sources/:id`、`/subscriptions/:id`、`/destinations/:id` 与总览共用页面并带 FLIP 平滑位移；来源详情单次取自 `GET /api/v1/sources/{id}/lane`，支持就地解密与复制原值、身份备注与删除、手动「立即检测」、内联接入引导条，以及订阅编辑、安装引导、目的地编辑、推送规则与仓库差异更新的全套就地弹窗。
- **规则工作台与试跑台**：`SourceEditor` 收敛为三分区（`匹配与字段` / `输出与检测` / `基本与高级`）并拆分为独立子模块，1024px 以上常驻四级试跑台（支持粘贴 cURL / 原始 HTTP 报文与多样例），并配套带安全自检与元数据编辑的导出分享弹窗。
- **统一记录与扁平设置**：**推送** 下分为单页双区的 **目的地** 与 **通知**；**记录** 下合并为 **同步与推送** 统一时间线（支持类型/来源/目的地/异常筛选与行内立即重试）与 **审计日志**；**设置** 扁平化为 **连接与网络**、**账户与令牌** 与 **系统信息** 三个子页。
- **深浅双色体系**：基于 CSS 变量与 `oklch(285)` 紫灰色阶，跟随系统或手动切换，浅色与深色模式均满足 WCAG AA 对比度要求。
