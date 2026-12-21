#!/usr/bin/env bash
# 按依赖顺序部署整套可观测中心。
#
# 用法：
#   ./deploy.sh                 # 全量部署（跳过脱敏 secret-*.yaml，自动应用 secrets-live/）
#   ./deploy.sh --dry-run       # 只打印将执行的命令
#   ./deploy.sh --only 10-loki  # 只部署某个目录
#   ./deploy.sh --only 10-loki --only 11-tempo
#   ./deploy.sh --skip-optional # 跳过 50/51/52（ES/APM、ClickHouse、OpenSearch 生态）
#
# 说明：
#   * 单个目录内的资源用 `kubectl apply -f <目录>` 一次提交，K8S 自身处理依赖重试
#   * 部署后建议按手册第 9 章做健康检查，不要只看 apply 是否成功
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
DRY=0
SKIP_OPTIONAL=0
ONLY=()

ORDER=(
  00-namespace 00-cluster-rbac
  10-loki 11-tempo 12-mimir 13-prometheus
  14-node-exporter 15-kube-state-metrics
  20-otel-collector 21-otel-collector-logs 22-otel-collector-logs-archive
  30-nginx-otel-gw 31-apisix
  40-grafana
  50-elastic-stack 51-clickhouse 52-opensearch
)
OPTIONAL=(50-elastic-stack 51-clickhouse 52-opensearch)

while [[ $# -gt 0 ]]; do
  case "$1" in
    --dry-run) DRY=1; shift ;;
    --skip-optional) SKIP_OPTIONAL=1; shift ;;
    --only) ONLY+=("$2"); shift 2 ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 1 ;;
  esac
done

run() {
  if [[ $DRY -eq 1 ]]; then echo "+ $*"; else "$@"; fi
}

in_list() { local x="$1"; shift; for y in "$@"; do [[ "$y" == "$x" ]] && return 0; done; return 1; }

for d in "${ORDER[@]}"; do
  [[ ${#ONLY[@]} -gt 0 ]] && ! in_list "$d" "${ONLY[@]}" && continue
  [[ $SKIP_OPTIONAL -eq 1 ]] && in_list "$d" "${OPTIONAL[@]}" && { echo "== 跳过（可选）$d"; continue; }

  dir="$HERE/$d"
  [[ -d "$dir" ]] || { echo "!! 缺少目录 $d" >&2; exit 1; }

  # 排除脱敏 secret 留档
  files=()
  while IFS= read -r f; do
    [[ "$(basename "$f")" == secret-* ]] && continue
    files+=("$f")
  done < <(find "$dir" -maxdepth 1 -name '*.yaml' | sort)

  echo "==> [$d] ${#files[@]} 个文件"
  for f in "${files[@]}"; do
    run kubectl apply -f "$f"
  done
done

# 真实 Secret（从旧集群导出）
if [[ -d "$HERE/secrets-live" ]] && [[ ${#ONLY[@]} -eq 0 ]]; then
  echo "==> [secrets-live] 应用真实凭据"
  while IFS= read -r f; do run kubectl apply -f "$f"; done \
    < <(find "$HERE/secrets-live" -name '*.yaml' | sort)
elif [[ ${#ONLY[@]} -eq 0 ]]; then
  echo "!! 未找到 secrets-live/：请先执行 00-prereq/create-secrets.sh 从旧集群导出真实凭据" >&2
fi

echo
echo "完成。下一步：按《部署手册.md》第 11 章做健康检查与全链路验收。"
