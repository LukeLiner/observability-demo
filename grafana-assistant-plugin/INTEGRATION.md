# ZCode Grafana Assistant 接入与迁移手册

插件 ID 是 `zicode-grafana-assistant-app`，注意保留拼写中的 `i`。应用入口为 `/a/zicode-grafana-assistant-app`。本项目使用 Grafana 13.4.0、Linux amd64 Alpine、ZCode 0.16.9 和 GCX 1.12.0。以下命令在 Bash 中执行。

## 一、把插件装到另一个 Grafana

已有 `zcode-grafana-assistant-linux-amd64.tar.gz` 时，从这里开始。压缩包包含前后端、ZCode、GCX、动态库、部署脚本和配置模板。凭据、运行时数据、历史会话、产物和容器镜像均须单独管理。

```bash
mkdir -p assistant-install
tar -xzf zcode-grafana-assistant-linux-amd64.tar.gz -C assistant-install
cd assistant-install
export NS=lgtm  # 换成目标命名空间
kubectl config current-context
kubectl -n "$NS" get deployment grafana
kubectl -n "$NS" exec deploy/grafana -c grafana -- sh -c \
  'uname -m; cat /etc/os-release; test -w /var/lib/grafana && df -h /var/lib/grafana'
```

**适用范围**　脚本面向本项目结构的单副本 Kubernetes Deployment。Deployment 与主容器均名为 `grafana`，HTTP 端口 3000，`/var/lib/grafana` 挂载可写、可执行、重启后保留的 PVC。确认有约 300 MiB 暂存空间及足够的产物空间。容器内需有 `sh`、`tar` 和 `mktemp`。ARM、glibc 或其他 Grafana 版本需要另行准备兼容的二进制和动态库并验证。使用 Helm 或 GitOps 时请将下列改动写入对应配置源，避免后续同步覆盖。

**授权范围**　当前配置使用 `yolo`，ZCode 可自动调用 shell 和文件工具。GCX 的只读约束仅适用于它自己的包装器。下载接口按组织和登录名校验，但同一操作系统账户运行的 Agent 能访问共享工作区。仅向可信用户开放本演示实例。需要强隔离时应使用独立运行环境和独立存储。插件会把任务及相关查询结果发给所选模型，先确认数据允许外发。

### 1. 准备目标环境的配置和凭据

在目标 Grafana 组织的 Service accounts 页面创建专用账号并生成令牌。GCX 使用 Viewer，官方 MCP 使用另一个具备所需最小权限的账号。只查询时两者均可用 Viewer。另备可用的、支持工具调用的 OpenAI 兼容模型及额度。

通过集群原有密钥系统准备 `mcp-grafana-credentials`。首次创建也可在项目外新建只限本人读取的 `assistant.env`，三行分别是 `PROVIDER_API_KEY=...`、`GCX_GRAFANA_TOKEN=...`、`GRAFANA_SERVICE_ACCOUNT_TOKEN=...`。文件不要放入仓库或压缩包。

```bash
# 仅在目标命名空间还没有此 Secret 时执行
kubectl -n "$NS" create secret generic mcp-grafana-credentials \
  --from-env-file="$HOME/assistant.env"
```

| 需要核对的文件 | 目标环境中的处理 |
| --- | --- |
| `deploy/01-plugin-provisioning.yaml` | 调整 `orgId`、`gcxOrgId`（字符串）、`provider.provider`、`baseUrl`、`model`。默认示例为智谱。保留 `secureJsonData` 中的环境变量引用。脚本按 `NS` 渲染命名空间。 |
| `deploy/02-grafana-deployment-patch.yaml` | 合并原有未签名插件白名单和 provisioning 挂载。保留原有其他插件配置，避免同路径挂载被遮蔽。检查 sidecar 镜像来源、版本和 8000 端口。生产环境建议固定已验证的镜像摘要。 |
| 存储和网络 | 工作区默认配置为 `/var/lib/grafana/workspace`。模型地址从 Pod 内可达。Grafana 13 插件进程的环境变量受限，模型和 GCX 密钥通过 provisioning → secureJsonData 传递。关闭 Grafana gzip 和代理 SSE 缓冲，读空闲时限应大于 20 秒心跳间隔，另查网关总时限。 |

**仅使用 GCX** 时设 `gcxEnabled: true`、`grafanaMcpEnabled: false`。新装时可从 02 删除整个 `mcp-grafana` 容器，此时可省略对应的 `GRAFANA_SERVICE_ACCOUNT_TOKEN`。若原来已安装 sidecar，关闭开关会停止注册该服务，移除旧容器还需修改 Deployment。仅用官方 MCP 时设 `gcxEnabled: false`，若要省略 GCX 令牌，同步移除 02 的 `GCX_GRAFANA_TOKEN` 环境项和 01 的 `gcxToken`。脚本始终检查完整运行时。

