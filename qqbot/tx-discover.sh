#!/data/data/com.termux/files/usr/bin/sh
# Runs in NATIVE Termux shell (uid 10504). Discover how ZeroTermux launches proot
# so we can restart the container after --kill-on-exit killed it.
OUT=/sdcard/Download/tx-discover.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "UID=$(id -u) HOME=$HOME PWD=$PWD" >> "$OUT"
echo "=== HOME LIST ===" >> "$OUT"
ls -la "$HOME" >> "$OUT" 2>&1 | head -40
echo "=== ROOTFS DIRS ===" >> "$OUT"
ls -ld "$HOME"/bookworm-arm64 "$HOME"/../*arm64* 2>&1 | head -10 >> "$OUT"
echo "=== LAUNCH SCRIPTS ===" >> "$OUT"
find "$HOME" -maxdepth 2 -type f \( -name '*.sh' -o -name '*proot*' -o -name 'start*' \) 2>/dev/null | head -30 >> "$OUT"
echo "=== ZEROTERMUX CONFIG ===" >> "$OUT"
ls -la "$HOME"/.zerocore "$HOME"/.termux 2>&1 | head -30 >> "$OUT"
echo "=== SHELL HISTORY (proot cmds) ===" >> "$OUT"
grep -h 'proot' "$HOME"/.*history 2>/dev/null | tail -5 >> "$OUT"
echo "=== DONE ===" >> "$OUT"
