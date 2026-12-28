#!/bin/bash
# fix3: rewrite autostart so NapCat is retried at most once per 300s
# (fast-login currently fails with "登录需要手Q验证"), preventing runaway
# /opt/QQ/qq processes. Also emit login guidance for the operator.
OUT=/sdcard/Download/qqbot-fix3.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"

INIT=/root/qqbot-autostart.sh
cp "$INIT" "$INIT.bak-fix3" 2>/dev/null
OLDPID=$(cat /root/.qqbot-init.lock 2>/dev/null)
[ -n "$OLDPID" ] && kill "$OLDPID" 2>>"$OUT"
# 清掉所有失败残留的 NapCat / Linux QQ 进程
pkill -f '/root/NapCat.linux.arm64/napcat.mjs' 2>>"$OUT"
sleep 1
rm -f /root/.qqbot-init.lock

cat > "$INIT" <<'INIT_EOF'
#!/bin/bash
# Autostart + watchdog. 4 proot services checked every 30s; NapCat (:8092)
# at most once per 300s because failed fast-login must not spawn endless QQ.
LOCK=/root/.qqbot-init.lock
if [ -f "$LOCK" ] && kill -0 "$(cat "$LOCK" 2>/dev/null)" 2>/dev/null; then
  exit 0
fi
echo $$ > "$LOCK"
export PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin
export HOME=/root LANG=zh_CN.UTF-8 TERM=xterm-256color
LOG=/root/qqbot-init.log
: > "$LOG"
RS_KEY=$(sed -n 's/.*"gateway_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /root/deploy/qqbot/qqbot.json 2>/dev/null | head -1)
[ -z "$RS_KEY" ] && RS_KEY=$(sed -n 's/.*"api_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /root/deploy/qqbot/qqbot.json 2>/dev/null | head -1)

start_gw()   { (cd /root/deploy/workbuddy2api && setsid ./wb2api >> wb2api.log 2>&1 < /dev/null &); }
start_nc()   {
  pkill -f '/root/NapCat.linux.arm64/napcat.mjs' 2>/dev/null
  sleep 1
  (cd /root/NapCat.linux.arm64 && setsid env ELECTRON_RUN_AS_NODE=1 NODE_OPTIONS="--unhandled-rejections=warn --max-old-space-size=512" /opt/QQ/qq /root/NapCat.linux.arm64/napcat.mjs -q 3467208422 >> /root/nc.log 2>&1 < /dev/null &)
}
start_bot()  { (cd /root/deploy/qqbot && sh supervise.sh start >> "$LOG" 2>&1); }
start_cord() { (cd /root/cordis && setsid env PATH=/root/node22/bin:$PATH NODE_OPTIONS=--max-old-space-size=1536 /root/node22/bin/node /root/cordis/host.mjs >> boot.log 2>&1 < /dev/null &); }
start_rs()   { (cd /root/deploy/qqbot-rs && setsid env RS_GATEWAY=http://127.0.0.1:7863/v1 RS_GATEWAY_KEY="$RS_KEY" RS_MODEL=cn:deepseek-v4-flash RS_CORDIS=http://127.0.0.1:8091 RS_SELF=http://127.0.0.1:8093 RS_AUTONOMY_AUTO=1 RS_AUTONOMY_INTERVAL=1800 RS_AUTONOMY_ROUNDS=3 ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> boot.log 2>&1 < /dev/null &); }
nc_up() { curl -s -m 3 http://127.0.0.1:8092/get_status 2>/dev/null | grep -q online; }

(exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null && exec 3<&- || start_gw
pgrep -f 'qqbot -config' >/dev/null 2>&1 || start_bot
pgrep -f 'host.mjs'      >/dev/null 2>&1 || start_cord
pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || start_rs
nc_up || start_nc

TICK=0
while true; do
  sleep 30
  TICK=$((TICK+1))
  if ! (exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null; then start_gw; else exec 3<&-; fi
  pgrep -f 'qqbot -config' >/dev/null 2>&1 || start_bot
  pgrep -f 'host.mjs'      >/dev/null 2>&1 || start_cord
  pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || start_rs
  # NapCat only every 10 ticks (=300s), and only if still down
  if [ $((TICK % 10)) -eq 0 ]; then nc_up || start_nc; fi
done
INIT_EOF
chmod +x "$INIT"
bash "$INIT" >> "$OUT" 2>&1 &
echo "NEW_AUTOSTART_PID=$!" >> "$OUT"

sleep 6
echo "=== NAPCAT STATUS ===" >> "$OUT"
curl -s -m 5 http://127.0.0.1:8092/get_status >> "$OUT" 2>&1; echo "" >> "$OUT"
echo "=== 4 PROOT SERVICES ===" >> "$OUT"
(ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null) | grep -E ':8090|:8091|:8093|:7863' >> "$OUT" 2>&1
echo "=== QQ PROC COUNT ===" >> "$OUT"
pgrep -fc '/root/NapCat.linux.arm64/napcat.mjs' >> "$OUT" 2>&1
echo "=== LOGIN GUIDANCE ===" >> "$OUT"
grep -a '二维码\|Login Token\|快速登录\|手Q验证\|WebUi' /root/nc.log | tail -8 >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
