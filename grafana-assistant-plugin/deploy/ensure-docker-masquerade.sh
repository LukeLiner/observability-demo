#!/bin/bash
# 守护：确保 Docker bridge 网络的 MASQUERADE 规则存在（nft 后端）
# 背景：Docker 26.1.4 的 nat 表规则管理半残，会间歇 flush POSTROUTING 且不重建 MASQUERADE，
#       导致 kind 集群(172.18)/mcp-stack(172.20)/docker0(172.17) 出网中断（DNS EAI_AGAIN / 对话无响应）。
# 本脚本由 systemd timer 每分钟触发，缺则补回，实现 1 分钟内自愈。
set -u

LOGFILE="${LOGFILE:-/var/log/ensure-docker-masquerade.log}"

# 需要保证存在的规则：<子网> <网桥接口>
RULES=(
  "172.18.0.0/16 br-067a8cb7946f"   # kind
  "172.20.0.0/16 br-53f955e85f8b"   # mcp-stack_default
  "172.17.0.0/16 docker0"           # docker0
)

added=0
for entry in "${RULES[@]}"; do
  subnet="${entry%% *}"
  iface="${entry##* }"
  if iptables -t nat -C POSTROUTING -s "$subnet" ! -o "$iface" -j MASQUERADE 2>/dev/null; then
    : # 已存在，跳过
  else
    iptables -t nat -A POSTROUTING -s "$subnet" ! -o "$iface" -j MASQUERADE
    echo "$(date '+%F %T') 补回 MASQUERADE: -s $subnet ! -o $iface" >> "$LOGFILE"
    added=$((added+1))
  fi
done

[ "$added" -gt 0 ] && echo "$(date '+%F %T') 本次补回 $added 条" >> "$LOGFILE"
exit 0
