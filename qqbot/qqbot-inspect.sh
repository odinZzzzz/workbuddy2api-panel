#!/bin/bash
# Append-only helper: runs INSIDE the persistent proot container.
# Dumps gateway dir + cordis dir + start scripts into /sdcard for PC to read.
OUT=/sdcard/Download/qqbot-inspect.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "=== /root/deploy/workbuddy2api ===" >> "$OUT"
ls -la /root/deploy/workbuddy2api >> "$OUT" 2>&1
echo "=== /root/start.sh ===" >> "$OUT"; cat /root/start.sh >> "$OUT" 2>&1
echo "=== all .sh under /root/deploy ===" >> "$OUT"
find /root/deploy -maxdepth 3 -type f -name '*.sh' >> "$OUT" 2>&1
echo "=== /root/.bash_history gateway lines ===" >> "$OUT"
grep -hiE '7863|gateway|wb2api|workbuddy|node.*server' /root/.bash_history 2>/dev/null | tail -30 >> "$OUT"
echo "=== procs ===" >> "$OUT"; ps aux | head -20 >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
