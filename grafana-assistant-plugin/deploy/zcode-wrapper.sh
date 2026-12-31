#!/bin/sh
# zcode agent-server 启动包装脚本（由 Makefile `zcode-runtime` target 拷贝为运行时目录内的 `zcode`）
#
# 为什么需要这个脚本：
#   zcode 的 node 运行时是 Alpine nodejs v24.14.0 构建（musl，gcc 13.2.1），
#   它动态依赖 libstdc++.so.6 与 libgcc_s.so.1；但官方 grafana/grafana 镜像
#   （Alpine）默认不带这两个库（13.4.0 起连 libgcc_s.so.1 也不再自带），
#   导致 node 启动即报 "Error loading shared library ..."。
#   因此把 musl 版 libstdc++.so.6 / libgcc_s.so.1 与本脚本同目录放置，
#   并用 LD_LIBRARY_PATH 指向它们。
#
# 运行时目录结构（由 Makefile `zcode-runtime` target 组装）：
#   node            node 可执行文件
#   zcode.cjs       ZCode SEA bundle
#   zcode           本脚本
#   libstdc++.so.6  musl 版 C++ 标准库（Alpine libstdc++ 包）
#   libgcc_s.so.1   musl 版 gcc 运行时（Alpine libgcc 包，13.4.0 镜像必需）
#   provider/       provider 配置
# 目录解析不依赖 dirname（Grafana 13 下插件子进程可能没有 PATH，外部命令不可用）
case "$0" in
  */*) DIR="${0%/*}" ;;
  *) DIR="." ;;
esac
export LD_LIBRARY_PATH="$DIR${LD_LIBRARY_PATH:+:$LD_LIBRARY_PATH}"
# 插件后端进程可能没有 PATH（Grafana 13 的受控环境变量），兜底导出。
export PATH="$DIR:/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin${PATH:+:$PATH}"
exec "$DIR/node" "$DIR/zcode.cjs" "$@"
