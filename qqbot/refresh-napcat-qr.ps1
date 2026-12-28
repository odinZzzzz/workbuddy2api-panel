# Refresh NapCat QQ-login QR via qqbot-rs /exec channel (no UI, no IME, no unlock).
#
# Why this version: the old one injected `bash /sdcard/.../nc-qr.sh` into the
# Termux UI via `adb shell input text`. A Chinese IME turns `%s` into `5`, so the
# command becomes `5bash ...` and never runs. This version reads qrcode.png
# directly from inside proot through qqbot-rs POST /exec (python3 -> base64),
# which sidesteps the screen, keyboard and lock state entirely.
#
# NapCat rewrites qrcode.png every ~2 min. Always fetch right before scanning.
# Usage: pwsh -File refresh-napcat-qr.ps1
param([int]$StaleSec = 150)
$ErrorActionPreference = 'Continue'
$dir = $PSScriptRoot
$outPng = Join-Path $dir 'napcat-qrcode.png'
$execUrl = 'http://127.0.0.1:18093/exec'

function RS([string]$program, [string[]]$argv, [int]$timeout = 20000, [int]$maxb = 120000) {
  $body = @{ program = $program; args = $argv; timeout_ms = $timeout; max_bytes = $maxb } | ConvertTo-Json -Depth 6 -Compress
  try {
    $r = Invoke-WebRequest -Uri $execUrl -Method POST -Body ([Text.Encoding]::UTF8.GetBytes($body)) -ContentType 'application/json' -UseBasicParsing -TimeoutSec 45
    return ($r.Content | ConvertFrom-Json).result
  } catch { return [pscustomobject]@{ ok = $false; ERR = $_.Exception.Message } }
}

# 0) 已登录就没必要出码
try {
  $r = Invoke-WebRequest -Uri 'http://127.0.0.1:18092/get_status' -UseBasicParsing -TimeoutSec 4
  if ($r.StatusCode -eq 200) { Write-Output "RESULT=ONLINE 8092 已登录，无需扫码：$($r.Content.Substring(0,[Math]::Min(100,$r.Content.Length)))"; return }
} catch {}
Write-Output 'RESULT=NEED_LOGIN 8092 未在线，取最新二维码'

# 1) qqbot-rs /exec 是否活着
$h = RS 'date' @()
if (-not $h.ok) { Write-Output "RESULT=EXEC_DOWN /exec 通道不可用（qqbot-rs :8093 挂了？）：$($h.ERR) $($h.error)"; return }

# 2) 在 proot 内读 qrcode.png -> base64 + mtime + 最新解码 URL
$py = @'
import base64,os,time,re
p="/root/NapCat.linux.arm64/qrcode.png"
st=os.stat(p)
print("MTIME",time.strftime("%Y-%m-%d %H:%M:%S",time.localtime(st.st_mtime)))
print("EPOCH",int(st.st_mtime))
print("B64",base64.b64encode(open(p,"rb").read()).decode())
try:
    s=open("/root/nc.log",encoding="utf-8",errors="replace").read()
    u=re.findall(r"URL:\s*(\S+)",s)
    print("URL",u[-1] if u else "")
except Exception as e:
    print("URL","")
'@
$b64 = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($py))
$code = "exec(__import__('base64').b64decode('$b64').decode())"
$r2 = RS 'python3' @('-c', $code) 25000 200000
if (-not $r2.ok) { Write-Output "RESULT=READ_FAILED $($r2.error) $($r2.stderr)"; return }

$lines = $r2.stdout -split "`n"
$mtime = (($lines | Where-Object { $_ -match '^MTIME ' }) -replace '^MTIME ', '').Trim()
$epoch = [int]((($lines | Where-Object { $_ -match '^EPOCH ' }) -replace '^EPOCH ', '').Trim())
$b64img = (($lines | Where-Object { $_ -match '^B64 ' }) -replace '^B64 ', '').Trim()
$url = (($lines | Where-Object { $_ -match '^URL ' }) -replace '^URL ', '').Trim()
if (-not $b64img) { Write-Output 'RESULT=NO_PNG python3 没读到 qrcode.png 内容'; return }

[IO.File]::WriteAllBytes($outPng, [Convert]::FromBase64String($b64img))
$nowEpoch = [int][double]::Parse((Get-Date -UFormat '%s'))
$age = $nowEpoch - $epoch

Write-Output "SRC_MTIME=$mtime  QR_AGE_SEC=$age  BYTES=$((Get-Item -LiteralPath $outPng).Length)"
Write-Output "LATEST_URL=$url"
if ($age -gt $StaleSec) { Write-Output "QR_STALE=YES 码龄 ${age}s > ${StaleSec}s，可能已过期；NapCat ≤2 分钟换一张，稍等重跑本脚本" }
else { Write-Output 'QR_STALE=NO 码新鲜，立刻扫；扫完务必在手Q点「确认登录」' }
Write-Output "QR_PNG=$outPng"

try { $r3 = Invoke-WebRequest -Uri 'http://127.0.0.1:18092/get_status' -UseBasicParsing -TimeoutSec 4; Write-Output "8092_NOW=$($r3.StatusCode)" }
catch { Write-Output '8092_NOW=ERR（扫码确认后 watchdog 自动拉起，跑 verify-napcat-login.ps1 验收）' }
Write-Output 'DONE 手机 QQ 扫上方最新码授权 3467208422；码 ~2 分钟一换，扫之前重跑本脚本拿最新。'
