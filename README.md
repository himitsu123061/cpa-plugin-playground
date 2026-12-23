# cpa-plugin-playground

将 `https://playground.google/`（`gamegen.playground.google`）直接作为原生上游 Provider 接入 **CLIProxyAPI (CPA) / EasyCLIProxyAPI (ECPA)** 的原生动态库插件。

## 核心特性

- **原生 C ABI 动态库**：支持 Windows (`.dll`)、Linux (`.so`)、macOS (`.dylib`)，直接放进 ECPA `plugins/` 目录或通过自定义插件商店一键安装。
- **双执行模式**：
  - `mode: cdp`（默认）：插件内嵌纯 Go Chrome CDP WebSocket 客户端，直接连接本机 Chrome（`127.0.0.1:9222`）已登录的 `playground.google` 标签页，**无需启动任何 Python 进程**。
  - `mode: http`：转发到远程或本地运行的 `playground2api` 服务（默认 `http://127.0.0.1:8765`），适合 ECPA 部署在云端 VPS、Chrome 跑在本地的场景。
- **暴露模型**：
  - `playground-helium`（1M 上下文，64K 最大输出）
  - `playground-neon`（1M 上下文，64K 最大输出）
- **内置 ECPA 左侧菜单可视化控制台（v1.1.0+）**：参考 `gemini-web2api`，在 ECPA 左侧「插件」菜单下自动注册 **「Google Playground」** 面板：
  - 点击 **「一键启动 Chrome 登录 Playground」** 自动寻找本机 Chrome/Edge、分配空闲调试端口和独立持久化目录并弹窗登录；
  - 实时检测每个账号的 `gamerTag`、在线状态、本周配额百分比进度条与重置时间；
  - 支持添加多个账号自动轮询调度、关闭后一键重新拉起窗口，以及面板内直接测试 `playground-helium` / `playground-neon` 对话。
- **内置增强**：自适应 2D 游戏/视觉小说场景包装、护栏拒答自动静默重试、多轮对话自动复用 `gameId`、漏推送自动轮询兜底。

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
      mode: "cdp"
      cdp_url: "http://127.0.0.1:9222"
      auto_game_framing: true
      auto_retry_refusal: true
      reuse_single_game_id: false
      timeout_seconds: 180
```

2. 在 ECPA 管理界面打开 **插件商店**，找到 **Google Playground Provider (`playground`)** 点击安装即可。

---

## 安装方式二：手动下载动态库放入 `plugins/`

1. 前往 [Releases](https://github.com/himitsu123061/cpa-plugin-playground/releases) 下载对应平台的压缩包（例如 Windows 下载 `playground_<version>_windows_amd64.zip`）。
2. 解压出 `playground.dll`（Linux 为 `playground.so`，macOS 为 `playground.dylib`），放到 ECPA 的：
   - `plugins/windows/amd64/playground.dll`（或直接放 `plugins/playground.dll`）
3. 按上面示例在 `config.yaml` 中开启 `plugins.enabled: true` 与 `plugins.configs.playground` 并重启 ECPA。

---

## 前提条件（`mode: cdp` 模式）

1. 本机 Chrome/Edge 开启远程调试端口（`--remote-debugging-port=9222`）。
2. 在该浏览器中打开并登录 `https://playground.google/create?engine=playground` 保持标签页开启即可。

## 若 ECPA 跑在远程服务器（`mode: http` 模式）

在本地电脑运行 [playground2api](https://github.com/himitsu123061/playground2api) 并暴露给服务器，然后在 `config.yaml` 中改为：

```yaml
plugins:
  enabled: true
  configs:
    playground:
      enabled: true
      mode: "http"
      upstream_url: "http://你的本地服务地址:8765"
      upstream_api_key: ""
```

## 验证插件是否加载成功

1. 请求管理接口确认 `registered: true` 和 `effective_enabled: true`：
   - `GET /v0/management/plugins`
2. 查询 Playground 实时周配额：
   - `GET /v0/management/plugins/playground/quota`
3. 直接向 ECPA 发送标准 OpenAI 请求，`model` 填 `playground-helium` 或 `playground-neon`。
