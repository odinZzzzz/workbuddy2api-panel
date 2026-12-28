#!/bin/bash
# One-shot fixer run INSIDE the persistent proot container.
# 1) Remove `bash start.sh` from /root/.bashrc (that whiptail wizard blocks
#    every login shell). 2) Install a non-interactive autostart init that
#    boots gateway / qqbot / cordis / qqbot-rs with a watchdog, but only once.
OUT=/sdcard/Download/qqbot-fix.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"; date '+%F %T %Z' >> "$OUT"

# --- 1) neuter the wizard ---------------------------------------------------
cp /root/.bashrc /root/.bashrc.bak-keepalive 2>/dev/null
sed -i '/^[[:space:]]*bash[[:space:]]\+start\.sh[[:space:]]*$/d' /root/.bashrc
echo "=== bashrc tail ===" >> "$OUT"; tail -5 /root/.bashrc >> "$OUT" 2>&1

# --- 2) install autostart init (idempotent, silent) ------------------------
INIT=/root/qqbot-autostart.sh
cat > "$INIT" <<'INIT_EOF'
#!/bin/bash
# Non-interactive autostart: called from /root/.bashrc with `bash ... &`.
# Guards with a lockfile so only one watchdog exists per container.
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
start_bot()  { (cd /root/deploy/qqbot && sh supervise.sh start >> "$LOG" 2>&1); }
start_cord() { (cd /root/cordis && setsid env PATH=/root/node22/bin:$PATH NODE_OPTIONS=--max-old-space-size=1536 /root/node22/bin/node /root/cordis/host.mjs >> boot.log 2>&1 < /dev/null &); }
start_rs()   { (cd /root/deploy/qqbot-rs && setsid env RS_GATEWAY=http://127.0.0.1:7863/v1 RS_GATEWAY_KEY="$RS_KEY" RS_MODEL=cn:deepseek-v4-flash RS_CORDIS=http://127.0.0.1:8091 RS_SELF=http://127.0.0.1:8093 RS_AUTONOMY_AUTO=1 RS_AUTONOMY_INTERVAL=1800 RS_AUTONOMY_ROUNDS=3 ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> boot.log 2>&1 < /dev/null &); }

(exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null && exec 3<&- || start_gw
pgrep -f 'qqbot -config' >/dev/null 2>&1 || start_bot
pgrep -f 'host.mjs'     >/dev/null 2>&1 || start_cord
pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || start_rs

while true; do
  sleep 30
  if ! (exec 3<>/dev/tcp/127.0.0.1/7863) 2>/dev/null; then start_gw; else exec 3<&-; fi
  pgrep -f 'qqbot -config' >/dev/null 2>&1 || start_bot
  pgrep -f 'host.mjs'      >/dev/null 2>&1 || start_cord
  pgrep -f 'qqbot-rs --addr' >/dev/null 2>&1 || start_rs
done
INIT_EOF
chmod +x "$INIT"

# Append autostart line to bashrc (only once)
grep -q 'qqbot-autostart.sh' /root/.bashrc || \
  printf '\n# QQ bot 静默自愈（替代原来的 start.sh 向导）\nbash /root/qqbot-autostart.sh >/dev/null 2>&1 &\n' >> /root/.bashrc
echo "=== bashrc after ===" >> "$OUT"; tail -4 /root/.bashrc >> "$OUT" 2>&1

# --- 3) launch it right now (without needing a new login) ------------------
bash "$INIT" >> "$OUT" 2>&1 &
echo "AUTOSTART_PID=$!" >> "$OUT"
sleep 12
echo "=== LISTEN ===" >> "$OUT"
(ss -ltn 2>/dev/null || netstat -ltn 2>/dev/null) | grep -E ':8090|:8091|:8093|:7863' >> "$OUT" 2>&1
echo "=== PROCS ===" >> "$OUT"; ps aux | grep -E '[w]b2api|[q]qbot|[h]ost.mjs' | head -12 >> "$OUT" 2>&1
echo "=== DONE ===" >> "$OUT"
