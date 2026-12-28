#!/bin/bash
# Single persistent proot init: wakelock (via notification action, PC keepalive),
# qqbot + Cordis + qqbot-rs + gateway, then stay alive forever.
# No --kill-on-exit anywhere. One container only.
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export HOME=/root LANG=zh_CN.UTF-8 TERM=xterm-256color
OUT=/sdcard/Download/qqbot-boot.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "UID=$(id -u) PWD=$PWD" >> "$OUT"

RS_KEY=$(sed -n 's/.*"gateway_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /root/deploy/qqbot/qqbot.json 2>/dev/null | head -1)
[ -z "$RS_KEY" ] && RS_KEY=$(sed -n 's/.*"api_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /root/deploy/qqbot/qqbot.json 2>/dev/null | head -1)
echo "RS_KEY_LEN=${#RS_KEY}" >> "$OUT"

# Inspect helper (one-shot per boot, output to /sdcard)
[ -f /sdcard/Download/qqbot-inspect.sh ] && bash /sdcard/Download/qqbot-inspect.sh &

# 1) Gateway 7863 — workbuddy2api Go binary
echo "=== gateway ===" >> "$OUT"
if ! (exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null; then
  GDIR=/root/deploy/workbuddy2api
  BIN=$(find "$GDIR" -maxdepth 2 -type f -perm -111 2>/dev/null | grep -iE 'wb2api|workbuddy|server|gateway' | head -1)
  echo "GDIR=$GDIR BIN=$BIN" >> "$OUT"
  if [ -n "$BIN" ]; then
    (cd "$(dirname "$BIN")" && setsid "$BIN" >> /root/deploy/workbuddy2api/boot.log 2>&1 < /dev/null &)
    echo "GATEWAY_STARTED=$!" >> "$OUT"
  else
    # /root/start.sh 会弹交互式 dialog（反向 WS 设置），绝不调用。
    echo "GATEWAY_NO_BIN" >> "$OUT"; ls -la "$GDIR" >> "$OUT" 2>&1
  fi
else
  echo "7863 up" >> "$OUT"; exec 3<&-
fi

# 2) qqbot (supervisor 自愈)
echo "=== qqbot ===" >> "$OUT"
cd /root/deploy/qqbot && sh supervise.sh start >> "$OUT" 2>&1

# 3) Cordis host
echo "=== cordis ===" >> "$OUT"
if ! pgrep -f 'host.mjs' >/dev/null 2>&1; then
  cd /root/cordis || echo CORDIS_CD_FAIL >> "$OUT"
  if [ -f /root/cordis/start.sh ]; then
    setsid bash /root/cordis/start.sh >> /root/cordis/boot.log 2>&1 < /dev/null &
  else
    setsid env PATH=/root/node22/bin:$PATH NODE_OPTIONS=--max-old-space-size=1536 \
      /root/node22/bin/node /root/cordis/host.mjs >> /root/cordis/boot.log 2>&1 < /dev/null &
  fi
  echo "CORDIS_PID=$!" >> "$OUT"
else
  echo "already running" >> "$OUT"
fi

# 4) qqbot-rs sidecar
echo "=== qqbot-rs ===" >> "$OUT"
if ! pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1; then
  cd /root/deploy/qqbot-rs || echo RS_CD_FAIL >> "$OUT"
  setsid env RS_GATEWAY=http://127.0.0.1:7863/v1 RS_GATEWAY_KEY="$RS_KEY" \
    RS_MODEL=cn:deepseek-v4-flash RS_CORDIS=http://127.0.0.1:8091 \
    RS_SELF=http://127.0.0.1:8093 RS_AUTONOMY_AUTO=1 \
    RS_AUTONOMY_INTERVAL=1800 RS_AUTONOMY_ROUNDS=3 \
    ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> /root/deploy/qqbot-rs/boot.log 2>&1 < /dev/null &
  echo "RS_PID=$!" >> "$OUT"
else
  echo "already running" >> "$OUT"
fi

# 5) Lightweight in-container watchdog: every 30s, restart dead pieces.
echo "=== watchdog armed ===" >> "$OUT"
(
  while true; do
    sleep 30
    pgrep -f 'qqbot -config' >/dev/null 2>&1 || (cd /root/deploy/qqbot && sh supervise.sh start >> "$OUT" 2>&1)
    pgrep -f 'host.mjs' >/dev/null 2>&1 || (cd /root/cordis && setsid env PATH=/root/node22/bin:$PATH NODE_OPTIONS=--max-old-space-size=1536 /root/node22/bin/node /root/cordis/host.mjs >> /root/cordis/boot.log 2>&1 < /dev/null &)
    pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || (cd /root/deploy/qqbot-rs && setsid env RS_GATEWAY=http://127.0.0.1:7863/v1 RS_GATEWAY_KEY="$RS_KEY" RS_MODEL=cn:deepseek-v4-flash RS_CORDIS=http://127.0.0.1:8091 RS_SELF=http://127.0.0.1:8093 RS_AUTONOMY_AUTO=1 ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> /root/deploy/qqbot-rs/boot.log 2>&1 < /dev/null &)
  done
) &

sleep 12
echo "=== PROCS ===" >> "$OUT"; ps aux | grep -E '[q]qbot|[n]ode|[w]b2api|[w]orkbuddy' | head -15 >> "$OUT" 2>&1
echo "=== LISTEN ===" >> "$OUT"
(ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null) | grep -E ':8090|:8091|:8093|:7863' >> "$OUT" 2>&1
echo "=== DONE (init stays alive) ===" >> "$OUT"
exec sleep 100000000
