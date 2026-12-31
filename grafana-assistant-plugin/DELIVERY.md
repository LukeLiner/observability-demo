# ZCode Grafana Assistant 插件 — 交付文档

> [ZCode Grafana Assistant 接入与迁移手册](./INTEGRATION.md) 包含安装、GCX 超时配置、产物下载、验证与回退步骤。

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
| `deploy/gcx-mcp.cjs` / `deploy/gcx-mcp.sh` | gcx 只读 stdio MCP 包装（Grafana 官方 CLI 接入，2026-12-29） |
| `zcode-runtime/gcx` | gcx v1.12.0 linux/amd64 静态二进制（SHA-256 校验固定于 Makefile） |
| `GCX-INTEGRATION.md` | gcx 接入方案与实施记录 |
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
| `grafanaMcpEnabled` | 官方 Grafana MCP（mcp-grafana sidecar）总开关，缺省 `true`；`false` 时从会话中移除 `grafana` 服务 |
| `gcxEnabled` | gcx（Grafana 官方 CLI，只读）开关，缺省 `false`；`true` 时注册只读 `gcx` stdio MCP 服务 |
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

### 7.2 Grafana 13.4.0 升级 + gcx 接入的回归修复（2026-12-29）

集群 Grafana 升级到 13.4.0 并接入 gcx（Grafana 官方 CLI，只读 MCP 包装）过程中，定位并修复
4 个环境层面问题（详细复盘见 `GCX-INTEGRATION.md` 第 11 节）：

1. **13.4.0 镜像缺 `libgcc_s.so.1`**（11.4.0 自带）：musl node 启动失败，agent/stock MCP 全挂。
   修复：`zcode-runtime` 目标随 `libstdc++.so.6` 一起从 Alpine v3.20 提取 `libgcc_s.so.1`。
2. **Grafana 13 只给插件后端 ~10 个受控环境变量（无 PATH）**：令牌改走 `secureJsonData.gcxToken`
   （Secret → 容器 env → provisioning 占位符 → gRPC 解密下发）；`buildCLIEnv` 补 PATH，
   wrapper 改 `${0%/*}` 解析目录。
3. **zcode 0.16.9 stdio MCP 为换行分隔 JSON**：原 Content-Length 分帧导致握手挂死
   （`connecting` 不落地）。两个 MCP 包装改为自动识别分帧。修复后会话 3 个 MCP 服务全部
   connected（88 → 93 工具）。
4. **384Mi 内存限额 OOMKilled**：agent 拉起 node 后 grafana 容器 CrashLoop，调到 768Mi。

另注意：Git Bash `tar` 拷贝进 PVC 会丢可执行位，插件二进制不可执行会导致 Grafana
`plugin not installed` CrashLoop，拷贝后需 `chmod +x`。

### 7.3 stock MCP 下线与 MCP 禁用开关（2026-12-30）

- **stock MCP（A 股行情）整体下线**：删除 `deploy/stock-mcp.cjs` / `deploy/stock-mcp.sh`、
  `zcode-runtime` 内拷贝与 PVC 上的 `/var/lib/grafana/zcode/stock-mcp{,.cjs}`，Makefile
  `zcode-runtime` 目标不再组装，provisioning 移除 `stock` 条目。
- **新增 MCP 禁用开关**（provisioning `jsonData` + 前端配置页均可用）：
  - `grafanaMcpEnabled`（缺省 `true`）：`false` 时从会话移除官方 Grafana MCP（SSE sidecar）；
    开启时若列表无 `grafana` 条目会自动补回默认 SSE 条目（`http://localhost:8000/sse`）——
    与 `gcxEnabled` 对称的"开关权威"语义，UI 保存回写过滤后的列表不会把 grafana 永久丢掉；
  - `gcxEnabled`（缺省 `false`）：gcx 只读接入的总开关；
  - 前端「MCP 配置」tab 顶部有「MCP 服务开关」区（两个 Switch），走
    `POST api/plugins/{id}/settings` 与 provisioning 写同一份 jsonData；
  - **注意**：本集群插件由 ConfigMap provisioning，Grafana 每次启动会重新执行 provisioning，
    **UI 保存的值会在下次 Grafana 重启时被覆盖**。UI 开关适合临时切换；持久开关请改
    `deploy/01-plugin-provisioning.yaml` 后 `kubectl apply`。

### 7.4 "agent turn timed out" 根因与重试预算封顶（2026-12-30）

**现象**：对话流式输出长时间无响应后，前端收到 `agent turn timed out`（chat.go 流式路径在
单轮超过 `agentTimeoutSeconds`（旧版缺省 300s）时主动判死）。

**根因**：zcode 的模型请求重试默认策略为 **10 次 + 指数退避（2s→4s→…→60s 封顶）**，仅退避
等待就累计 ~362s——LLM 端点一时不可达（宿主机/Docker 重启后 kind 网络收敛期、DNS 上游抖动、
bigmodel 限流均可触发，2026-12-29 12:11Z 与 12-30 上午均观察到 `model.network.failed →
model.retry.scheduled` 循环）时，重试会静默吃满 300s 超时窗口，用户全程无进度提示。

