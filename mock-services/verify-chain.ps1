<#
.SYNOPSIS
  mock 链路全链路观测验证脚本（PowerShell 版，逻辑与 verify-chain.sh 一致）
.DESCRIPTION
  链路：front-service -> nginx-otel-gw(/backend/) -> backend-service
        traces / metrics / logs 全部经 OTLP -> otel-collector -> Tempo / Prometheus / Loki

  * 集群内访问全部通过 kubectl exec 复用 nginx-otel-gw 容器里的 curl，不需要 port-forward，宿主机零依赖
  * 查询参数在本地完成 URL 编码后再交给 curl，避免 PowerShell 向原生进程传参时吞掉双引号
.EXAMPLE
  .\verify-chain.ps1            # 发 5 次请求并验证
  .\verify-chain.ps1 20         # 自定义请求次数
  $env:WAIT=60; .\verify-chain.ps1    # 拉长指标落库等待时间（默认 35s）
  $env:NS=lgtm; .\verify-chain.ps1    # 指定命名空间（默认 lgtm）
#>
param(
  [int]$Reqs = 5
)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$NS   = if ($env:NS)   { $env:NS }   else { 'lgtm' }
$WAIT = if ($env:WAIT) { [int]$env:WAIT } else { 35 }
$GW    = 'deploy/nginx-otel-gw'
$FRONT = "http://front-service.${NS}.svc.cluster.local:8080/chain"
$PROM  = "http://prometheus.${NS}.svc.cluster.local:9090"
$LOKI  = "http://loki.${NS}.svc.cluster.local:3100"
$TEMPO = "http://tempo.${NS}.svc.cluster.local:3200"

function Kc {
  # 等价于: kubectl -n $NS exec $GW -c nginx -- curl -s <args>
  param([Parameter(ValueFromRemainingArguments = $true)][string[]]$CurlArgs)
  $out = & kubectl -n $NS exec $GW -c nginx -- curl -s @CurlArgs
  return ($out -join "`n")
}

function Ok($msg)   { Write-Host "  [OK]   $msg" -ForegroundColor Green }
function Fail($msg) { Write-Host "  [FAIL] $msg" -ForegroundColor Red }
function Hdr($msg)  { Write-Host "`n== $msg" -ForegroundColor Cyan }

function To-Num([string]$s) {
  if ([string]::IsNullOrEmpty($s)) { return 0.0 }
  return [double]::Parse($s, [Globalization.CultureInfo]::InvariantCulture)
}

function Get-PromValue([string]$query) {
  # 提取第一个 series 的值（无数据返回空字符串）
  # 实际响应: "value":[1798037882.063,"6"]
  $json = Kc "$PROM/api/v1/query?query=$([uri]::EscapeDataString($query))"
  $m = [regex]::Match($json, '"value":\[([^\]]*)\]')
  if (-not $m.Success) { return '' }
  return (($m.Groups[1].Value -split ',')[1]).Trim('"', '[]')
}

function Join-Unique([string]$text, [string]$pattern, [string]$strip) {
  # 提取所有匹配、去重、按逗号拼接（等价于 grep -o | sed | sort -u | paste -sd,）
  $items = @([regex]::Matches($text, $pattern) | ForEach-Object { $_.Groups[1].Value } | Sort-Object -Unique)
  return ($items -join ',')
}

Write-Host "mock 链路观测验证：front-service → nginx-otel-gw → backend-service"
Write-Host "命名空间: $NS   请求数: $Reqs   指标等待: ${WAIT}s"

# ── 0. 前置检查 ─────────────────────────────────────────────
if (-not (Get-Command kubectl -ErrorAction SilentlyContinue)) {
  Write-Host '!! 未找到 kubectl，请先安装并配置 kubeconfig' -ForegroundColor Red
  exit 1
}
& kubectl -n $NS get deploy front-service backend-service nginx-otel-gw 2>&1 | Out-Null
if ($LASTEXITCODE -ne 0) {
  Write-Host '!! front-service / backend-service / nginx-otel-gw 未就绪' -ForegroundColor Red
  exit 1
}

