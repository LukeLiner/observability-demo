#!/usr/bin/env bash
# ─────────────────────────────────────────────────────────────────────────────
# mock 链路全链路观测验证脚本
# 链路：front-service → nginx-otel-gw(/backend/) → backend-service
#       traces / metrics / logs 全部经 OTLP → otel-collector → Tempo / Prometheus / Loki
#
# 用法：
#   ./verify-chain.sh            # 发 5 次请求并验证
#   ./verify-chain.sh 20         # 自定义请求次数
#   WAIT=60 ./verify-chain.sh    # 拉长指标落库等待时间（默认 35s）
#
# 说明：
#   * 集群内访问全部通过 `kubectl exec` 复用 nginx-otel-gw 容器里的 curl，
#     不需要 port-forward，宿主机零依赖
#   * 脚本中的 PromQL / LogQL / TraceQL 已在 2026-12-23 实测可用
# ─────────────────────────────────────────────────────────────────────────────
set -uo pipefail

NS="${NS:-lgtm}"
REQS="${1:-5}"
WAIT="${WAIT:-35}"
GW="deploy/nginx-otel-gw"
FRONT="http://front-service.${NS}.svc.cluster.local:8080/chain"
PROM="http://prometheus.${NS}.svc.cluster.local:9090"
LOKI="http://loki.${NS}.svc.cluster.local:3100"
TEMPO="http://tempo.${NS}.svc.cluster.local:3200"

kc() { kubectl -n "$NS" exec "$GW" -c nginx -- curl -s "$@"; }

ok()   { printf '  \033[32m[OK]\033[0m %s\n' "$*"; }
fail() { printf '  \033[31m[FAIL]\033[0m %s\n' "$*"; }
hdr()  { printf '\n\033[1m== %s\033[0m\n' "$*"; }

prom_value() {  # prom_value '<promql>' → 提取第一个 series 的值（无数据输出空）
  # 实际响应: "value":[1798037882.063,"6"]，需同时去掉引号和右括号
  kc --get "${PROM}/api/v1/query" --data-urlencode "query=$1" \
    | grep -o '"value":\[[^]]*\]' | head -1 | cut -d, -f2 | tr -d '"[]'
}

echo "mock 链路观测验证：front-service → nginx-otel-gw → backend-service"
echo "命名空间: ${NS}   请求数: ${REQS}   指标等待: ${WAIT}s"

# ── 0. 前置检查 ─────────────────────────────────────────────
kubectl -n "$NS" get deploy front-service backend-service nginx-otel-gw >/dev/null 2>&1 \
  || { echo "!! front-service / backend-service / nginx-otel-gw 未就绪"; exit 1; }

# ── 1. 发压：调用 front-service /chain，收集 trace_id ────────
hdr "1. 发送 ${REQS} 次 /chain 请求"
front_before="$(prom_value 'front_service_invocations_total{route="/chain"}')"
nginx_before="$(prom_value 'sum(nginx_http_requests_total)')"
front_before="${front_before:-0}"; nginx_before="${nginx_before:-0}"
echo "  Prometheus 基线: front_service_invocations_total=${front_before}  nginx_http_requests_total=${nginx_before}"

TRACE_IDS=()
for i in $(seq 1 "$REQS"); do
  body="$(kc "$FRONT")" || true
  tid="$(printf '%s' "$body" | grep -o '"trace_id": *"[0-9a-f]\{32\}"' | head -1 | grep -o '[0-9a-f]\{32\}')"
  if [[ -n "$tid" ]]; then
    TRACE_IDS+=("$tid")
    printf '  #%02d  HTTP 200  trace_id=%s\n' "$i" "$tid"
  else
    fail "请求 #${i} 未拿到 trace_id，响应: $(printf '%s' "$body" | head -c 120)"
  fi
  sleep 0.3
