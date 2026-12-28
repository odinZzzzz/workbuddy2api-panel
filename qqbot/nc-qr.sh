#!/bin/bash
# 强制把 proot 内「当前最新」的 NapCat 二维码拷到 /sdcard，并写出新鲜度证据。
# 关键：NapCat 每约 2 分钟重写 qrcode.png，必须每次重新 cp，不能用旧副本。
rm -f /sdcard/Download/napcat-qrcode.png
cp /root/NapCat.linux.arm64/qrcode.png /sdcard/Download/napcat-qrcode.png 2>/dev/null
OUT=/sdcard/Download/nc-qr.txt
: > "$OUT"
echo "TIME=$(date '+%F %T %Z')" >> "$OUT"
echo "SRC_EPOCH=$(stat -c '%Y' /root/NapCat.linux.arm64/qrcode.png 2>&1)" >> "$OUT"
echo "SRC_MTIME=$(stat -c '%y' /root/NapCat.linux.arm64/qrcode.png 2>&1)" >> "$OUT"
echo "SRC_BYTES=$(stat -c '%s' /root/NapCat.linux.arm64/qrcode.png 2>&1)" >> "$OUT"
echo "LATEST_URL=$(grep -a '二维码解码URL' /root/nc.log | tail -1)" >> "$OUT"
echo "COPIED_BYTES=$(stat -c '%s' /sdcard/Download/napcat-qrcode.png 2>&1)" >> "$OUT"
echo DONE >> "$OUT"
