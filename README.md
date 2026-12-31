# 可观测中心部署清单（GLTM + Collector）

> [ZCode Grafana Assistant 接入与迁移手册](./grafana-assistant-plugin/INTEGRATION.md) 包含安装、GCX 超时配置、产物下载、验证与回退步骤。

> [Kind LGTM 双 S3 部署与验收手册](./lgtm/s3/README.md) 适用于 `lgtm/`。用 [lgtm/deploy.sh](./lgtm/deploy.sh) 部署，Loki 和 Tempo 直接写入热 S3，RustFS 按 1 天规则转冷。Prometheus 继续使用原 PVC。

从运行中的集群（K8S v1.32.0，`observability` / `nginx-gw` / `mimir` 三个命名空间）**实测导出**的完整部署配置，按服务分目录存放，可直接在新的 K8S 集群上重建同一套可观测中心。

- 导出时间：2026-11-07
- 对象总数：87（Deployment 17 / StatefulSet 1 / DaemonSet 3 / Service 20 / ConfigMap 20 / PVC 9 / Secret 8 / ServiceAccount 2 / Namespace 3 / ClusterRole 2 + ClusterRoleBinding 2）
- 导出脚本：`../export-observability-center.py`（可随时重跑，覆盖本目录）

> **重建请直接看 [`部署手册.md`](./部署手册.md)**，本文件只是清单索引。

---

## 一、数据流

```
                    ┌─────────────────────────────────────────────────────────┐
 业务应用 / SDK ──OTLP──▶ otel-collector (ClusterIP 4317 gRPC / 4318 HTTP)    │
 nginx-otel-gw  ──OTLP──▶   │                                              │
 apisix (L4 透传)──OTLP──▶   │ traces → tempo.observability:4317            │
                            │ logs   → loki.observability:3100/otlp        │
                            │        + clickhouse.observability:9000(双写) │
                            │ metrics→ 自身 :8889 ← prometheus 抓取        │
                            │ 旁路   → opensearch / elasticsearch /        │
                            │          apm-server / data-prepper / signoz  │
                            └─────────────────────────────────────────────────┘

 kubelet /var/log/pods ──hostPath──▶ otel-collector-logs (DaemonSet) ──▶ loki
                                     otel-collector-logs-archive ──▶ /var/log/otel-archive/*.jsonl

 grafana (NodePort 30300)
   ├── Prometheus  (ClusterIP 9090)   ← 指标
   ├── Loki        (ClusterIP 3100)   ← 日志
   ├── Tempo       (ClusterIP 3200)   ← 链路
   ├── ClickHouse  (NodePort 30812/30900)
   └── OpenSearch  / OpenSearch(traces)
```

## 二、目录结构

```
observability-center/
├── README.md                    # 本文件（索引）
├── 部署手册.md                   # ★ 一步步重建手册
├── deploy.sh                    # 按依赖顺序批量 apply（跳过脱敏 secret）
├── .gitignore                   # 屏蔽 secrets-live/
├── 00-prereq/
│   └── create-secrets.sh        # 从旧集群导出真实 Secret 值
├── 00-namespace/                # observability / nginx-gw / mimir
├── 00-cluster-rbac/             # Prometheus、kube-state-metrics 的 ClusterRole(+Binding)
├── 10-loki/                     # Deployment + SVC + CM + PVC
├── 11-tempo/                    # Deployment + SVC(tempo/tempo-external) + CM + PVC
├── 12-mimir/                    # Deployment + SVC + CM + PVC(10Gi)
├── 13-prometheus/               # Deployment + SVC(NodePort 30090) + SA + CM + PVC
├── 14-node-exporter/            # DaemonSet + SVC
├── 15-kube-state-metrics/       # Deployment + SVC + SA
├── 20-otel-collector/           # Deployment + SVC(ClusterIP) + CM（分流核心）
├── 21-otel-collector-logs/      # DaemonSet + CM（/var/log/pods → Loki）
├── 22-otel-collector-logs-archive/  # DaemonSet + CM（higress 日志归档）
├── 30-nginx-otel-gw/            # Deployment + SVC(NodePort 30082) + CM（自定义镜像）
├── 31-apisix/                   # Deployment + SVC(NodePort 30083) + SVC apisix-otlp(NodePort 34317/34318) + CM ×2
├── 40-grafana/                  # Deployment(含 mcp-grafana sidecar) + SVC(30300) + PVC + CM ×5 + Secret ×3
├── 50-elastic-stack/            # ES / Kibana / Logstash / APM / Fleet（可选生态）
├── 51-clickhouse/               # StatefulSet + SVC + CM ×2 + Secret ×2（可选生态）
└── 52-opensearch/               # OpenSearch / Dashboards / Data Prepper（可选生态）
```

文件命名：`<kind>-<name>.yaml`，一个对象一个文件，便于单独 diff / 单独 apply。

## 三、服务清单

