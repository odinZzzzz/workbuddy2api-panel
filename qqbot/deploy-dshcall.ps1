# 让 QQ bot 能调用 PC 上 DSH 的一次性部署脚本（手机侧）。
#
# 默认 dry-run，只打印计划；加 -Execute 才真动手机。
#
# 做五件事：
#   1) adb reverse tcp:18095 tcp:18095   —— 手机 loopback 打到 PC 的 dsh-bridge
#   2) 推 dsh-call.mjs 到 /root/cordis/plugins/
#   3) 写 /root/.dsh_bridge_token（600），与 PC 的 ~/.dsh/dsh-bridge.token 一致
#   4) 换 qqbot 二进制（带 cordis_invoke_timeout_seconds 支持）+ qqbot.json 配 300 秒
#   5) reload Cordis，确认 /tools 里出现 plugin__dsh-call__ask
#
# 前置：PC 侧 dsh-bridge.mjs 已在跑（node dsh-bridge.mjs）。
[CmdletBinding()]
param(
    [switch]$Execute,
    [string]$Binary = (Join-Path $PSScriptRoot 'qqbot-linux-arm64-dshcall'),
    [string]$Plugin = (Join-Path $PSScriptRoot 'dsh-call.mjs'),
    [string]$TokenFile = (Join-Path $env:USERPROFILE '.dsh\dsh-bridge.token'),
    [int]$BridgePort = 18095,
    [int]$InvokeTimeoutSeconds = 300,
    [string]$Adb = ''
)

$ErrorActionPreference = 'Stop'

# ---------- adb ----------
if (-not $Adb) {
    $Adb = @(
        'D:\ai_tool\platform-tools\adb.exe',
        'C:\Users\Admin\AppData\Local\Android\Sdk\platform-tools\adb.exe'
    ) | Where-Object { Test-Path $_ } | Select-Object -First 1
}
if (-not $Adb -or -not (Test-Path $Adb)) { throw '找不到 adb.exe，用 -Adb 指定' }

$Sidecar = 'http://127.0.0.1:18093/exec'
$REMOTE_PLUGIN = '/root/cordis/plugins/dsh-call.mjs'
$REMOTE_TOKEN = '/root/.dsh_bridge_token'
$REMOTE_DIR = '/root/deploy/qqbot'
$REMOTE_BIN = '/root/deploy/qqbot/qqbot'
$REMOTE_NEW = '/root/deploy/qqbot/qqbot.new'
$REMOTE_BAK = '/root/deploy/qqbot/qqbot.bak-dshcall'
$REMOTE_CFG = '/root/deploy/qqbot/qqbot.json'

# 把一段 Python 源码塞进 /exec：源码 base64 → python3 -c 里 exec(解码)。
# boot 必须无分号（args_safe 拒 `;`），且用 argv.pop(1) 把 b64 摘掉，
# 否则容器脚本的 sys.argv[1:] 会整体错位。
function Invoke-Py([string]$Source, [string[]]$PyArgv, [int]$TimeoutMs = 30000, [int]$MaxBytes = 4096) {
    $b64 = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($Source))
    $boot = 'exec(__import__("base64").b64decode(__import__("sys").argv.pop(1)))'
    $payload = @{
        program    = 'python3'
        args       = @('-c', $boot, $b64) + $PyArgv
        timeout_ms = $TimeoutMs
        max_bytes  = $MaxBytes
    } | ConvertTo-Json -Depth 6 -Compress

    $r = Invoke-WebRequest -Uri $Sidecar -Method POST `
        -Body ([Text.Encoding]::UTF8.GetBytes($payload)) `
        -ContentType 'application/json' -UseBasicParsing -TimeoutSec 180
    $j = ($r.Content | ConvertFrom-Json).result
    if (-not $j.ok) {
        throw "/exec python3 失败 code=$($j.code) err=$($j.error) stderr=$($j.stderr)"
    }
    return [string]$j.stdout
}

