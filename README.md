<p align="center">
  <img src="docs/images/logo.svg" width="88" alt="Ferry">
</p>

<h1 align="center">Ferry</h1>

<p align="center">
  <strong>登录态的摆渡人。</strong><br>
  在本人手机上接住 App 的登录态，校验、留档，再稳稳推送至本人的自动化任务。
</p>

<p align="center">
  <a href="LICENSE"><img src="https://img.shields.io/github/license/lonelyman0108/ferry?style=flat-square" alt="Apache-2.0"></a>
  <a href="https://github.com/lonelyman0108/ferry/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/lonelyman0108/ferry/ci.yml?branch=main&style=flat-square&label=CI" alt="CI"></a>
  <img src="https://img.shields.io/github/go-mod/go-version/lonelyman0108/ferry?style=flat-square&logo=go&logoColor=white" alt="Go">
  <img src="https://img.shields.io/badge/单二进制-一个端口-5b49b8?style=flat-square" alt="单二进制">
</p>

<p align="center">
  <a href="#快速开始">快速开始</a> ·
  <a href="docs/getting-started.md">上手教程</a> ·
  <a href="docs/architecture.md">工作原理</a> ·
  <a href="docs/security.md">安全模型</a> ·
  <a href="README.en.md">English</a>
</p>

<p align="center">
  <img src="docs/images/overview.png" alt="Ferry 总览：设备、来源与目的地的流向图" width="860">
</p>

## 为什么是 Ferry

青龙里的签到脚本离不开登录态，而登录态总会过期。过期之后，要么翻抓包记录手动复制，要么给每个 App 单写一个读取插件——两条路都不体面。

Ferry 换了一种做法：**登录态只在本人打开 App 时产生，就在那一刻接住它。**

- **一份脚本，五种客户端。** Surge、Loon、Quantumult X、Stash、Egern 共用同一个 `ferry.js`，订阅按客户端各自生成；读取规则在后台调整，手机按 ETag 自动拉取，只有 MITM 域名变更时订阅才会标记为待更新。
- **先验，再信。** 每个新值都经过静态格式校验，可选有效性检测或人工审核；JWT 自动解析过期时间并提前预警，也支持随时手动触发有效性检测或按来源配置可选的定期检测。
- **高效规则调试。** 规则工作台内置四级试跑台，可直接粘贴 cURL 或原始 HTTP 报文并支持多样例，同屏验证请求匹配、字段读取与校验、输出变量渲染与有效性检测。
- **实时联动，留档可回溯。** 管理界面通过 SSE 实时更新流向图、待处理与推送状态；每次回传均存为独立版本，支持查看、恢复与重推；统一时间线集中追踪回传、审核、推送与通知，查看敏感原值须留存独立审计日志。
- **推送有始有终。** 输出变量按推送规则写入青龙或 Webhook，失败按指数退避自动重试，状态直接呈现在流向图与时间线上。
- **一个二进制，一个端口。** Go 编译，内嵌管理界面；SQLite 开箱即用，需要时可切换 PostgreSQL 或 MySQL。

## 支持什么

| | |
| :-- | :-- |
| **代理客户端** | <img src="https://img.shields.io/badge/Surge-1F1F1F?style=flat-square" alt="Surge"> <img src="https://img.shields.io/badge/Loon-6E56CF?style=flat-square" alt="Loon"> <img src="https://img.shields.io/badge/Quantumult_X-0A84FF?style=flat-square" alt="Quantumult X"> <img src="https://img.shields.io/badge/Stash-FF6B00?style=flat-square" alt="Stash"> <img src="https://img.shields.io/badge/Egern-2E7D32?style=flat-square" alt="Egern"> <img src="https://img.shields.io/badge/Shadowrocket（复用_Surge）-555555?style=flat-square" alt="Shadowrocket"> |
| **目的地** | <img src="https://img.shields.io/badge/青龙_OpenAPI-0F9D58?style=flat-square" alt="青龙"> <img src="https://img.shields.io/badge/Webhook（可选_HMAC_签名）-5A6B7B?style=flat-square" alt="Webhook"> |
| **通知** | <img src="https://img.shields.io/badge/Bark-FF3B30?style=flat-square" alt="Bark"> <img src="https://img.shields.io/badge/Telegram-26A5E4?style=flat-square&logo=telegram&logoColor=white" alt="Telegram"> <img src="https://img.shields.io/badge/Webhook-5A6B7B?style=flat-square" alt="Webhook"> |
| **数据库** | <img src="https://img.shields.io/badge/SQLite-003B57?style=flat-square&logo=sqlite&logoColor=white" alt="SQLite"> <img src="https://img.shields.io/badge/PostgreSQL-4169E1?style=flat-square&logo=postgresql&logoColor=white" alt="PostgreSQL"> <img src="https://img.shields.io/badge/MySQL-4479A1?style=flat-square&logo=mysql&logoColor=white" alt="MySQL"> |

各客户端在模块语法和脚本 API 上的差异，整理在 [客户端差异](docs/clients.md)。

## 边界

Ferry 只为一种场景而生：**本人账号、本人设备、本人的自动化任务。**

