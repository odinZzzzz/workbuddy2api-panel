# Revive the Xiaomi 11 adb channel, rebuild forwards, verify all four services.
# Usage: pwsh -File revive-phone.ps1 [-ProbeChat] [-IP 192.168.3.172]
param(
  [switch]$ProbeChat,
  [string]$IP = '192.168.3.172'
)
$ErrorActionPreference = 'Continue'
$adb = 'D:\ai_tool\platform-tools\adb.exe'
if (-not (Test-Path $adb)) { $adb = 'C:\Users\Admin\AppData\Local\Android\Sdk\platform-tools\adb.exe' }

function A { param([string[]]$a) & $adb @a 2>&1 }
function Line($s) { Write-Output $s }

Line '=== STEP 1: find a USB device ==='
A @('kill-server') | Out-Null
Start-Sleep -Milliseconds 700
$devs = @(A @('devices'))
$serial = ''
foreach ($l in $devs) {
  if ($l -match '^([^\s:]+)\s+device(\s|$)') { $serial = $Matches[1]; break }
}
Line ("USB_SERIAL=" + ($(if ($serial) { $serial } else { '<none>' })))

if ($serial) {
  Line '=== STEP 2: re-enable adb tcpip 5555 over USB (lost after phone reboot) ==='
  A @('-s', $serial, 'tcpip', '5555') | ForEach-Object { Line $_ }
  Start-Sleep -Seconds 2
  $ipOut = A @('-s', $serial, 'shell', 'ip -f inet addr show wlan0')
  $m = [regex]::Match(($ipOut -join "`n"), 'inet\s+(\d+\.\d+\.\d+\.\d+)/')
  if ($m.Success) { $IP = $m.Groups[1].Value; Line ("PHONE_IP=$IP") }
} else {
  Line '=== STEP 2: no USB, try direct wifi connect ==='
}

Line ("=== STEP 3: connect $IP`:5555 ===")
$c = A @('connect', "$IP`:5555")
$c | ForEach-Object { Line $_ }
$online = @(A @('devices')) -match '\s+device(\s|$)'
if (-not $online) {
  Line 'RESULT=OFFLINE  (phone needs: power on + WiFi + USB once for `adb tcpip 5555`, or wireless debugging re-paired)'
  exit 2
}

Line '=== STEP 4: rebuild forwards ==='
A @('forward', '--remove-all') | Out-Null
$fw = @(
  @('tcp:18090','tcp:8090'), @('tcp:18091','tcp:8091'), @('tcp:18092','tcp:8092'),
  @('tcp:17863','tcp:7863'), @('tcp:18093','tcp:8093')
)
foreach ($p in $fw) { A @('forward', $p[0], $p[1]) | ForEach-Object { Line $_ } }

Line '=== STEP 5: health probes ==='
$probes = @(
  @(18090,'/healthz','qqbot'), @(18091,'/health','cordis'),
  @(18093,'/healthz','rust'), @(17863,'/healthz','gateway')
)
$ok = 0
foreach ($p in $probes) {
  try {
    $r = Invoke-WebRequest -Uri "http://127.0.0.1:$($p[0])$($p[1])" -UseBasicParsing -TimeoutSec 5
    Line ("{0}={1} {2}" -f $p[2], $r.StatusCode, $r.Content)
    if ($r.StatusCode -eq 200) { $ok++ }
  } catch { Line ("{0}=ERR {1}" -f $p[2], $_.Exception.Message) }
}
Line "HEALTHY=$ok/4"

if ($ProbeChat -and $ok -ge 1) {
  Line '=== STEP 6: private-chat probe ==='
  $ts = [int][double]::Parse((Get-Date -UFormat %s))
  $body = @{
    post_type='message'; message_type='private'; sub_type='friend'
    self_id=3467208422; user_id=941628696; message_id=(990000000+$ts); time=$ts
    message=@(@{type='text'; data=@{text='在吗'}})
    raw_message='在吗'; sender=@{user_id=941628696; nickname='芥末真辣'; card=''}
  } | ConvertTo-Json -Depth 6 -Compress
  try {
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:18090/onebot' -Method Post `
      -Body ([Text.Encoding]::UTF8.GetBytes($body)) -ContentType 'application/json' `
      -UseBasicParsing -TimeoutSec 8
    Line "PROBE_POST=$($r.StatusCode)"
  } catch { Line "PROBE_POST_ERR=$($_.Exception.Message)" }
}
Line "RESULT=$(if ($ok -eq 4) { 'ALL_UP' } else { 'PARTIAL' })"
