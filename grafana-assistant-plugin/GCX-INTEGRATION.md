# gcx 接入方案

> 状态：**已实施并通过端到端验证（2026-12-29）**。实施过程中发现并修复了 4 个环境层面的坑，
> 见第 11 节「实施记录」。文中原始方案保留，已按实际落地情况修订。
> 适用范围：`grafana-assistant-plugin`（zicode-grafana-assistant-app）。

---

## 1. 背景与目标

当前插件让 agent 通过 **MCP**（`grafana/mcp-grafana` sidecar）访问 Grafana，可用的工具是固定的 14 个。

**gcx** 是 Grafana 官方 CLI，是 MCP 之外的另一种方式：agent 直接执行 `gcx` 命令，每条命令返回 JSON/YAML、结构化错误和固定的退出码。它还带 `gcx api <path>`，可以直接调用任意 Grafana HTTP API，覆盖面比固定的 MCP 工具广。

**目标**：在现有插件里增加 gcx 接入，让 agent 在同一个对话中既能用 MCP 工具，也能用 gcx。

---

## 2. 先看结论：有一个阻塞项

| 事项 | 现状 | 结论 |
|---|---|---|
| **Grafana 版本** | 配置文件已改为 `grafana/grafana:13.4.0`（`lgtm/40-grafana/deployment-grafana.yaml`、`README.md`），**集群尚未实际升级** | 已确认升级。gcx 官方兼容矩阵：13+ 完整支持；12.x 多数功能可用；低于 12 不支持，退出码为 6 |
| 自托管下的指标/日志/链路查询 | gcx 在 OSS 上需要手动配置数据源端点 | 可行，但配置方式待确认（见第 9 节） |
| zcode 不是 gcx 已知的 agent 工具 | gcx 自动检测 Claude Code、Codex、Gemini CLI 等 | 可行，需要手动设置 `GCX_AGENT_NAME` |
| gcx 二进制能否在 Grafana 的 Alpine 镜像里运行 | 未验证 | 需要在接入第 1 步实测 |
| gcx 没有 `mcp` 子命令 | 已确认 | 不能把 gcx 直接当 MCP 服务注册，需要自己写一层包装 |

**需要先决定**：是否为了 gcx 把 Grafana 升级到 13 以上。不升级的话，gcx 大部分命令会直接失败，接入没有意义。

---

## 3. 方案对比

| 方案 | 做法 | 优点 | 缺点 |
|---|---|---|---|
| **A. 包装成 stdio MCP 服务（推荐）** | 写一个 `gcx-mcp.cjs`，把 gcx 命令暴露成 MCP 工具，注册到 `mcpServers` | 与现有 `stock-mcp` 完全同一套模式；不需要改前端和流式协议；工具参数和输出可控 | 需要新增一个包装脚本 |
| B. 直接给 agent 用 shell | 把 gcx 加入 `PATH`，用 skill 告诉 agent 怎么用 | 不用写代码 | 依赖模型自己拼命令；输出格式、超时、危险命令都不受控 |

以下步骤按方案 A 编写。

---

## 4. 目标架构

```
Grafana Pod
├─ grafana 容器
│  ├─ 插件后端 (Go)
│  │    └─ buildCLIEnv() 注入 GRAFANA_SERVER / GRAFANA_ORG_ID / GRAFANA_TOKEN / GCX_AGENT_NAME
│  └─ zcode agent-server (node)
│       ├─ MCP: grafana  (SSE → localhost:8000，现有)
│       ├─ MCP: stock    (stdio，现有)
│       └─ MCP: gcx      (stdio → gcx-mcp 包装脚本 → 执行 gcx 二进制，新增)
└─ mcp-grafana sidecar (现有)
```

调用链：

```
用户提问 → 插件后端 → zcode agent → [MCP gcx] → gcx-mcp.cjs → gcx api ... -o json → Grafana API
```

---

## 5. 接入步骤

### 步骤 0：前置条件（阻塞项）

