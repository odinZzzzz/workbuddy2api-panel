$ErrorActionPreference = 'Continue'
# PC 侧 mui-bridge 常驻包装：只在本机 18094 没响应时拉起 node。
# 为什么先探活：Windows 上 Get-NetTCPConnection 对这个 socket 报不出 LISTENING 行
# （同 dsh-gateway 的坑），按端口枚举判断会重复启动 -> EADDRINUSE 死循环。
# token 从 ~/.dsh/mui-bridge.token 读（不进仓库、不写死在脚本里）。
$base = $PSScriptRoot
$bridge = Join-Path $base 'mui-bridge.mjs'
$log = Join-Path $base 'mui-bridge.log'
$tokFile = Join-Path $env:USERPROFILE '.dsh\mui-bridge.token'

function W($s) {
  Add-Content -LiteralPath $log -Value "$(Get-Date -Format 'yyyy-MM-dd HH:mm:ss') $s" -Encoding UTF8
}

if (-not (Test-Path -LiteralPath $tokFile)) { W "MISSING_TOKEN $tokFile"; exit 1 }
$token = (Get-Content -LiteralPath $tokFile -Raw).Trim()
if ($token -eq '') { W 'EMPTY_TOKEN'; exit 1 }
$env:MUI_BRIDGE_TOKEN = $token
[Console]::OutputEncoding = [Text.UTF8Encoding]::new($false)
$OutputEncoding = [Text.UTF8Encoding]::new($false)

function Bridge-Up {
  try {
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:18094/health' -Method POST `
      -Body '{}' -ContentType 'application/json' `
      -Headers @{ 'X-MUI-Token' = $token } -UseBasicParsing -TimeoutSec 4
    return ($r.StatusCode -eq 200)
  } catch { return $false }
}

W "runner start pid=$PID bridge=$bridge"
while ($true) {
  if (Bridge-Up) {
    # 已有实例在跑（可能是本 runner 上一轮拉起，或另一个任务），不重复启动。
    Start-Sleep -Seconds 10
    continue
  }
  W 'bridge down, starting node'
  try {
    & node $bridge 2>&1 | ForEach-Object { W ("node: " + $_) }
  } catch {
    W "node error: $($_.Exception.Message)"
  }
  W 'node exited, recheck in 3s'
  Start-Sleep -Seconds 3
}