### 2. 安装或升级

升级前保留原插件、`zcode` 目录和原配置，参考第六节。脚本会修改 Deployment 并重启 Grafana，单副本有短暂停机。

```bash
kubectl -n "$NS" patch deployment grafana --dry-run=server \
  --patch-file deploy/02-grafana-deployment-patch.yaml -o name
PREBUILT=1 bash deploy/deploy.sh
kubectl -n "$NS" logs deploy/grafana -c grafana | grep -i zicode
kubectl -n "$NS" exec deploy/grafana -c grafana -- /var/lib/grafana/zcode/gcx --version
```

脚本检查 Secret，应用 01、02，在 PVC 暂存文件，设置执行权限并重启。它不会复制源环境的 Secret。首次安装后刷新浏览器，进入应用页。重启后 provisioning 会重新加载，长期调整请写回 01。

## 二、在本仓库构建

从仓库根目录进入 `grafana-assistant-plugin`。准备 Node.js、npm、Go 1.23、make、curl、tar、sha256sum，以及与目标平台匹配的上游 ZCode 发行目录（含 `node`、`zcode.cjs`、`provider/zcode-builtin.json`）。

```bash
npm ci
npm run typecheck
make test
make build
make zcode-runtime ZCODE_DIST=/absolute/path/to/zcode-dist
make gcx-runtime
make bundle
```

`make build` 先构建前端，随后生成带 `_linux_amd64` 后缀的 Go 后端。单独执行 `npm run build` 会清空 dist 中的后端，需再执行 `make backend`。`make gcx-runtime` 校验下载包并同步 `deploy/gcx-mcp.cjs` 和启动脚本。`make bundle` 按清单打包当前已构建的文件。已有完整的 `dist/` 和 `zcode-runtime/` 时可直接打包或按第一节部署。修改运行时包装器后记得重新组装。

## 三、其他部署形态

对既有 Docker 或裸机 Grafana，可按下表手工复制或挂载。从 01 的 `data.zicode-assistant.yaml` 取出内嵌 YAML 并去掉公共缩进，保存为单独的 provisioning 文件。设置容器环境变量 `PROVIDER_API_KEY`、`GCX_GRAFANA_TOKEN`、`GF_PLUGINS_ALLOW_LOADING_UNSIGNED_PLUGINS=zicode-grafana-assistant-app`、`GF_SERVER_ENABLE_GZIP=false`。禁止将真实凭据写入镜像。无同 Pod 的 sidecar 时，关闭官方 MCP，或将其 SSE URL 改为实际服务地址。重启后按第四节验证。

| 包内路径 | Grafana 容器内路径 |
| --- | --- |
| `dist/` 中全部文件 | `/var/lib/grafana/plugins/zicode-grafana-assistant-app/`，`plugin.json` 直接位于此目录 |
| `zcode-runtime/` 中全部文件 | `/var/lib/grafana/zcode/`，保留两份动态库和 provider 目录 |
| 01 内嵌的应用配置 | `/etc/grafana/provisioning/plugins/zicode-assistant.yaml` |
| 可写持久卷 | `/var/lib/grafana/workspace`，运行时还需可写 `/tmp` |

检查插件后端、`node`、`zcode`、`gcx`、`gcx-mcp` 有执行权限，shell 文件使用 LF 行尾。GCX 当前固定访问 `http://localhost:3000`。不同端口、HTTPS 或必须经子路径访问时，请同步调整 `pkg/plugin/settings.go` 中的 `grafanaLocalURL` 和 02 的 `GRAFANA_URL`，重新构建后端。多副本要向每个副本分发插件和运行时，并为下载提供相同的持久化文件视图。

## 四、验证聊天、产物与下载

