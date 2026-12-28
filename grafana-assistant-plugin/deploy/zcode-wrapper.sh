#!/bin/sh
# zcode agent-server 启动包装脚本（由 Makefile `zcode-runtime` target 拷贝为运行时目录内的 `zcode`）
#
# 为什么需要这个脚本：
#   zcode 的 node 运行时是 Alpine nodejs v24.14.0 构建（musl，gcc 13.2.1），
#   它动态依赖 libstdc++.so.6；但官方 grafana/grafana 镜像（Alpine）默认不带该库，
#   导致 node 启动即报 "Error loading shared library libstdc++.so.6"。
#   因此把 musl 版 libstdc++.so.6 与本脚本同目录放置，并用 LD_LIBRARY_PATH 指向它。
#
# 运行时目录结构（由 Makefile `zcode-runtime` target 组装）：
#   node            node 可执行文件
#   zcode.cjs       ZCode SEA bundle
#   zcode           本脚本
#   libstdc++.so.6  musl 版 C++ 标准库（Alpine libstdc++ 包）
#   provider/       provider 配置
DIR="$(cd "$(dirname "$0")" && pwd)"
export LD_LIBRARY_PATH="$DIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
exec "$DIR/node" "$DIR/zcode.cjs" "$@"
