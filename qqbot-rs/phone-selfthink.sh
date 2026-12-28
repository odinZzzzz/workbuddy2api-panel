#!/system/bin/sh
OUT=/sdcard/Download/selfthink-query.txt
: > "$OUT"
echo "=== TIME ===" >> "$OUT"
date '+%F %T %Z' >> "$OUT"
echo "=== selfthink/agenda/explore/wrapup ????? ===" >> "$OUT"
grep -anE 'selfthink|agenda|explore|wrap|dropped|DSML|tool:|reply' /root/deploy/qqbot/qqbot.log >> "$OUT" 2>&1
echo "=== ?????? ===" >> "$OUT"
wc -l /root/deploy/qqbot/qqbot.log >> "$OUT"
cp /root/deploy/qqbot/qqbot.log /sdcard/Download/qqbot-full.log
echo "=== RUST autonomy status ===" >> "$OUT"
echo "=== RUST trace.jsonl ?? 30 ? ===" >> "$OUT"
tail -n 30 /root/deploy/qqbot-rs/data/trace.jsonl >> "$OUT" 2>&1
echo "=== RUST agenda.jsonl ?? ===" >> "$OUT"
cat /root/deploy/qqbot-rs/data/agenda.jsonl >> "$OUT" 2>&1
echo "=== Cordis plugins ===" >> "$OUT"
ls -1 /root/cordis/plugins/*.mjs >> "$OUT" 2>&1
echo "=== ps ===" >> "$OUT"
ps aux | grep -E '[q]qbot' >> "$OUT" 2>&1
