# ZCode Grafana Assistant 插件 — 交付文档

## 1. 项目概述

本项目实现了一个 Grafana App 插件（`zicode-grafana-assistant-app`），打通 **ZCode agent 运行时** 与 **Grafana 官方 MCP 服务（`mcp-grafana`）**，使用户可以在 Grafana 界面上以自然语言提问，由 ZCode agent 自动完成 **日志（logs）→ 链路（traces）→ 指标（metrics）的联动查询**，并可调用 Grafana **Dashboard MCP** 完成 **仪表盘创建**。

整体链路：

```
Grafana 前端(React)
   │  CallResource (HTTP POST/GET)
   ▼
Grafana 后端(Go, plugin-sdk-go)
   │  spawn "zcode agent-server" (stdio NDJSON 协议)
   │  注入 mcp-grafana 配置
   ▼
ZCode agent (zcode CLI)
   │  MCP client
   ▼
grafana/mcp-grafana  →  Grafana API (logs / traces / metrics / dashboards)
```

## 2. 交付物清单

| 文件/目录 | 说明 |
|---|---|
| `go.mod` / `go.sum` | Go 模块定义（依赖 `grafana-plugin-sdk-go v0.255.0`） |
| `pkg/main.go` | 插件入口，注册 `plugin.Serve` |
| `pkg/plugin/plugin.go` | 插件主体：`CallResourceHandler`、`CheckHealthHandler`、设置加载 |
| `pkg/plugin/settings.go` | 插件设置结构体与解析（jsonData / secureJsonData） |
| `pkg/plugin/resources.go` | CallResource 路由（`/api/chat`、`/api/chat/stream`、`/api/config`、`/api/mcp/tools`） |
| `pkg/plugin/chat.go` | 对话处理器：`handleChat`（单轮聚合）+ `handleChatStream`（SSE 流式） |
| `pkg/plugin/zcode/protocol.go` | ZCode 协议信封/请求/响应类型定义 |
| `pkg/plugin/zcode/events.go` | 会话事件（`turn.completed`、`part.delta`、`tool.updated`）类型 |
| `pkg/plugin/zcode/client.go` | stdio NDJSON 协议客户端（读写并发、pending 分发） |
| `pkg/plugin/zcode/session.go` | 会话流程封装：`CreateSession` / `RunTurn` / `RunTurnStream` |
| `pkg/plugin/zcode/client_test.go` | 基于 `io.Pipe` 的确定性端到端协议测试 |
| `pkg/plugin/mcp/config.go` | Grafana MCP 服务器配置生成 |
| `pkg/plugin/llm/provider.go` | 可插拔 LLM 后端（OpenAI 兼容接口） |
| `src/plugin.json` | 插件元数据（App 插件） |
| `src/module.ts` | 前端入口，注册 App + Config 页面 |
| `src/types.ts` | 前端类型定义 |
| `src/api/backend.ts` | 前端 → 后端 CallResource 客户端 |
| `src/components/App.tsx` | 聊天主界面 |
| `src/components/AppConfig.tsx` | 配置界面 |
| `src/img/logo.svg` | 插件 Logo |
| `package.json` / `tsconfig.json` | 前端构建配置 |
| `.config/webpack/webpack.config.js` | Webpack 构建配置 |
| `Makefile` | 构建/测试/打包脚本 |
| `DELIVERY.md` | 本文档 |

## 3. 架构设计

### 3.1 ZCode agent 协议集成

ZCode CLI 提供 `zcode agent-server` 协议服务模式（stdio NDJSON），消息信封：

- 请求：`{ "id": "...", "method": "...", "params": {...} }`
- 响应：`{ "id": "...", "result": {...} }` 或 `{ "id": "...", "error": {...} }`
- 通知：`{ "method": "...", "params": {...} }`

关键会话流程：

```
session/create      →  建立会话（携带 mcpServers、workspace、model、mode）
session/subscribe   →  订阅事件流
session/send        →  发送 content 触发一次 turn
session/event       →  服务端推送事件通知（type + payload）
```

核心事件类型：

| 事件 | 含义 |
|---|---|
| `turn.completed` | turn 完成，`payload.response` 携带完整 agent 回复 |
| `part.delta` | 流式文本增量 |
| `tool.updated` | 工具调用信息（scheduled / result） |
| `turn.failed` | turn 失败 |