- [x] 确认 Grafana 版本策略：升级到 13.4.0（配置文件已改，见 `lgtm/40-grafana/deployment-grafana.yaml`）。
- [x] 拉取 `grafana/grafana:13.4.0` 镜像并导入节点。
- [x] 备份 PVC `grafana-data`，执行升级，确认 Grafana 启动、原有看板和数据源正常。
- [x] 确认升级后插件正常加载，流式对话可用（注意：升级后需补 libgcc_s.so.1，见第 11 节坑 #1）。
- [x] 确认 Service Account 的权限满足 gcx 要执行的操作：专用只读账号 `gcx-readonly`（Viewer 角色）。

### 步骤 1：把 gcx 二进制放进 zcode 运行时目录

1. 从 GitHub Releases 下载固定版本的 **linux/amd64** 包，记录 SHA-256。
2. 解压出 `gcx`，放到 `grafana-assistant-plugin/zcode-runtime/gcx`。
3. 在 Alpine 环境里实测能否运行（Grafana 镜像没有 glibc）：

   ```sh
   docker run --rm -v "$PWD/zcode-runtime:/rt" grafana/grafana:13.4.0 /rt/gcx --version
   ```

   如果报缺少共享库，需要改用静态编译版本（`CGO_ENABLED=0 go install`）。
4. `Makefile` 新增 `gcx` 目标，随 `zcode-runtime` 一起组装。

**涉及文件**：`Makefile`、`zcode-runtime/gcx`（二进制）。

### 步骤 2：编写 gcx 的 stdio MCP 包装

1. 新增 `deploy/gcx-mcp.cjs`，参照 `deploy/stock-mcp.cjs` 的结构（stdio JSON-RPC 2.0，只用 Node 内置模块）。
2. 暴露的工具（初版建议两个）：

   | 工具名 | 参数 | 说明 |
   |---|---|---|
   | `gcx_api` | `path`、`method`（默认 GET）、`body`（可选） | 调用 `gcx api <path> -o json`，访问任意 Grafana API |
   | `gcx_run` | `args`（字符串数组） | 执行任意 gcx 子命令，输出统一加 `-o json` |

3. 每个工具返回：`exitCode`、`stdout`、`stderr`，并对输出做长度截断（沿用 2000 字符上限）。
4. 设置执行超时（建议 60 秒）和输出大小上限。
5. 新增 `deploy/gcx-mcp.sh`，内容与 `deploy/stock-mcp.sh` 相同，改为启动 `gcx-mcp.cjs`。
6. `Makefile` 的 `zcode-runtime` 目标增加两行拷贝。

**涉及文件**：`deploy/gcx-mcp.cjs`、`deploy/gcx-mcp.sh`、`Makefile`。

### 步骤 3：后端注入 gcx 所需的环境变量

1. `pkg/plugin/settings.go` 的 `AppSettings` 新增配置项：

   | 字段 | 类型 | 默认值 | 说明 |
   |---|---|---|---|
   | `gcxEnabled` | bool | `false` | 总开关 |
   | `gcxPath` | string | `/var/lib/grafana/zcode/gcx-mcp` | gcx-mcp 包装（stdio MCP 入口） |
   | `gcxAllowlist` | []string | 空 | 允许的 gcx 子命令；为空用包装默认列表 |
   | `gcxOrgId` | string | `1` | Grafana 组织 ID |

2. 令牌通道（实施时修订）：**Grafana 13 不把容器环境变量传给插件后端进程**（实测只有
   ~10 个受控变量，无 PATH），原来的「Secret → 容器 env → 插件 `os.Getenv`」方案拿不到令牌。
   实际采用 Grafana 标准机制：

   ```text
   Secret GCX_GRAFANA_TOKEN
     → 02 清单注入容器 env GCX_GRAFANA_TOKEN（仅用于 provisioning 展开占位符）
     → 01 清单 secureJsonData.gcxToken: ${GCX_GRAFANA_TOKEN}
     → Grafana 解密后经 gRPC DecryptedSecureJSONData 下发插件
     → ParseSettings 合并为 gcxToken，注入 gcx MCP 服务的 GRAFANA_TOKEN
     → zcode → gcx-mcp 子进程
   ```

