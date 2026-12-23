# cpa-plugin-playground

将 `https://playground.google/` 直接作为原生上游 Provider 接入 **CLIProxyAPI (CPA) / EasyCLIProxyAPI (ECPA)** 的原生动态库插件。

## v2.2.1 核心特性

- **全场景防拒答、反安全误杀与零游戏味引擎（v2.2.1 深度实测升级）**：
  - **干净 `CreateGame` 种子隔离**：新建会话固定使用纯净中性种子（`"2D pixel adventure game"`，去除 `HTML5` 锚定），彻底避免原始提示词或系统上下文污染草稿容器，兼容 Python/Go/Rust/C++/SQL/PowerShell 等非 JS 任务。
  - **跨轮无碰撞仓库/URL/品牌名可逆别名**：基于确定性哈希将 `github.com`/`gitlab.com`/`gitee.com`/`bitbucket.com` 仓库 URL、裸仓库名与 `*ProxyAPI*`/`*CLIProxy*` 品牌词临时映射为良性 2D 工具别名，跨多轮对话永不碰撞，回复前无损还原。
  - **手术级系统提示词清洗 + RAG 隔离 + 尾部优先指令保留**：自动剥离 39 类工具定义/越狱覆盖 XML 块（含立即触发 `gen_status=4` 的 `<system_override>`、`<tools>`、`<policy>`、`<operator>` 等）与本地路径/越狱话术；独立提取并保留 `<context>`/`<rag_context>` 检索资料块；长系统提示词采用尾部优先保留真实格式/语言/人设指令。
  - **11 域零泄露自适应包装 + 否定子句防误路由**：先剥离“不要出现代码/游戏词”等否定子句再做意图分类；精准区分 RAG 问答、文学创作（含多轮同游戏无缝桥接）、开源 PR、专业邮件、纯翻译 JSON、DevOps/Infra、后端/SQL/PowerShell、多语言代码、数学证明、健康计划与人文社科；移除高风险词（如“黑客”、多人联机）与反游戏触发词。
  - **全覆盖误杀/拒答检测 + 浓缩历史回放多阶重试**：同时检测 2D 护栏拒答（含 Markdown 加粗及中英文新变体）与全部 `gen_status=4` 安全误杀文案（`flagged as potentially unsafe`、`agent response was flagged`、`don't meet playground community guidelines`），自动新开干净草稿执行有界重试（`UNSAFE` 直跳 Tier 3，多轮重试保留浓缩上下文锚点），并后台 `DeleteGameUi` 清理废草稿。

- **内置默认 Chrome 一键同步扩展（免 F12、免重登、1 秒导入）**：
  - 插件内置完整的 Manifest V3 Chrome 扩展生成器（零外部文件依赖）与本地回环同步服务（严格绑定 `127.0.0.1:18319` + 持久化 `0600` 随机同步口令 `X-Sync-Token`）。
  - 在 ECPA 面板一键导出到本地目录或下载预配置 `.zip`（已自动填好本地同步地址与口令，无需在 Chrome 中输入任何配置）。
  - 直接复用你日常默认 Chrome 已登录的 Google 账号，点击扩展图标即可一键将 `playground.google`（含 `.google` 域 `HttpOnly` 凭证）同步到 ECPA，自动完成在线探活与同 `gamer_tag` 原地去重更新。
- **纯 Go HTTP `batchexecute` 协议直连（默认 `mode: direct`）**：
  - 同步完成后无需常驻任何 Chrome/Chromium 窗口，也不需要 Python 环境。
  - 自动抓取并刷新 Google Boq CSRF 令牌（`SNlM0e` / `FdrFJe` / `cfb2h`），通过原生 HTTP 直连 `https://playground.google/_/PlaygroundUi/data/batchexecute`。
  - 支持账号级与全局级 HTTP/HTTPS/SOCKS5 代理（`proxy_url`）。
- **备用手动全格式凭证导入**：
  - 依然保留 F12 备用导入：支持 DevTools `Copy as cURL`（bash / cmd / PowerShell）、原始 `Cookie:` 头、Cookie-Editor / StorageState JSON、Netscape `cookies.txt` 与裸 `__Secure-1PSID`。
  - 原始 Cookie 仅以 `0600` 权限落盘本地，API 与前端一律脱敏展示。
- **混合多账号轮询 & 兼容备选模式**：
  - 支持同时配置多个纯 HTTP Cookie 账号与旧版 Chrome CDP 账号，自动轮询调度并故障转移。
  - 保留 `mode: cdp`（本机 Chrome CDP）与 `mode: http`（转发到外部 `playground2api`）作为可选回退模式。
