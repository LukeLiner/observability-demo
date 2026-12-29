#!/usr/bin/env bash
# 把离线镜像包（*.tar.gz）加载到 kind 集群。默认依次加载两组镜像，两组目录互不合并：
#   lgtm/images          -> lgtm/images/images.txt
#   mock-services/images -> mock-services/images/images.txt
#
# 背景：kind load image-archive 只接受未压缩的 .tar，不能直接吃 .tar.gz，
#       所以默认先 gunzip 解压到临时目录再导入；也可用 --method docker 走
#       docker load -i + kind load docker-image。
#
# 用法（在本目录 lgtm/ 下执行）：
#   ./kind-load-images.sh                           # 加载 lgtm + mock-services 两组
#   ./kind-load-images.sh --only lgtm               # 只加载其中一组（lgtm / mock-services）
#   ./kind-load-images.sh --only lgtm,mock-services
#   ./kind-load-images.sh --name my-cluster         # 指定集群名
#   ./kind-load-images.sh --method docker           # 改用 docker load + docker-image 方式
#   ./kind-load-images.sh --dry-run                 # 只打印将执行的命令
#
# 说明：
#   * 每组镜像各自有独立的 images.txt 和离线包目录，不合并。
#   * 镜像 tag 从各组 images.txt 第 1 列读取，与部署清单的 image: 完全一致，
#     配合 imagePullPolicy: IfNotPresent，导入后不会再尝试拉取公网镜像。
#   * kind 默认 containerd 运行时，镜像导入到节点 k8s.io namespace。
set -euo pipefail

HERE="$(cd "$(dirname "$0")" && pwd)"

# 每组镜像各自有独立的 images.txt 和离线包目录，不合并
declare -A IMG_DIRS=(
  ["lgtm"]="$HERE/images"
  ["mock-services"]="$HERE/../mock-services/images"
)

CLUSTER="kind"
METHOD="archive"
ONLY="lgtm,mock-services"
DRY=0

while [[ $# -gt 0 ]]; do
  case "$1" in
    --name)    CLUSTER="$2"; shift 2 ;;
    --method)  METHOD="$2"; shift 2 ;;
    --only)    ONLY="$2"; shift 2 ;;
    --dry-run) DRY=1; shift ;;
    -h|--help) sed -n '2,20p' "$0"; exit 0 ;;
    *) echo "未知参数: $1" >&2; exit 1 ;;
  esac
done

[[ "$METHOD" == "archive" || "$METHOD" == "docker" ]] || { echo "!! --method 只能是 archive 或 docker" >&2; exit 1; }
for s in ${ONLY//,/ }; do
  [[ -n "${IMG_DIRS[$s]:-}" ]] || { echo "!! --only 含未知镜像组 '$s'（可选：${!IMG_DIRS[*]}）" >&2; exit 1; }
done
command -v kind >/dev/null 2>&1 || { echo "!! 未找到 kind，请先安装 kind 并创建集群" >&2; exit 1; }
kind get clusters | grep -qx "$CLUSTER" || { echo "!! 找不到 kind 集群 '$CLUSTER'（当前集群：$(kind get clusters | tr '\n' ' ')）" >&2; exit 1; }

run() { if [[ $DRY -eq 1 ]]; then echo "+ $*"; else "$@"; fi; }

# Git Bash/MSYS 下 mktemp 返回 /tmp/...，原生 Windows 的 kind.exe 不认识该路径，
# 需要用 cygpath -w 转成 C:\... 形式；Linux/WSL 下原样返回。
to_native_path() {
  if command -v cygpath >/dev/null 2>&1; then cygpath -w "$1"; else printf '%s' "$1"; fi
}

TMP="$(mktemp -d)"
trap 'rm -rf "$TMP"' EXIT

total=0

# 加载一组镜像：$1 = 组名
load_set() {
  local name="$1" img_dir="${IMG_DIRS[$1]}"
  local list_file="$img_dir/images.txt"
  if [[ ! -f "$list_file" ]]; then
    echo "!! 跳过镜像组 [$name]：缺少 $list_file"
    return 0
  fi
  echo
  echo "==== 镜像组 [$name]  $img_dir ===="

  local count=0 img file _rest pkg
  while read -r img file _rest; do
    [[ -z "${img:-}" || "$img" == \#* ]] && continue
    [[ -n "${file:-}" ]] || { echo "!! [$name] images.txt 格式错误：缺少文件名（$img）" >&2; exit 1; }
    pkg="$img_dir/$file"
    [[ -f "$pkg" ]] || { echo "!! [$name] 缺少离线包 $pkg（镜像 $img）" >&2; exit 1; }
    echo "==> [$name][$((++count))] $img  <-  $pkg"

    if [[ "$METHOD" == "archive" ]]; then
      local tar_file="$TMP/${file%.gz}"
      local tar_arg
      tar_arg="$(to_native_path "$tar_file")"
      if [[ $DRY -eq 1 ]]; then
        echo "+ gunzip -c $pkg > $tar_file"
        echo "+ kind load image-archive $tar_arg --name $CLUSTER"
      else
        gunzip -c "$pkg" > "$tar_file"
        kind load image-archive "$tar_arg" --name "$CLUSTER"
      fi
    else
      run docker load -i "$(to_native_path "$pkg")"
      run kind load docker-image "$img" --name "$CLUSTER"
    fi
  done < <(tr -d '\r' < "$list_file")

  total=$((total + count))
  echo "镜像组 [$name] 完成：$count 个镜像"
}

for s in ${ONLY//,/ }; do
  load_set "$s"
done

echo
echo "完成：共加载 $total 个镜像到 kind 集群 '$CLUSTER'"
NODE="$(kind get nodes --name "$CLUSTER" | head -n1)"
echo "核对命令：docker exec $NODE ctr -n k8s.io images ls"
