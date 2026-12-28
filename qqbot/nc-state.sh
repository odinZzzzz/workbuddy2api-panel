#!/bin/bash
OUT=/sdcard/Download/nc-state.txt
: > "$OUT"
echo "TIME=$(date '+%F %T %Z')" >> "$OUT"
echo "=== nc.log last 12 ===" >> "$OUT"
grep -aE '快速登录|手Q验证|WebUi|二维码|Login Token|online|error|ERROR' /root/nc.log | tail -12 >> "$OUT" 2>&1
echo "=== 8092 get_status ===" >> "$OUT"
curl -s -m 4 http://127.0.0.1:8092/get_status >> "$OUT" 2>&1; echo "" >> "$OUT"
echo "=== napcat procs ===" >> "$OUT"
ps -A -o PID,ARGS | grep -E '[n]apcat.mjs|[/]opt/QQ/qq' >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