1. 登录目标组织，用浏览器打开 `/api/plugins/zicode-grafana-assistant-app/resources/api/health`，预期 `status=ok`。将末尾的 `health` 换成 `config` 和 `mcp/tools` 检查配置及服务名。服务列表仅证明注册，工具执行还需下一步。
2. 在应用中输入「只用 gcx_api 查询 /api/health，返回 version 和 database」。应有 `mcp__gcx__gcx_api` 工具卡和正常答案。再查「用 gcx_run 执行 dashboards list，列出标题和 UID」验证令牌权限。无参数列表默认返回摘要，可用 `--jq` 指定字段。
3. 勾选「保存回答为 Markdown」，输入「用 GCX 列出看板，生成 UTF-8 文件 看板.csv，列为 uid 和 title」。成功后在「产物 · output」中分别下载 CSV 和 `answer.md`，核对内容。取消勾选只影响额外的回答副本。模型需实际创建 CSV 等文件；若只返回文本，请检查权限与工具卡。
4. 刷新页面，在同一浏览器历史会话中再次下载。换组织或登录用户访问原下载地址应返回 404。清空本地会话不会删除卷上的文件。升级后若点击下载跳到 Grafana 的 Page not found，请强制刷新浏览器并核对部署的 `module.js` 是否已同步。

插件为每轮创建 `<workspacePath>/output/<组织ID>-<登录名摘要>/<随机轮次ID>/`，通过提示和 `ZCODE_OUTPUT_DIR` 告知 Agent。仅收集直接位于此目录下的普通文件，忽略隐藏文件、链接及子目录。下载使用附件响应并按 256 KiB 分块。未配置工作区时使用临时目录 `/tmp/zcode-workspace`。产物无自动过期机制，请按数据保留要求设置 PVC 配额、备份和清理周期。更换工作区或登录名后旧链接可能失效。

接口基址为 `/api/plugins/zicode-grafana-assistant-app/resources/api`。`POST /chat` 的 JSON 或 `POST /chat/stream` 的 `done` 事件携带 `artifacts: [{id,name,size}]`。请求体可传 `{"prompt":"生成一份巡检报告","saveMarkdown":true}`。下载使用同一身份 `GET /artifacts/<id>`，原样拼接后端返回的 ID，勿传服务器文件路径。

## 五、排查超时

| 现象 | 先检查什么 |
| --- | --- |
| 连续无进展 | `agentIdleTimeoutSeconds` 默认 180。模型流、工具事件会重新计时，SSE 心跳不计入。检查模型连通性、DNS、限流、GCX 命令及 MCP 状态。 |
| 整轮达到时限 | `agentTimeoutSeconds` 默认 1800，包括启动、重试和所有工具调用。旧配置显式的 300 / 600 仍生效，升级时更新 01 并核对 `/api/config`。先缩小查询时间、指标数量或使用 `--jq`。 |
| HTTP 429 且提示余额不足 | 检查模型对应的资源包、配额和密钥。补充额度或切换可用的模型。若更换 Secret，重启 Grafana 让环境变量和 provisioning 生效。普通限流还需检查模型请求频率。 |
| 响应流提前中断 | 检查反向代理缓冲、压缩、网关总时限和 Pod 重启。客户端只在流式接口不受支持时回退，已发送的任务中断后不会自动重复执行。 |
| 401 / 403、工具不可用 | 检查 Viewer 令牌、目标组织、数据源权限、运行时文件权限和动态库。服务开关可在配置页调整。 |
| 文件未显示 | 核对工作区为绝对路径、卷可写、有剩余空间，登录态有效，工具确实写入本轮目录。 |

```bash
kubectl -n "$NS" exec deploy/grafana -c grafana -- tail -30 /tmp/zcode-plugin-debug.log
kubectl -n "$NS" exec deploy/grafana -c grafana -- ls /tmp/zcode-home/.zcode/cli/log
```

按会话 ID 对照 ZCode 的 `model.network.failed`、`model.retry.scheduled`、`mcp.startup.completed` 与工具事件。日志位于临时目录，重启前保留必要信息，对外分享前脱敏。

## 六、升级前备份和回退

```bash
# 升级前，在受控目录保存备份。不要把备份提交到 Git。
umask 077
kubectl -n "$NS" get configmap grafana-plugin-provisioning -o yaml > before-config.yaml
kubectl -n "$NS" exec deploy/grafana -c grafana -- tar -C /var/lib/grafana \
  -cf - plugins/zicode-grafana-assistant-app zcode > before-runtime.tar
tar -tf before-runtime.tar | head
```

回退时先恢复原 ConfigMap 和 Deployment 配置源。在同一个 PVC 的临时目录解开备份，用目录重命名替换 `plugins/zicode-grafana-assistant-app` 和 `zcode`，保留被替换版本直到验证完毕。执行 `kubectl -n "$NS" rollout restart deploy/grafana` 并等待就绪，再核对第四节。仅执行 Deployment 回滚不会恢复 PVC 和 ConfigMap。首次安装需卸载时还应撤销新增挂载、环境变量、sidecar 和不再需要的服务账号，保留原有 Grafana 配置及数据。
