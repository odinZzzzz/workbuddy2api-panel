#!/bin/bash
# 在 proot 容器内 kill 一个由 watchdog 托管的服务，验证它会被自动拉起。
OUT=/sdcard/Download/watchdog-proof.txt
: > "$OUT"
echo "TIME_START=$(date '+%F %T %Z')" >> "$OUT"
OLDPID=$(pgrep -f 'qqbot-rs --addr' | head -1)
echo "RS_PID_BEFORE=$OLDPID" >> "$OUT"
echo "HEALTH_BEFORE=$(curl -s -m 3 http://127.0.0.1:8093/healthz | head -c 60)" >> "$OUT"
if [ -n "$OLDPID" ]; then
  kill "$OLDPID" 2>>"$OUT"
  echo "KILL_EXIT=$?" >> "$OUT"
else
  echo "NO_PID_TO_KILL" >> "$OUT"
fi
sleep 3
echo "HEALTH_AFTER_KILL=$(curl -s -m 3 http://127.0.0.1:8093/healthz | head -c 60)" >> "$OUT"
echo "RS_PID_AFTER_3S=$(pgrep -f 'qqbot-rs --addr' | head -1)" >> "$OUT"
# 等 40s 覆盖一个 30s watchdog 周期
sleep 40
echo "TIME_END=$(date '+%F %T %Z')" >> "$OUT"
echo "RS_PID_AFTER_40S=$(pgrep -f 'qqbot-rs --addr' | head -1)" >> "$OUT"
echo "HEALTH_AFTER_40S=$(curl -s -m 3 http://127.0.0.1:8093/healthz | head -c 80)" >> "$OUT"
echo "=== AUTOSTART PROCS ===" >> "$OUT"
ps -A -o PID,ARGS | grep '[q]qbot-autostart.sh' >> "$OUT" 2>&1
echo DONE >> "$OUT"
