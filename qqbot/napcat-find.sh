#!/bin/bash
OUT=/sdcard/Download/napcat-find.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T' >> "$OUT"
echo "=== /root top ===" >> "$OUT"; ls -la /root >> "$OUT" 2>&1
echo "=== find napcat/onebot under /root (maxdepth 4) ===" >> "$OUT"
find /root -maxdepth 4 \( -iname '*napcat*' -o -iname '*onebot*' -o -iname '*qqnt*' \) >> "$OUT" 2>&1 | head -40
echo "=== qqbot.json onebot lines ===" >> "$OUT"
grep -inE 'onebot|8092|napcat' /root/deploy/qqbot/qqbot.json >> "$OUT" 2>&1
echo "=== bash_history napcat hints ===" >> "$OUT"
grep -hiE 'napcat|8092|onebot|qqnt|ELECTRON_RUN_AS_NODE' /root/.bash_history 2>/dev/null | tail -25 >> "$OUT"
echo "=== /opt (android QQ) ===" >> "$OUT"; ls -la /opt 2>/dev/null | head -20 >> "$OUT"
echo "=== DONE ===" >> "$OUT"
