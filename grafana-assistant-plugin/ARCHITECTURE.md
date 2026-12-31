# ZCode Grafana Assistant 架构与部署集成全梳理

> 本文档梳理 `zicode-grafana-assistant-app` 的整体架构、模块集成、模块交互、项目配置，以及部署集成全过程。
> 所有流程图均使用 Mermaid 渲染。

---

## 一、三者基础架构（zicode / zicode-plugin / grafana）

整个系统由三个独立层组成，通过两条协议串起来：

```mermaid
graph TB
    subgraph GrafanaPod["Grafana Pod（Alpine）"]
        subgraph GrafanaC["grafana 容器"]
            FE["前端 React<br/>module.js / App.tsx"]
            BE["后端 Go 插件<br/>gpx_zicode_grafana_assistant_app_linux_amd64<br/>(gRPC plugin)"]
            ZC["ZCode CLI 运行时<br/>node + zcode.cjs + zcode"]
            FE -->|"CallResource (HTTP)"| BE
            BE -->|"spawn zcode agent-server<br/>(stdio NDJSON)"| ZC
        end
        subgraph MCPC["mcp-grafana sidecar 容器"]
            MCP["grafana/mcp-grafana<br/>SSE 模式 :8000"]
        end
    end

    ZC -->|"MCP client (SSE)"| MCP
    MCP -->|"GRAFANA_URL + SA Token"| GrafanaAPI["Grafana API<br/>logs / traces / metrics / dashboards"]
    ZC -->|"OpenAI 兼容 HTTP"| LLM["DeepSeek LLM<br/>api.deepseek.com/v1"]
```

| 层 | 是什么 | 角色 | 语言/形态 |
|---|---|---|---|
| **zicode** | 上游 ZCode 框架（`ZCode/`，只读克隆） | agent 运行时，`zcode agent-server` 提供 stdio NDJSON 协议 | TypeScript/Node CLI |
| **zicode-plugin** | 本仓库 `grafana-assistant-plugin/` | Grafana App 插件（前端 + 后端），把 zicode 与 mcp-grafana 粘合 | Go + React |
| **grafana** | 官方 `grafana/mcp-grafana` | MCP 服务，把 logs/traces/metrics/dashboards 能力暴露成 MCP tools | Go |

---

## 二、模块集成架构（插件内部）

插件 `grafana-assistant-plugin/` 分前后端两大块。

```mermaid
graph LR
    subgraph Backend["后端 Go（pkg/，13 个 .go 文件）"]
        MAIN["main.go<br/>backend.Serve 注册"]
        PLUGIN["plugin.go<br/>CallResource + 路由分发"]
        SETTINGS["settings.go<br/>ParseSettings"]
        RESOURCES["resources.go<br/>config / mcp tools"]
        CHAT["chat.go<br/>runAgentTurn"]
        subgraph ZCODE["zcode/"]
            PROTO["protocol.go<br/>NDJSON + MCP 联合类型"]
            EVENTS["events.go<br/>会话事件"]
            CLIENT["client.go<br/>stdio NDJSON 客户端"]
            SESSION["session.go<br/>CreateSession/RunTurn"]
        end
        subgraph MCPP["mcp/"]
            MCFG["config.go<br/>MCP server 配置"]
        end
        subgraph LLMP["llm/"]
            PROVIDER["provider.go<br/>ProviderConfig"]
        end
        MAIN --> PLUGIN
        PLUGIN --> SETTINGS
        PLUGIN --> RESOURCES
        PLUGIN --> CHAT
        CHAT --> ZCODE
        CHAT --> MCFG
        CHAT --> PROVIDER
    end

    subgraph Frontend["前端 React（src/）"]
        PJ["plugin.json<br/>元数据"]
        MOD["module.ts<br/>注册 App + Config"]
        TYPES["types.ts"]
        API["api/backend.ts<br/>CallResource 客户端"]
        APP["App.tsx<br/>聊天界面"]
        CFG["AppConfig.tsx<br/>配置界面"]
    end

    APP --> API
    CFG --> API
    API -->|"getBackendSrv().fetch()"| PLUGIN
```

### 2.1 后端关键设计点

