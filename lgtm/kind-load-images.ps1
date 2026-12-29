# 把离线镜像包（*.tar.gz）加载到 kind 集群。默认依次加载两组镜像，两组目录互不合并：
#   lgtm/images         -> lgtm/images/images.txt
#   mock-services/images -> mock-services/images/images.txt
# Windows PowerShell 版本；若已在 WSL2 / Git Bash 中，直接用 kind-load-images.sh。
#
# 用法（在本目录 lgtm/ 下执行）：
#   .\kind-load-images.ps1                       # 加载 lgtm + mock-services 两组
#   .\kind-load-images.ps1 -Only lgtm            # 只加载其中一组（lgtm / mock-services）
#   .\kind-load-images.ps1 -Only lgtm,mock-services
#   .\kind-load-images.ps1 -ClusterName my-cluster
#   .\kind-load-images.ps1 -Method docker
#   .\kind-load-images.ps1 -DryRun
param(
  [string]$ClusterName = "kind",
  [ValidateSet("archive", "docker")][string]$Method = "archive",
  [string[]]$Only = @("lgtm", "mock-services"),
  [switch]$DryRun
)
$ErrorActionPreference = "Stop"
$ScriptDir = $PSScriptRoot

# 每组镜像各自有独立的 images.txt 和离线包目录，不合并
$AllSources = [ordered]@{
  "lgtm"          = Join-Path $ScriptDir "images"
  "mock-services" = Join-Path $ScriptDir "..\mock-services\images"
}
foreach ($s in $Only) {
  if (-not $AllSources.Contains($s)) { throw "未知镜像组 '$s'（可选：$($AllSources.Keys -join ', ')）" }
}

if (-not (Get-Command kind -ErrorAction SilentlyContinue)) { throw "未找到 kind，请先安装 kind 并创建集群" }
$clusters = @(kind get clusters)
if ($clusters -notcontains $ClusterName) { throw "找不到 kind 集群 '$ClusterName'（当前：$($clusters -join ', ')）" }

function Invoke-Step([string]$Cmd, [string[]]$Args) {
  if ($DryRun) { Write-Host "+ $Cmd $($Args -join ' ')" }
  else { & $Cmd @Args; if ($LASTEXITCODE -ne 0) { throw "$Cmd 执行失败（退出码 $LASTEXITCODE）" } }
}

$tmp = Join-Path ([IO.Path]::GetTempPath()) ("kind-load-" + [guid]::NewGuid().ToString("N"))
New-Item -ItemType Directory -Path $tmp | Out-Null
$total = 0
try {
  foreach ($name in $Only) {
    $imgDir = $AllSources[$name]
    $listFile = Join-Path $imgDir "images.txt"
    if (-not (Test-Path $listFile)) {
      Write-Host "!! 跳过镜像组 [$name]：缺少 $listFile" 
      continue
    }

    Write-Host ""
    Write-Host "==== 镜像组 [$name]  $imgDir ===="
    $count = 0
    Get-Content $listFile | Where-Object { $_ -and -not $_.TrimStart().StartsWith("#") } | ForEach-Object {
      $cols = $_ -split '\s+'
      $img, $file = $cols[0], $cols[1]
      if (-not $img -or -not $file) { return }
      $pkg = Join-Path $imgDir $file
      if (-not (Test-Path $pkg)) { throw "[$name] 缺少离线包 $pkg（镜像 $img）" }
      $count++
      $total++
      Write-Host "==> [$name][$count] $img  <-  $pkg"

      if ($Method -eq "archive") {
        $tar = Join-Path $tmp ($file -replace '\.gz$', '')
        if (-not $DryRun) {
          # 用 .NET GZipStream 解压，无需外部 gzip
          $src = [IO.File]::OpenRead((Resolve-Path $pkg).Path)
          $gz = [IO.Compression.GZipStream]::new($src, [IO.Compression.CompressionMode]::Decompress)
          $dst = [IO.File]::Create($tar)
          try { $gz.CopyTo($dst) } finally { $dst.Dispose(); $gz.Dispose(); $src.Dispose() }
        }
        Invoke-Step "kind" @("load", "image-archive", $tar, "--name", $ClusterName)
      } else {
        Invoke-Step "docker" @("load", "-i", $pkg)
        Invoke-Step "kind" @("load", "docker-image", $img, "--name", $ClusterName)
      }
    }
    Write-Host "镜像组 [$name] 完成：$count 个镜像"
  }
} finally {
  Remove-Item -Recurse -Force $tmp -ErrorAction SilentlyContinue
}

$node = (@(kind get nodes --name $ClusterName))[0]
Write-Host ""
Write-Host "完成：共加载 $total 个镜像到 kind 集群 '$ClusterName'"
Write-Host "核对命令：docker exec $node ctr -n k8s.io images ls"
