# One-shot: fetch the freshest NapCat QR (via qqbot-rs /exec), then watch :8092
# until it comes online and run the full read-only verification.
# No UI injection, no IME, no unlock. Just scan the presented PNG while fresh.
# Usage: pwsh -File scan-and-verify.ps1 [-WaitSec 300]
param([int]$WaitSec = 300)
$ErrorActionPreference = 'Continue'
$dir = $PSScriptRoot
$refresh = Join-Path $dir 'refresh-napcat-qr.ps1'
$verify  = Join-Path $dir 'verify-napcat-login.ps1'
$log     = Join-Path $dir 'login-watch.log'

"=== $(Get-Date -Format 'HH:mm:ss') step1 取当刻最新码 ==="
& $refresh

"=== $(Get-Date -Format 'HH:mm:ss') step2 盯 8092（最多 ${WaitSec}s，每 10s 一探）==="
$online = $false
$deadline = (Get-Date).AddSeconds($WaitSec)
while ((Get-Date) -lt $deadline) {
  try {
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:18092/get_status' -UseBasicParsing -TimeoutSec 4
    if ($r.StatusCode -eq 200) {
      $online = $true
      "$(Get-Date -Format 'HH:mm:ss') 8092 ONLINE: $($r.Content.Substring(0,[Math]::Min(160,$r.Content.Length)))" | Add-Content -LiteralPath $log -Encoding UTF8
      break
    }
  } catch {}
  Start-Sleep -Seconds 10
}
if (-not $online) {
  "$(Get-Date -Format 'HH:mm:ss') TIMEOUT 8092 在 ${WaitSec}s 内未上线" | Add-Content -LiteralPath $log -Encoding UTF8
  Write-Output "RESULT=TIMEOUT 8092 仍未上线。多半码过期了——重跑本脚本拿下一张（NapCat ≤2min 换码），扫完务必点「确认登录」。"
  return
}

"=== $(Get-Date -Format 'HH:mm:ss') step3 全链验收 ==="
& $verify
