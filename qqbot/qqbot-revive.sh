#!/system/bin/sh
# Run inside ZeroTermux (native or proot). Restart every bot service that
# Android killed while the screen was locked. Idempotent.
OUT=/sdcard/Download/qqbot-revive.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"
echo "UID=$(id -u) PWD=$PWD" >> "$OUT"

cd /root/deploy/qqbot || { echo CD_FAIL >> "$OUT"; exit 1; }
echo "=== qqbot supervisor ===" >> "$OUT"
sh supervise.sh start >> "$OUT" 2>&1

echo "=== cordis host ===" >> "$OUT"
if ! pgrep -f 'node /root/cordis/host.mjs' >/dev/null 2>&1; then
  cd /root/cordis || echo CORDIS_CD_FAIL >> "$OUT"
  setsid /root/node22/bin/node /root/cordis/host.mjs >> /root/cordis/host.log 2>&1 < /dev/null &
  echo "CORDIS_PID=$!" >> "$OUT"
else
  echo "already running" >> "$OUT"
fi

echo "=== qqbot-rs ===" >> "$OUT"
if ! pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1; then
  cd /root/deploy/qqbot-rs || echo RS_CD_FAIL >> "$OUT"
  # 凭据从已有环境继承（交互 shell 里 export 过），不写盘
  setsid env RS_GATEWAY="${RS_GATEWAY:-http://127.0.0.1:7863/v1}" \
    RS_GATEWAY_KEY="${RS_GATEWAY_KEY:-}" RS_MODEL="${RS_MODEL:-cn:deepseek-v4-flash}" \
    RS_CORDIS="${RS_CORDIS:-http://127.0.0.1:8091}" RS_SELF="${RS_SELF:-http://127.0.0.1:8093}" \
    RS_AUTONOMY_AUTO=1 RS_AUTONOMY_INTERVAL=1800 RS_AUTONOMY_ROUNDS=3 \
    ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> /root/deploy/qqbot-rs/restart.log 2>&1 < /dev/null &
  echo "RS_PID=$!" >> "$OUT"
else
  echo "already running" >> "$OUT"
fi

echo "=== gateway 7863 ===" >> "$OUT"
# 7863 由宿主进程提供；若它也没了，记录事实，等下一层处理
(exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null && { echo "7863 up" >> "$OUT"; exec 3<&-; } || echo "7863 DOWN" >> "$OUT"

sleep 5
echo "=== PROCS ===" >> "$OUT"
ps aux | grep -E '[q]qbot|[n]ode /root/cordis' | head -10 >> "$OUT" 2>&1
echo "=== LISTEN ===" >> "$OUT"
(command -v ss >/dev/null && ss -ltn | grep -E ':8090|:8091|:8092|:8093|:7863') >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
