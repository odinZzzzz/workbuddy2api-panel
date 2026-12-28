# Phone app cleanup — stop non-whitelisted third-party packages only.
# Runs on the PC over adb. Never touches system apps (only `pm list packages -3`).
# com.termux carries ALL proot services; force-stopping it kills the whole bot.
param(
  [switch]$DryRun,
  [string[]]$Whitelist = @(),
  [int]$IntervalSec = 0
)
$ErrorActionPreference = 'Continue'
$adb = 'D:\ai_tool\platform-tools\adb.exe'
if (-not (Test-Path -LiteralPath $adb)) { $adb = 'C:\Users\Admin\AppData\Local\Android\Sdk\platform-tools\adb.exe' }
$log = Join-Path $PSScriptRoot 'phone-app-cleanup.log'
$stamp = 'yyyy-MM-dd HH:mm:ss'

# Packages that must never be force-stopped.
$BaseWhitelist = @(
  'com.termux',                       # proot container: gateway/qqbot/Cordis/qqbot-rs/NapCat
  'com.tencent.mobileqq',            # 手Q验证 needs the phone QQ client
  'com.android.adbkeyboard',         # Chinese input over adb
  'com.github.metacubex.clash.meta', # VPN / proxy; stopping it drops the network
  'com.mobilerun.portal',            # mobilerun agent
  'com.miui.home',                   # launcher
  'com.android.systemui',
  'com.miui.securitycenter',
  'com.lbe.security.miui'
)
$script:EffectiveWhitelist = @(
  (@($BaseWhitelist) + @($Whitelist)) |
    Where-Object { -not [string]::IsNullOrWhiteSpace($_) } |
    ForEach-Object { $_.Trim() } |
    Select-Object -Unique
)

function W([string]$s) {
  $line = "$(Get-Date -Format $stamp) $s"
  Add-Content -LiteralPath $log -Value $line -Encoding UTF8
  Write-Output $line
}