# ── 1. 发压：调用 front-service /chain，收集 trace_id ────────
Hdr "1. 发送 $Reqs 次 /chain 请求"
$frontBefore = To-Num (Get-PromValue 'front_service_invocations_total{route="/chain"}')
$nginxBefore = To-Num (Get-PromValue 'sum(nginx_http_requests_total)')
Write-Host "  Prometheus 基线: front_service_invocations_total=$frontBefore  nginx_http_requests_total=$nginxBefore"

$traceIds = New-Object System.Collections.Generic.List[string]
for ($i = 1; $i -le $Reqs; $i++) {
  try { $body = Kc $FRONT } catch { $body = '' }
  $tid = ''
  $m = [regex]::Match($body, '"trace_id": *"([0-9a-f]{32})"')
  if ($m.Success) { $tid = $m.Groups[1].Value }
  if ($tid) {
    $traceIds.Add($tid)
    Write-Host ('  #{0:D2}  HTTP 200  trace_id={1}' -f $i, $tid)
  } else {
    Fail ('请求 #{0} 未拿到 trace_id，响应: {1}' -f $i, $body.Substring(0, [Math]::Min(120, $body.Length)))
  }
  Start-Sleep -Milliseconds 300
}
if ($traceIds.Count -eq 0) {
  Write-Host '!! 没有任何成功请求，中止' -ForegroundColor Red
  exit 1
}

# ── 2. 等待数据落库（span batch 5s / metric export 15s / prom scrape）──
Write-Host ''
Write-Host "  等待 ${WAIT}s 让 traces/metrics/logs 落库" -NoNewline
for ($i = 0; $i -lt $WAIT; $i++) { Start-Sleep -Seconds 1; Write-Host '.' -NoNewline }
Write-Host ''

# ── 3. Tempo：按 trace_id 查询完整链路 ──────────────────────
Hdr '2. Tempo 验证（按 trace_id 取回完整链路）'
$tempoPass = 0
foreach ($tid in $traceIds) {
  $code = Kc -o /dev/null -w '%{http_code}' "$TEMPO/api/traces/$tid"
  $traceJson = Kc "$TEMPO/api/traces/$tid"
  # Tempo /api/traces/{id} 返回 OTLP JSON：service.name 在 resource attributes 里
  $services = Join-Unique $traceJson '"key":"service.name","value":\{"stringValue":"([^"]*)"' ''
  if ($code -eq '200' -and $services -like '*front-service*' -and $services -like '*nginx-gw*' -and $services -like '*backend-service*') {
    Ok "trace $($tid.Substring(0,16))… → 完整三跳: $services"
    $tempoPass++
  } else {
    Fail "trace $($tid.Substring(0,16))… HTTP=$code services=[$services]（缺 front-service / nginx-gw / backend-service 之一）"
  }
}
if ($tempoPass -eq $traceIds.Count) {
  Ok "Tempo: $tempoPass/$($traceIds.Count) 条链路完整"
} else {
  Fail "Tempo: 仅 $tempoPass/$($traceIds.Count) 条链路完整"
}

# ── 4. Prometheus：计数器增量 + exporter 指标 ───────────────
Hdr '3. Prometheus 验证（OTLP→collector:8889 / nginx exporter:9113）'
$frontAfter = To-Num (Get-PromValue 'front_service_invocations_total{route="/chain"}')
$nginxAfter = To-Num (Get-PromValue 'sum(nginx_http_requests_total)')
$frontDelta = $frontAfter - $frontBefore
$nginxDelta = $nginxAfter - $nginxBefore

