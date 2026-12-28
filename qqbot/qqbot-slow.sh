#!/system/bin/sh
OUT=/sdcard/Download/qqbot-slow.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"
date '+%F %T %Z' >> "$OUT"
echo "=== LOG TAIL 220 ===" >> "$OUT"
tail -n 220 /root/deploy/qqbot/qqbot.log >> "$OUT" 2>&1
echo "=== GATEWAY HEALTH ===" >> "$OUT"
# 不打印 key，只看账号健康数
curl -s --max-time 4 http://127.0.0.1:7863/healthz >> "$OUT" 2>&1
echo "" >> "$OUT"
echo "=== PROCS ===" >> "$OUT"
ps aux | grep -E '[q]qbot|[n]ode' | head -12 >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