# adb call with a hard timeout; mirrors phone-keepalive.ps1's proven A().
function A([string[]]$a, [int]$timeout = 12) {
  $id = [guid]::NewGuid().ToString('N')
  $out = Join-Path $env:TEMP "appclean-$PID-$id.out"
  $err = Join-Path $env:TEMP "appclean-$PID-$id.err"
  try {
    $p = Start-Process -FilePath $adb -ArgumentList $a -NoNewWindow -PassThru `
         -RedirectStandardOutput $out -RedirectStandardError $err
    if (-not $p.WaitForExit($timeout * 1000)) {
      try { $p.Kill() } catch {}
      return @('__TIMEOUT__')
    }
    $o = @()
    if (Test-Path -LiteralPath $out) { $o += @(Get-Content -LiteralPath $out -ErrorAction SilentlyContinue) }
    if (Test-Path -LiteralPath $err) {
      $o += @(Get-Content -LiteralPath $err -ErrorAction SilentlyContinue |
        Where-Object { $_ -notmatch 'daemon (not running|started)' })
    }
    return @($o)
  } catch {
    return @("__ERROR__: $($_.Exception.Message)")
  } finally {
    Remove-Item -LiteralPath $out, $err -Force -ErrorAction SilentlyContinue
  }
}

function Get-MemAvailableKb {
  $out = @(A @('shell', 'cat', '/proc/meminfo') 10)
  if ($out -contains '__TIMEOUT__') { return $null }
  if (($out -join "`n") -match '__ERROR__') { return $null }
  $m = [regex]::Match(($out -join "`n"), '(?m)^\s*MemAvailable:\s*(\d+)\s*kB')
  if (-not $m.Success) { return $null }
  return [int64]$m.Groups[1].Value
}

function Get-ThirdPartyPackages {
  $out = @(A @('shell', 'pm', 'list', 'packages', '-3') 25)
  if ($out -contains '__TIMEOUT__') { throw 'pm list packages -3 timed out' }
  if (($out -join "`n") -match '__ERROR__') { throw ($out -join ' | ') }
  $pkgs = @()
  foreach ($line in $out) {
    if ($line -match '^\s*package:(.+?)\s*$') { $pkgs += $Matches[1] }
  }
  return @($pkgs | Sort-Object -Unique)
}

# 当前用户正在交互的 app 必须跳过：目标是「不用的都杀」，不是打断前台使用。
# 锁屏/无焦点时返回 $null（此时没有「正在用」的 app，清理照常）。
function Get-ForegroundPackage {
  $out = @(A @('shell', 'dumpsys', 'activity', 'activities') 10)
  if ($out -contains '__TIMEOUT__') { return $null }
  $text = $out -join "`n"
  foreach ($re in @(
    'topResumedActivity=.*?\bu0\s+([A-Za-z0-9_.]+)/',
    'mResumedActivity=.*?\bu0\s+([A-Za-z0-9_.]+)/',
    'mCurrentFocus=.*?\bu0\s+([A-Za-z0-9_.]+)/'
  )) {
    $m = [regex]::Match($text, $re)
    if ($m.Success) { return $m.Groups[1].Value }
  }
  return $null
}

function Test-Whitelisted([string]$name) {
  if ([string]::IsNullOrWhiteSpace($name)) { return $false }
  foreach ($entry in $script:EffectiveWhitelist) {
    if ($name.Equals($entry, [System.StringComparison]::OrdinalIgnoreCase)) { return $true }
    # also protect "<pkg>:<service>" process forms
    if ($name.StartsWith($entry + ':', [System.StringComparison]::OrdinalIgnoreCase)) { return $true }
  }
  return $false
}

function Stop-Package([string]$pkg) {
  $out = @(A @('shell', 'am', 'force-stop', $pkg) 10)
  if ($out -contains '__TIMEOUT__') { return [pscustomobject]@{ Ok = $false; Detail = 'timeout' } }
  $detail = ($out -join ' | ').Trim()
  if ($detail -match '__ERROR__') { return [pscustomobject]@{ Ok = $false; Detail = $detail } }
  $bad = @($out | Where-Object {
    $_ -match '(?i)\b(error|exception|failed|failure|not found|unknown package|does not exist)\b'
  })
  if ($bad.Count -gt 0) { return [pscustomobject]@{ Ok = $false; Detail = ($bad -join ' | ') } }
  return [pscustomobject]@{ Ok = $true; Detail = $detail }
}

function Invoke-Cleanup {
  $before = Get-MemAvailableKb
  if ($null -eq $before) { W 'MemAvailable before: unavailable' }
  else { W ('MemAvailable before: {0} kB ({1:N1} MB)' -f $before, ($before / 1024.0)) }

  $packages = @(Get-ThirdPartyPackages)
  $total = $packages.Count
  $skipped = 0
  $stopped = 0
  $failed = 0
  $wouldStop = 0
  $fgPkg = Get-ForegroundPackage
  if ($fgPkg) { W "foreground in use: $fgPkg (will be skipped)" }
  W "cleanup start dryrun=$([bool]$DryRun) total=$total whitelist=$($script:EffectiveWhitelist.Count)"

  foreach ($pkg in $packages) {
    if ($fgPkg -and $pkg.Equals($fgPkg, [System.StringComparison]::OrdinalIgnoreCase)) {
      $skipped++
      W "SKIP foreground $pkg"
      continue
    }
    if (Test-Whitelisted $pkg) {
      $skipped++
      W "SKIP whitelist $pkg"
      continue
    }
    if ($DryRun) {
      $wouldStop++
      W "DRYRUN would force-stop $pkg"
      continue
    }
    $r = Stop-Package $pkg
    if ($r.Ok) {
      $stopped++
      W "STOP $pkg"
    } else {
      $failed++
      W "FAIL $pkg : $($r.Detail)"
    }
  }

  if (-not $DryRun) { Start-Sleep -Seconds 2 }   # let LMK / caches settle before reading after
  $after = Get-MemAvailableKb
  if ($null -eq $after) { W 'MemAvailable after: unavailable' }
  else { W ('MemAvailable after: {0} kB ({1:N1} MB)' -f $after, ($after / 1024.0)) }

  if ($null -ne $before -and $null -ne $after) {
    $releasedKb = [int64]$after - [int64]$before
    $releasedMb = [math]::Round($releasedKb / 1024.0, 1)
    W "released: $releasedKb kB ($releasedMb MB)"
  } else {
    W 'released: unavailable'
  }
  W "cleanup done total=$total skipped=$skipped stopped=$stopped failed=$failed would_stop=$wouldStop"
}

if ($IntervalSec -gt 0) {
  W "cleanup loop start interval=$IntervalSec s pid=$PID"
  while ($true) {
    try { Invoke-Cleanup } catch { W "cleanup error: $($_.Exception.Message)" }
    Start-Sleep -Seconds $IntervalSec
  }
} else {
  try { Invoke-Cleanup } catch { W "cleanup error: $($_.Exception.Message)" }
}