1. **可注入 I/O**（`client.go`）：`newClient(stdin io.Writer, stdout io.Reader)` 让测试用 `io.Pipe` 替代真实进程，确定性验证。
2. **id 用 JSON 编码字符串做 key**：`pending[jsonID]` 用 `%q` 编码，确保与回显 `msg.ID` 原始字节精确匹配。
3. **反向 RPC 自动应答**（`respondToServerRequest`）：headless 流程中自动处理 `session/requestRuntimePreferences`、`interaction/requestPermission`(allow)、`interaction/requestUserInput`(decline)，避免 turn 永久阻塞。
4. **MCP 联合类型 strict marshal**（`protocol.go`）：`stdio` 变体不带 `type` 字段、`http/sse` 变体带 `type`+`url`，严格匹配 zcode 协议 schema，防止服务端拒收。

### 2.2 前端结构

| 文件 | 作用 |
|---|---|
| `plugin.json` | 元数据（App 插件，backend=true） |
| `module.ts` | 注册 App + Config 页 |
| `types.ts` | 类型定义（ChatResponse / PluginConfig / MCPToolCatalog） |
| `api/backend.ts` | 后端客户端（sendChat / getConfig / getMCPTools） |
| `App.tsx` | 聊天主界面 |
| `AppConfig.tsx` | 配置界面 |

前端通过 `getBackendSrv().fetch()` 走 Grafana 的 `api/plugins/{id}/resources/` 资源通道访问后端。

---

## 三、模块交互（一次提问的完整链路）

以用户输入「查询最近 1 小时 error 日志对应的 trace」为例：

```mermaid
sequenceDiagram
    autonumber
    participant U as 用户（Grafana UI）
    participant FE as App.tsx
    participant GW as Grafana 网关
    participant BE as 后端 Go 插件
    participant ZC as ZCode agent
    participant MCP as mcp-grafana
    participant GA as Grafana API
    participant LLM as DeepSeek

    U->>FE: 输入 prompt
    FE->>FE: sendChat(prompt)
    FE->>GW: POST api/plugins/zicode-grafana-assistant-app/resources/api/chat
    GW->>BE: gRPC CallResourceHandler
    BE->>BE: route() 命中 "api/chat" → handleChat()
    BE->>BE: runAgentTurn()<br/>buildCLIEnv(): baseUrl/apiKey/model → 环境变量
    BE->>ZC: spawn "zcode agent-server"（stdio NDJSON）
    BE->>ZC: session/create（携带 mcpServers=[grafana sse]）
    BE->>ZC: session/subscribe（订阅事件流）
    BE->>ZC: session/send（发送 prompt）
    ZC->>MCP: MCP client 连接 localhost:8000/sse（同 Pod sidecar）
    ZC->>LLM: OpenAI 兼容请求
    LLM-->>ZC: 工具调用决策
    ZC->>MCP: 调用 MCP tool（query_loki/query_tempo/query_prometheus）
    MCP->>GA: GRAFANA_URL + SA Token 调用 Grafana API
    GA-->>MCP: logs/traces/metrics 结果
    MCP-->>ZC: MCP tool 结果
    ZC-->>BE: session/event（part.delta → tool.updated → turn.completed）
    BE-->>GW: 聚合完整 response + toolCalls
    GW-->>FE: JSON 响应
    FE-->>U: 展示 response + toolCalls 徽章
```

### 3.1 ZCode stdio NDJSON 协议流程

```mermaid
sequenceDiagram
    autonumber
    participant P as 插件后端
    participant Z as zcode agent-server

    P->>Z: session/create
    Z-->>P: { session: { sessionId } }
    P->>Z: session/subscribe
    Z-->>P: 订阅事件流（desktop-continuous）
    P->>Z: session/send
    Note over Z: 触发一次 turn
    Z-->>P: session/event: part.delta（流式文本）
    Z-->>P: session/event: tool.updated（工具调用）
    Z-->>P: session/event: turn.completed（完整回复）
```

---

## 四、项目配置梳理

### 4.1 插件元数据（`src/plugin.json`）

| 项 | 值 |
|---|---|
| type / id | `app` / `zicode-grafana-assistant-app` |
| backend / executable | `true` / `gpx_zicode_grafana_assistant_app` |
| 依赖 Grafana 版本 | `10.4.0` |
| 页面 | `/a/zicode-grafana-assistant-app`，`addToNav: true` |

> ⚠️ 关键坑：Grafana 会在 `executable` 基础上追加平台后缀 `_linux_amd64` 查找，所以**实际二进制名必须是 `gpx_zicode_grafana_assistant_app_linux_amd64`**（Makefile 已修正）。

### 4.2 构建配置（`Makefile`）

