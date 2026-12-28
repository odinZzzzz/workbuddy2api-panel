#!/bin/bash
# Runs INSIDE the already-persistent proot container. No nested proot, no
# /root/start.sh (that is a whiptail wizard), no am. Starts all four services
# and watchdogs them; stays alive so the container never exits.
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export HOME=/root LANG=zh_CN.UTF-8 TERM=xterm-256color
OUT=/sdcard/Download/qqbot-init.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "UID=$(id -u) PWD=$PWD" >> "$OUT"

RS_KEY=$(sed -n 's/.*"gateway_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /root/deploy/qqbot/qqbot.json 2>/dev/null | head -1)
[ -z "$RS_KEY" ] && RS_KEY=$(sed -n 's/.*"api_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /root/deploy/qqbot/qqbot.json 2>/dev/null | head -1)
echo "RS_KEY_LEN=${#RS_KEY}" >> "$OUT"

# 1) gateway 7863 = wb2api binary with config.json in its own dir
if ! (exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null; then
  echo "=== gateway: start wb2api ===" >> "$OUT"
  (cd /root/deploy/workbuddy2api && setsid ./wb2api >> wb2api.log 2>&1 < /dev/null &)
  echo "GW_PID=$!" >> "$OUT"
else
  echo "=== gateway: 7863 up ===" >> "$OUT"; exec 3<&-
fi

# 2) qqbot (own supervisor)
echo "=== qqbot ===" >> "$OUT"
(cd /root/deploy/qqbot && sh supervise.sh start) >> "$OUT" 2>&1

# 3) Cordis host
echo "=== cordis ===" >> "$OUT"
if ! pgrep -f 'host.mjs' >/dev/null 2>&1; then
  if [ -f /root/cordis/start.sh ]; then
    (cd /root/cordis && setsid bash start.sh >> boot.log 2>&1 < /dev/null &)
  else
    (cd /root/cordis && setsid env PATH=/root/node22/bin:$PATH NODE_OPTIONS=--max-old-space-size=1536 /root/node22/bin/node /root/cordis/host.mjs >> boot.log 2>&1 < /dev/null &)
  fi
  echo "CORDIS_PID=$!" >> "$OUT"
else
  echo "already running" >> "$OUT"
fi

# 4) qqbot-rs
echo "=== qqbot-rs ===" >> "$OUT"
if ! pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1; then
  (cd /root/deploy/qqbot-rs && setsid env RS_GATEWAY=http://127.0.0.1:7863/v1 RS_GATEWAY_KEY="$RS_KEY" RS_MODEL=cn:deepseek-v4-flash RS_CORDIS=http://127.0.0.1:8091 RS_SELF=http://127.0.0.1:8093 RS_AUTONOMY_AUTO=1 RS_AUTONOMY_INTERVAL=1800 RS_AUTONOMY_ROUNDS=3 ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> boot.log 2>&1 < /dev/null &)
  echo "RS_PID=$!" >> "$OUT"
else
  echo "already running" >> "$OUT"
fi

# 5) watchdog: restart any dead service every 30s
(
  while true; do
    sleep 30
    if ! (exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null; then
      (cd /root/deploy/workbuddy2api && setsid ./wb2api >> wb2api.log 2>&1 < /dev/null &)
    else exec 3<&-; fi
    pgrep -f 'qqbot -config' >/dev/null 2>&1 || (cd /root/deploy/qqbot && sh supervise.sh start >> "$OUT" 2>&1)
    pgrep -f 'host.mjs' >/dev/null 2>&1 || (cd /root/cordis && setsid env PATH=/root/node22/bin:$PATH NODE_OPTIONS=--max-old-space-size=1536 /root/node22/bin/node /root/cordis/host.mjs >> boot.log 2>&1 < /dev/null &)
    pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || (cd /root/deploy/qqbot-rs && setsid env RS_GATEWAY=http://127.0.0.1:7863/v1 RS_GATEWAY_KEY="$RS_KEY" RS_MODEL=cn:deepseek-v4-flash RS_CORDIS=http://127.0.0.1:8091 RS_SELF=http://127.0.0.1:8093 RS_AUTONOMY_AUTO=1 ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> boot.log 2>&1 < /dev/null &)
  done
) &

sleep 12
echo "=== LISTEN ===" >> "$OUT"
(ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null) | grep -E ':8090|:8091|:8093|:7863' >> "$OUT" 2>&1
echo "=== DONE (init alive) ===" >> "$OUT"
exec sleep 100000000