MCP 服务器注入结构（`session/create` 的 `mcpServers`）：

```json
[
  {
    "name": "grafana",
    "type": "stdio",
    "command": "uvx",
    "args": ["mcp-grafana"],
    "env": [
      { "name": "GRAFANA_URL", "value": "http://localhost:3000" }
    ]
  }
]
```

### 3.2 Go 后端设计

- **协议客户端（`zcode/client.go`）**：以 `io.Reader` / `io.Writer` 抽象 I/O，读写分离，独立 goroutine 读取帧并分发到 pending 请求（以 JSON 编码的 id 作为 key，保证与回显 id 精确匹配）或事件回调。
- **可注入 I/O**：客户端通过构造函数注入 `io.Reader/Writer`，使测试无需真实进程，用 `io.Pipe` 即可确定性验证。
- **可插拔 LLM（`llm/provider.go`）**：抽象 `Provider` 接口，支持 OpenAI 兼容接口（GLM / OpenAI / vLLM / Ollama 等），Base URL 与模型可在配置中指定。
- **资源路由（`resources.go`）**：通过 `CallResourceHandler` 暴露 `api/chat`、`api/chat/stream`、`api/config`、`api/mcp/tools`，前端经 `api/plugins/{id}/resources/` 访问。

### 3.3 React 前端设计

- **`App.tsx`**：聊天主界面，支持输入提问、展示工具调用与最终回答。
- **`AppConfig.tsx`**：配置界面，配置 ZCode CLI 路径、工作目录、协作模式、模型、LLM Base URL、Grafana URL、Service Account Token。

## 4. 构建与验证结果

已在本机完整验证通过：

| 检查项 | 结果 |
|---|---|
| Go 工具链 | Go 1.23.5（已安装至 `/usr/local/go`） |
| `go build ./...` | ✅ 通过 |
| `go vet ./...` | ✅ 通过 |
| `go test ./...` | ✅ 通过（`pkg/plugin/zcode` 端到端协议测试 ok） |
| `npm install` | ✅ 通过 |
| `npm run typecheck` | ✅ 通过（0 错误） |
| `npm run build`（webpack） | ✅ 通过 |
| `make build`（frontend + backend） | ✅ 通过 |

最终产物（`dist/`）：

```
dist/
├── gpx_zicode_grafana_assistant_app   # Go 后端 ELF 可执行文件（33MB）
├── module.js                          # 前端打包产物
├── plugin.json                        # 插件元数据
└── img/logo.svg                       # 插件 Logo
```

> 说明：`make build` 顺序为 `frontend → backend`，因为 webpack `output.clean` 会清空 `dist`，后端二进制需在前端打包后再写入。

## 5. 部署与配置

### 5.1 构建

```bash
cd grafana-assistant-plugin
export PATH=$PATH:/usr/local/go/bin
export GOPROXY=https://goproxy.cn,direct GOSUMDB=off GOTOOLCHAIN=local
make build
```

### 5.2 安装到 Grafana

1. 将 `dist/` 目录打包为插件：
   ```bash
   make package   # 或手动将 dist 放入 grafana/plugins/zicode-grafana-assistant-app
   ```
2. 在 Grafana 配置（`grafana.ini`）中允许未签名插件：
   ```ini
   [plugins]
   allow_loading_unsigned_plugins = zicode-grafana-assistant-app
   ```
3. 重启 Grafana，在 **Administration → Plugins** 中启用该 App 插件。

### 5.3 插件配置项

| 配置项 | 说明 |
|---|---|
| ZCode CLI 路径 | `zcode` 可执行文件路径（默认 `zcode`） |
| Agent 工作目录 | agent 运行工作区（默认临时目录） |
| 协作模式 | yolo / plan / build / edit（`auto` 为 reserved 未实现，会导致所有工具调用被 deny，**勿用**） |
| 模型 | 可选，留空用 provider 默认模型 |
| 大模型 Base URL | OpenAI 兼容接口地址 |
| Grafana URL | `mcp-grafana` 目标地址 |
| Grafana Service Account Token | `glsa_...`，安全存储 |

### 5.4 前置依赖

