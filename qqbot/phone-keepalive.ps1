# Phone keepalive — idempotent self-heal, no root required.
# Root cause it fixes (2026-11-15): PC-side adb server wedged -> device list empty,
# forwards gone, all four health probes refused. A kill-server + connect revived it.
# Also covers phone reboot: if USB is attached, re-issue `adb tcpip 5555` and learn
# the new wlan0 IP (replaces root-only persist.adb.tcp.port).
param([switch]$Loop, [int]$IntervalSec = 120)
$ErrorActionPreference = 'Continue'
$adb = 'D:\ai_tool\platform-tools\adb.exe'
if (-not (Test-Path $adb)) { $adb = 'C:\Users\Admin\AppData\Local\Android\Sdk\platform-tools\adb.exe' }
$script:ip = '192.168.3.172'
$log = Join-Path $PSScriptRoot 'phone-keepalive.log'
$stamp = 'yyyy-MM-dd HH:mm:ss'

function A([string[]]$a, [int]$timeout = 12) {
  $out = "$env:TEMP\ka-$PID.out"; $err = "$env:TEMP\ka-$PID.err"
  $p = Start-Process -FilePath $adb -ArgumentList $a -NoNewWindow -PassThru `
       -RedirectStandardOutput $out -RedirectStandardError $err
  if (-not $p.WaitForExit($timeout * 1000)) { try { $p.Kill() } catch {}; return @('__TIMEOUT__') }
  $o = @()
  if (Test-Path $out) { $o += Get-Content $out }
  if (Test-Path $err) { $o += Get-Content $err | Where-Object { $_ -notmatch 'daemon (not running|started)' } }
  return $o
}
function W($s) {
  $line = "$(Get-Date -Format $stamp) $s"
  Add-Content -LiteralPath $log -Value $line -Encoding UTF8
  Write-Output $line
}
function Probe($port, $path) {
  try { return ((Invoke-WebRequest -Uri "http://127.0.0.1:$port$path" -UseBasicParsing -TimeoutSec 4).StatusCode -eq 200) }
  catch { return $false }
}
function UsbSerial {
  foreach ($l in @(A @('devices'))) {
    if ($l -notmatch '^\S+\s+device') { continue }
    $first = ($l.Trim() -split '\s+')[0]
    if ($first -notmatch ':') { return $first }   # wifi serial is IP:port
  }
  return $null
}
function ReopenTcpIpFromUsb {
  $s = UsbSerial
  if (-not $s) { return $null }
  A @('-s', $s, 'tcpip', '5555') | Out-Null
  Start-Sleep -Seconds 2
  $ipOut = A @('-s', $s, 'shell', 'ip -f inet addr show wlan0')
  $m = [regex]::Match(($ipOut -join "`n"), 'inet\s+(\d+\.\d+\.\d+\.\d+)/')
  if ($m.Success) { return $m.Groups[1].Value }
  return $null
}

function Ensure-Reverse([int]$Port, [string]$Label) {
  # adb reverse 与 forward 是两套通道；adb server 重启 / 设备重连后 reverse 会清空。
  # 去重：按 "tcp:<port> tcp:<port>" 精确匹配，已存在就不重复建，也不动别的 reverse。
  $rv = @(A @('reverse','--list')) | Where-Object { $_ -match "tcp:$Port" }
  if ($rv.Count -eq 0) {
    A @('reverse',"tcp:$Port","tcp:$Port") | Out-Null
    $rv2 = @(A @('reverse','--list')) | Where-Object { $_ -match "tcp:$Port" }
    if ($rv2.Count -gt 0) { W "$Label reverse tcp:$Port established" }
    else { W "$Label reverse tcp:$Port FAILED (device offline?)" }
  }
}

function Ensure-MuiReverse {
  # 手机 proot 内 Cordis 的 mui-phone 插件通过 127.0.0.1:18094 打回 PC 桥。
  Ensure-Reverse 18094 'mui'
  # dsh-call 插件通过 127.0.0.1:18095 打回 PC 的 dsh-bridge（让 bot 借用 PC 的 DSH）。
  Ensure-Reverse 18095 'dsh'
}

