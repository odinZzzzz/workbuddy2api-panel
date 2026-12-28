#!/system/bin/sh
OUT=/sdcard/Download/diag2.txt
: > "$OUT"
echo "=== pwd ===" >> "$OUT"; pwd >> "$OUT"
echo "=== deploy tree ===" >> "$OUT"; ls -la /root/deploy/qqbot/ >> "$OUT" 2>&1
echo "=== config keys ===" >> "$OUT"; grep -oE '"[a-z_]+"[[:space:]]*:[[:space:]]*("[^"]*"|true|false|[0-9]+)' /root/deploy/qqbot/qqbot.json | grep -E 'gateway|model|self|tool|timeout|listen|key' >> "$OUT" 2>&1
echo "=== ps ===" >> "$OUT"; ps aux | grep -E '[q]qbot|[c]ordis|[n]ode' >> "$OUT" 2>&1
echo "=== log tail 30 ===" >> "$OUT"; tail -n 30 /root/deploy/qqbot/qqbot.log >> "$OUT" 2>&1
echo "=== status with key ===" >> "$OUT"
K=$(sed -n 's/.*"gateway_key"[[:space:]]*:[[:space:]]*"\([^"]*\)".*/\1/p' /root/deploy/qqbot/qqbot.json)
echo "keylen=${#K}" >> "$OUT"
wget -qO- --header="Authorization: Bearer $K" http://127.0.0.1:7863/status >> "$OUT" 2>&1
echo "" >> "$OUT"
echo "=== chat probe ===" >> "$OUT"
echo '{"model":"cn:deepseek-v4-flash","messages":[{"role":"user","content":"????????"}],"stream":false}' > /sdcard/Download/cp.json
wget -qO- --header="Authorization: Bearer $K" --header="Content-Type: application/json" --post-file=/sdcard/Download/cp.json http://127.0.0.1:7863/v1/chat/completions >> "$OUT" 2>&1
echo "" >> "$OUT"
