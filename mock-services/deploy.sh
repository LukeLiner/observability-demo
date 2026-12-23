#!/usr/bin/env bash
# 构建并启动 front-service(Python) / backend-service(Node) 两个 mock 服务，
# 三者都部署在 lgtm 命名空间，调用链：front-service -> nginx-otel-gw -> backend-service。
#
# 用法：
#   ./deploy.sh                # 构建镜像 -> (kind 自动 load) -> kubectl apply -> 重启 nginx-otel-gw
#   ./deploy.sh --no-build     # 跳过 docker build，只部署
#   ./deploy.sh --dry-run      # 只打印命令
#   ./deploy.sh --push <reg>   # build 后给镜像打 <reg>/ 前缀并 push
#
# 前置：lgtm 命名空间的 otel-collector(4317) 与 nginx-otel-gw(80) 已就绪。
# 注意：collector 是 ClusterIP，只有 4317/4318 集群内 DNS 可直达，
#       所以 mock 容器需运行在同一个 K8s 集群里（kind / 自建集群均可）。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
BUILD=1
DRY=0
REGISTRY=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --no-build) BUILD=0; shift ;;
    --dry-run) DRY=1; shift ;;
    --push) REGISTRY="${2%/}"; shift 2 ;;
    -h|--help) sed -n '2,15p' "$0"; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 1 ;;
  esac
done

run() {
  if [[ $DRY -eq 1 ]]; then echo "+ $*"; else "$@"; fi
}

FRONT_IMG="front-service:1.0"
BACK_IMG="backend-service:1.0"

if [[ $BUILD -eq 1 ]]; then
  echo "==> 构建镜像"
  run docker build -t "$FRONT_IMG" "$HERE/front-service"
  run docker build -t "$BACK_IMG" "$HERE/backend-service"

  if [[ -n "$REGISTRY" ]]; then
    for img in "$FRONT_IMG" "$BACK_IMG"; do
      run docker tag "$img" "$REGISTRY/$img"
      run docker push "$REGISTRY/$img"
    done
  fi
fi

# kind 集群无法直接拉取本地镜像，需要显式 load（imagePullPolicy: IfNotPresent）
CTX="$(kubectl config current-context 2>/dev/null || true)"
if [[ "$CTX" == kind-* ]] && command -v kind >/dev/null 2>&1; then
  echo "==> 载入 kind 集群 ($CTX)"
  run kind load docker-image "$FRONT_IMG" "$BACK_IMG" --name "${CTX#kind-}"
fi

echo "==> 部署 mock 服务 (namespace: lgtm)"
run kubectl apply -f "$HERE/k8s/mock-services.yaml"

echo "==> 刷新 nginx-otel-gw 配置 (namespace: lgtm)"
run kubectl apply -f "$ROOT/lgtm/30-nginx-otel-gw/configmap-nginx-otel-gw-config.yaml"
if run kubectl get deployment nginx-otel-gw -n lgtm >/dev/null 2>&1; then
  # nginx.conf 是 subPath 挂载，ConfigMap 变更不会自动生效，必须重启 Pod
  run kubectl rollout restart deployment/nginx-otel-gw -n lgtm
  run kubectl rollout status deployment/nginx-otel-gw -n lgtm --timeout=120s
else
  echo "!! nginx-otel-gw 未部署，请先执行: kubectl apply -f $ROOT/lgtm/30-nginx-otel-gw/" >&2
fi

run kubectl rollout status deployment/front-service -n lgtm --timeout=120s
run kubectl rollout status deployment/backend-service -n lgtm --timeout=120s

echo
echo "完成。验证全链路（任取一条）："
echo "  kubectl run otel-curl --rm -it --restart=Never --image=curlimages/curl -- \\"
echo "    curl -s http://front-service.lgtm.svc.cluster.local:8080/chain"
echo "  kubectl port-forward -n lgtm svc/front-service 8080:8080"
echo "  curl -s http://127.0.0.1:8080/chain"
echo
echo "Grafana Tempo 按返回的 trace_id 查询，应看到 front-service -> nginx-gw -> backend-service。"
