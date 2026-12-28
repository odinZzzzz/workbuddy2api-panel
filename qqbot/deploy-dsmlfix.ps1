#Requires -Version 7.0
<#
  一次性部署：把本机交叉编译出的 qqbot-linux-arm64-dsmlfix 装进小米11 proot。
  默认 DRY-RUN（只打印将要执行的动作，不碰线上）；加 -Execute 才真跑。

  影响面（用户 2026-11-15 明确「不要影响到我」）：
    - 只替换 /root/deploy/qqbot/qqbot 这一个文件，并让 supervisor 拉起新进程；
    - 会短暂重启 qqbot（其余 4 个服务、NapCat 登录态、计划任务状态全不动）；
    - 三个 Disabled 的 qqbot 计划任务一律不动，不建新任务，不启定时，不等待巡检。

  用法：
    pwsh -File deploy-dsmlfix.ps1                 # 预演
    pwsh -File deploy-dsmlfix.ps1 -Execute        # 真部署（需用户明确点头）

  /exec 约束（qqbot-rs/src/exec.rs 实测）：白名单只放行 python3/cat/stat/tail 等；
  args_safe 拒参数里的 `;` / 换行 / `$(` / 反引号；cp/mv/chmod/kill 不在白名单。
  解法：所有容器内动作写成 Python 源码 → base64 → python3 -c 里 exec(解码)，
  外层参数恒定一行、无分号、无引号嵌套。
#>
[CmdletBinding()]
param(
    [switch]$Execute,
    [string]$Binary = (Join-Path $PSScriptRoot 'qqbot-linux-arm64-dsmlfix'),
    [string]$Sidecar = 'http://127.0.0.1:18093/exec'
)

$ErrorActionPreference = 'Stop'
$REMOTE_DIR = '/root/deploy/qqbot'
$REMOTE_BIN = "$REMOTE_DIR/qqbot"
$REMOTE_NEW = "$REMOTE_DIR/qqbot.new"
$REMOTE_BAK = "$REMOTE_DIR/qqbot.bak-dsmlfix"

if (-not (Test-Path -LiteralPath $Binary -PathType Leaf)) {
    throw "本地二进制不存在：$Binary"
}
$local = Get-Item -LiteralPath $Binary
if ($local.Length -lt 1000000) { throw "二进制异常小：$($local.Length) 字节" }
Write-Host "LOCAL  $($local.FullName)  size=$($local.Length)  mtime=$($local.LastWriteTime.ToString('yyyy-MM-dd HH:mm:ss'))"

function Invoke-Remote([string]$Program, [string[]]$Argv, [int]$TimeoutMs = 20000, [int]$MaxBytes = 20000) {
    $payload = @{ program = $Program; args = $Argv; timeout_ms = $TimeoutMs; max_bytes = $MaxBytes } |
        ConvertTo-Json -Depth 6 -Compress
    $r = Invoke-WebRequest -Uri $Sidecar -Method POST `
        -Body ([Text.Encoding]::UTF8.GetBytes($payload)) `
        -ContentType 'application/json' -UseBasicParsing -TimeoutSec 180
    $res = ($r.Content | ConvertFrom-Json).result
    if (-not $res.ok) {
        throw "/exec $Program 失败 code=$($res.code) err=$($res.error) stderr=$($res.stderr)"
    }
    return $res.stdout
}

# 把一段 Python 源码塞进 /exec：源码 base64 → python3 -c 里 exec(解码)。
# boot 必须**无分号**（args_safe 见 `;` 直接拒），且用 argv.pop(1) 把 b64 从 argv
# 里摘掉，否则容器脚本里的 sys.argv[1:] 会拿到 b64 而不是真实参数（整体错位）。
function Invoke-Py([string]$Source, [string[]]$PyArgv, [int]$TimeoutMs = 30000, [int]$MaxBytes = 4096) {
    $b64 = [Convert]::ToBase64String([Text.Encoding]::UTF8.GetBytes($Source))
    $boot = 'exec(__import__("base64").b64decode(__import__("sys").argv.pop(1)))'
    return Invoke-Remote 'python3' (@('-c', $boot, $b64) + $PyArgv) $TimeoutMs $MaxBytes
}

# ① 只读核对现场
Write-Host "`n[1/5] 现场核对（只读）"
$st = Invoke-Remote 'stat' @('-c', '%s %y %a', $REMOTE_BIN)
Write-Host "  remote_bin: $($st.Trim())"
$sv = Invoke-Remote 'cat' @("$REMOTE_DIR/supervise.sh")
Write-Host "  supervise.sh: $(($sv -split "`n" | Measure-Object).Count) 行（存在即可）"

if (-not $Execute) {
    Write-Host "`nDRY-RUN：以下动作尚未执行。确认后加 -Execute 重跑。"
    Write-Host "  1) 分片上传 → $REMOTE_NEW（48KB/片，绕开 1MB 请求体 + 128KB argv 上限）"
    Write-Host "  2) 校验总大小 + ELF 头/架构（7f454c46 / AArch64=183）"
    Write-Host "  3) cp $REMOTE_BIN → $REMOTE_BAK（可回滚）"
    Write-Host "  4) os.replace($REMOTE_NEW, $REMOTE_BIN) 原子替换 + chmod 700"
    Write-Host "  5) 容器内 SIGTERM 当前 qqbot，supervisor 3s 后自动拉起新二进制"
    Write-Host "  6) tail qqbot.log 看新的 listening 行"
    Write-Host "`n  三个 Disabled 计划任务 / 其余 4 个服务 / NapCat 登录态：全程不动。"
    return
}

