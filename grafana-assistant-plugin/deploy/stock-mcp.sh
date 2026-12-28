#!/bin/sh
# A 股行情 MCP 启动包装脚本（stdio）。
#
# 与 zcode wrapper 同理：zcode-runtime 里的 node 是 Alpine(musl) 构建，
# 动态依赖同目录的 libstdc++.so.6；直接 exec node 会报
#   "Error loading shared library libstdc++.so.6"
# 所以用 LD_LIBRARY_PATH 指向本脚本同目录。
#
# 本脚本由 Makefile `zcode-runtime` target 拷贝为 zcode-runtime/stock-mcp，
# 插件 provisioning 里用 stdio 类型指向它：
#   mcpServers:
#     - name: stock
#       type: stdio
#       command: /var/lib/grafana/zcode/stock-mcp
DIR="$(cd "$(dirname "$0")" && pwd)"
export LD_LIBRARY_PATH="$DIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
exec "$DIR/node" "$DIR/stock-mcp.cjs" "$@"