| 目录 | 命名空间 | 工作负载 | 镜像 | 端口（NodePort） | 存储 |
|---|---|---|---|---|---|
| 10-loki | observability | Deployment ×1 | `grafana/loki:3.3.2` | 3100 ClusterIP | 2Gi |
| 11-tempo | observability | Deployment ×1 | `grafana/tempo:2.6.1` | 3200 / 4317 / 4318，tempo-external 32350 | 2Gi |
| 12-mimir | mimir | Deployment ×1 | `docker.1panel.live/grafana/mimir:3.2.2` | 9009 / 9095 | 10Gi |
| 13-prometheus | observability | Deployment ×1 | `prom/prometheus:v3.1.0` | 9090 (**30090**) | 3Gi |
| 14-node-exporter | observability | DaemonSet ×1 | `prom/node-exporter:v1.8.2` | 9100 | — |
| 15-kube-state-metrics | observability | Deployment ×1 | `kube-state-metrics:v2.13.0` | 8080 | — |
| 20-otel-collector | observability | Deployment ×1 | `otel/opentelemetry-collector-contrib:0.162.0` | 4317/4318/8888/8889 **ClusterIP**（不暴露 NodePort，入口只有 nginx-otel-gw） | — |
| 21-otel-collector-logs | observability | DaemonSet ×1 | `otel/opentelemetry-collector-contrib:0.114.0` | — | hostPath `/var/lib/otelcol-logs` |
| 22-otel-collector-logs-archive | observability | DaemonSet ×1 | 同上 | — | hostPath `/var/log/otel-archive` |
| 30-nginx-otel-gw | nginx-gw | Deployment ×1 | `nginx-otel:1.27.5` ★自建 + `nginx-prometheus-exporter:1.4.0` | 80 (**30082**) | — |
| 31-apisix | nginx-gw | Deployment ×1 | `apache/apisix:3.19.0` | 9080 (**30083**) 7 层 → Grafana；4317/4318 (**34317/34318**) 4 层透传 → collector（`stream_proxy` + `stream_routes`） | — |
| 40-grafana | observability | Deployment ×1（2 容器） | `grafana/grafana:13.4.0` + `grafana/mcp-grafana:latest` | 3000 (**30300**) | 1Gi |
| 50-elastic-stack | observability | Deployment ×5 | `elasticsearch/kibana:8.19.6`、`logstash:8.12.2`、`elastic-agent:8.19.6` ×2 | 9200 / 5601(**30560**) / 5044 / 8200 / 8220 | 7Gi |
| 51-clickhouse | observability | StatefulSet ×1 | `clickhouse/clickhouse-server:24.8-alpine` | 8123(**30812**)/9000(**30900**) | 2Gi |
| 52-opensearch | observability | Deployment ×3 | `opensearch:2.14.0`、`opensearch-dashboards:2.14.0`、`data-prepper:2.14.0` | 9200/5601(**30561**)/21890 | 5Gi |

★ `nginx-otel:1.27.5` 不是公网镜像，构建方法见手册第 7 章（Dockerfile 在 `docs/config/opencode-traces/nginx-otel/`）。

## 四、依赖的外部资源

以下**不属于本目录**，重建时需要自行确认：

| 资源 | 被谁依赖 | 缺失后果 |
|---|---|---|
| StorageClass `standard`（rancher.io/local-path） | 全部 PVC | PVC 一直 Pending |
| `biz` 命名空间 | `otel-collector-logs` 的 `filelog/biz` | 该 receiver 匹配 0 个文件，仅告警 |
| `ai-gw` 命名空间（higress） | `otel-collector-logs` 的 higress 三个 receiver、archive DaemonSet | 同上 |
| SigNoz（`172.18.0.1:4317`） | `otel-collector` 的 `otlp/signoz` exporter | 持续报连接失败日志，不影响其它出口 |
| 业务侧 OTLP 上报地址 | `biz` 等服务 | 集群内用 `otel-collector.lgtm.svc.cluster.local:4317`/`:4318`；集群外走 APISIX 4 层遥测入口 `<NodeIP>:34317`（gRPC）/`<NodeIP>:34318`（HTTP），纯 TCP 透传到 collector，Grafana 入口不承载遥测数据 |

## 五、与 `docs/k8s-deploy/` 的关系

| | `docs/k8s-deploy/`（旧） | 本目录（新） |
|---|---|---|
| 覆盖范围 | 5 个核心服务，`manifests.yaml` 一个文件一服务 | 15 个服务 + 命名空间 + RBAC，一个对象一个文件 |
| Mimir | 无 | 有 |
| DaemonSet 采集（logs/archive/node-exporter/ksm） | 无 | 有 |
| 网关（nginx-otel-gw / apisix） | 无 | 有 |
| ES / APM / ClickHouse / OpenSearch | 无 | 有（可跳过） |

**以本目录为准**；`docs/k8s-deploy/` 保留作为最小演示形态的历史参考。

## 六、已知问题（导出时保留的原状，未擅自修改）

1. `40-grafana/configmap-grafana-datasources.yaml` 里 ClickHouse 密码 `ch123456` 写在 **ConfigMap**（明文），建议后续改为 Secret 引用。
2. `configmap-grafana-config.yaml` 的 `grafana.ini` 里有 SMTP 账号明文（密码走 `GF_SMTP_PASSWORD` 环境变量）。
3. `otel-collector` 的 `otlp/signoz` 出口硬编码宿主机 IP `172.18.0.1`，换集群必然失效。
4. 全部 PVC 走 `local-path`，**Pod 一旦漂移到别的节点，PVC 无法迁移**（单节点亲和，重建时注意）。
