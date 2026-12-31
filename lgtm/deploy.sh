#!/usr/bin/env bash
# 部署当前 kubectl 上下文的 lgtm 命名空间。先按 s3/README.md 导入 RustFS 镜像。
# bash deploy.sh --dry-run
# bash deploy.sh --only 05-rustfs-hot --only 06-rustfs-cold --only 07-rustfs-init
# bash deploy.sh --only 10-loki --only 11-tempo
set -euo pipefail
cd "$(dirname "$0")"
ORDER=(00-namespace 00-cluster-rbac 05-rustfs-hot 06-rustfs-cold 07-rustfs-init
       10-loki 11-tempo 13-prometheus 14-node-exporter 15-kube-state-metrics
       20-otel-collector 21-otel-collector-logs 30-nginx-otel-gw 40-grafana)
DRY=0
ONLY=()
while (( $# )); do
  case "$1" in
    --dry-run) DRY=1; shift ;;
    --only) ONLY+=("${2:?missing directory}"); shift 2 ;;
    --skip-optional) shift ;; # 兼容旧命令，当前清单没有可选组件
    -h|--help) head -n 5 "$0"; exit 0 ;;
    *) echo "未知参数 $1" >&2; exit 1 ;;
  esac
done

run() {
  if (( DRY )); then echo "+ $*"; else "$@"; fi
}

# 使用已有 Secret。密码仅经 stdin 传给 kubectl，不写入文件或命令行。
prepare_secrets() {
  local name found claims password
  local missing=()
  if (( DRY )); then echo '+ 检查并在首次部署时创建 5 个 S3 Secret'; return; fi
  for name in s3-hot-admin s3-cold-admin s3-tier s3-loki s3-tempo; do
    found=$(kubectl -n lgtm get secret "$name" --ignore-not-found -o name)
    if [[ -z "$found" ]]; then missing+=("$name"); fi
  done
  if (( ${#missing[@]} == 0 )); then return; fi
  claims=$(kubectl -n lgtm get pvc data-s3-hot-0 data-s3-cold-0 --ignore-not-found -o name)
  if [[ -n "$claims" ]]; then
    echo "检测到既有 S3 数据卷，请先恢复缺失的 Secret ${missing[*]}" >&2
    exit 1
  fi
  for name in "${missing[@]}"; do
    password=$(openssl rand -hex 18)
    printf '{"apiVersion":"v1","kind":"Secret","metadata":{"name":"%s"},"stringData":{"password":"%s"}}' \
      "$name" "$password" | kubectl -n lgtm create -f -
  done
}

init_buckets() {
  local state
  for tier in hot cold; do
    run kubectl -n lgtm rollout status statefulset/s3-"$tier" --timeout=180s
  done
  # 只替换已结束的 Job，保证再次部署也核验桶和生命周期。
  if (( ! DRY )); then
    state=$(kubectl -n lgtm get job s3-init --ignore-not-found -o 'jsonpath={.status.conditions[?(@.status=="True")].type}')
    case "$state" in
      *Complete*|*Failed*) kubectl -n lgtm delete job s3-init --wait=true ;;
    esac
  fi
  run kubectl apply -f 07-rustfs-init/configmap-s3-init.yaml
  run kubectl create -f 07-rustfs-init/job-s3-init.yaml
  if ! run kubectl -n lgtm wait --for=condition=complete job/s3-init --timeout=200s; then
    kubectl -n lgtm logs job/s3-init >&2 || true
    exit 1
  fi
  run kubectl -n lgtm logs job/s3-init
}

for d in "${ONLY[@]}"; do
  [[ " ${ORDER[*]} " == *" $d "* ]] || { echo "未知目录 $d" >&2; exit 1; }
done
prepared=0
apps=()
for d in "${ORDER[@]}"; do
  if (( ${#ONLY[@]} )) && [[ " ${ONLY[*]} " != *" $d "* ]]; then continue; fi
  [[ -d "$d" ]] || { echo "缺少清单目录 $d" >&2; exit 1; }
  echo "==> $d"
  case "$d" in
    05-rustfs-hot|06-rustfs-cold)
      if (( ! prepared )); then prepare_secrets; prepared=1; fi ;;
    07-rustfs-init) init_buckets; continue ;;
    10-loki|11-tempo)
      app=${d#*-}
      apps+=("$app")
      run kubectl apply -f "$d/pvc-$app-data.yaml"
      cm=$(run kubectl apply -f "$d/configmap-$app-config.yaml")
      echo "$cm"
      dep=$(run kubectl apply -f "$d/deployment-$app.yaml")
      echo "$dep"
      # Pod 只在启动时读取配置。仅改 ConfigMap 时也让其重新加载。
      if [[ "$cm" == *" configured" && "$dep" == *" unchanged" ]]; then
        run kubectl -n lgtm rollout restart "deployment/$app"
      fi
      for svc in "$d"/service-*.yaml; do run kubectl apply -f "$svc"; done
      continue ;;
  esac
  for f in "$d"/*.yaml; do
    [[ -f "$f" && "${f##*/}" != secret-* ]] || continue
    run kubectl apply -f "$f"
  done
done
if [[ -d secrets-live && ${#ONLY[@]} -eq 0 ]]; then
  for f in secrets-live/*.yaml; do
    [[ -f "$f" ]] && run kubectl apply -f "$f"
  done
fi
for app in "${apps[@]}"; do
  run kubectl -n lgtm rollout status "deployment/$app" --timeout=240s
done
echo "完成。验收方法见 lgtm/s3/README.md。"