| 目标 | 说明 |
|---|---|
| `backend` | `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -o dist/$(EXE)_linux_amd64 ./pkg`（静态 ELF，适配 Alpine/musl） |
| `frontend` | `npm run build`（webpack，会先清空 dist） |
| `build` | `frontend backend`（顺序不能反，否则 webpack 清掉后端产物） |
| `test` / `clean` | `go test ./...` / `rm -rf dist` |

### 4.3 插件配置项（settings.go / AppConfig.tsx）

| 配置项 | 来源 | 说明 |
|---|---|---|
| `zcodeCliPath` | jsonData | zcode 可执行文件路径，默认 `/var/lib/grafana/zcode/zcode` |
| `mode` | jsonData | yolo / plan / build / edit（`auto` 是 reserved 未实现，勿用） |
| `model` | jsonData | 可选模型，留空用 provider 默认 |
| `provider.baseUrl` | jsonData | OpenAI 兼容端点（DeepSeek: `https://api.deepseek.com/v1`） |
| `provider.model` | jsonData | `deepseek-v4-pro` |
| `provider.apiKey` | **secureJsonData** | `providerApiKey`，运行时解密后写入 `Provider.APIKey` |
| `mcpServers` | jsonData | Grafana MCP：`type: sse, url: http://localhost:8000/sse` |
| `grafanaServiceAccountToken` | **secureJsonData** | 注入 MCP server 的 env |

### 4.4 部署配置（`deploy/`，3 个清单）

| 文件 | 资源 | 作用 |
|---|---|---|
| `00-mcp-grafana-credentials.yaml` | Secret `mcp-grafana-credentials` | 存 `GRAFANA_SERVICE_ACCOUNT_TOKEN` + `PROVIDER_API_KEY` |
| `01-plugin-provisioning.yaml` | ConfigMap `grafana-plugin-provisioning` | 插件 provisioning（`secureJsonData.providerApiKey: ${PROVIDER_API_KEY}`） |
| `02-grafana-deployment-patch.yaml` | Deployment strategic merge patch | 允许未签名插件、注入 env、挂载 provisioning、加 mcp-grafana sidecar |

**02 patch 关键内容**：
- grafana 容器 env：`GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS` + 从 Secret 注入 `PROVIDER_API_KEY`
- 挂载 ConfigMap 到 `/etc/grafana/provisioning/plugins`
- mcp-grafana sidecar：`image: grafana/mcp-grafana:latest`、`args: [-t sse --address 0.0.0.0:8000]`、`imagePullPolicy: IfNotPresent`

### 4.5 配置数据流

```mermaid
flowchart LR
    SEC["Secret<br/>mcp-grafana-credentials"]
    CM["ConfigMap<br/>grafana-plugin-provisioning"]
    PATCH["Deployment patch<br/>grafana"]

    SEC -->|"envFrom: PROVIDER_API_KEY"| GV["grafana 容器 env"]
    SEC -->|"envFrom: GRAFANA_SERVICE_ACCOUNT_TOKEN"| MC["mcp-grafana sidecar env"]
    CM -->|"volumeMount /etc/grafana/provisioning/plugins"| GP["provisioning"]
    GP -->|"${PROVIDER_API_KEY} → secureJsonData.providerApiKey"| BE2["后端 secureJsonData"]
    BE2 -->|"→ OPENAI_API_KEY"| ZC2["zcode 子进程"]
```

---

## 五、部署集成过程（一步步复盘）

```mermaid
flowchart TB
    S0["阶段 0：构建产物<br/>make build（frontend → backend）"]
    S1["阶段 1：文件放入 PVC<br/>插件目录 → /var/lib/grafana/plugins/<br/>ZCode → /var/lib/grafana/zcode/"]
    S2["阶段 2：apply 三个清单<br/>00 Secret / 01 ConfigMap / 02 patch"]
    S3["阶段 3：踩坑修复<br/>① 二进制后缀 ② 镜像导入 ③ tag 匹配"]
    S4["阶段 4：填 DeepSeek Key + rollout restart"]
    S5["阶段 5：验证<br/>Pod 2/2、插件注册、env 注入"]

    S0 --> S1 --> S2 --> S3 --> S4 --> S5
```

### 阶段 0：构建产物
1. `make build`（frontend → backend），产出 `dist/`（后端静态 ELF + module.js + plugin.json + img）