3. `pkg/plugin/chat.go` 的 `buildCLIEnv` 在 `gcxEnabled` 时追加 `GRAFANA_SERVER` /
   `GRAFANA_ORG_ID` / `GRAFANA_TOKEN` / `GCX_PATH`（进程级兜底，MCP 服务级 env 为准）。
   另外补了 PATH（见第 11 节坑 #2）。

4. `pkg/plugin/mcp/config.go` 增加 `GCXServer()`，生成 stdio 类型的 MCP 配置（`command` 指向
   `/var/lib/grafana/zcode/gcx-mcp`）；`ParseSettings` 在 `gcxEnabled` 为真时把 gcx 追加到
   `MCPServers` 并合并 env。

**涉及文件**：`pkg/plugin/settings.go`、`pkg/plugin/chat.go`、`pkg/plugin/mcp/config.go`、
`deploy/01-plugin-provisioning.yaml`、`deploy/02-grafana-deployment-patch.yaml`。

### 步骤 4：更新部署清单

1. `deploy/01-plugin-provisioning.yaml` 的 `mcpServers` 增加：

   ```yaml
   - name: gcx
     type: stdio
     command: /var/lib/grafana/zcode/gcx-mcp
   ```

   并新增 `gcxEnabled: true`。
2. `deploy/02-grafana-deployment-patch.yaml` 不需要改，令牌已经通过 Secret 注入。
3. 如果升级 Grafana，需要同时修改 `lgtm/40-grafana/deployment-grafana.yaml` 的镜像版本，并回归验证现有看板和数据源。

**涉及文件**：`deploy/01-plugin-provisioning.yaml`、`lgtm/40-grafana/deployment-grafana.yaml`（仅升级时）。

### 步骤 5（可选）：安装 gcx 自带的 agent skills

gcx 内置了告警调查、根因分析、Dashboard 创建、SLO 管理等 skills：

```sh
gcx agent skills install --all     # 安装到 ~/.agents/skills
```

zcode 读取的是 `$HOME/.zcode/skills`（`HOME` 已被重定向到 `/tmp/zcode-home`），位置不一致。两种处理方式：

- **构建期安装**：在制作运行时目录时执行安装，再把生成的 skill 写进插件的 `skills` 配置（`settings.go` 里的 `Skills` 字段已支持）。
- **运行期安装**：在 `buildCLIEnv` 里调用 gcx 安装并复制到 `/tmp/zcode-home/.zcode/skills`。

建议先不做，等 gcx 基本调用跑通后再评估。

### 步骤 6：部署

1. `make build`，产物放入 Grafana PVC 的插件目录。
2. 把 `zcode-runtime/` 下的 `gcx`、`gcx-mcp.cjs`、`gcx-mcp` 复制到 PVC 的 `/var/lib/grafana/zcode/`。
3. `kubectl -n lgtm apply -f deploy/01-plugin-provisioning.yaml`。
4. `kubectl -n lgtm rollout restart deployment/grafana`。

### 步骤 7：验证

| 序号 | 验证项 | 方法 | 通过标准 |
|---|---|---|---|
| 1 | gcx 能在容器里运行 | `kubectl exec` 执行 `/var/lib/grafana/zcode/gcx --version` | 输出版本号，退出码 0 |
| 2 | gcx 能连上 Grafana | `kubectl exec` 设置环境变量后执行 `gcx config check` | 退出码 0，不是 6 |
| 3 | gcx 能读数据 | `gcx api /api/health -o json` | 返回 `database: ok` |
| 4 | MCP 服务注册成功 | 调用插件的 `/api/mcp/tools` | `servers` 里出现 `gcx` |
| 5 | 对话里能调用 gcx | 提问“用 gcx 列出所有文件夹” | 工具卡片显示 `gcx_api`，结果正确 |
| 6 | 原 MCP 不受影响 | 提问触发 `query_prometheus` 等 | 照常返回 |
| 7 | 失败时错误可见 | 故意访问无权限的路径 | 工具卡片显示 `exitCode` 和 `stderr` |