**修复**：`buildCLIEnv` 注入 `ZCODE_MODEL_RETRY_MAX_RETRIES=5` 与
`ZCODE_MODEL_RETRY_MAX_DELAY_MS=15000`（zcode 原生支持的覆盖项），最坏退避 ~44s，让重试预算
远小于单轮超时，且失败时把底层错误快速抛给用户而不是静默挂满 5 分钟。如需更长耐心，调大
provisioning 的 `agentTimeoutSeconds` 或在 UI/清单中自定义。

**排查手段**（旧 Pod 日志不可恢复——`/tmp` 是容器内临时目录，容器 stdout 也不进 Loki，
otel-collector-logs 只收 nginx 文件日志）：
- 插件调试日志：Pod 内 `/tmp/zcode-plugin-debug.log`（每轮 runAgentTurn 分步埋点）；
- zcode 日志：Pod 内 `/tmp/zcode-home/.zcode/cli/log/zcode-*.jsonl`，`model.retry.*` /
  `tool.call.*` / `mcp.startup.completed` 事件可完整还原一轮的行为；
- 连通性：`kubectl exec ... -c grafana -- curl https://open.bigmodel.cn/api/paas/v4/...`。

### 7.5 GCX 长任务与产物下载

- 单轮上限 `agentTimeoutSeconds` 默认 1800 秒。`agentIdleTimeoutSeconds` 默认 180 秒，收到模型和工具进展后重新计时。配置页保存时保留这两个值。
- ZCode 事件队列满时等待消费，避免丢失完成事件。子进程退出时关闭通知流。JSON 与 SSE 共用执行和收集逻辑。
- `dashboards list` 默认筛选摘要字段。工具注册、模型请求、工具执行是不同阶段。模型返回额度不足时需处理所选模型的可用资源。
- 产物位于工作区的 `output` 下，下载需要原组织和登录身份。接入和验证步骤见 [迁移手册](./INTEGRATION.md)。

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

### 8.2 gcx 接入端到端验证结果（2026-12-29，全部通过）

| 验证项 | 结果 | 证据 |
|---|---|---|
| MCP 服务注册 | ✅ | `servers = [grafana, stock, gcx]`；会话内 3 个 connected，93 个工具 |
| Pod 内直调 gcx | ✅ | `gcx api /api/health` → `database: ok`，version 13.4.0 |
| 对话调用 `mcp__gcx__gcx_api` | ✅ | `/api/health` 返回版本 13.4.0、database ok |
| 对话调用 `mcp__gcx__gcx_run` | ✅ | `dashboards list` 返回 3 个 provisioned dashboard |
| 只读拒绝路径 | ✅ | `dashboards delete` 被拒，拒绝原因原样透传 |
| 原 grafana MCP 不受影响 | ✅ | `list_datasources` 正常返回 Prometheus/Loki/Tempo |
| 最小权限（Viewer） | ✅ | 读 200；写（POST dashboard）403 denied |
| 令牌脱敏 | ✅ | `/api/config` 中 `GRAFANA_TOKEN` 恒为空串 |
| Loki 查询 | ✅ | 最近 1 小时 0 条（数据约 2.5 小时前） |
| Dashboard MCP 建看板 | ✅ | `Zicode Test`（uid `zicode-test`，含 "Running Pods" stat 面板）；`/api/search?query=Zicode` 返回 `{"id":7,"uid":"zicode-test","title":"Zicode Test"}` |

### 8.3 stock 下线 + MCP 开关验证结果（2026-12-30，全部通过）

| 验证项 | 结果 | 证据 |
|---|---|---|
| 默认态 | ✅ | `/api/config`：`grafanaMcpEnabled=true`，`mcpServers=[grafana, gcx]`（stock 已移除） |
| 关闭 grafana MCP | ✅ | `grafanaMcpEnabled: false` + 重启后 `mcpServers=[gcx]` |
| 恢复开启 | ✅ | 改回 `true` 后 `mcpServers=[grafana, gcx]` |
| 双 MCP 对话 E2E | ✅ | 一轮内 `mcp__gcx__gcx_run`（×2，自动加 `--jq` 重试）+ `mcp__grafana__list_datasources`，汇总 3 dashboard / 3 数据源 |
| PVC 清理 | ✅ | Pod 内 `/var/lib/grafana/zcode/stock-mcp{,.cjs}` 已删除 |
| UI 保存链路（关） | ✅ | 模拟前端 `POST api/plugins/{id}/settings`（`grafanaMcpEnabled:false`，列表无 grafana）→ 200，config 变为 `[gcx]` |
| UI 保存链路（开）+ 补回语义 | ✅ | 再次保存（`true`，列表仍无 grafana 条目）→ grafana 以默认 SSE 条目自动补回；空 `secureJsonData` 不会清掉已存令牌 |
| provisioning 覆盖 | ✅ | 重启后 provisioning 重新生效，恢复权威态 `[grafana(SSE), gcx]` |