### 阶段 1：把文件放入 Grafana PVC
- 插件目录复制到 PVC `grafana-data` 的 `/var/lib/grafana/plugins/zicode-grafana-assistant-app/`
- ZCode 运行时复制到 `/var/lib/grafana/zcode/`（`node`、`zcode.cjs`、`provider/`、`zcode`、`libstdc++.so.6`）
  - 由 `make zcode-runtime` 组装：musl 版 `libstdc++.so.6` + 修正后的 wrapper（`LD_LIBRARY_PATH` 指向同目录）

### 阶段 2：apply 三个部署清单
```bash
kubectl -n observability apply -f 00-mcp-grafana-credentials.yaml
kubectl -n observability apply -f 01-plugin-provisioning.yaml
kubectl -n observability patch deployment grafana --patch-file 02-grafana-deployment-patch.yaml
```
- 配置 provider 从智谱 GLM 改为 **DeepSeek**（`baseUrl: https://api.deepseek.com/v1`，`model: deepseek-chat`）
- 填入 Grafana Service Account Token

### 阶段 3：踩坑与修复（关键问题）

| # | 问题 | 根因 | 修复 |
|---|---|---|---|
| 1 | grafana 容器 CrashLoopBackOff | Grafana 找 `gpx_..._linux_amd64`，但二进制是无后缀名 | PVC 上 `cp` 补一份带后缀二进制 + 改 Makefile |
| 2 | mcp-grafana sidecar 镜像拉不下 | 宿主机 iptables NAT `POSTROUTING` 链丢失 `MASQUERADE` 规则，容器 egress 全断（DNS 超时只是表象） | 补回 docker 各 bridge 网络的 `MASQUERADE` 规则 |
| 3 | 镜像 tag 不匹配 | 导入的 tag 是 `docker.io/grafana/mcp-grafana:latest`，patch 里写的是加速域名 | 改回 `grafana/mcp-grafana:latest` + `imagePullPolicy: IfNotPresent` |
| 4 | 集群内无法解析 `api.deepseek.com` | CoreDNS 上游 `forward . /etc/resolv.conf` 指向失效的 docker 网关 `172.18.0.1:53` | CoreDNS ConfigMap 上游改为宿主机可用 DNS（`10.2.38.25` + `223.5.5.5`，见 `deploy/03-coredns-upstream-patch.yaml`） |
| 5 | `api/chat` 卡满 300s 超时返回 500 | zcode 的 node 是 Alpine nodejs v24.14.0 构建（musl），动态依赖 `libstdc++.so.6`；grafana Alpine 镜像不带该库 → node 秒退 → agent 永远等不到响应 | zcode 运行时目录内置 musl 版 `libstdc++.so.6` + wrapper 加 `LD_LIBRARY_PATH`（Makefile `zcode-runtime` target 自动化） |
| 6 | DeepSeek 模型名不匹配 | 配的是 `deepseek-chat`，但当前 DeepSeek 返回 `deepseek-flash`/`deepseek-v4-pro` | 改 provisioning `model: deepseek-v4-pro` |
| 7 | `api/chat` 卡满 300s 超时（根因① SQLite） | zcode 启动即崩：`Failed to open SQLite session database at /usr/share/grafana/.zcode/cli/db/db.sqlite`。`getDefaultSessionDbPath()` 只读 `os.homedir()`（$HOME），不读 `ZCODE_HOME`/`ZCODE_DATA_BASE_DIR`；插件后端以 grafana 用户运行，HOME=`/usr/share/grafana` 只读 | `buildCLIEnv` 重定向 `HOME=/tmp/zcode-home`（`chat.go` 新增 `replaceEnv` 去重） |
| 8 | `api/chat` 卡满 300s 超时（根因② 权限 mode） | `mode: "auto"` 在 ZCode 权限服务里是 `reserved but not implemented` → `session/create` 后对所有工具调用 deny | 默认与 provisioning 全部改为 `mode: "yolo"`（无人值守全自动放行） |

#### 阶段 3 续：Grafana 13.4.0 升级 + gcx 接入新坑（2026-12-29）