### 回滚

在 `01-plugin-provisioning.yaml` 里设 `gcxEnabled: false`（或删除 gcx 的 `mcpServers` 条目），重启 Grafana。其余文件不影响现有功能。

---

## 6. 配置项汇总

| 配置项 | 位置 | 是否敏感 |
|---|---|---|
| `gcxEnabled` | provisioning `jsonData` | 否 |
| `gcxPath` | provisioning `jsonData` | 否 |
| `gcxOrgId` | provisioning `jsonData` | 否 |
| `gcxAllowlist` | provisioning `jsonData` | 否 |
| `GCX_GRAFANA_TOKEN` | Secret `mcp-grafana-credentials` → 02 清单容器 env → 01 清单 `secureJsonData.gcxToken` → 插件 gRPC | 是 |

---

## 7. 风险与应对

| 风险 | 说明 | 应对 |
|---|---|---|
| **写入类操作无确认** | 插件当前是 `yolo` 模式，所有工具自动放行；`gcx_api` 能调用任意 API，包括删除看板、改告警 | 默认只开放只读；`method` 非 GET 或 `gcx_run` 未命中允许列表时直接拒绝；或者先完成“确认列表”改造再开放写操作 |
| Grafana 版本不满足 | 11.4.0 下 gcx 退出码为 6 | 已确认升级到 13.4.0，配置文件已改 |
| 跨大版本升级 | 从 11.4 直接到 13.4 跳过 12，数据库迁移跨两个大版本 | 升级前备份 PVC `grafana-data`；官方建议逐个大版本升级，稳妥做法是先到 12.x 最新版再到现在这个版本 |
| 插件在新版本下能否加载 | 插件按 Grafana 10.4 开发，未在 13 上验证；13 的默认镜像是否仍是 Alpine 也需要确认（插件的 node 运行时依赖 musl 和 `/bin/sh`） | 升级后先验证插件加载、MCP 和流式对话，再做 gcx 接入 |
| HTTP 压缩默认开启 | 13 起 `enable_gzip` 默认为 true，可能影响插件的 SSE 流式输出 | 已在部署清单里设置 `GF_SERVER_ENABLE_GZIP=false` 保持原行为 |
| 内存上限偏低 | 当前容器限制 384Mi，13 的实际占用未验证 | **已发生并修复**：384Mi 在 13.4 下 OOMKilled（插件 agent 会拉起 node），已调到 768Mi（见第 11 节坑 #4） |
| 二进制在 Alpine 上无法运行 | 与之前 node 缺 `libstdc++.so.6` 同类问题 | 步骤 1 实测，必要时静态编译 |
| 令牌权限过大 | gcx 以 Service Account 身份执行，权限等于该账号的权限 | 新建专用最小权限 Service Account |
| 查询类命令在 OSS 上不可用 | 需要手动配置数据源端点 | 第 9 节确认配置方式 |
| 输出过大占满上下文 | `gcx api` 可能返回大 JSON | 包装层截断，并支持 `--jq` 过滤 |

---

## 8. 改动清单

| 类型 | 文件 | 改动 |
|---|---|---|
| 新增 | `zcode-runtime/gcx` | gcx 二进制 |
| 新增 | `deploy/gcx-mcp.cjs` | stdio MCP 包装 |
| 新增 | `deploy/gcx-mcp.sh` | 启动包装脚本 |
| 修改 | `Makefile` | 组装 gcx 相关文件 |
| 修改 | `pkg/plugin/settings.go` | 新增 gcx 配置项与解析 |
| 修改 | `pkg/plugin/chat.go` | `buildCLIEnv` 注入环境变量 |
| 修改 | `pkg/plugin/mcp/config.go` | 新增 `GCXServer()` |
| 修改 | `deploy/01-plugin-provisioning.yaml` | 注册 gcx MCP 服务 |
| 可能修改 | `lgtm/40-grafana/deployment-grafana.yaml` | 升级 Grafana 版本 |
| 修改 | `ARCHITECTURE.md`、`DELIVERY.md` | 补充 gcx 接入说明 |