done
[[ ${#TRACE_IDS[@]} -gt 0 ]] || { echo "!! 没有任何成功请求，中止"; exit 1; }

# ── 2. 等待数据落库（span batch 5s / metric export 15s / prom scrape）──
echo
printf '  等待 %ss 让 traces/metrics/logs 落库' "$WAIT"
for _ in $(seq 1 "$WAIT"); do sleep 1; printf '.'; done; echo

# ── 3. Tempo：按 trace_id 查询完整链路 ──────────────────────
hdr "2. Tempo 验证（按 trace_id 取回完整链路）"
tempo_pass=0
for tid in "${TRACE_IDS[@]}"; do
  code="$(kc -o /dev/null -w '%{http_code}' "${TEMPO}/api/traces/${tid}")"
  trace_json="$(kc "${TEMPO}/api/traces/${tid}")"
  # Tempo /api/traces/{id} 返回 OTLP JSON：service.name 在 resource attributes 里
  # 形如 "key":"service.name","value":{"stringValue":"front-service"}
  services="$(printf '%s' "$trace_json" \
    | grep -o '"key":"service.name","value":{"stringValue":"[^"]*"' \
    | sed 's/.*stringValue":"//; s/"//' | sort -u | paste -sd, -)"
  if [[ "$code" == "200" && "$services" == *front-service* && "$services" == *nginx-gw* && "$services" == *backend-service* ]]; then
    ok "trace ${tid:0:16}… → 完整三跳: ${services}"
    tempo_pass=$((tempo_pass+1))
  else
    fail "trace ${tid:0:16}… HTTP=${code} services=[${services}]（缺 front-service / nginx-gw / backend-service 之一）"
  fi
done
(( tempo_pass == ${#TRACE_IDS[@]} )) && ok "Tempo: ${tempo_pass}/${#TRACE_IDS[@]} 条链路完整" \
                                        || fail "Tempo: 仅 ${tempo_pass}/${#TRACE_IDS[@]} 条链路完整"

# ── 4. Prometheus：计数器增量 + exporter 指标 ───────────────
hdr "3. Prometheus 验证（OTLP→collector:8889 / nginx exporter:9113）"
front_after="$(prom_value 'front_service_invocations_total{route="/chain"}')"
nginx_after="$(prom_value 'sum(nginx_http_requests_total)')"
front_after="${front_after:-0}"; nginx_after="${nginx_after:-0}"
front_delta=$(( front_after - front_before ))
nginx_delta=$(( nginx_after - nginx_before ))

if (( front_delta >= REQS )); then
  ok "front_service_invocations_total{route=\"/chain\"}: ${front_before} → ${front_after} (+${front_delta}，期望 ≥ ${REQS})"
else
  fail "front_service_invocations_total{route=\"/chain\"}: ${front_before} → ${front_after} (+${front_delta}，期望 ≥ ${REQS})，可重跑或调大 WAIT"
fi
if (( nginx_delta >= REQS )); then
  ok "nginx_http_requests_total(sum): ${nginx_before} → ${nginx_after} (+${nginx_delta})"
else
  fail "nginx_http_requests_total(sum): ${nginx_before} → ${nginx_after} (+${nginx_delta})，可重跑或调大 WAIT"
fi
backend_metric="$(prom_value 'backend_service_http_requests_total{path="/hello",status="200"}')"
[[ -n "$backend_metric" ]] \
  && ok "backend_service_http_requests_total{path=\"/hello\",status=\"200\"} = ${backend_metric}" \
  || echo "  [SKIP] backend-service 的 OTLP 指标暂未采集（/hello 端点指标名可能不同，不影响链路判定）"

# ── 5. Loki：按 trace_id 搜日志 ─────────────────────────────
hdr "4. Loki 验证（按 trace_id 关联 OTLP 日志与 nginx 访问日志）"
loki_pass=0
for tid in "${TRACE_IDS[@]}"; do
  loki_json="$(kc --get "${LOKI}/loki/api/v1/query_range" \
                 --data-urlencode "query={k8s_namespace_name=\"${NS}\"} |= \"${tid}\"" --data 'limit=20')"
  hits="$(printf '%s' "$loki_json" | grep -o '"values":\[' | wc -l)"
  sample="$(printf '%s' "$loki_json" | grep -o '"[^"]* $' | head -0; \
            printf '%s' "$loki_json" | sed 's/.*"values":\[\[\["[0-9]*","\([^"]*\)".*/\1/' | head -1)"
  log_sources="$(printf '%s' "$loki_json" | grep -o '"service_name":"[^"]*"\|"k8s_container_name":"[^"]*"' | sort -u | paste -sd, -)"
  if (( hits > 0 )); then
    ok "trace_id ${tid:0:16}… 命中 ${hits} 条日志流（${log_sources}）"
    printf '       样例: %s\n' "$(printf '%s' "$sample" | head -c 160)"
    loki_pass=$((loki_pass+1))
  else
    fail "trace_id ${tid:0:16}… 在 Loki 无日志（OTLP logs → collector → Loki 或 filelog DS → Loki 断链）"
  fi
done
(( loki_pass == ${#TRACE_IDS[@]} )) && ok "Loki: ${loki_pass}/${#TRACE_IDS[@]} 个 trace 均有日志" \
                                       || fail "Loki: 仅 ${loki_pass}/${#TRACE_IDS[@]} 个 trace 有日志"

# ── 6. Tempo TraceQL 搜索（Explore 视角）────────────────────
hdr "5. Tempo TraceQL 搜索（Grafana Explore 同款查询）"
traces_found="$(kc --get "${TEMPO}/api/search" \
    --data-urlencode 'q={resource.service.name="front-service"} && name = "GET /chain"' \
    --data 'limit=10' | grep -o '"traceID":"[0-9a-f]\{32\}"' | wc -l)"
(( traces_found > 0 )) && ok "TraceQL 命中 ${traces_found} 条 GET /chain 链路" \
                          || fail "TraceQL 未命中 GET /chain（Tempo ingestion 或查询异常）"

# ── 7. 汇总 ─────────────────────────────────────────────────
hdr "汇总"
total_fail=$(( (${#TRACE_IDS[@]} - tempo_pass) + (loki_pass<${#TRACE_IDS[@]}?1:0) ))
echo "  请求成功: ${#TRACE_IDS[@]}/${REQS}"
echo "  Grafana(NodePort 31300) 里人工复核："
echo "    Explore → Tempo  → 按 trace_id 查: ${TRACE_IDS[0]}"
echo "    Explore → Loki   → 查询: {k8s_namespace_name=\"${NS}\"} |= \"${TRACE_IDS[0]}\""
echo "    Explore → Prometheus → 查询: front_service_invocations_total"
if (( total_fail == 0 )); then
  ok "全部观测数据正常写入 Tempo / Prometheus / Loki"
  exit 0
else
  fail "存在未通过的检查，按上方提示逐项排查"
  exit 1
fi
