# ARTEX 一键启动（PowerShell 实现）
#
# 为什么是 .ps1 而不是纯 .bat：本机是中文 Windows（代码页 936/GBK），cmd.exe 按 GBK
# 读批处理，脚本里的中文极易乱码；PowerShell 原生 UTF-8、工具是内置 cmdlet，没这些坑。
# 外层 启动ARTEX.bat 只做一行 ASCII 转发。
#
# 逻辑：PG 没跑就起它（等它真监听）→ ARTEX 没跑就起它（等它真监听）→ 打印地址。
# 默认【不自动打开浏览器】（双击启动就是为了后台跑起来，不想被浏览器打断）；
# 需要自动开就手工执行：powershell -ExecutionPolicy Bypass -File scripts\start-artex.ps1 -Open
param([switch]$Open)
$ErrorActionPreference = 'Continue'
$root = Split-Path -Parent $PSScriptRoot     # 本文件在 scripts\ 下，根目录是上一级
if (-not (Test-Path (Join-Path $root 'artex.exe'))) { $root = 'D:\ARTEX' }

# PostgreSQL 的位置不能写死：不同部署里 pgsql 可能和 art ex.exe 同级，也可能在
# 部署根（ARTEX\ 的上一级）。按「谁里面有 bin\postgres.exe」来自动定位，
# 最后才回退到老的 D:\pgsql。
# 通知推送要走代理：本机在墙内，Telegram 这类渠道直连是断的。
# 从 Windows 系统代理自动读（Clash/V2Ray 开了系统代理就行），转成 Go 认的
# HTTPS_PROXY；Start-Process 启动的 start.bat 会继承这些环境变量。
#
# ARTEX_NOTIFY_ALLOW_LOCAL=1 是配套的：上面的代理是 127.0.0.1，而通知模块默认
# 用 SSRF 守卫拒绝投递到本机地址，不放行就连代理都连不上。
$proxyReg = Get-ItemProperty 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings' -ErrorAction SilentlyContinue
if ($proxyReg -and $proxyReg.ProxyEnable -eq 1 -and $proxyReg.ProxyServer) {
  $p = [string]$proxyReg.ProxyServer
  # ProxyServer 可能是 "127.0.0.1:7897"，也可能是 "http=...;https=..." 这种多协议写法
  if ($p -match 'https=([^;]+)') { $p = $Matches[1] }
  elseif ($p -match 'http=([^;]+)') { $p = $Matches[1] }
  if ($p -notmatch '^[a-z]+://') { $p = "http://$p" }
  $env:HTTPS_PROXY = $p
  $env:HTTP_PROXY  = $p
  $env:ARTEX_NOTIFY_ALLOW_LOCAL = '1'
  Write-Host "  代理: $p（通知推送走它）" -ForegroundColor DarkGray
}