前端（`src/`）不需要改动。

---

## 9. 待确认清单（已全部确认）

| # | 问题 | 结论 |
|---|---|---|
| 1 | 是否升级 Grafana 到 13+？ | 已升级到 13.4.0 |
| 2 | gcx 用哪个版本？ | v1.12.0，SHA-256 `dd994919…eb340c`（与官方 release API digest 一致），固定在 Makefile |
| 3 | 下载地址？ | `https://github.com/grafana/gcx/releases/download/v1.12.0/gcx_1.12.0_linux_amd64.tar.gz`，`make gcx-runtime` |
| 4 | 是否只开放只读操作？ | 是。包装层双重防线（动词白名单 + GET-only），`gcx-readonly` Viewer 账号兜底 |
| 5 | `GCX_AGENT_NAME`？ | 无需设置：包装层在每条 gcx 命令上追加 `--agent`，等价且可控 |
| 6 | 数据源端点如何配置？ | 无需配置：gcx 读环境变量 `GRAFANA_SERVER/GRAFANA_ORG_ID/GRAFANA_TOKEN` 即可调 Grafana API；指标/日志/链路经 `/api/ds/query` 由 Grafana 代理到 Prometheus/Loki/Tempo |
| 7 | 是否安装 gcx 自带 skills？ | 暂不安装，基础调用已跑通后再评估 |
| 8 | 是否新建最小权限 Service Account？ | 已建：`gcx-readonly`（Viewer，org 1），令牌存 Secret `mcp-grafana-credentials` 的 `GCX_GRAFANA_TOKEN` 键 |

---

## 10. 参考信息（来自 gcx 官方 README 与文档）

- 仓库：<https://github.com/grafana/gcx>
- 安装脚本：`curl -fsSL https://raw.githubusercontent.com/grafana/gcx/main/scripts/install.sh | sh`
- 环境变量配置：`GRAFANA_SERVER`、`GRAFANA_ORG_ID`、`GRAFANA_TOKEN`
- 输出格式：`-o json`、`-o yaml`，可配合 `--jq '<expr>'` 过滤
- agent 模式：自动检测 Claude Code、Codex、Gemini CLI 等；其他工具通过 `GCX_AGENT_NAME` 手动指定
- `gcx api` 只接受路径，不接受完整 URL
- skills：`gcx agent skills list`、`gcx agent skills install --all`

---

## 11. 实施记录（2026-12-29）

方案按第 5 节落地，过程中发现并修复 4 个**与 gcx 无关但会阻断接入**的环境问题。前两个
是 Grafana 13.4.0 升级引入的回归，第三个影响所有 stdio 型 MCP（含原有 stock），第四个影响
整个插件。

### 坑 #1：13.4.0 镜像不带 `libgcc_s.so.1`（升级回归）

`grafana/grafana:11.4.0`（Alpine）自带 `libgcc_s.so.1`，13.4.0 不带。zcode 运行时的 musl node
动态依赖 libstdc++ 和 libgcc，升级后 Pod 里 node 启动即报 `Error loading shared library
libgcc_s.so.1`，**stock MCP 与整个 agent 运行时全部失效**。

修复：Makefile `zcode-runtime` 目标从 Alpine v3.20 下载 `libgcc-13.2.1_git20240309-r1.apk`，
提取 `libgcc_s.so.1` 与 `libstdc++.so.6` 一起放进 `zcode-runtime/`（wrapper 的
`LD_LIBRARY_PATH` 已指向本目录，脚本无需改动）。

