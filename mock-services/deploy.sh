#!/usr/bin/env bash
# 构建并启动 front-service(Python) / backend-service(Node) 两个 mock 服务，
# 三者都部署在 lgtm 命名空间，调用链：front-service -> nginx-otel-gw -> backend-service。
#
# 用法：
#   ./deploy.sh                # 优先从 ./image/ 导入已保存的离线镜像，否则 docker build
#   ./deploy.sh --build        # 强制重新构建（需联网 pip/npm）
#   ./deploy.sh --no-build     # 跳过镜像导入/构建，只部署
#   ./deploy.sh --dry-run      # 只打印命令
#   ./deploy.sh --push <reg>   # 镜像就绪后给镜像打 <reg>/ 前缀并 push
#
# 前置：lgtm 命名空间的 otel-collector(4317) 与 grafana(3000) 已就绪
#       （nginx.conf 的 upstream 依赖二者 DNS）。nginx-otel-gw 缺失时本脚本会
#       自动 apply $ROOT/lgtm/30-nginx-otel-gw/ 整目录重建（镜像需已 kind load）。
# 注意：collector 是 ClusterIP，只有 4317/4318 集群内 DNS 可直达，
#       所以 mock 容器需运行在同一个 K8s 集群里（kind / 自建集群均可）。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
BUILD=1
FORCE_BUILD=0
DRY=0
REGISTRY=""

while [[ $# -gt 0 ]]; do
  case "$1" in
    --build) FORCE_BUILD=1; shift ;;
    --no-build) BUILD=0; shift ;;
    --dry-run) DRY=1; shift ;;
    --push) REGISTRY="${2%/}"; shift 2 ;;
    -h|--help) sed -n '2,16p' "$0"; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 1 ;;
  esac
done

run() {
  if [[ $DRY -eq 1 ]]; then echo "+ $*"; else "$@"; fi
}

# nginx-otel-gw 依赖的两个镜像（重建 nginx 时必须已在 kind 节点上）
NGINX_IMAGES=("nginx-otel:1.27.5" "nginx/nginx-prometheus-exporter:1.4.0")

# 检查 kind 集群的所有节点是否都有某镜像（crictl 列表按 repo+tag 匹配）
kind_has_image() {
  local img="$1" repo tag n
  repo="${img%%:*}"; tag="${img##*:}"
  [[ -n "$(docker ps --filter "name=${CTX#kind-}-" --format '{{.Names}}')" ]] || return 1
  for n in $(docker ps --filter "name=${CTX#kind-}-" --format '{{.Names}}'); do
    docker exec "$n" crictl images 2>/dev/null \
      | grep -Eq "^[^ ]*/?${repo} +${tag} " || return 1
  done
  return 0
}

# 任一 kind 节点缺镜像时自动补齐：本机 docker 没有 → 先从 ./image/ 离线包 docker load，
# 再 kind load 推到所有节点；非 kind 集群直接跳过（自建集群自行拉取）
ensure_kind_image() {
  local img="$1" tar
  [[ "$CTX" == kind-* ]] && command -v kind >/dev/null 2>&1 || return 0
  kind_has_image "$img" && return 0
  echo "==> kind 节点缺少 $img，自动导入"
  if ! docker image inspect "$img" >/dev/null 2>&1; then
    tar="$IMG_DIR/$(echo "$img" | sed 's#[/:]#_#g').tar.gz"
    [[ -f "$tar" ]] || { echo "!! $img 既不在本机 docker，也没有离线包 $tar" >&2; return 1; }
    run docker load -i "$tar"
  fi
  run kind load docker-image "$img" --name "${CTX#kind-}"
}

FRONT_IMG="front-service:1.0"
BACK_IMG="backend-service:1.0"

IMG_DIR="$HERE/image"
FRONT_TAR="$IMG_DIR/front-service_1.0.tar.gz"
BACK_TAR="$IMG_DIR/backend-service_1.0.tar.gz"

if [[ $BUILD -eq 1 ]]; then
  if [[ $FORCE_BUILD -eq 1 || ! -f "$FRONT_TAR" || ! -f "$BACK_TAR" ]]; then
    echo "==> 构建镜像"
    # 基础镜像优先从 ./image/ 导入，避开失效的 registry mirror
    for base in python_3.12-slim.tar.gz node_20-alpine.tar.gz; do
      if [[ ! -f "$IMG_DIR/$base" ]]; then continue; fi
      run docker load -i "$IMG_DIR/$base"
    done
    run docker build --network=host -t "$FRONT_IMG" "$HERE/front-service"
    run docker build --network=host -t "$BACK_IMG" "$HERE/backend-service"
  else
    echo "==> 从 ./image/ 导入离线镜像"
    run docker load -i "$FRONT_TAR"
    run docker load -i "$BACK_TAR"
  fi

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

# nginx-otel-gw 的镜像补齐：exporter 目前可能只存在于部分节点（pod 漂移会 ImagePullBackOff）
for img in "${NGINX_IMAGES[@]}"; do
  ensure_kind_image "$img"
done

echo "==> 部署 mock 服务 (namespace: lgtm)"
run kubectl apply -f "$HERE/k8s/mock-services.yaml"

echo "==> 刷新 nginx-otel-gw 配置 (namespace: lgtm)"
run kubectl apply -f "$ROOT/lgtm/30-nginx-otel-gw/configmap-nginx-otel-gw-config.yaml"
if run kubectl get deployment nginx-otel-gw -n lgtm >/dev/null 2>&1; then
  # nginx.conf 是 subPath 挂载，ConfigMap 变更不会自动生效，必须重启 Pod
  run kubectl rollout restart deployment/nginx-otel-gw -n lgtm
  run kubectl rollout status deployment/nginx-otel-gw -n lgtm --timeout=120s
else
  echo "==> nginx-otel-gw 未部署，自动重建: kubectl apply -f $ROOT/lgtm/30-nginx-otel-gw/"
  # backend-service 的 Service 已在上一步创建，upstream DNS 可解析，nginx 可正常启动
  run kubectl apply -f "$ROOT/lgtm/30-nginx-otel-gw/"
  run kubectl rollout status deployment/nginx-otel-gw -n lgtm --timeout=120s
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
