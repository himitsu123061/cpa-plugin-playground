# cpa-plugin-playground

将 `https://playground.google/` 直接作为原生上游 Provider 接入 **CLIProxyAPI (CPA) / EasyCLIProxyAPI (ECPA)** 的原生动态库插件。

## v2.0.0 核心特性

- **纯 Go HTTP `batchexecute` 协议直连（默认 `mode: direct`）**：
  - 不再需要启动或常驻任何 Chrome/Chromium 窗口，也不需要 Python 环境。
  - 自动抓取并刷新 Google Boq CSRF 令牌（`SNlM0e` / `FdrFJe` / `cfb2h`），通过原生 HTTP 直连 `https://playground.google/_/PlaygroundUi/data/batchexecute`。
  - 支持账号级与全局级 HTTP/HTTPS/SOCKS5 代理（`proxy_url`）。
- **默认浏览器极速授权 + 全格式凭证导入**：
  - 面板一键在系统默认浏览器打开 `https://playground.google/create?engine=playground`，直接复用你日常已登录的 Chrome，无需再走隔离窗口风控流程。
  - 一键粘贴即可自动识别并导入：
    1. DevTools `Copy as cURL`（bash / cmd / PowerShell）
    2. 原始 `Cookie:` 请求头或 `a=b; c=d` 字符串
    3. Cookie-Editor / EditThisCookie JSON 数组与 Playwright `StorageState` JSON
    4. Netscape `cookies.txt`
    5. 极简手动粘贴 `__Secure-1PSID`
  - 导入后立即进行在线 HTTP 探活，获取 `gamerTag`、G1 订阅等级与实时本周配额，原始 Cookie 仅以 `0600` 权限落盘本地，API 与前端一律脱敏展示。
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

1. 前往 [Releases](https://github.com/himitsu123061/cpa-plugin-playground/releases) 下载对应平台的压缩包（例如 Windows 下载 `playground_2.0.0_windows_amd64.zip`）。
2. 解压出 `playground.dll`（Linux 为 `playground.so`，macOS 为 `playground.dylib`），放到 ECPA 的 `plugins/` 目录。
3. 在 `config.yaml` 中开启 `plugins.enabled: true` 与 `plugins.configs.playground` 并重启 ECPA。

---

## 快速上手（默认 `mode: direct`）

1. 打开 ECPA 左侧菜单 **插件 -> Google Playground**。
2. 点击 **「1. 在默认浏览器中打开 Playground」**，确保浏览器里已正常进入 Playground 创作页面。
3. 在该页面按 `F12` -> `Network` -> 过滤 `batchexecute`（或 `create`）-> 右键任意请求 -> **Copy as cURL**（或复制 `Cookie` 请求头 / 使用 Cookie-Editor 导出 JSON）。
4. 粘贴回控制台输入框，点击 **「2. 一键导入并验证账号」**。验证通过后即可关闭浏览器窗口，后续全部由插件纯 HTTP 托管运行。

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

- `GET /v0/management/plugins/playground/status`：插件状态、模式、模型与脱敏账号列表
- `POST /v0/management/plugins/playground/open-default-browser`：使用系统默认浏览器打开 Playground
- `POST /v0/management/plugins/playground/accounts/import-cookie`：多格式导入并在线校验 Cookie 账号
- `GET /v0/management/plugins/playground/accounts`：列出已配置账号
- `POST /v0/management/plugins/playground/accounts/refresh`：刷新单个或全部账号在线状态与本周配额
- `POST /v0/management/plugins/playground/accounts/toggle`：启用/禁用账号
- `POST /v0/management/plugins/playground/accounts/delete`：删除账号
- `GET /v0/management/plugins/playground/quota`：查询实时本周配额
- `POST /v0/management/plugins/playground/test-chat`：在线端到端模型连通性测试（支持指定 `account_id`）
