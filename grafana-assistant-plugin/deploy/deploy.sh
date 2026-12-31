#!/usr/bin/env bash
# 单副本 Grafana，/var/lib/grafana 位于 PVC。先创建 Secret，详见 INTEGRATION.md。
set -euo pipefail
# Git Bash must pass Linux paths through to kubectl unchanged.
export MSYS_NO_PATHCONV=1
NS="${NS:-lgtm}"
PLUGIN_ID="zicode-grafana-assistant-app"
EXE=gpx_zicode_grafana_assistant_app_linux_amd64
cd "$(dirname "$0")/.."
if [[ "${PREBUILT:-0}" != 1 ]]; then
  make build
  make zcode-runtime gcx-runtime
fi
for f in dist/{plugin.json,module.js,"$EXE"} zcode-runtime/{node,zcode,zcode.cjs,provider/zcode-builtin.json,libstdc++.so.6,libgcc_s.so.1,gcx,gcx-mcp,gcx-mcp.cjs}; do
  [[ -s "$f" ]] || { echo "缺少 $f" >&2; exit 1; }
done
# 使用目标集群已有的凭据，避免把源集群的令牌带到其他 Grafana。
kubectl -n "$NS" get secret mcp-grafana-credentials -o name
kubectl -n "$NS" get deployment grafana -o name
sed "s/^  namespace: lgtm$/  namespace: $NS/" deploy/01-plugin-provisioning.yaml | kubectl -n "$NS" apply -f -
kubectl -n "$NS" patch deployment grafana --patch-file deploy/02-grafana-deployment-patch.yaml
kubectl -n "$NS" rollout status deployment/grafana --timeout=180s

# 在同一个 PVC 上暂存，避免直接覆写仍在运行的可执行文件。
remote() { kubectl -n "$NS" exec -i deployment/grafana -c grafana -- "$@"; }
stage="$(remote mktemp -d /var/lib/grafana/.assistant-XXXXXXXX)"
tar -cf - dist zcode-runtime/{node,zcode,zcode.cjs,provider,libstdc++.so.6,libgcc_s.so.1,gcx,gcx-mcp,gcx-mcp.cjs} | remote tar xf - -C "$stage"
remote sh -eu -c '
  stage=$1
  plugin=/var/lib/grafana/plugins/$2
  runtime=/var/lib/grafana/zcode
  chmod +x "$stage/dist/$3" "$stage"/zcode-runtime/node "$stage"/zcode-runtime/zcode "$stage"/zcode-runtime/gcx "$stage"/zcode-runtime/gcx-mcp
  mkdir -p "$plugin" "$runtime/provider"
  mkdir -p "$plugin/img"
  cp -R "$stage/dist/img/." "$plugin/img/"
  for f in "$stage"/dist/*; do
    if [ -f "$f" ]; then mv -f "$f" "$plugin/"; fi
  done
  cp -R "$stage/zcode-runtime/provider/." "$runtime/provider/"
  for f in node zcode zcode.cjs libstdc++.so.6 libgcc_s.so.1 gcx gcx-mcp gcx-mcp.cjs; do
    mv -f "$stage/zcode-runtime/$f" "$runtime/$f"
  done
  case "$stage" in /var/lib/grafana/.assistant-????????) rm -rf "$stage" ;; esac
  echo "插件和运行时已安装到 $plugin 和 $runtime"
' sh "$stage" "$PLUGIN_ID" "$EXE"
kubectl -n "$NS" rollout restart deployment/grafana
kubectl -n "$NS" rollout status deployment/grafana --timeout=180s
