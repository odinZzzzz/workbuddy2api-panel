#!/data/data/com.termux/files/usr/bin/bash
# ZeroTermux native-side launcher: start the proot container with bot services,
# hold a wakelock via the Termux notification action, and keep the container alive.
# No root, no Magisk. Replaces bookworm-arm64.sh for unattended operation.
unset LD_PRELOAD
cd "$HOME" || exit 1
OUT=/sdcard/Download/qqbot-boot-native.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"

# 1) Acquire Termux wakelock (CPU + WiFi stay on while screen is locked).
#    Caller here IS Termux (uid 10504), so its own non-exported service is allowed.
/system/bin/am startservice --user 0 -a com.termux.service_wake_lock \
  com.termux/com.termux.app.TermuxService >> "$OUT" 2>&1
echo "WAKELOCK_AM_EXIT=$?" >> "$OUT"
sleep 1
/system/bin/dumpsys power 2>/dev/null | grep -iE 'PARTIAL_WAKE_LOCK|mHoldingWakeLockSuspendBlocker' >> "$OUT"

# 2) Kill any stale container processes to avoid duplicate listeners
pkill -f 'bookworm-arm64/etc/proc' 2>/dev/null
pkill -f 'qqbot -config' 2>/dev/null
pkill -f 'node /root/cordis/host.mjs' 2>/dev/null
pkill -f 'qqbot-rs --addr' 2>/dev/null
sleep 1

# 3) Launch proot with the SAME binds as bookworm-arm64.sh, but run our init.
#    --kill-on-exit removed: our init execs `sleep infinity` so the container
#    never exits, and the bot services survive screen-off / adb reconnect.
BOOT=/sdcard/Download/qqbot-boot.sh
exec proot \
  --bind=/vendor --bind=/system \
  --bind=/data/data/com.termux/files/usr \
  --bind=/storage --bind=/storage/self/primary:/sdcard \
  --bind=/data/data/com.termux/files/home \
  --bind=/data/data/com.termux/cache \
  --bind=/data/dalvik-cache \
  --bind=bookworm-arm64/tmp:/dev/shm \
  --bind=bookworm-arm64/etc/proc/.sysctl_entry_cap_last_cap:/proc/sys/kernel/cap_last_cap \
  --bind=bookworm-arm64/etc/proc/.vmstat:/proc/vmstat \
  --bind=bookworm-arm64/etc/proc/.version:/proc/version \
  --bind=bookworm-arm64/etc/proc/.uptime:/proc/uptime \
  --bind=bookworm-arm64/etc/proc/.stat:/proc/stat \
  --bind=bookworm-arm64/etc/proc/.loadavg:/proc/loadavg \
  --bind=bookworm-arm64/etc/proc/.bus/input/devices:/proc/bus/input/devices \
  --bind=bookworm-arm64/etc/proc/.modules:/proc/modules \
  --bind=/sys \
  --bind=/proc/self/fd/2:/dev/stderr --bind=/proc/self/fd/1:/dev/stdout \
  --bind=/proc/self/fd/0:/dev/stdin --bind=/proc/self/fd:/dev/fd \
  --bind=/proc --bind=/dev/urandom:/dev/random \
  --bind=/data/data/com.termux/files/usr/tmp:/tmp \
  --bind=/data/data/com.termux/files:bookworm-arm64/termux \
  --bind=/dev \
  --root-id --cwd=/root -L --kernel-release=6.2.1-perf \
  --sysvipc --link2symlink \
  --rootfs=bookworm-arm64/ \
  /usr/bin/env -i HOME=/root LANG=zh_CN.UTF-8 TERM=xterm-256color \
  /bin/bash "$BOOT"