$pgBin = $null
$pgData = $null
foreach ($cand in @((Split-Path -Parent $root), $root, 'D:\')) {
  $p = Join-Path $cand 'pgsql'
  if (Test-Path (Join-Path $p 'bin\postgres.exe')) {
    $pgBin  = Join-Path $p 'bin'
    $pgData = Join-Path $cand 'pgdata'
    break
  }
}
if (-not $pgBin) {
  $pgBin  = 'D:\pgsql\bin'
  $pgData = 'D:\pgdata'
}
$url    = 'http://localhost:8787'

# 监听地址：默认只听回环（127.0.0.1，别的机器访问不到）。
# -LAN 时听 0.0.0.0，同网段设备就能用本机 IP 打开面板。
#
# 为什么默认不开：ARTEX 是渗透平台，面板能建任务、下发命令、看全部资产，
# 暴露到局域网等于把这台机器上的执行能力给同网段所有人。要开是显式动作。
# 监听地址由 ARTEX 自己按 config.json 的 allow_lan 决定（面板「系统配置 → 局域网访问」
# 里改，重启生效）。这里不再传 -addr，避免启动脚本和面板配置各说各话。

# 端口以 ARTEX\config.json 为准（初始化时可能落在非默认端口，被占用时会顺延）。
$pgPort = 15433
$cfgPath = Join-Path $root 'config.json'
if (Test-Path $cfgPath) {
  try {
    $c = Get-Content -LiteralPath $cfgPath -Raw | ConvertFrom-Json
    if ($c.database -and $c.database.port) { $pgPort = [int]$c.database.port }
  } catch { }
}

function Test-Port($port) {
  # 只认「有进程在监听」——比 Test-NetConnection 快且不产生额外连接
  $r = netstat -an | Select-String ":$port\s.*LISTENING"
  return [bool]$r
}
function Wait-Port($port, $seconds, $what) {
  for ($i = 0; $i -lt $seconds; $i++) {
    if (Test-Port $port) { return $true }
    Start-Sleep -Seconds 1
  }
  Write-Host "  [x] $what $seconds 秒内没起来" -ForegroundColor Red
  return $false
}

Write-Host ""
Write-Host "  ARTEX 一键启动" -ForegroundColor White
Write-Host "  --------------------------------------------"

# ── 0. 已运行则切换为「停止」──────────────────────────────────────────────────
# 双击同一个文件既能启动也能停止：省得记两个入口。
# 只停 ARTEX，不动 PostgreSQL —— 数据库停掉会拖慢下次启动（要做崩溃恢复），
# 而且别的工具可能也在用它。
$artexRunning = @(Get-Process artex -ErrorAction SilentlyContinue).Count -gt 0
if ($artexRunning -or (Test-Port 8787)) {
  Write-Host "  ARTEX 正在运行，切换为停止模式" -ForegroundColor Yellow
  Write-Host ""

  # 先停守护循环，再停业务进程。顺序反了的话 start.bat 会把 artex 当崩溃重拉，
  # 你在复制新二进制时会一直有个进程抢着启动。
  $guard = Get-CimInstance Win32_Process -Filter "Name='cmd.exe'" -ErrorAction SilentlyContinue |
    Where-Object { $_.CommandLine -like '*start.bat*' }
  foreach ($g in @($guard)) {
    Write-Host "  [1/2] 停止守护循环 (PID $($g.ProcessId)) ..." -ForegroundColor Cyan
    Stop-Process -Id $g.ProcessId -Force -ErrorAction SilentlyContinue
  }
  if (-not $guard) { Write-Host "  [1/2] 未发现守护循环（可能是直接运行的）" -ForegroundColor DarkGray }

  Get-Process artex -ErrorAction SilentlyContinue | ForEach-Object {
    Write-Host "  [2/2] 停止 artex.exe (PID $($_.Id)) ..." -ForegroundColor Cyan
    Stop-Process -Id $_.Id -Force -ErrorAction SilentlyContinue
  }

  # 等端口真正释放（最多 10 秒），否则紧接着复制二进制会踩到「文件被占用」
  $released = $false
  for ($i = 0; $i -lt 10; $i++) {
    if (-not (Test-Port 8787)) { $released = $true; break }
    Start-Sleep -Seconds 1
  }

  Write-Host ""
  if ($released) {
    Write-Host "  已停止，端口 8787 已释放" -ForegroundColor Green
    Write-Host "  再次双击本文件即可启动" -ForegroundColor DarkGray
  } else {
    Write-Host "  端口 8787 仍被占用，请检查残留进程" -ForegroundColor Red
    netstat -ano | Select-String ":8787\s.*LISTENING"
  }
  Write-Host ""
  Start-Sleep -Seconds 2
  exit 0
}

# ── 1. PostgreSQL ────────────────────────────────────────────────────────────
if (Test-Port $pgPort) {
  Write-Host "  [1/3] PostgreSQL 已在运行" -ForegroundColor DarkGray
} else {
  Write-Host "  [1/3] 启动 PostgreSQL ..." -ForegroundColor Cyan
  # 不要用 pg_ctl start —— Windows 上它会挂死（pg_ctl 去读 postgres 的 stdout 管道等
  # EOF，而 postgres 永不关闭这个管道）。直接后台拉起 postgres.exe，输出重定向到文件。
  if (-not (Get-Process postgres -ErrorAction SilentlyContinue)) {
    Remove-Item "$pgData\postmaster.pid" -Force -ErrorAction SilentlyContinue
  }
  Start-Process -FilePath "$pgBin\postgres.exe" -ArgumentList '-D', $pgData, '-p', $pgPort `
    -RedirectStandardOutput "$pgData\server.log" -RedirectStandardError "$pgData\server.err.log" `
    -WindowStyle Hidden
  # 重启后可能要做崩溃恢复，给足 60 秒
  if (-not (Wait-Port $pgPort 60 'PostgreSQL')) {
    Write-Host "      看日志：$pgData\server.log" -ForegroundColor Yellow
    Read-Host "  按回车退出"
    exit 1
  }
}

# ── 2. ARTEX ─────────────────────────────────────────────────────────────────
$artexRunning = @(Get-Process artex -ErrorAction SilentlyContinue).Count -gt 0
if ($artexRunning -or (Test-Port 8787)) {
  Write-Host "  [2/3] ARTEX 已在运行" -ForegroundColor DarkGray
} else {
  Write-Host "  [2/3] 启动 ARTEX ..." -ForegroundColor Cyan
  # 走官方 start.bat（守护：崩溃自动重拉 + 支持页面一键更新），隐藏窗口后台跑
  # 重定向到文件：-WindowStyle Hidden 会把子进程的 stdout/stderr 丢弃，
  # 导致双击启动的 ARTEX 没有日志可看（只有手动带 -Redirect* 启动时才有）。
  # 这里显式指定两个文件，保证任何启动方式都能回溯。
  $logDir = Join-Path $root 'data'
  if (-not (Test-Path $logDir)) { New-Item -ItemType Directory -Path $logDir -Force | Out-Null }
  # start.bat 里是 `"%BIN%" %*`，参数会原样透传给 artex.exe。
  Start-Process -FilePath (Join-Path $root 'start.bat') `
    -WorkingDirectory $root -WindowStyle Hidden `
    -RedirectStandardOutput (Join-Path $logDir 'artex-out.log') `
    -RedirectStandardError  (Join-Path $logDir 'artex-err.log')
  if (-not (Wait-Port 8787 40 'ARTEX')) {
    Write-Host "      看日志：$root\data\artex-err.log" -ForegroundColor Yellow
    Read-Host "  按回车退出"
    exit 1
  }
}

# ── 3. 浏览器（默认不自动开）──────────────────────────────────────────────────
if ($Open) {
  Write-Host "  [3/3] 打开浏览器 ..." -ForegroundColor Cyan
  Start-Process $url
} else {
  Write-Host "  [3/3] 不自动打开浏览器" -ForegroundColor DarkGray
}

Write-Host "  --------------------------------------------"
Write-Host "  已就绪: $url" -ForegroundColor Green
Write-Host "  局域网访问：面板「系统配置 → 局域网访问」里开开关（重启生效）" -ForegroundColor DarkGray
Write-Host "  要开界面：自己打开上面的地址（或再执行本脚本加 -Open）" -ForegroundColor DarkGray
Write-Host "  停止: 双击「停止ARTEX.bat」" -ForegroundColor DarkGray
Write-Host ""
Start-Sleep -Seconds 2
