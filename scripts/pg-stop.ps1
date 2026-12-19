# 停止本机自带的 PostgreSQL。
#
# pg_ctl stop 在这里能用（postgres 退出后管道会关，不会像 start 那样挂死），
# 但为稳妥用 Start-Process 起 pg_ctl 并等它结束，避免继承 stdout。

$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot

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
  Write-Host '  [pg] 找不到 pgsql\bin\postgres.exe。' -ForegroundColor Red
  exit 1
}
if (-not (Test-Path (Join-Path $pgData 'PG_VERSION'))) {
  Write-Host "  [pg] 找不到数据目录 $pgData，没什么可停的。" -ForegroundColor Yellow
  exit 0
}

if (-not (Get-Process postgres -ErrorAction SilentlyContinue)) {
  Write-Host '  [pg] PostgreSQL 没在运行' -ForegroundColor Yellow
  Remove-Item (Join-Path $pgData 'postmaster.pid') -Force -ErrorAction SilentlyContinue
  exit 0
}

Write-Host '  [pg] 停止 PostgreSQL...' -ForegroundColor Cyan
$proc = Start-Process -FilePath (Join-Path $pgBin 'pg_ctl.exe') `
  -ArgumentList @('-D', $pgData, 'stop', '-m', 'fast') `
  -WindowStyle Hidden -PassThru
$proc | Wait-Process -Timeout 60 -ErrorAction SilentlyContinue

if (Get-Process postgres -ErrorAction SilentlyContinue) {
  Write-Host '  [pg] fast 停不下来，强制结束进程...' -ForegroundColor Yellow
  Get-Process postgres -ErrorAction SilentlyContinue | Stop-Process -Force -ErrorAction SilentlyContinue
  Start-Sleep -Seconds 2
}

if (Get-Process postgres -ErrorAction SilentlyContinue) {
  Write-Host '  [pg] 停止失败，还有 postgres 进程活着' -ForegroundColor Red
  exit 1
}
Remove-Item (Join-Path $pgData 'postmaster.pid') -Force -ErrorAction SilentlyContinue
Write-Host '  [pg] 已停止' -ForegroundColor Green
exit 0
