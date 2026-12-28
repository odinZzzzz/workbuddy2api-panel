#!/system/bin/sh
# Written to /sdcard/Download, executed in Termux. We may be inside proot
# (`exit` returns to native Termux shell). So: try native wakelock first;
# if that binary is missing, exit proot and retry in the native shell.
OUT=/sdcard/Download/tx-wakelock.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "UID=$(id -u) PATH=$PATH" >> "$OUT"
echo "PWD=$PWD" >> "$OUT"
if command -v termux-wake-lock >/dev/null 2>&1; then
  echo "=== NATIVE WAKELOCK ===" >> "$OUT"
  termux-wake-lock >> "$OUT" 2>&1
  echo "EXIT=$?" >> "$OUT"
else
  echo "=== NOT NATIVE (proot) -> leave proot ===" >> "$OUT"
  # 退出 proot 后，Termux 原生 shell 会继续执行下面这行（写进输入队列由调用方补）
fi
echo "=== DONE ===" >> "$OUT"