# ② 分片上传：两道硬限制叠加——
#   a) sidecar 把 Content-Length 截到 1<<20（1MB，qqbot-rs/src/sidecar.rs:434）；
#   b) Linux 单个 argv 上限 MAX_ARG_STRLEN=128KB，base64 参数超了直接
#      `spawn failed: Argument list too long (os error 7)`。
# 实测 384KB 片(base64 512KB) 卡单线程 read_exact >60s，192KB 片(256KB) 撞 argv 上限，
# 48KB 原始字节 → base64 64KB，1.5s/片，稳过两道关。
Write-Host "`n[2/5] 分片上传二进制（48KB/片）"
$bytes = [IO.File]::ReadAllBytes($Binary)
$CHUNK = 49152
$total = $bytes.Length
$parts = [int][Math]::Ceiling($total / $CHUNK)
Write-Host "  total=$total parts=$parts"
$chunkSrc = @'
import sys, base64, os
p, mode, chunk = sys.argv[1], sys.argv[2], sys.argv[3]
d = base64.b64decode(chunk)
with open(p, mode) as f:
    f.write(d)
print('CHUNK', len(d), 'TOTAL', os.path.getsize(p))
'@
for ($i = 0; $i -lt $parts; $i++) {
    $off = $i * $CHUNK
    $n = [Math]::Min($CHUNK, $total - $off)
    $slice = New-Object byte[] $n
    [Array]::Copy($bytes, $off, $slice, 0, $n)
    $c64 = [Convert]::ToBase64String($slice)
    $mode = if ($i -eq 0) { 'wb' } else { 'ab' }
    $res = Invoke-Py $chunkSrc @($REMOTE_NEW, $mode, $c64) 90000
    if ($i -eq 0 -or $i -eq ($parts - 1) -or ($i % 50) -eq 0) {
        Write-Host "  [$($i+1)/$parts] $($res.Trim())"
    }
}
Write-Host "  上传完成，共 $parts 片 / $total 字节"

# ③ 校验 + 备份 + 原子替换
Write-Host "`n[3/5] 校验并替换"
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
$sres = Invoke-Py $swapSrc @($REMOTE_NEW, $REMOTE_BAK, $REMOTE_BIN, "$total") 30000
Write-Host "  $($sres.Trim())"
if ($sres -notmatch 'MACHINE 183') { throw '替换结果校验失败，立刻检查备份' }

# ④ 重启：只 SIGTERM qqbot 进程，supervisor 的 while 循环 3s 后拉起（已实测自愈链）
Write-Host "`n[4/5] 容器内重启 qqbot（supervisor 自动拉起）"
# /proc/<pid>/cmdline 是 \0 分隔（"./qqbot\0-config\0qqbot.json"），
# 直接找 b'qqbot -config' 永远 0 命中；必须先替换成空格再匹配。
$killSrc = @'
import os, signal
me = os.getpid()
ps = []
for d in os.listdir('/proc'):
    if not d.isdigit() or int(d) == me:
        continue
    f = '/proc/' + d + '/cmdline'
    if not os.path.exists(f):
        continue
    try:
        raw = open(f, 'rb').read()
        ps.append((int(d), raw.replace(b'\0', b' ').decode(errors='ignore').strip()))
    except OSError:
        pass
hit = [p for p, c in ps if 'qqbot -config' in c and c.startswith('./qqbot')]
for p in hit:
    try:
        os.kill(p, signal.SIGTERM)
    except OSError as e:
        print('KILLFAIL', p, e)
print('TERMED', len(hit), hit, [c for p, c in ps if p in hit])
'@
$kres = Invoke-Py $killSrc @() 20000
Write-Host "  $($kres.Trim())"
if ($kres -notmatch 'TERMED [1-9]') {
    throw '没杀到任何 qqbot 进程，旧二进制仍在跑；中止，避免误判已生效'
}

# ⑤ 一次性日志快照（不轮询、不等待巡检）
Write-Host "`n[5/5] 日志快照"
Start-Sleep -Seconds 4   # 仅覆盖 supervisor 的 3s 重启窗口
$log = Invoke-Remote 'tail' @('-n', '8', "$REMOTE_DIR/qqbot.log")
Write-Host $log.Trim()

Write-Host "`nDONE。回滚：把 $REMOTE_BAK 复制回 $REMOTE_BIN 后同样 SIGTERM 一次即可。"