### 坑 #2：Grafana 13 不给插件后端进程传环境变量（回归 + 设计陷阱）

实测插件后端进程只拿到 ~10 个受控变量（`GF_VERSION`、`PLUGIN_*` 等），**没有 PATH**，更没有
容器里注入的 `GCX_GRAFANA_TOKEN`。连锁后果：

- `os.Getenv("GCX_GRAFANA_TOKEN")` 永远为空 → 令牌改走 `secureJsonData`（见步骤 3）；
- zcode 及其 MCP 子进程没有 PATH → wrapper 里 `dirname` 报 `not found`，node 路径解析错误
  → 修复：`buildCLIEnv` 在继承不到 PATH 时补标准 Alpine PATH；三个 wrapper 改用纯 shell
  的 `${0%/*}` 解析目录并兜底导出 PATH，不再依赖任何外部命令。

### 坑 #3：zcode 0.16.9 的 stdio MCP 分帧是「换行分隔 JSON」

原 `stock-mcp.cjs`/`gcx-mcp.cjs` 用 LSP 风格 `Content-Length` 分帧，而 zcode 0.16.9 使用官方
MCP stdio 传输（`@modelcontextprotocol/client`，按 `\n` 分帧）。子进程活着但握手永远
"connecting"，工具一个都注册不上（SSE 型 grafana 服务不受影响）。

修复：两个 .cjs 的传输层改为按首条入站字节自动识别分帧（默认换行分隔，兼容
Content-Length），出站跟随同一模式。修复后 `mcp.startup.completed` 从
`{connected:1, failed:2}` 变为 `{connected:3}`，工具总数 88 → 93。

### 坑 #4：384Mi 内存限额在 13.4 下 OOMKilled

对话触发 agent 会话（拉起 node）后 grafana 容器 OOMKilled（exit 137）CrashLoop。13.4 基础
占用比 11.4 高。修复：`lgtm/40-grafana/deployment-grafana.yaml` 与在线 Deployment 的
grafana 容器内存 384Mi → 768Mi（requests 128Mi → 256Mi）。

### 部署注意

- MSYS/Git Bash 的 `tar` 会丢可执行位：拷贝进 PVC 后必须 `chmod +x`（插件二进制丢了执行位
  会导致 Grafana 报 `plugin not installed` 并 CrashLoop）。
- 令牌经 `secureJsonData` 下发，`/api/config` 返回里 `GRAFANA_TOKEN` 恒为空串（脱敏），属预期。

### 端到端验证结果（2026-12-29，全部通过）

| 序号 | 验证项 | 结果 |
|---|---|---|
| 1 | gcx 二进制在 Pod 内运行 | `gcx version 1.12.0`，exit 0 |
| 2 | `gcx api /api/health`（Pod 内直调） | `database: ok`，version 13.4.0 |
| 3 | MCP 服务注册 | `servers = [grafana, stock, gcx]`；会话内 3 个全部 connected，93 个工具 |
| 4 | 对话调用 `gcx_api` | `toolCalls = [mcp__gcx__gcx_api]`，返回版本 13.4.0 / database ok |
| 5 | 对话调用 `gcx_run` | `dashboards list` 返回 3 个 provisioned dashboard |
| 6 | 只读拒绝 | `dashboards delete` 被拒：「动词 delete 不是只读动词」，原因原样透传给用户 |
| 7 | 原 grafana MCP | `list_datasources` 正常返回 Prometheus/Loki/Tempo |
| 8 | 最小权限 | Viewer 令牌可读（datasources/search 200），写被 403（`dashboards:create` denied） |
| 9 | 令牌脱敏 | `/api/config` 中 `GRAFANA_TOKEN` 为空串 |

回滚方式不变：`01-plugin-provisioning.yaml` 设 `gcxEnabled: false`（或删掉 gcx 的
`mcpServers` 条目），重启 Grafana。