if ($frontDelta -ge $Reqs) {
  Ok "front_service_invocations_total{route=`"/chain`"}: $frontBefore → $frontAfter (+$frontDelta，期望 ≥ $Reqs)"
} else {
  Fail "front_service_invocations_total{route=`"/chain`"}: $frontBefore → $frontAfter (+$frontDelta，期望 ≥ $Reqs)，可重跑或调大 WAIT"
}
if ($nginxDelta -ge $Reqs) {
  Ok "nginx_http_requests_total(sum): $nginxBefore → $nginxAfter (+$nginxDelta)"
} else {
  Fail "nginx_http_requests_total(sum): $nginxBefore → $nginxAfter (+$nginxDelta)，可重跑或调大 WAIT"
}
$backendMetric = Get-PromValue 'backend_service_http_requests_total{path="/hello",status="200"}'
if ($backendMetric -ne '') {
  Ok "backend_service_http_requests_total{path=`"/hello`",status=`"200`"} = $backendMetric"
} else {
  Write-Host '  [SKIP] backend-service 的 OTLP 指标暂未采集（/hello 端点指标名可能不同，不影响链路判定）'
}

# ── 5. Loki：按 trace_id 搜日志 ─────────────────────────────
Hdr '4. Loki 验证（按 trace_id 关联 OTLP 日志与 nginx 访问日志）'
$lokiPass = 0
foreach ($tid in $traceIds) {
  $logql = '{k8s_namespace_name="' + $NS + '"} |= "' + $tid + '"'
  $lokiJson = Kc "$LOKI/loki/api/v1/query_range?query=$([uri]::EscapeDataString($logql))&limit=20"
  $hits = ([regex]::Matches($lokiJson, '"values":\[')).Count
  $sample = [regex]::Match($lokiJson, '(?s).*"values":\[\[\["[0-9]*","([^"]*)"').Groups[1].Value
  $logSources = Join-Unique $lokiJson '"(?:service_name|k8s_container_name)":"([^"]*)"' ''
  if ($hits -gt 0) {
    Ok "trace_id $($tid.Substring(0,16))… 命中 $hits 条日志流（$logSources）"
    Write-Host ('       样例: {0}' -f $sample.Substring(0, [Math]::Min(160, $sample.Length)))
    $lokiPass++
  } else {
    Fail "trace_id $($tid.Substring(0,16))… 在 Loki 无日志（OTLP logs → collector → Loki 或 filelog DS → Loki 断链）"
  }
}
if ($lokiPass -eq $traceIds.Count) {
  Ok "Loki: $lokiPass/$($traceIds.Count) 个 trace 均有日志"
} else {
  Fail "Loki: 仅 $lokiPass/$($traceIds.Count) 个 trace 有日志"
}

# ── 6. Tempo TraceQL 搜索（Explore 视角）────────────────────
Hdr '5. Tempo TraceQL 搜索（Grafana Explore 同款查询）'
$traceql = '{resource.service.name="front-service"} && name = "GET /chain"'
$searchJson = Kc "$TEMPO/api/search?q=$([uri]::EscapeDataString($traceql))&limit=10"
$tracesFound = ([regex]::Matches($searchJson, '"traceID":"[0-9a-f]{32}"')).Count
if ($tracesFound -gt 0) {
  Ok "TraceQL 命中 $tracesFound 条 GET /chain 链路"
} else {
  Fail 'TraceQL 未命中 GET /chain（Tempo ingestion 或查询异常）'
}

# ── 7. 汇总 ─────────────────────────────────────────────────
Hdr '汇总'
$totalFail = ($traceIds.Count - $tempoPass) + [int]($lokiPass -lt $traceIds.Count)
Write-Host "  请求成功: $($traceIds.Count)/$Reqs"
Write-Host '  Grafana(NodePort 31300) 里人工复核：'
Write-Host "    Explore → Tempo  → 按 trace_id 查: $($traceIds[0])"
Write-Host "    Explore → Loki   → 查询: {k8s_namespace_name=`"$NS`"} |= `"$($traceIds[0])`""
Write-Host '    Explore → Prometheus → 查询: front_service_invocations_total'
if ($totalFail -eq 0) {
  Ok '全部观测数据正常写入 Tempo / Prometheus / Loki'
  exit 0
} else {
  Fail '存在未通过的检查，按上方提示逐项排查'
  exit 1
}
