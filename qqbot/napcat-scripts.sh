#!/bin/bash
OUT=/sdcard/Download/napcat-scripts.txt
: > "$OUT"
echo "=== /root/start-all.sh ===" >> "$OUT"; cat /root/start-all.sh >> "$OUT" 2>&1
echo "=== /root/napcat.sh ===" >> "$OUT"; cat /root/napcat.sh >> "$OUT" 2>&1
echo "=== NapCat.linux.arm64/napcat.sh ===" >> "$OUT"; cat /root/NapCat.linux.arm64/napcat.sh >> "$OUT" 2>&1
echo "=== napcat.log ===" >> "$OUT"; cat /root/napcat.log >> "$OUT" 2>&1
echo "=== nc.log tail ===" >> "$OUT"; tail -n 25 /root/nc.log >> "$OUT" 2>&1
echo "=== onebot11_3467208422.json ===" >> "$OUT"; cat /root/NapCat.linux.arm64/config/onebot11_3467208422.json >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