- **暴露模型**：
  - `playground-helium`（1M 上下文，64K 最大输出）
  - `playground-neon`（1M 上下文，64K 最大输出）
- **内置增强**：自适应 2D 游戏/视觉小说场景包装、护栏拒答自动静默重试、多轮对话按账号隔离自动复用 `gameId`。

---

## 安装方式一：在 ECPA 插件商店一键安装（推荐）

1. 在 ECPA / CPA 的 `config.yaml` 中开启插件并添加本仓库的商店源：

```yaml
plugins:
  enabled: true
  dir: "plugins"
  store-sources:
    - "https://raw.githubusercontent.com/himitsu123061/cpa-plugin-playground/main/registry.json"
  configs:
    playground:
      enabled: true
      priority: 10
      mode: "direct"
      proxy_url: "" # 可选，例如 http://127.0.0.1:7890 或 socks5://127.0.0.1:1080
      auto_game_framing: true
      auto_retry_refusal: true
      reuse_single_game_id: false
      timeout_seconds: 180
```

2. 在 ECPA 管理界面打开 **插件商店**，找到 **Google Playground Provider (`playground`)** 点击安装即可。

---

## 安装方式二：手动下载动态库放入 `plugins/`

1. 前往 [Releases](https://github.com/himitsu123061/cpa-plugin-playground/releases) 下载对应平台的压缩包（例如 Windows 下载 `playground_2.2.1_windows_amd64.zip`）。
2. 解压出 `playground.dll`（Linux 为 `playground.so`，macOS 为 `playground.dylib`），放到 ECPA 的 `plugins/` 目录。
3. 在 `config.yaml` 中开启 `plugins.enabled: true` 与 `plugins.configs.playground` 并重启 ECPA。

---

## 快速上手（默认 Chrome 一键同步）

1. 打开 ECPA 左侧菜单 **插件 -> Google Playground**。
2. 点击 **「一键生成扩展并打开目录」**（或点击 **「下载扩展压缩包 (.zip)」** 后解压）。
3. 在默认 Chrome 打开 `chrome://extensions` -> 开启右上角 **开发者模式** -> 点击 **加载已解压的扩展程序**，选择刚生成的 `chrome-extension` 目录（仅首次安装一次，后续重启或升级 ECPA 无需重装）。
4. 确认默认 Chrome 已登录 `https://playground.google/create?engine=playground`，点击 Chrome 工具栏中的 **Playground -> ECPA** 扩展图标 -> 点击 **「一键同步当前账号到 ECPA」**，1 秒完成导入并显示实时周配额。

---

## 可选模式

### `mode: cdp`（传统 Chrome CDP 模式）

在控制台折叠区「高级 / 备选：独立 Chrome CDP 模式」中一键启动独立持久化 Chrome 或手动填 `http://127.0.0.1:9222`。

### `mode: http`（转发到外部 `playground2api`）

```yaml
plugins:
  enabled: true
  configs:
    playground:
      enabled: true
      mode: "http"
      upstream_url: "http://你的服务地址:8765"
      upstream_api_key: ""
```

---

## 管理 API 概览

- `GET /v0/management/plugins/playground/status`：插件状态、模式、模型、本地同步扩展状态与脱敏账号列表
- `GET /v0/management/plugins/playground/extension/info`：查看本地回环同步服务状态与扩展导出目录（不暴露口令）
- `POST /v0/management/plugins/playground/extension/export-local`：生成/更新本地已解压 Chrome MV3 扩展并可选打开文件夹
- `GET /v0/management/plugins/playground/extension/download`：下载预配置 Chrome MV3 扩展压缩包（`playground-ecpa-sync-ext.zip`）
- `POST /v0/management/plugins/playground/open-default-browser`：使用系统默认浏览器打开 Playground
- `POST /v0/management/plugins/playground/accounts/import-cookie`：多格式导入并在线校验 Cookie 账号
- `GET /v0/management/plugins/playground/accounts`：列出已配置账号
- `POST /v0/management/plugins/playground/accounts/refresh`：刷新单个或全部账号在线状态与本周配额
- `POST /v0/management/plugins/playground/accounts/toggle`：启用/禁用账号
- `POST /v0/management/plugins/playground/accounts/delete`：删除账号
- `GET /v0/management/plugins/playground/quota`：查询实时本周配额
- `POST /v0/management/plugins/playground/test-chat`：在线端到端模型连通性测试（支持指定 `account_id`）
