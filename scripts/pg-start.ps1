# 启动本机自带的 PostgreSQL（只监听 127.0.0.1）。
#
# 为什么不用 pg_ctl start：Windows 上它会挂死 —— pg_ctl 去读 postgres 的
# stdout 管道等 EOF，而 postgres 是常驻进程永不关闭这个管道。直接后台拉起
# postgres.exe + 重定向到文件，才是这台机器上能用的方式（start-artex.ps1
# 也是这么做的，两处保持一致）。
#
# 状态判断用 TCP 探活，不用 pg_isready（后者在启动窗口期会返回非 0，
# 容易误判成"没起来"）。

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot

# pgsql / pgdata 可能和 artex.exe 同级，也可能在部署根，自动定位
$pgBin = $null
$pgData = $null
foreach ($cand in @($root, (Split-Path -Parent $root))) {
  $p = Join-Path $cand 'pgsql'
  if (Test-Path (Join-Path $p 'bin\postgres.exe')) {
    $pgBin  = Join-Path $p 'bin'
    $pgData = Join-Path $cand 'pgdata'
    break
  }
}
if (-not $pgBin) {
  Write-Host '  [pg] 找不到 pgsql\bin\postgres.exe，无法启动数据库。' -ForegroundColor Red
  exit 1
}
if (-not (Test-Path (Join-Path $pgData 'PG_VERSION'))) {
  Write-Host "  [pg] 找不到数据目录 $pgData\PG_VERSION，集群未初始化。" -ForegroundColor Red
  exit 1
}

# 端口以 config.json 为准
$pgPort = 15433
$cfgPath = Join-Path $root 'config.json'
if (Test-Path $cfgPath) {
  try {
    $c = Get-Content -LiteralPath $cfgPath -Raw | ConvertFrom-Json
    if ($c.database -and $c.database.port) { $pgPort = [int]$c.database.port }
  } catch { }
}

function Test-Port([int]$port) {
  $client = New-Object System.Net.Sockets.TcpClient
  try {
    $iar = $client.BeginConnect('127.0.0.1', $port, $null, $null)
    if (-not $iar.AsyncWaitHandle.WaitOne(800)) { return $false }
    $client.EndConnect($iar)
    return $true
  } catch {
    return $false
  } finally {
    $client.Close()
  }
}

if (Test-Port $pgPort) {
  Write-Host "  [pg] 已在运行（127.0.0.1:$pgPort）" -ForegroundColor Green
  exit 0
}

# 上次被强杀可能留下 postmaster.pid，不清掉 postgres 会拒绝启动
if (-not (Get-Process postgres -ErrorAction SilentlyContinue)) {
  Remove-Item (Join-Path $pgData 'postmaster.pid') -Force -ErrorAction SilentlyContinue
}

$outLog = Join-Path $pgData 'server.log'
$errLog = Join-Path $pgData 'server.err.log'

Write-Host "  [pg] 启动 PostgreSQL（端口 $pgPort）..." -ForegroundColor Cyan
Start-Process -FilePath (Join-Path $pgBin 'postgres.exe') `
  -ArgumentList @('-D', $pgData, '-p', $pgPort) `
  -RedirectStandardOutput $outLog -RedirectStandardError $errLog `
  -WindowStyle Hidden

# 崩溃恢复可能要几十秒，给 60 秒
$ok = $false
for ($i = 0; $i -lt 120; $i++) {
  if (Test-Port $pgPort) { $ok = $true; break }
  Start-Sleep -Milliseconds 500
}
if (-not $ok) {
  Write-Host "  [pg] 启动超时（60 秒），看日志：$outLog" -ForegroundColor Red
  exit 1
}
Write-Host "  [pg] 已启动（127.0.0.1:$pgPort）" -ForegroundColor Green
exit 0
