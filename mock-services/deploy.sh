#!/usr/bin/env bash
# 部署 mock 链路的三个服务：front-service / backend-service / nginx-otel-gw
#
# 用法：
#   ./deploy.sh                 # 导入离线镜像 → 部署 nginx-otel-gw → 部署前后端 → 等待就绪
#   ./deploy.sh --skip-images   # 跳过镜像导入（集群节点已有镜像时使用）
#   ./deploy.sh --skip-gw       # 跳过 nginx-otel-gw（已部署时使用），只部署前后端
#   ./deploy.sh --dry-run       # 只打印将执行的命令
#   ./deploy.sh --timeout 300   # 自定义等待就绪的超时秒数（默认 180）
#
# 说明：
#   * 前置条件：命名空间 lgtm 已存在（由仓库根目录 deploy.sh 的 00-namespace 创建）
#   * front-service 经 nginx-otel-gw 调用 backend-service，并把 trace/metric/log 发到 otel-collector
#   * 离线镜像放在 ./images/*.tar.gz，本地已有同名镜像时自动跳过导入
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
ROOT="$(cd "$HERE/.." && pwd)"
NS="lgtm"
GW_DIR="$ROOT/lgtm/30-nginx-otel-gw"
MOCK_YAML="$HERE/k8s/mock-services.yaml"
IMG_DIR="$HERE/images"
TIMEOUT=180
LOAD_IMAGES=1
DEPLOY_GW=1
DRY=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --skip-images) LOAD_IMAGES=0; shift ;;
    --skip-gw)     DEPLOY_GW=0; shift ;;
    --dry-run)     DRY=1; shift ;;
    --timeout)     TIMEOUT="$2"; shift 2 ;;
    -h|--help)     sed -n '2,15p' "$0"; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 1 ;;
  esac
done

run() {
  if [[ $DRY -eq 1 ]]; then echo "+ $*"; else "$@"; fi
}

[[ -f "$MOCK_YAML" ]] || { echo "!! 缺少 $MOCK_YAML" >&2; exit 1; }
command -v kubectl >/dev/null 2>&1 || { echo "!! 未找到 kubectl" >&2; exit 1; }

# ── 0. 前置检查 ─────────────────────────────────────────────
if [[ $DRY -eq 0 ]]; then
  kubectl get ns "$NS" >/dev/null 2>&1 \
    || { echo "!! 命名空间 $NS 不存在，请先执行仓库根目录的 ./deploy.sh --only 00-namespace" >&2; exit 1; }
fi

# ── 1. 导入离线镜像 ────────────────────────────────────────
if [[ $LOAD_IMAGES -eq 1 ]]; then
  if ! command -v docker >/dev/null 2>&1; then
    echo "!! 未找到 docker，无法导入离线镜像；节点已有镜像时可加 --skip-images" >&2
    exit 1
  fi
  if [[ -d "$IMG_DIR" ]]; then
    # 优先查 images.txt（每行: 镜像名 文件名 大小），没有清单时按文件名还原
    # 文件名是镜像名把 '/'、':' 换成 '_' 的结果：a_b → a:b，a_b_c → a/c
    while IFS= read -r f; do
      base="$(basename "$f")"; base="${base%.tar.gz}"
      img="$(tr -d '\r' < "$IMG_DIR/images.txt" 2>/dev/null \
             | awk -v f="$(basename "$f")" '$2==f{print $1; exit}')"
      [[ -n "$img" ]] || img="$(echo "$base" | awk -F_ '{ if (NF>=3) print $1"/"$NF; else print $1":"$NF }')"
      if docker image inspect "$img" >/dev/null 2>&1; then
        echo "== 镜像已存在，跳过导入: $img"
      else
        echo "==> 导入镜像 $f"
        run docker load -i "$f"
      fi
    done < <(find "$IMG_DIR" -maxdepth 1 -name '*.tar.gz' | sort)
  else
    echo "!! 未找到离线镜像目录 $IMG_DIR，可加 --skip-images 跳过" >&2
    exit 1
  fi
  echo
fi

# ── 2. nginx-otel-gw（前后端之间的网关）────────────────────
if [[ $DEPLOY_GW -eq 1 ]]; then
  echo "==> 部署 nginx-otel-gw"
  [[ -d "$GW_DIR" ]] || { echo "!! 缺少目录 $GW_DIR，可加 --skip-gw 跳过" >&2; exit 1; }
  while IFS= read -r f; do
    [[ "$(basename "$f")" == secret-* ]] && continue
    run kubectl apply -f "$f"
  done < <(find "$GW_DIR" -maxdepth 1 -name '*.yaml' | sort)
  echo
fi

# ── 3. front-service / backend-service ─────────────────────
echo "==> 部署 front-service / backend-service"
run kubectl apply -f "$MOCK_YAML"
echo

# ── 4. 等待就绪 ─────────────────────────────────────────────
DEPLOYS=(front-service backend-service)
[[ $DEPLOY_GW -eq 1 ]] && DEPLOYS+=(nginx-otel-gw)
for d in "${DEPLOYS[@]}"; do
  run kubectl -n "$NS" rollout status "deploy/$d" --timeout="${TIMEOUT}s"
done

echo
echo "完成。已部署: ${DEPLOYS[*]}（命名空间 $NS）"
echo "下一步：./verify-chain.sh 验证链路"