# 分片写文件：sidecar 把 Content-Length 截到 1MB，Linux 单 argv 上限 128KB，
# 所以 48KB 原始字节 → base64 64KB，稳过两道关（上次 DSML 部署实测值）。
function Push-File([string]$LocalPath, [string]$RemotePath, [int]$Chunk = 49152) {
    $bytes = [IO.File]::ReadAllBytes($LocalPath)
    $total = $bytes.Length
    $parts = [int][Math]::Ceiling($total / $Chunk)
    Write-Host "  上传 $([IO.Path]::GetFileName($LocalPath)) → $RemotePath（$total 字节 / $parts 片）"
    $chunkSrc = @'
import sys, base64, os
p, mode, chunk = sys.argv[1], sys.argv[2], sys.argv[3]
d = base64.b64decode(chunk)
with open(p, mode) as f:
    f.write(d)
print('CHUNK', len(d), 'TOTAL', os.path.getsize(p))
'@
    for ($i = 0; $i -lt $parts; $i++) {
        $off = $i * $Chunk
        $n = [Math]::Min($Chunk, $total - $off)
        $slice = New-Object byte[] $n
        [Array]::Copy($bytes, $off, $slice, 0, $n)
        $c64 = [Convert]::ToBase64String($slice)
        $mode = if ($i -eq 0) { 'wb' } else { 'ab' }
        $null = Invoke-Py $chunkSrc @($RemotePath, $mode, $c64) 90000
        if ($i -eq 0 -or $i -eq ($parts - 1) -or ($i % 50) -eq 0) {
            Write-Host "    [$($i + 1)/$parts]"
        }
    }
    return $total
}

# ---------- 前置检查 ----------
Write-Host "`n[0/6] 前置检查"
if (-not (Test-Path $Binary)) { throw "找不到二进制 $Binary" }
if (-not (Test-Path $Plugin)) { throw "找不到插件 $Plugin" }
if (-not (Test-Path $TokenFile)) { throw "找不到 token $TokenFile（先跑一次 dsh-bridge.mjs 会自动生成）" }
$binSize = (Get-Item $Binary).Length
$token = (Get-Content $TokenFile -Raw).Trim()
Write-Host "  binary : $Binary ($binSize 字节)"
Write-Host "  plugin : $Plugin ($((Get-Item $Plugin).Length) 字节)"
Write-Host "  token  : 长度 $($token.Length)"
Write-Host "  adb    : $Adb"

$devices = & $Adb devices 2>&1 | Select-String -Pattern '\sdevice$'
if (-not $devices) { throw '没有在线设备，先 adb connect' }
Write-Host "  device : $($devices -join '; ')"

# PC 侧桥必须活着，否则手机调过去也是空
try {
    $h = Invoke-WebRequest -Uri "http://127.0.0.1:$BridgePort/health" -UseBasicParsing -TimeoutSec 5
    Write-Host "  bridge : $($h.Content)"
} catch {
    throw "PC 侧 dsh-bridge 没在跑（127.0.0.1:$BridgePort/health 不通）"
}

if (-not $Execute) {
    Write-Host "`n[dry-run] 将要执行："
    Write-Host "  1) adb reverse tcp:$BridgePort tcp:$BridgePort"
    Write-Host "  2) 推插件 → $REMOTE_PLUGIN（分片）"
    Write-Host "  3) 写 $REMOTE_TOKEN（内容 = PC 的 token，chmod 600）"
    Write-Host "  4) 推二进制 → $REMOTE_NEW，校验 ELF/AArch64/大小，备份后原子替换 $REMOTE_BIN"
    Write-Host "  5) 改 $REMOTE_CFG 的 cordis_invoke_timeout_seconds = $InvokeTimeoutSeconds"
    Write-Host "  6) SIGTERM qqbot（supervisor 3 秒拉起）→ reload Cordis → 验证工具注册"
    Write-Host "`n加 -Execute 才真动手机。"
    exit 0
}

# ---------- 1) reverse ----------
Write-Host "`n[1/6] adb reverse"
& $Adb reverse --remove tcp:$BridgePort 2>&1 | Out-Null
& $Adb reverse tcp:$BridgePort tcp:$BridgePort 2>&1 | Out-Null
$rev = & $Adb reverse --list 2>&1
Write-Host "  $($rev -join '; ')"
if (-not ($rev -join ' ' -match "tcp:$BridgePort")) { throw "reverse tcp:$BridgePort 没建立" }

# ---------- 2) 插件 ----------
Write-Host "`n[2/6] 推插件"
$null = Push-File $Plugin $REMOTE_PLUGIN 49152
Write-Host "  $(Invoke-Py 'import os,sys
p=sys.argv[1]
print("OK", os.path.getsize(p))' @($REMOTE_PLUGIN) 15000)"

# ---------- 3) token ----------
Write-Host "`n[3/6] 写 token"
$tokSrc = @'
import sys, os
p, tok = sys.argv[1], sys.argv[2]
with open(p, 'w') as f:
    f.write(tok + '\n')
