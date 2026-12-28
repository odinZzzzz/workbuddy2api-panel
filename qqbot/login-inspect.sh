#!/bin/bash
OUT=/sdcard/Download/login-inspect.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T' >> "$OUT"
echo "=== /root/.bash_profile ===" >> "$OUT"; cat /root/.bash_profile >> "$OUT" 2>&1
echo "=== /root/.profile ===" >> "$OUT"; cat /root/.profile >> "$OUT" 2>&1
echo "=== /root/.bashrc ===" >> "$OUT"; cat /root/.bashrc >> "$OUT" 2>&1
echo "=== /etc/profile.d ===" >> "$OUT"; ls -la /etc/profile.d/ >> "$OUT" 2>&1
echo "=== grep start.sh in all profiles ===" >> "$OUT"
grep -rn 'start.sh' /root/.bash_profile /root/.profile /root/.bashrc /etc/profile /etc/profile.d/ /etc/bash.bashrc 2>/dev/null >> "$OUT"
echo "=== gateway config.json (head) ===" >> "$OUT"; head -40 /root/deploy/workbuddy2api/config.json >> "$OUT" 2>&1
echo "=== existing autostart hints ===" >> "$OUT"
ls -la /root/.termux /data/data/com.termux/files/home/.termux 2>/dev/null >> "$OUT"
echo "=== DONE ===" >> "$OUT"
