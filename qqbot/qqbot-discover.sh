#!/bin/bash
# Runs INSIDE proot. Discovery only: who served 7863 before, what is deployed.
OUT=/sdcard/Download/qqbot-discover.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "=== /root/deploy ===" >> "$OUT"; ls -la /root/deploy >> "$OUT" 2>&1
echo "=== all start.sh ===" >> "$OUT"
find /root -maxdepth 3 -type f \( -name 'start.sh' -o -name 'supervise.sh' -o -name '*.service' \) 2>/dev/null | head -40 >> "$OUT"
echo "=== 7863 owner via /proc (if any) ===" >> "$OUT"
for p in /proc/[0-9]*; do
  ls -l "$p/fd" 2>/dev/null | grep -q 'socket' || continue
  grep -qi 'workbuddy\|wb2api\|gateway' "$p/cmdline" 2>/dev/null && { tr '\0' ' ' < "$p/cmdline"; echo; } >> "$OUT" 2>&1
done
echo "=== systemctl / pm2 / node procs ===" >> "$OUT"
ps aux | grep -E '[w]orkbuddy|[w]b2api|[g]ateway|[n]ode|[p]ython|[g]o ' | head -20 >> "$OUT" 2>&1
echo "=== bash_history hints ===" >> "$OUT"
grep -hiE '7863|gateway|wb2api|workbuddy' /root/.bash_history 2>/dev/null | tail -20 >> "$OUT"
echo "=== DONE ===" >> "$OUT"