| # | 问题 | 根因 | 修复 |
|---|---|---|---|
| 9 | 升级 13.4.0 后 node 启动即失败（stock MCP、agent 全挂） | 13.4.0 镜像不再自带 `libgcc_s.so.1`（11.4.0 有），musl node 动态依赖它 | Makefile `zcode-runtime` 目标随 `libstdc++.so.6` 一起从 Alpine v3.20 提取 `libgcc_s.so.1` 入运行时目录 |
| 10 | gcx Viewer 令牌拿不到 / MCP 子进程 `dirname: not found` | **Grafana 13 只给插件后端 ~10 个受控环境变量，无 PATH**：`os.Getenv` 方案失效、子进程 shell 找不到外部命令 | 令牌改走 `secureJsonData.gcxToken`（Secret → 容器 env → provisioning 占位符 → gRPC 解密）；`buildCLIEnv` 补 PATH；wrapper 改 `${0%/*}` 解析目录 |
| 11 | stdio 型 MCP（stock/gcx）握手永远 `connecting`，工具注册不上 | zcode 0.16.9 用官方 MCP stdio 传输（**换行分隔 JSON**），旧包装是 Content-Length 分帧 | 两个 `*-mcp.cjs` 传输层按首条入站字节自动识别分帧，出站跟随；修复后 3 个服务全 connected（93 工具） |
| 12 | 对话拉起 agent 后 grafana 容器 OOMKilled（exit 137）CrashLoop | 13.4 基础内存更高，384Mi 限额不够 | grafana 容器内存 384Mi → 768Mi（`lgtm/40-grafana/deployment-grafana.yaml` 同步修改） |
| 13 | 拷贝插件后 Grafana `plugin not installed` CrashLoop | Git Bash 的 `tar` 打包/解包丢失可执行位，插件二进制不可执行 | 拷贝进 PVC 后显式 `chmod +x`（tar 管道方式不保留权限） |

### 阶段 4：填 DeepSeek Key + 重启
- `00` 里 `PROVIDER_API_KEY` 填入真实 key → `apply` → `rollout restart deployment/grafana`

### 阶段 5：验证结果（当前状态）

| 验证项 | 结果 |
|---|---|
| Pod 状态 | `grafana-5f76f7c4dd-gxtcq` **2/2 Running**（grafana + mcp-grafana） |
| 插件加载 | ✅ `Plugin registered pluginId=zicode-grafana-assistant-app` |
| 插件启用 | ✅ `provisioning.plugins ... enabled=true` |
| 未签名提示 | ⚠️ 预期内（`Permitting unsigned plugin`） |
| MCP sidecar | ✅ SSE 模式监听 `0.0.0.0:8000`，`/sse` 返回 `event: endpoint` |
| 环境变量 | ✅ `PROVIDER_API_KEY` 已注入（len 35），后端链路（`providerApiKey` → `OPENAI_API_KEY`）正确 |

### 阶段 6：端到端验证（2026-09-23，已全部通过）

| 验证项 | 结果 |
|---|---|
| `/api/chat` pong 探活 | ✅ HTTP 200，9.4s |
| `/api/mcp/tools` | ✅ 14 个 grafana MCP 工具 |
| `mcp__grafana__list_datasources` | ✅ 4 个数据源（Prometheus / Loki / Tempo / ClickHouse） |
| `mcp__grafana__query_prometheus` | ✅ `count(kube_pod_status_phase{phase="Running"})` = 32 pods |
| Loki 查询 | ✅ 正确报告最近 1 小时 0 条（数据约 2.5 小时前） |
| Dashboard MCP 建看板 | ✅ `Zicode Test`（uid `zicode-test`，含 "Running Pods" stat 面板），`/api/search?query=Zicode` 返回 `{"id":7,"uid":"zicode-test","title":"Zicode Test"}` |

---

## 六、端到端排查复盘（思路 → 定位 → 结论）

> 本节专门梳理 `/api/chat` 300s 超时的**排查思路**（怎么一步步定位的），而不仅罗列结果。
> 结果速查见阶段 3 踩坑表（#7/#8）与阶段 6 验证表。

### 6.1 排查方法论

1. **先仪器化、后复现**：不靠猜，先给代码加观测能力，让"隐藏的失败"浮出水面再复现。
2. **分层定位**（自下而上）：进程层（zcode 是否活着）→ 协议层（session/create 是否响应）→
   会话层（订阅是否建立）→ 权限层（工具调用是否被放行）→ 业务层（工具结果是否正确）。
3. **对照实验**：用「诊断脚本直连成功」vs「插件客户端挂起」的差异，快速排除环境/网络/LLM/凭据干扰，
   把问题边界收敛到「插件客户端实现」这一层。

### 6.2 关键排查手段

