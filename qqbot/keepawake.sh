#!/system/bin/sh
# Run inside ZeroTermux proot. Android /system/bin/am is bound into proot;
# caller is Termux (uid 10504) so its non-exported service is reachable.
OUT=/sdcard/Download/keepawake.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "=== AM ===" >> "$OUT"; ls -l /system/bin/am >> "$OUT" 2>&1
echo "=== RUN ===" >> "$OUT"
/system/bin/am startservice --user 0 -a com.termux.service_wake_lock com.termux/com.termux.app.TermuxService >> "$OUT" 2>&1
echo "EXIT=$?" >> "$OUT"
echo "=== DONE ===" >> "$OUT"
