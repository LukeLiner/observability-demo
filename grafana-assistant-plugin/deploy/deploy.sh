#!/usr/bin/env bash
# 规范化部署脚本：构建插件 + 组装 zcode 运行时 + apply 清单 + 拷贝到 Grafana PVC + 重启。
#
# 用法：
#   NS=lgtm ./deploy/deploy.sh
#   ZCODE_DIST=/path/to/zcode-dist ./deploy/deploy.sh   # 覆盖 ZCode 构建产物目录
#
# 前置：
#   - 本机 kubectl 能访问目标 KIND 集群
#   - ZCODE_DIST 目录下存在 node / zcode.cjs / provider/（ZCode 上游构建产物）
set -euo pipefail

NS="${NS:-lgtm}"
PLUGIN_ID="zicode-grafana-assistant-app"
SCRIPT_DIR="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
ROOT_DIR="$(cd "$SCRIPT_DIR/.." && pwd)"

echo "==> [1/6] 构建插件（frontend + backend）"
make -C "$ROOT_DIR" build

echo "==> [2/6] 组装 zcode 运行时（含 libstdc++.so.6 补丁 + LD_LIBRARY_PATH wrapper）"
make -C "$ROOT_DIR" zcode-runtime

echo "==> [3/6] apply 部署清单"
kubectl -n "$NS" apply -f "$ROOT_DIR/deploy/00-mcp-grafana-credentials.yaml"
kubectl -n "$NS" apply -f "$ROOT_DIR/deploy/01-plugin-provisioning.yaml"
kubectl -n "$NS" patch deployment grafana --patch-file "$ROOT_DIR/deploy/02-grafana-deployment-patch.yaml"

echo "==> [4/6] 等待 grafana pod 就绪"
kubectl -n "$NS" rollout status deployment/grafana --timeout=120s
POD="$(kubectl -n "$NS" get pod -l app=grafana -o jsonpath='{.items[0].metadata.name}')"
echo "    pod=$POD"

echo "==> [5/6] 拷贝插件 + zcode 运行时到 PVC"
kubectl -n "$NS" exec "$POD" -c grafana -- mkdir -p "/var/lib/grafana/plugins/$PLUGIN_ID" "/var/lib/grafana/zcode"
tar -C "$ROOT_DIR/dist" -cf - . | kubectl -n "$NS" exec -i "$POD" -c grafana -- tar xf - -C "/var/lib/grafana/plugins/$PLUGIN_ID"
tar -C "$ROOT_DIR/zcode-runtime" -cf - . | kubectl -n "$NS" exec -i "$POD" -c grafana -- tar xf - -C "/var/lib/grafana/zcode"

echo "==> [6/6] 重启 grafana 使插件与运行时生效"
kubectl -n "$NS" rollout restart deployment/grafana
kubectl -n "$NS" rollout status deployment/grafana --timeout=120s

echo "==> 部署完成。验证："
echo "    kubectl -n $NS logs deploy/grafana -c grafana | grep -i zicode"
