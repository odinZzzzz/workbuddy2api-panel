#!/data/data/com.termux/files/usr/bin/bash
# Native-side: try wakelock via direct am (caller = Termux uid 10504), then
# run a ONE-SHOT proot discover to learn how gateway 7863 is started.
unset LD_PRELOAD
cd "$HOME" || exit 1
OUT=/sdcard/Download/tx-discover2.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "=== WAKELOCK via am (native uid 10504) ===" >> "$OUT"
/system/bin/am startservice --user 0 -a com.termux.service_wake_lock \
  com.termux/com.termux.app.TermuxService >> "$OUT" 2>&1
echo "AM_EXIT=$?" >> "$OUT"
sleep 1
echo "=== POWER ===" >> "$OUT"
/system/bin/dumpsys power 2>/dev/null | grep -iE 'PARTIAL_WAKE_LOCK|mHoldingWakeLockSuspendBlocker' >> "$OUT"

# One-shot proot to inspect /root/deploy/workbuddy2api
exec proot \
  --bind=/vendor --bind=/system --bind=/data/data/com.termux/files/usr \
  --bind=/storage --bind=/storage/self/primary:/sdcard \
  --bind=/data/data/com.termux/files/home --bind=/data/data/com.termux/cache \
  --bind=/data/dalvik-cache --bind=bookworm-arm64/tmp:/dev/shm \
  --bind=bookworm-arm64/etc/proc/.sysctl_entry_cap_last_cap:/proc/sys/kernel/cap_last_cap \
  --bind=bookworm-arm64/etc/proc/.vmstat:/proc/vmstat \
  --bind=bookworm-arm64/etc/proc/.version:/proc/version \
  --bind=bookworm-arm64/etc/proc/.uptime:/proc/uptime \
  --bind=bookworm-arm64/etc/proc/.stat:/proc/stat \
  --bind=bookworm-arm64/etc/proc/.loadavg:/proc/loadavg \
  --bind=bookworm-arm64/etc/proc/.bus/input/devices:/proc/bus/input/devices \
  --bind=bookworm-arm64/etc/proc/.modules:/proc/modules --bind=/sys \
  --bind=/proc/self/fd/2:/dev/stderr --bind=/proc/self/fd/1:/dev/stdout \
  --bind=/proc/self/fd/0:/dev/stdin --bind=/proc/self/fd:/dev/fd \
  --bind=/proc --bind=/dev/urandom:/dev/random \
  --bind=/data/data/com.termux/files/usr/tmp:/tmp \
  --bind=/data/data/com.termux/files:bookworm-arm64/termux --bind=/dev \
  --root-id --cwd=/root -L --kernel-release=6.2.1-perf \
  --sysvipc --link2symlink --kill-on-exit \
  --rootfs=bookworm-arm64/ \
  /usr/bin/env -i HOME=/root LANG=zh_CN.UTF-8 TERM=xterm-256color \
  /bin/bash /sdcard/Download/qqbot-discover.sh
