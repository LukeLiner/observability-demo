#!/bin/sh
# gcx 只读 MCP 启动包装脚本（stdio）。
#
# 与 stock-mcp wrapper 同理：zcode-runtime 里的 node 是 Alpine(musl) 构建，
# 动态依赖同目录的 libstdc++.so.6，需要用 LD_LIBRARY_PATH 指向本脚本同目录。
#
# 本脚本由 Makefile `gcx-runtime` target 拷贝为 zcode-runtime/gcx-mcp，
# 插件 provisioning 里用 stdio 类型指向它：
#   mcpServers:
#     - name: gcx
#       type: stdio
#       command: /var/lib/grafana/zcode/gcx-mcp
# 目录解析不依赖 dirname（Grafana 13 下插件子进程可能没有 PATH，外部命令不可用）
case "$0" in
  */*) DIR="${0%/*}" ;;
  *) DIR="." ;;
esac
export LD_LIBRARY_PATH="$DIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
# zcode 的 MCP stdio 子进程按白名单继承环境变量，PATH 不在其中；gcx 的子命令
# 与 node 都可能需要 PATH，这里兜底导出。
export PATH="$DIR:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin${PATH:+:$PATH}"
exec "$DIR/node" "$DIR/gcx-mcp.cjs" "$@"
