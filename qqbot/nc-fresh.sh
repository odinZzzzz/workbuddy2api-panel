#!/bin/bash
OUT=/sdcard/Download/nc-fresh.txt
: > "$OUT"
echo "TIME_NOW=$(date '+%F %T %Z')" >> "$OUT"
echo "=== qrcode.png real mtime (proot) ===" >> "$OUT"
ls -l --time-style=full-iso /root/NapCat.linux.arm64/qrcode.png >> "$OUT" 2>&1
echo "=== nc.log size + mtime ===" >> "$OUT"
ls -l --time-style=full-iso /root/nc.log >> "$OUT" 2>&1
echo "=== nc.log tail 30 ===" >> "$OUT"
tail -30 /root/nc.log >> "$OUT" 2>&1
echo "=== all 二维码解码URL lines (last 5) ===" >> "$OUT"
grep -a '二维码解码URL' /root/nc.log | tail -5 >> "$OUT" 2>&1
echo "=== 请扫描 / 登录失败 / 保存 lines (last 8) ===" >> "$OUT"
grep -aE '请扫描|登录失败|二维码已保存|onQRCode|快速登录' /root/nc.log | tail -8 >> "$OUT" 2>&1
echo "=== napcat / qq procs ===" >> "$OUT"
ps -A -o PID,ARGS | grep -iE '[n]apcat.mjs|[o]pt/QQ/qq|[q]q ' >> "$OUT" 2>&1
echo "=== autostart watchdog procs ===" >> "$OUT"
ps -A -o PID,ARGS | grep '[q]qbot-autostart' >> "$OUT" 2>&1
echo DONE >> "$OUT"
