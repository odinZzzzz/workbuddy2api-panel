#!/bin/bash
OUT=/sdcard/Download/napcat-config.txt
: > "$OUT"
echo "=== napcat.json ===" >> "$OUT"; cat /root/NapCat.linux.arm64/config/napcat.json >> "$OUT" 2>&1
echo "=== napcat_3467208422.json ===" >> "$OUT"; cat /root/NapCat.linux.arm64/config/napcat_3467208422.json >> "$OUT" 2>&1
echo "=== onebot11_3467208422.json ===" >> "$OUT"; cat /root/NapCat.linux.arm64/config/onebot11_3467208422.json >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
