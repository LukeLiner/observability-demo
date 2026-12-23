#!/usr/bin/env bash
# 把 mock-services 依赖的镜像 save 到 ./image/，下次离线直接 ./deploy.sh 即可拉起。
#
# 用法：
#   ./save-images.sh            # 保存当前本地已有的镜像
#   ./save-images.sh --rebuild  # 先重新构建服务镜像再保存
#
# 产物（./image/）：
#   python_3.12-slim.tar.gz      front-service 的基础镜像
#   node_20-alpine.tar.gz        backend-service 的基础镜像
#   front-service_1.0.tar.gz     front-service 服务镜像（deploy.sh 直接 load）
#   backend-service_1.0.tar.gz   backend-service 服务镜像（deploy.sh 直接 load）
#   images.txt                   镜像清单
#   load-images.sh               手动一键导入脚本
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
OUT="$HERE/image"
REBUILD=0

[[ ${1:-} == "--rebuild" ]] && REBUILD=1

if [[ $REBUILD -eq 1 ]]; then
  echo "==> 重新构建服务镜像"
  docker build --network=host -t front-service:1.0 "$HERE/front-service"
  docker build --network=host -t backend-service:1.0 "$HERE/backend-service"
fi

mkdir -p "$OUT"
: > "$OUT/images.txt"

IMAGES=(
  python:3.12-slim
  node:20-alpine
  front-service:1.0
  backend-service:1.0
)

for img in "${IMAGES[@]}"; do
  if ! docker image inspect "$img" >/dev/null 2>&1; then
    echo "!! 本地缺少镜像 $img，请先执行 ./save-images.sh --rebuild" >&2
    exit 1
  fi
  file="$(echo "$img" | tr '/:' '__').tar.gz"
  echo "==> $img -> $OUT/$file"
  docker save "$img" | gzip -1 > "$OUT/$file.part"
  mv "$OUT/$file.part" "$OUT/$file"
  echo "$img  $file  $(du -h "$OUT/$file" | cut -f1)" | tee -a "$OUT/images.txt"
done

cat > "$OUT/load-images.sh" <<'EOS'
#!/usr/bin/env bash
# 手动把本目录所有镜像导入 Docker（deploy.sh 会自动调用，一般无需手动执行）
set -euo pipefail
cd "$(dirname "$0")"
for f in *.tar.gz; do echo "==> $f"; docker load -i "$f"; done
echo "完成，可用 images.txt 核对"
EOS
chmod +x "$OUT/load-images.sh"

echo
du -sh "$OUT"
echo "完成：$OUT（下次直接 ./deploy.sh 会自动从此处 load，无需联网构建）"
