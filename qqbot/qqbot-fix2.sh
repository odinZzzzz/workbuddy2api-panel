#!/bin/bash
# Add NapCat (:8092) to the persistent autostart watchdog. Run once inside
# the proot container. Rewrites /root/qqbot-autostart.sh idempotently.
OUT=/sdcard/Download/qqbot-fix2.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"

INIT=/root/qqbot-autostart.sh
cp "$INIT" "$INIT.bak-nonc" 2>/dev/null

cat > "$INIT" <<'INIT_EOF'
#!/bin/bash
# Non-interactive autostart + watchdog for all five services.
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
start_nc()   { (cd /root/NapCat.linux.arm64 && setsid env ELECTRON_RUN_AS_NODE=1 NODE_OPTIONS="--unhandled-rejections=warn --max-old-space-size=512" /opt/QQ/qq /root/NapCat.linux.arm64/napcat.mjs -q 3467208422 >> /root/nc.log 2>&1 < /dev/null &); }
start_bot()  { (cd /root/deploy/qqbot && sh supervise.sh start >> "$LOG" 2>&1); }
start_cord() { (cd /root/cordis && setsid env PATH=/root/node22/bin:$PATH NODE_OPTIONS=--max-old-space-size=1536 /root/node22/bin/node /root/cordis/host.mjs >> boot.log 2>&1 < /dev/null &); }
start_rs()   { (cd /root/deploy/qqbot-rs && setsid env RS_GATEWAY=http://127.0.0.1:7863/v1 RS_GATEWAY_KEY="$RS_KEY" RS_MODEL=cn:deepseek-v4-flash RS_CORDIS=http://127.0.0.1:8091 RS_SELF=http://127.0.0.1:8093 RS_AUTONOMY_AUTO=1 RS_AUTONOMY_INTERVAL=1800 RS_AUTONOMY_ROUNDS=3 ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> boot.log 2>&1 < /dev/null &); }

nc_up() { curl -s -m 3 http://127.0.0.1:8092/get_status 2>/dev/null | grep -q online; }

(exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null && exec 3<&- || start_gw
nc_up || start_nc
pgrep -f 'qqbot -config' >/dev/null 2>&1 || start_bot
pgrep -f 'host.mjs'      >/dev/null 2>&1 || start_cord
pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || start_rs

while true; do
  sleep 30
  if ! (exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null; then start_gw; else exec 3<&-; fi
  nc_up || start_nc
  pgrep -f 'qqbot -config' >/dev/null 2>&1 || start_bot
  pgrep -f 'host.mjs'      >/dev/null 2>&1 || start_cord
  pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || start_rs
done
INIT_EOF
chmod +x "$INIT"

# Kill the old watchdog (it lacks NapCat) so only the new one holds the lock.
OLDPID=$(cat /root/.qqbot-init.lock 2>/dev/null)
[ -n "$OLDPID" ] && kill "$OLDPID" 2>>"$OUT"
sleep 1
rm -f /root/.qqbot-init.lock
bash "$INIT" >> "$OUT" 2>&1 &
echo "NEW_AUTOSTART_PID=$!" >> "$OUT"

sleep 30
echo "=== NAPCAT STATUS ===" >> "$OUT"
curl -s -m 5 http://127.0.0.1:8092/get_status >> "$OUT" 2>&1; echo "" >> "$OUT"
echo "=== LISTEN ===" >> "$OUT"
(ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null) | grep -E ':8090|:8091|:8092|:8093|:7863' >> "$OUT" 2>&1
echo "=== NC LOG TAIL ===" >> "$OUT"; tail -n 8 /root/nc.log >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
