#!/usr/bin/env bash
# 把 lgtm/ 下所有 YAML 依赖的镜像打包为离线 tar.gz，便于上传云盘 / 拷贝到内网。
#
# 用法：
#   ./pack-images.sh                # 输出到 ./images
#   ./pack-images.sh /data/images   # 指定输出目录
#   ./pack-images.sh --list         # 只打印镜像清单（不打包）
#
# 产物：
#   images/images.txt         镜像清单
#   images/<name>.tar.gz      每个镜像一个离线包
#   images/load-images.sh     目标机器上一键导入（docker / ctr 自动识别）
#
# 说明：
#   * 镜像列表从 lgtm/ 的 *.yaml 里实时解析，YAML 改了重跑即可
#   * 本地已有镜像直接打包，没有的才 pull；pull 失败自动尝试 1panel / daocloud 代理
#   * 注意：20-otel-collector 用 0.162.0，21/22 两个日志 DS 用 0.114.0，二者都要留
set -uo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"
SRC="$HERE/lgtm"
OUT="$HERE/images"
LIST_ONLY=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --list) LIST_ONLY=1; shift ;;
    -h|--help) sed -n '2,18p' "$0"; exit 0 ;;
    -*) echo "未知参数: $1" >&2; exit 1 ;;
    *) OUT="$1"; shift ;;
  esac
done

[[ -d "$SRC" ]] || { echo "!! 找不到 $SRC" >&2; exit 1; }

mapfile -t IMAGES < <(
  grep -rh 'image: ' --include='*.yaml' "$SRC" \
    | sed 's/.*image: *//' | tr -d '"' | awk 'NF' | sort -u
)

[[ ${#IMAGES[@]} -gt 0 ]] || { echo "!! 没解析到任何镜像" >&2; exit 1; }

if [[ $LIST_ONLY -eq 1 ]]; then
  printf '%s\n' "${IMAGES[@]}"
  echo "共 ${#IMAGES[@]} 个镜像" >&2
  exit 0
fi

mkdir -p "$OUT"

has_local() { docker image inspect "$1" >/dev/null 2>&1; }

# 逐个候选源尝试拉取，成功后统一打回原始 tag
pull_image() {
  local img="$1" path tag cand
  path="${img%%:*}"
  [[ "$img" == *:* ]] && tag="${img##*:}" || tag="latest"

  local cands=("$img")
  case "$path" in
    registry.k8s.io/*) cands+=("k8s-gcr.m.daocloud.io/${path#registry.k8s.io/}") ;;
    docker.elastic.co/*) cands+=("docker.1panel.live/${path#docker.elastic.co/}") ;;
    *.*/*) : ;;
    *) cands+=("docker.1panel.live/$path") ;;
  esac
  cands+=("docker.1panel.live/$path")

  for cand in "${cands[@]}"; do
    echo "   pull $cand"
    if docker pull "$cand" >/dev/null 2>&1; then
      if [[ "$cand" != "$img" ]]; then docker tag "$cand" "$img"; fi
      return 0
    fi
  done
  return 1
}

: > "$OUT/images.txt"
fail=0

for img in "${IMAGES[@]}"; do
  echo "==> $img"
  if ! has_local "$img"; then
    pull_image "$img" || { echo "   !! 拉取失败，跳过" >&2; fail=1; continue; }
  fi

  file="$(echo "$img" | sed 's#[/:]#_#g').tar.gz"
  echo "   save -> $OUT/$file"
  if docker save "$img" | gzip -1 > "$OUT/$file.part"; then
    mv "$OUT/$file.part" "$OUT/$file"
    echo "$img  $file  $(du -h "$OUT/$file" | cut -f1)" | tee -a "$OUT/images.txt"
  else
    rm -f "$OUT/$file.part"
    echo "   !! 导出失败" >&2
    fail=1
  fi
done

cat > "$OUT/load-images.sh" <<'EOS'
#!/usr/bin/env bash
# 在目标机器上导入本目录所有离线镜像。docker / containerd 自动判断。
set -euo pipefail
cd "$(dirname "$0")"
if command -v docker >/dev/null 2>&1 && docker info >/dev/null 2>&1; then
  for f in *.tar.gz; do echo "==> $f"; docker load -i "$f"; done
elif command -v ctr >/dev/null 2>&1; then
  for f in *.tar.gz; do echo "==> $f"; gunzip -c "$f" | ctr -n k8s.io images import -; done
else
  echo "!! 未找到 docker / ctr，请手动导入" >&2; exit 1
fi
echo "完成，可用 ./images.txt 核对"
EOS
chmod +x "$OUT/load-images.sh"

echo
du -sh "$OUT"
[[ $fail -eq 0 ]] || { echo "!! 有镜像未成功打包，请检查上面的日志" >&2; exit 1; }
echo "完成：$OUT"