function Heal {
  $fwLines = @(A @('forward','--list')) | Where-Object { $_ -match 'tcp:' }
  $dev = @(A @('devices')) | Where-Object { $_ -match '\s+device(\s|$)' }
  # reverse 与 forward 是两套通道，adb server 重启会只丢 reverse；必须每轮（含全绿
  # 提前 return 之前）都幂等确认，不能放进 REPAIR 分支里，否则全绿时永远不补。
  if ($dev.Count -gt 0) { Ensure-MuiReverse }
  $probes = @(@(18090,'/healthz'),@(18091,'/health'),@(18093,'/healthz'),@(17863,'/healthz'))
  $ok = 0; foreach ($p in $probes) { if (Probe $p[0] $p[1]) { $ok++ } }

  if ($dev.Count -gt 0 -and $fwLines.Count -ge 5 -and $ok -eq 4) { return 'OK' }
  W "REPAIR dev=$($dev.Count) fwd=$($fwLines.Count) healthy=$ok/4"

  # 1) No device at all: try USB -> re-enable network adb -> learn new IP
  if ($dev.Count -eq 0) {
    $newIp = ReopenTcpIpFromUsb
    if ($newIp) { $script:ip = $newIp; W "usb tcpip re-enabled, phone IP=$newIp" }
  }
  # 2) Wedged server / stale connection: restart adbd client and reconnect
  if ($dev.Count -eq 0 -or $ok -lt 4) {
    A @('kill-server') | Out-Null
    Start-Sleep -Milliseconds 700
    $c = A @('connect', "$($script:ip):5555")
    W "connect: $($c -join ' | ')"
    $dev = @(A @('devices')) | Where-Object { $_ -match '\s+device(\s|$)' }
  }
  # 3) Rebuild forwards when missing/incomplete
  $fw = @(A @('forward','--list')) | Where-Object { $_ -match 'tcp:' }
  if ($fw.Count -lt 5) {
    A @('forward','--remove-all') | Out-Null
    foreach ($p in @(@('tcp:18090','tcp:8090'),@('tcp:18091','tcp:8091'),
                     @('tcp:18092','tcp:8092'),@('tcp:17863','tcp:7863'),
                     @('tcp:18093','tcp:8093'))) { A @('forward',$p[0],$p[1]) | Out-Null }
    W 'forwards rebuilt'
  }
  # 4) Re-check
  $ok = 0; foreach ($p in $probes) { if (Probe $p[0] $p[1]) { $ok++ } }
  W "post-repair dev=$($dev.Count) healthy=$ok/4"
  if ($ok -eq 4) { return 'REPAIRED' }
  if ($dev.Count -eq 0) { return 'PHONE_OFFLINE' }
  return 'PARTIAL'
}

function Get-HealthSnapshot {
  try {
    $fw = @(A @('forward','--list')) | Where-Object { $_ -match 'tcp:' }
    $dev = @(A @('devices')) | Where-Object { $_ -match '\s+device(\s|$)' }
    $probes = @(@(18090,'/healthz'),@(18091,'/health'),@(18093,'/healthz'),@(17863,'/healthz'))
    $ok = 0
    foreach ($p in $probes) { if (Probe $p[0] $p[1]) { $ok++ } }
    return [pscustomobject]@{ Dev = @($dev).Count; Fwd = @($fw).Count; Healthy = $ok }
  } catch {
    return [pscustomobject]@{ Dev = 0; Fwd = 0; Healthy = 0 }
  }
}
if (Test-Path $log) {
  try { if ((Get-Item $log).Length -gt 1MB) {
    Set-Content -LiteralPath $log -Value (Get-Content $log -Tail 400) -Encoding UTF8
  } } catch {}
}

if ($Loop) {
  W "keepalive loop start interval=$IntervalSec s pid=$PID"
  while ($true) {
    $result = 'ERROR'
    try {
      $healOut = @(Heal)
      if ($healOut.Count -gt 0) { $result = [string]$healOut[-1] }
    } catch {
      W "loop error: $($_.Exception.Message)"
    }
    $s = Get-HealthSnapshot
    W "heartbeat dev=$($s.Dev) fwd=$($s.Fwd) healthy=$($s.Healthy)/4 result=$result"
    Start-Sleep -Seconds $IntervalSec
  }
} else {
  $result = 'ERROR'
  try {
    $healOut = @(Heal)
    if ($healOut.Count -gt 0) { $result = [string]$healOut[-1] }
  } catch {
    W "single error: $($_.Exception.Message)"
  }
  $s = Get-HealthSnapshot
  W "heartbeat dev=$($s.Dev) fwd=$($s.Fwd) healthy=$($s.Healthy)/4 result=$result"
}