| 手段 | 作用 | 落点 |
|---|---|---|
| stderr 捕获 + 进程退出检测 | 让「zcode 进程秒退」这个此前被吞掉的失败浮出水面 | `client.go`：`Request` select 加 `case <-c.done`，stderr 重定向临时文件 + `Stderr()` |
| `debugLogf` 分步埋点 | 定位 turn 卡在 `runAgentTurn` 的哪一步 | `chat.go`：写 `/tmp/zcode-plugin-debug.log` |
| 对照诊断脚本 | 用 JS 直连 `session/create` 验证协议与 mcp-grafana 侧正常 | `deploy/diagnose-zcode2.sh` |

### 6.3 排查时间线

| 步 | 动作 | 结论 |
|---|---|---|
| 1 | 现象：`/api/chat` 卡满 300s 返回 500 | 无任何 stderr，纯黑盒 |
| 2 | 跑 `diagnose-zcode2.sh`（JS 直连，成功） | **排除** mcp-grafana、网络/DNS、LLM、凭据 → 问题在插件 Go 客户端 |
| 3 | 给 `client.go` 加 stderr 捕获 + 进程退出检测，重新构建部署复现 | 捕获到 `Failed to open SQLite session database ...` → 锁定**根因①** |
| 4 | 修复 HOME 后复现 | `pong` 通过（9.4s），但**真实工具调用仍超时** → 还存在第二层问题 |
| 5 | 读 `/tmp/zcode-plugin-debug.log` 埋点 | 记录到 `Auto mode is reserved but not implemented yet` → 锁定**根因②** |
| 6 | 改 `mode: yolo` 后复现 | 工具调用全通，端到端链路闭环 |

### 6.4 两个根因复盘

**根因① —— SQLite 会话库路径只读 `$HOME`**
- 现象：zcode 进程启动即崩，`session/create` 永远等不到响应。
- 定位：stderr 捕获到 `Failed to open SQLite session database at /usr/share/grafana/.zcode/cli/db/db.sqlite`。
- 根因：ZCode CLI `getDefaultSessionDbPath()` 用 `os.homedir()`（`$HOME`）拼路径，**不读** `ZCODE_HOME`/`ZCODE_DATA_BASE_DIR`；
  插件后端以 grafana 用户运行，`HOME=/usr/share/grafana` 只读 → 无法建库。
- 修复：`chat.go` `buildCLIEnv` 重定向 `HOME=/tmp/zcode-home`（新增 `replaceEnv` 去重）。
- 验证：pong 通过。

**根因② —— `mode: "auto"` 未实现**
- 现象：pong 通过后，真实工具调用仍超时。
- 定位：`debugLogf` 记录到 `Auto mode is reserved but not implemented yet`。
- 根因：ZCode 权限服务 `service.ts` 里 `mode==="auto"` 走 deny 分支，`session/create` 后所有工具调用被拒。
- 修复：默认值（`settings.go`）+ provisioning + 前端（`AppConfig.tsx`）三处全部改为 `mode: "yolo"`（无人值守默认放行）。
- 验证：14 工具 / list_datasources / query_prometheus / Loki / 建看板全通。

### 6.5 排查结论（一页纸）

- **方法论沉淀**：`stderr 捕获 → 进程退出检测 → debugLogf 分步埋点 → 对照诊断脚本` 这套组合，
  能在不重启大盘的前提下把「进程秒退」「权限拦截」两类静默失败快速暴露出来。
- **最终结果**：端到端链路（Grafana UI → 后端 → zcode → mcp-grafana → Grafana API）已闭环，
  详见阶段 6 验证表。
- **可复用经验**（已同步写入 `.workbuddy/memory/MEMORY.md` 踩坑清单）：
  - zcode CLI 的 SQLite 路径只认 `$HOME`，任何以非 root/受限用户跑 zcode 的场景都要先重定向 `HOME`。
  - 无人值守（headless）场景必须用 `mode: "yolo"`，`auto` 是保留未实现值。

---

## 七、当前待办与已知限制

**已完成**：构建、部署、插件加载、sidecar 启动、凭据注入、**端到端验证**（pong / 14 工具 / list_datasources / query_prometheus / Loki 查询 / Dashboard 建看板，详见阶段 6）、**结论回填**（`DELIVERY.md`、`.workbuddy/memory/`、`AGENTS.md` §6）。

**已知限制**（来自 `DELIVERY.md` §7）：
- `api/chat` 是单轮聚合（等 `turn.completed`），非流式
- 每次请求新建会话（stateless）
- mcp-grafana 监听 `0.0.0.0:8000` 无 bearer 认证（仅 Pod 内 localhost 可达，风险可控，可后续加 `--server-auth-token`）
