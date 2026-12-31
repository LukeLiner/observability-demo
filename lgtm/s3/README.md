# Kind LGTM 双 S3 部署与验收

`lgtm` 中只有一套 Loki 和一套 Tempo。配置直接写在 Kubernetes 清单中。Collector 和 Grafana 继续通过 `loki`、`tempo` 两个 Service 访问它们，Service 名、端口、选择器和 Grafana 数据源 UID 不变。部署时无需 Python，也没有日常切换操作。

```text
业务 / SDK → otel-collector:4317、4318 ─┬→ loki:3100/otlp ─→ loki-hot ──→ loki-cold
节点日志 → otel-collector-logs ────────┘                      热 S3    1 天    冷 S3
             otel-collector ──────────→ tempo:4317 ─────→ tempo-hot ─→ tempo-cold

Grafana 查询 → loki:3100、tempo:3200 → s3-hot:9000 → 必要时回读 s3-cold:9000
Prometheus 抓取指标 → prometheus-data PVC
```

## 配置入口

| 修改内容 | 直接编辑的清单 | 当前设置 |
| --- | --- | --- |
| 热 S3 | [StatefulSet](../05-rustfs-hot/statefulset-s3-hot.yaml) / [Service](../05-rustfs-hot/service-s3-hot.yaml) | `s3-hot:9000`，10Gi |
| 冷 S3 | [StatefulSet](../06-rustfs-cold/statefulset-s3-cold.yaml) / [Service](../06-rustfs-cold/service-s3-cold.yaml) | `s3-cold:9000`，20Gi |
| 创建桶、账号、目标层和转冷天数 | [初始化 ConfigMap](../07-rustfs-init/configmap-s3-init.yaml) / [Job](../07-rustfs-init/job-s3-init.yaml) | 末尾 `pair loki LOKICOLD 1` 和 `pair tempo TEMPOCOLD 1` |
| 日志存储与保留 | [Loki ConfigMap](../10-loki/configmap-loki-config.yaml) / [Deployment](../10-loki/deployment-loki.yaml) | `storage_config.aws`，热桶 `loki-hot`，总保留 720h |
| 链路存储与保留 | [Tempo ConfigMap](../11-tempo/configmap-tempo-config.yaml) / [Deployment](../11-tempo/deployment-tempo.yaml) | `storage.trace.s3`，热桶 `tempo-hot`，总保留 168h |
| 部署顺序与 Secret | [lgtm/deploy.sh](../deploy.sh) | 先创建凭据和两套 S3，等待初始化成功，再部署应用 |

Loki 和 Tempo 的访问密钥通过各自 Deployment 的 `secretKeyRef` 注入 `S3_PASSWORD`，应用启动时展开配置变量。工作卷 `loki-s3-data` 和 `tempo-s3-data` 各 2Gi，保存 WAL、缓存和工作文件。持久化日志块、TSDB 索引、链路块和相关元数据写入对象存储。Prometheus 仍使用原 3Gi PVC 和 12h / 2GB 限制。

