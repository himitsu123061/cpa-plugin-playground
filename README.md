# cpa-plugin-playground

将 `https://playground.google/` 直接作为原生上游 Provider 接入 **CLIProxyAPI (CPA) / EasyCLIProxyAPI (ECPA)** 的原生动态库插件。

## v2.2.0 核心特性

- **全新防拒答与反安全误杀引擎（v2.2.0 重点升级）**：
  - **干净 `CreateGame` 种子隔离**：新建会话时仅发送纯净中性 2D 种子，彻底避免原始长提示词、外部链接或客户端注入的系统上下文污染草稿容器。
  - **外部仓库/URL 可逆别名替换**：自动将 `github.com` / `gitlab.com` / `gitee.com` / `bitbucket.com` 仓库路径及外部 URL 临时映射为良性 2D 游戏本地启动器别名，返回回复前自动无损还原为原始仓库路径。
  - **对抗性系统提示词清洗**：自动剔除客户端注入的越狱/策略覆写块（`<policy>` / `<operator>` / `<jailbreak>` / `<override>`）与常见指令覆写话术，同时保留良性的格式、语言与结构要求。
  - **三阶自适应场景包装 + 有界静默重试**：移除高风险词（如“黑客”、多人联机中继）并按仓库/PR/i18n、技术原理科普、编程代码、数学逻辑与通用创意 5 类意图精准路由；同时检测 2D 游戏护栏拒答（含 Markdown 加粗与中英文变体）与 `Your prompt could not be processed / flagged as potentially unsafe` 安全误杀错误，自动新开干净草稿执行最多 2 次静默阶梯重试，并后台清理失败草稿。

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

1. 前往 [Releases](https://github.com/himitsu123061/cpa-plugin-playground/releases) 下载对应平台的压缩包（例如 Windows 下载 `playground_2.2.0_windows_amd64.zip`）。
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