| 原则 | 落在哪里 |
|---|---|
| 只同步本人账号，凭据严格自托管 | 所有登录态与密钥仅保存在本人设备与自建实例；内置官方来源仓库 [ferry-hub](https://github.com/lonelyman0108/ferry-hub) 仅提供公开的规则定义，严格按需选用，导入与更新均须查看差异后手动确认，绝不自动覆盖，也不托管任何凭据 |
| 只在本人设备上运行 | 订阅须由本人手动安装，并信任自己生成的 CA 证书 |
| 每一次回传都看得见 | 手机端默认弹出可见通知，后台保留完整审计记录 |
| 不做隐藏，不做扩散 | 不提供静默采集、多用户批量分发或绕过手段 |

## 快速开始

```bash
docker run -d --name ferry -p 8080:8080 -v ferry-data:/data ghcr.io/lonelyman0108/ferry:latest
docker logs ferry        # 记下 setup_token=… 这一行
```

镜像同时提供 amd64 与 arm64，Docker Hub 上是 `lonelyman0108/ferry`。想用 compose、PostgreSQL，或直接下载二进制，见 [部署与配置](docs/deployment.md)。

四步走完第一条链路：

1. **初始化** —— 打开 `http://localhost:8080`，填写日志里的初始化令牌，按向导选择数据库、生成主密钥并创建管理员；完成后自动登录进入总览。
2. **建来源** —— 空白总览直接引导从官方仓库（[ferry-hub](https://github.com/lonelyman0108/ferry-hub)）导入来源，也可导入来源定义 JSON 或自定义编写；在规则工作台粘贴 cURL 或原始 HTTP 报文，匹配与取值结果当场可见。
3. **装订阅** —— 为手机代理客户端新建订阅（默认覆盖全部来源，`http://` 访问地址自动推荐开启传输加密）并一键安装；之后正常打开 App，登录态即自动回传。
4. **配推送** —— 新建青龙或 Webhook 目的地（支持保存前测试连接）并添加推送规则；新值生效后自动推送至目的地，所有回传、审核、推送与通知可在统一时间线与审计日志中实时查看。

## 来源仓库、规则分享与设置

- **来源定义 JSON 与安全检查**：来源导入导出采用统一 JSON 外壳（Schema 见 [schema/source.v1.json](schema/source.v1.json)），记录规则版本号、作者与标签；支持本地粘贴、多文件、在线链接、一键导入链接（`<访问地址>/sources/import?url=…`）与带安全自检的导出分享。命令行可用 `ferry source check` 校验来源定义与安全规则。
- **官方来源仓库 `ferry-hub`**：首次启动自动加入官方仓库 `ferry-hub`（可随时停用），也可添加第三方仓库；浏览页支持批量导入、差异对比更新与出处追溯，后台低频检查索引更新但绝不自动覆盖。违反安全与兼容性规则（检测域名越界、过宽泛域名或不兼容 ES2015 正则）的条目会明确标示风险。
- **扁平化设置**：**设置** 收拢为三个子页——**连接与网络**（访问地址、通知直达用的管理界面地址与 GitHub 网络设置）、**账户与令牌**（修改密码与只读 API 令牌）与 **系统信息**。GitHub 网络支持直连、镜像前缀（预置 `ghfast.top`、`ghproxy.net`、`gh-proxy.com` 或自定义 `https://` 前缀）或 HTTP / SOCKS5 代理，仅作用于 GitHub 域名。

每一步的细节，见 [上手教程](docs/getting-started.md)。

## 它是怎么运转的

```mermaid
flowchart LR
  subgraph Phone["本人手机"]
    App["App"] --> Proxy["代理客户端"] --> Script["ferry.js"]
  end
  subgraph Server["Ferry"]
    direction TB
    Check["校验 · 去重"] --> Version["版本 · 有效性检测 / 审核"]
  end
  Script -- "回传（可选传输加密）" --> Check
  Check -. "读取规则" .-> Script
  Version -- "推送至目的地（失败重试）" --> Dest["青龙 / Webhook"]
  Version -. "通知" .-> Ch["Bark / Telegram / Webhook"]
```

手机只在请求经过时取出声明过的字段；校验、留档、推送与实时状态分发都在服务端完成。组件划分、一次回传的完整旅程与核心概念，见 [工作原理](docs/architecture.md)。

<p align="center">
  <img src="docs/images/focus.png" alt="来源详情：左侧窄栏只留相关链路" width="860">
  <br><sub>点击任一节点进入聚焦视图，左侧窄栏只保留相关链路，所有操作就地完成。截图为本机测试实例的演示数据。</sub>
</p>

## 文档

| | |
|---|---|
| [上手教程](docs/getting-started.md) | 从第一个来源到推送至青龙的完整走查 |
| [工作原理](docs/architecture.md) | 组件、一次回传的完整旅程、核心概念与后端模块 |
| [安全模型](docs/security.md) | 主密钥、三种令牌、传输加密与防护边界 |
| [部署与配置](docs/deployment.md) | 运行方式、配置项、访问地址与备份 |
| [客户端差异](docs/clients.md) | 五种客户端的模块语法与脚本 API |
| [参与开发](CONTRIBUTING.md) | 本地运行、测试、提交与 PR 规范 |
| [安全问题报告](SECURITY.md) | 发现漏洞时如何私下告知 |

## 许可证

[Apache-2.0](LICENSE)