**冷热分层由 RustFS 执行。** 热端持有原键和定位信息，正文转到冷端后仍可通过原键读取。读取旧数据无需改 Grafana 数据源。满 1 天按对象上传时间计算，扫描是异步的，切块、补录和合并重写都会影响实际转冷时间。Loki 的 `index.period: 24h` 是索引周期。应用的 Compactor 负责总保留期，冷桶不得额外配置提前过期或手工清理。参考 [RustFS 分层机制](https://docs.rustfs.com/en/administration/data/tiered-storage)。

## 部署

以下命令在仓库根目录的 Bash 或 Git Bash 中执行。要求 Docker、kind、kubectl、OpenSSL、两个可调度的 Linux amd64 Worker 和 `standard` StorageClass。首次构建需要 curl、sha256sum、unzip、tar，能访问 GitHub Releases 与 `node:20-alpine` 镜像。应用镜像应预先导入 Kind 或能在集群中拉取。

```bash
# 仅新建集群时执行
kind create cluster --name kind-cluster --config lgtm/kind-config.yaml

# 确保 kubectl 指向目标集群，示例应为 kind-kind-cluster
kubectl config current-context
kubectl get nodes
kubectl get sc standard

# 已导入对应镜像可跳过构建
bash lgtm/s3/build.sh kind-cluster
bash lgtm/deploy.sh --dry-run
bash lgtm/deploy.sh
```

[构建脚本](./build.sh) 校验 RustFS 1.1.0 和 CLI 0.1.40 的 SHA-256，生成 `lgtm/rustfs:1.1.0-rc0.1.40`，并将镜像导入指定 Kind 集群。命名空间固定为 `lgtm`。已有安装如只需更新存储和两个应用，使用以下命令，避免重新应用其他组件。

```bash
bash lgtm/deploy.sh --only 05-rustfs-hot --only 06-rustfs-cold --only 07-rustfs-init \
  --only 10-loki --only 11-tempo
```

- 首次安装会生成五个随机 Secret，字段均为 `password`。`s3-hot-admin`、`s3-cold-admin` 用于管理，`s3-tier` 供热端访问冷桶，`s3-loki`、`s3-tempo` 分别用于两种热桶。也可提前创建同名 Secret。已有存储卷但凭据缺失时脚本会停止，应先恢复原凭据。
- `07-rustfs-init` 会重新运行已结束的初始化 Job，补建缺失的桶和规则，并验证目标和天数。已有规则与清单冲突时会报错，避免覆盖在用规则。修改已启用的转冷天数时，需同步更新 RustFS 上的规则，然后重跑初始化核验。仅修改清单不会覆盖冲突规则。
- 只修改应用 ConfigMap 时可用 `bash lgtm/deploy.sh --only 10-loki --only 11-tempo`。直接使用 `kubectl apply` 修改 ConfigMap 后需重启对应 Deployment 才会加载。单副本重建有短时中断，升级前应考虑上游重试和队列容量。
- 从原本地文件存储升级时，旧 `loki-data`、`tempo-data` 不再挂载，旧历史数据不会自动导入 S3。先按需要归档，再决定是否清理旧卷。不要让两套应用同时挂载同一工作卷或同时压缩相同的桶。

## 验收

```bash
kubectl -n lgtm get deploy loki tempo prometheus
kubectl -n lgtm get sts s3-hot s3-cold
kubectl -n lgtm logs job/s3-init
kubectl -n lgtm get pvc

# 可选，Python 3.9+，默认上下文 kind-kind-cluster
python -X utf8 lgtm/s3/verify.py smoke
python -X utf8 lgtm/s3/verify.py inventory
```

[验收脚本](./verify.py) 从热端 Pod 向 `otel-collector:4318` 发送同一 Trace ID 的 OTLP 日志和链路。等待批处理后，通过 `loki:3100` 的 LogQL 和 `tempo:3200` 的 Trace ID 接口核对唯一标识。脚本不重启应用，不强制刷盘。存储中出现对象可能晚于首次查回。`inventory` 仅用于实验桶，若显示 `partial` 则为部分结果。

记录 `smoke` 输出的 `Marker` 两个值。对象上传满一天并经过扫描后，再看 `inventory`，相应对象应从 `STANDARD` 变为 `LOKICOLD` 和 `TEMPOCOLD`，冷桶应出现正文。用同一组参数复查，以下为本机实测样本。

```bash
python -X utf8 lgtm/s3/verify.py read --marker 8cca7b8671172421bef3c1137e6d76bd 1798690511586
```

在 Grafana Explore 选择写入时段，使用 `{service_name="dual-s3-check"} |= "8cca7b8671172421bef3c1137e6d76bd"` 查询日志，Tempo 使用相同 Trace ID。保留期过后请重新生成样本。

## 本机实测记录

2026-12-31 在 Kind 的 `lgtm` 中完成原位升级。两条规则均由初始化 Job 读回验证为 1 天。通过实际 Collector 写入上面的样本，LogQL 和 Trace ID 均能查回。刷盘后热桶出现 495 字节日志块与 24962 字节 Parquet 文件。重复部署后再次查回成功。历史 S3 样本也能通过原有 Service 查询。

另在临时命名空间从空卷部署两套 RustFS、初始化 Job、Loki、Tempo 和 Collector。仅在该环境将两条规则改为 0 天，写入后确认 3 个 Loki 对象和 5 个 Tempo 对象转冷。停掉两个应用后用空的 `emptyDir` 替代工作卷，重建实例仍能按 LogQL 和 Trace ID 查回原样本。临时环境已清理。实际等待 1 天的自然转冷时间点尚未观测。

## 故障与容量

- S3 Pod Pending 时检查两个 Worker、反亲和、存储类和 PVC 绑定。两个 RustFS 都是单副本，Kind 的两个节点可能共享同一块宿主磁盘。
- 新写入查得到但热桶暂时为空时，检查应用是否已切块上传。冷读异常时检查双端 Ready、热端日志、冷端容量、分层账号和生命周期目标。不要直接删除冷桶对象。
- 热端不可用会影响两层。需要恢复能力时，必须一起保护热端元数据、冷端正文和凭据。两套 S3 在这里用于分层，不能提供高可用或独立备份。
- 容量与总保留期是实验默认值。按日落桶量、保留天数、合并空间和迁移积压预留余量。当前使用集群内部 HTTP，只适合受控实验环境。
