#!/system/bin/sh
# 后台常驻 qqbot-rs sidecar（proot 内），日志写 /sdcard/Download/rs-start.txt
OUT=/sdcard/Download/rs-start.txt
: > "$OUT"
pkill -f '/root/deploy/qqbot-rs/qqbot-rs' 2>/dev/null
sleep 1
cd /root/deploy/qqbot-rs || exit 1
setsid ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> "$OUT" 2>&1 &
echo "PID=$!" >> "$OUT"
sleep 2
echo "=== ps ===" >> "$OUT"
ps aux | grep '[q]qbot-rs' >> "$OUT" 2>&1
echo "=== data ===" >> "$OUT"
ls -l ./data >> "$OUT" 2>&1
echo "=== done ===" >> "$OUT"