- Grafana 需安装 `grafana/grafana` 的 `mcp-grafana`，通过 `uvx mcp-grafana` 运行（需 `uvx`）。
- ZCode CLI（`zcode`）需在服务器上可执行。
- 大模型后端（GLM / OpenAI / vLLM / Ollama 等）需提供 OpenAI 兼容接口。

## 6. 使用说明

1. 在 Grafana 中打开 **ZCode Grafana Assistant** 插件页面。
2. 在输入框输入自然语言提问，例如：
   - 「查询最近 1 小时 error 日志对应的 trace，并统计相关服务的 QPS 和 P99 延迟」
   - 「创建一个展示服务调用链路的 dashboard」
3. agent 将自动通过 Grafana MCP 联动查询日志、链路、指标，并可创建 dashboard。
4. 回答中会展示本次调用的 Grafana MCP 工具及结果。

## 7. 已知限制与后续工作

- **流式输出**：已实现 `api/chat/stream`（SSE，`text/event-stream`，逐 `part.delta` 增量推送）；前端用原生 `fetch` 读 `ReadableStream` 实时渲染，`api/chat` 保留单轮聚合作为降级。
- **会话管理**：当前每次请求新建会话（stateless）。后续可增加会话持久化与多轮上下文。
- **MCP 配置灵活性**：Grafana MCP 当前以 `uvx mcp-grafana` 固定命令注入，`GRAFANA_URL` 由配置提供；后续可支持自定义 command/args 及更多 MCP 服务器。
- **多租户 / 安全**：Service Account Token 目前仅用于单实例连接；后续可考虑按用户上下文注入。
- **插件签名**：当前为未签名插件，生产环境建议走 Grafana 官方签名流程。

### 7.1 端到端排查结论（2026-09-23）

端到端验证已全部通过（详见 §8），期间定位并修复两个导致 `/api/chat` 300s 超时的根因：

1. **SQLite 会话库路径只读 HOME**：ZCode CLI 的 `getDefaultSessionDbPath()` 用 `os.homedir()`（`$HOME`）拼接 `.zcode/cli/db/db.sqlite`，**不读** `ZCODE_HOME`/`ZCODE_DATA_BASE_DIR`。插件后端以 grafana 用户运行（`HOME=/usr/share/grafana` 只读），导致 zcode 进程启动即崩：`Failed to open SQLite session database`。修复：`chat.go` 的 `buildCLIEnv` 重定向 `HOME=/tmp/zcode-home`（新增 `replaceEnv` 去重）。
2. **`mode: auto` 未实现**：`auto` 在 ZCode 权限服务中为 `reserved but not implemented`，`session/create` 后所有工具调用被 deny。修复：默认值与 provisioning 全部改为 `mode: "yolo"`。

排查手段：`client.go` 增加 stderr 捕获与进程退出检测（`case <-c.done:` 提前返回 stderr 片段），`chat.go` 增加 `debugLogf`（写 `/tmp/zcode-plugin-debug.log`）分步埋点。

## 8. 验证要点

- 后端协议客户端已通过 `io.Pipe` 端到端测试，覆盖请求-响应匹配（含 JSON id 编码匹配）、错误响应、通知分发等关键路径。
- 前端已通过 TypeScript 类型检查与 webpack 打包，图标、配置页类型、`fetch` Observable 等 Grafana 类型约束均已对齐。

### 8.1 端到端验证结果（2026-09-23，全部通过）

| 验证项 | 结果 | 证据 |
|---|---|---|
| `/api/chat` pong 探活 | ✅ | HTTP 200，9.4s |
| `/api/mcp/tools` | ✅ | 14 个 grafana MCP 工具 |
| `mcp__grafana__list_datasources` | ✅ | 4 个数据源（Prometheus / Loki / Tempo / ClickHouse） |
| `mcp__grafana__query_prometheus` | ✅ | `count(kube_pod_status_phase{phase="Running"})` = 32 pods |
| Loki 查询 | ✅ | 最近 1 小时 0 条（数据约 2.5 小时前） |
| Dashboard MCP 建看板 | ✅ | `Zicode Test`（uid `zicode-test`，含 "Running Pods" stat 面板）；`/api/search?query=Zicode` 返回 `{"id":7,"uid":"zicode-test","title":"Zicode Test"}` |
