<#
.SYNOPSIS
  部署 mock 链路的三个服务：front-service / backend-service / nginx-otel-gw（与 deploy.sh 逻辑一致）
.DESCRIPTION
  前置条件：命名空间 lgtm 已存在（由仓库根目录 deploy.sh 的 00-namespace 创建）
  front-service 经 nginx-otel-gw 调用 backend-service，并把 trace/metric/log 发到 otel-collector
  离线镜像放在 ./images/*.tar.gz，本地已有同名镜像时自动跳过导入
.EXAMPLE
  .\deploy.ps1                 # 导入离线镜像 -> 部署 nginx-otel-gw -> 部署前后端 -> 等待就绪
  .\deploy.ps1 -SkipImages     # 跳过镜像导入（集群节点已有镜像时使用）
  .\deploy.ps1 -SkipGw         # 跳过 nginx-otel-gw（已部署时使用），只部署前后端
  .\deploy.ps1 -DryRun         # 只打印将执行的命令
  .\deploy.ps1 -Timeout 300    # 自定义等待就绪的超时秒数（默认 180）
#>
param(
  [switch]$SkipImages,
  [switch]$SkipGw,
  [switch]$DryRun,
  [int]$Timeout = 180
)

Set-StrictMode -Version Latest
[Console]::OutputEncoding = [Text.Encoding]::UTF8

$Here     = $PSScriptRoot
$Root     = Split-Path $Here -Parent
$NS       = 'lgtm'
$GwDir    = Join-Path $Root 'lgtm/30-nginx-otel-gw'
$MockYaml = Join-Path $Here 'k8s/mock-services.yaml'
$ImgDir   = Join-Path $Here 'images'

function Run {
  # 等价于 bash 的 run()：DryRun 时只打印命令
  param([Parameter(ValueFromRemainingArguments = $true)][string[]]$CmdArgs)
  if ($DryRun) { Write-Host "+ $($CmdArgs -join ' ')"; return 0 }
  $rest = @($CmdArgs | Select-Object -Skip 1)
  & $CmdArgs[0] @rest
  return $LASTEXITCODE
}

function Assert-LastExit([string]$what) {
  if ($LASTEXITCODE -ne 0) {
    Write-Host "!! $what 失败（退出码 $LASTEXITCODE）" -ForegroundColor Red
    exit 1
  }
}

if (-not (Test-Path $MockYaml)) {
  Write-Host "!! 缺少 $MockYaml" -ForegroundColor Red
  exit 1
}
if (-not (Get-Command kubectl -ErrorAction SilentlyContinue)) {
  Write-Host '!! 未找到 kubectl' -ForegroundColor Red
  exit 1
}

# ── 0. 前置检查 ─────────────────────────────────────────────
if (-not $DryRun) {
  & kubectl get ns $NS 2>&1 | Out-Null
  if ($LASTEXITCODE -ne 0) {
    Write-Host "!! 命名空间 $NS 不存在，请先用 Git Bash 执行仓库根目录的 ./deploy.sh --only 00-namespace" -ForegroundColor Red
    exit 1
  }
}

# ── 1. 导入离线镜像 ────────────────────────────────────────
if (-not $SkipImages) {
  if (-not (Get-Command docker -ErrorAction SilentlyContinue)) {
    Write-Host '!! 未找到 docker，无法导入离线镜像；节点已有镜像时可加 -SkipImages' -ForegroundColor Red
    exit 1
  }
  if (-not (Test-Path $ImgDir)) {
    Write-Host "!! 未找到离线镜像目录 $ImgDir，可加 -SkipImages 跳过" -ForegroundColor Red
    exit 1
  }
  # 优先查 images.txt（每行: 镜像名 文件名 大小），没有清单时按文件名还原
  # 文件名是镜像名把 '/'、':' 换成 '_' 的结果：a_b -> a:b，a_b_c -> a/c
  $map = @{}
  $list = Join-Path $ImgDir 'images.txt'
  if (Test-Path $list) {
    Get-Content $list | ForEach-Object {
      $parts = $_.Trim() -split '\s+'
      if ($parts.Count -ge 2) { $map[$parts[1]] = $parts[0] }
    }
  }
  Get-ChildItem -Path $ImgDir -Filter '*.tar.gz' -File | Sort-Object Name | ForEach-Object {
    $img = $map[$_.Name]
    if (-not $img) {
      $b = $_.Name.Substring(0, $_.Name.Length - '.tar.gz'.Length) -split '_'
      if ($b.Count -ge 3) { $img = "$($b[0])/$($b[-1])" } else { $img = "$($b[0]):$($b[-1])" }
    }
    & docker image inspect $img 2>&1 | Out-Null
    if ($LASTEXITCODE -eq 0) {
      Write-Host "== 镜像已存在，跳过导入: $img"
    } else {
      Write-Host "==> 导入镜像 $($_.FullName)"
      [void](Run docker load -i $_.FullName)
      Assert-LastExit "docker load $($_.Name)"
    }
  }
  Write-Host ''
}

# ── 2. nginx-otel-gw（前后端之间的网关）────────────────────
$deploys = @('front-service', 'backend-service')
if (-not $SkipGw) {
  Write-Host '==> 部署 nginx-otel-gw'
  if (-not (Test-Path $GwDir)) {
    Write-Host "!! 缺少目录 $GwDir，可加 -SkipGw 跳过" -ForegroundColor Red
    exit 1
  }
  Get-ChildItem -Path $GwDir -Filter '*.yaml' -File | Sort-Object Name | ForEach-Object {
    if ($_.Name -like 'secret-*') { return }
    [void](Run kubectl apply -f $_.FullName)
    Assert-LastExit "kubectl apply $($_.Name)"
  }
  $deploys += 'nginx-otel-gw'
  Write-Host ''
}

# ── 3. front-service / backend-service ─────────────────────
Write-Host '==> 部署 front-service / backend-service'
[void](Run kubectl apply -f $MockYaml)
Assert-LastExit 'kubectl apply mock-services.yaml'
Write-Host ''

# ── 4. 等待就绪 ─────────────────────────────────────────────
foreach ($d in $deploys) {
  [void](Run kubectl -n $NS rollout status "deploy/$d" --timeout="${Timeout}s")
  Assert-LastExit "rollout status deploy/$d"
}

Write-Host ''
Write-Host "完成。已部署: $($deploys -join ' ')（命名空间 $NS）"
Write-Host '下一步：.\verify-chain.ps1 验证链路'