os.chmod(p, 0o600)
print('TOKEN_WRITTEN', len(tok), oct(os.stat(p).st_mode & 0o777))
'@
Write-Host "  $(Invoke-Py $tokSrc @($REMOTE_TOKEN, $token) 15000)"

# ---------- 4) 二进制 ----------
Write-Host "`n[4/6] 推二进制并替换"
$null = Push-File $Binary $REMOTE_NEW 49152
$swapSrc = @'
import sys, os, shutil, struct
new, bak, live, want = sys.argv[1], sys.argv[2], sys.argv[3], int(sys.argv[4])
b = open(new, 'rb').read()
assert len(b) == want, 'SIZE MISMATCH %d != %d' % (len(b), want)
assert b[:4] == bytes.fromhex('7f454c46'), 'not ELF'
assert struct.unpack('<H', b[18:20])[0] == 183, 'not AArch64'
shutil.copy2(live, bak)
os.replace(new, live)
os.chmod(live, 0o700)
print('BACKUP', bak, 'REPLACED', live, len(b), 'ELF', b[:4].hex(), 'MACHINE', struct.unpack('<H', b[18:20])[0])
'@
Write-Host "  $(Invoke-Py $swapSrc @($REMOTE_NEW, $REMOTE_BAK, $REMOTE_BIN, "$binSize") 30000)"

# ---------- 5) 配置 ----------
Write-Host "`n[5/6] 改 qqbot.json（cordis_invoke_timeout_seconds = $InvokeTimeoutSeconds）"
$cfgSrc = @'
import sys, json, shutil, time
p, secs = sys.argv[1], int(sys.argv[2])
shutil.copy2(p, p + '.bak-dshcall-' + time.strftime('%Y%m%d-%H%M%S'))
cfg = json.load(open(p))
before = cfg.get('cordis_invoke_timeout_seconds')
cfg['cordis_invoke_timeout_seconds'] = secs
json.dump(cfg, open(p, 'w'), ensure_ascii=False, indent=2)
print('CFG', 'before=', before, 'after=', secs, 'cordis_host=', cfg.get('cordis_host'))
'@
Write-Host "  $(Invoke-Py $cfgSrc @($REMOTE_CFG, "$InvokeTimeoutSeconds") 15000)"

# ---------- 6) 重启 + reload ----------
Write-Host "`n[6/6] 重启 qqbot + reload Cordis"
$killSrc = @'
import os, signal
me = os.getpid()
hit = []
for d in os.listdir('/proc'):
    if not d.isdigit() or int(d) == me:
        continue
    f = '/proc/' + d + '/cmdline'
    if not os.path.exists(f):
        continue
    try:
        c = open(f, 'rb').read().replace(b'\0', b' ').decode(errors='ignore').strip()
    except OSError:
        continue
    if c.startswith('./qqbot') and '-config' in c:
        hit.append(int(d))
for p in hit:
    try:
        os.kill(p, signal.SIGTERM)
    except OSError as e:
        print('KILLFAIL', p, e)
print('TERMED', len(hit), hit)
'@
Write-Host "  $(Invoke-Py $killSrc @() 20000)"
Start-Sleep -Seconds 6

# reload 走 PC 的 forward（18091 → 8091），不依赖 proot 内 curl
try {
    $r = Invoke-WebRequest -Uri 'http://127.0.0.1:18091/reload' -Method POST -Body '{}' -ContentType 'application/json' -UseBasicParsing -TimeoutSec 30
    Write-Host "  reload: $($r.StatusCode) $($r.Content.Substring(0, [Math]::Min(200, $r.Content.Length)))"
} catch {
    Write-Host "  reload 失败（Cordis 可能没起）：$($_.Exception.Message)"
}

Start-Sleep -Seconds 2
try {
    $t = Invoke-WebRequest -Uri 'http://127.0.0.1:18091/tools' -UseBasicParsing -TimeoutSec 15
    $names = (($t.Content | ConvertFrom-Json).tools) | ForEach-Object { $_.name }
    $hit = $names | Where-Object { $_ -like '*dsh-call*' }
    Write-Host "  tools 总数=$($names.Count) dsh-call 命中=$($hit -join ',')"
} catch {
    Write-Host "  /tools 读取失败：$($_.Exception.Message)"
}

Write-Host "`nDONE。回滚：`n  cp $REMOTE_BAK $REMOTE_BIN && SIGTERM qqbot`n  并删 $REMOTE_PLUGIN、还原 qqbot.json 的 .bak-dshcall-* 备份"
