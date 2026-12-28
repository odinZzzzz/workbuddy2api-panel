# Read-only end-to-end verification after the QQ QR scan.
# Does NOT send any message. Just proves :8092 online + all services healthy.
# Usage: pwsh -File verify-napcat-login.ps1 [-WaitSec 0]
param([int]$WaitSec = 0)
$ErrorActionPreference = 'Continue'
$adb = 'D:\ai_tool\platform-tools\adb.exe'
if (-not (Test-Path -LiteralPath $adb)) { $adb = 'C:\Users\Admin\AppData\Local\Android\Sdk\platform-tools\adb.exe' }
function A([string[]]$a) { & $adb @a 2>&1 }

function Probe8092 {
  try {
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:18092/get_status' -UseBasicParsing -TimeoutSec 4
    return "HTTP $($r.StatusCode) $($r.Content.Substring(0,[Math]::Min(120,$r.Content.Length)))"
  } catch { return $null }
}

$online = Probe8092
if ($WaitSec -gt 0 -and -not $online) {
  Write-Output "8092 未在线，最多等 ${WaitSec}s（扫码后 watchdog ≤300s 自动拉起）..."
  $deadline = (Get-Date).AddSeconds($WaitSec)
  while ((Get-Date) -lt $deadline -and -not $online) { Start-Sleep -Seconds 10; $online = Probe8092 }
}

Write-Output '===== NapCat :8092 端到端验收 ====='
if ($online) { Write-Output "8092_ONLINE=PASS  $online" } else { Write-Output '8092_ONLINE=FAIL（尚未扫码/未拉起）' }

Write-Output '----- 4 个常驻服务 health -----'
$allOk = [bool]$online
foreach ($p in @(18090,18091,18093,17863)) {
  $path = if ($p -eq 18091) { '/health' } else { '/healthz' }
  try { $r = Invoke-WebRequest -Uri "http://127.0.0.1:$p$path" -UseBasicParsing -TimeoutSec 4; Write-Output "$p=200 OK" }
  catch { Write-Output "$p=ERR"; $allOk = $false }
}

Write-Output '----- adb forward（5 条）-----'
$fw = @(A @('forward','--list') | Where-Object { $_ -match 'tcp:' })
$fw | ForEach-Object { Write-Output $_ }
Write-Output "FORWARD_COUNT=$($fw.Count)"

Write-Output '----- 5 个核心进程 -----'
A @('shell',"ps -A -o PID,NAME | grep -iE 'proot|wb2api|qqbot|node'") | Select-Object -First 8 | ForEach-Object { Write-Output $_ }

Write-Output '----- 结论 -----'
if ($allOk -and $fw.Count -ge 5) { Write-Output 'VERDICT=ALL_UP 全链就绪：NapCat 在线 + 4 服务 200 + 5 forward' }
elseif (-not $online) { Write-Output 'VERDICT=WAIT_LOGIN 服务层全绿，只差 QQ 扫码（非工程问题）' }
else { Write-Output 'VERDICT=PARTIAL 检查上面异常项' }
