#!/system/bin/sh
grep -oE '"gateway_key"[[:space:]]*:[[:space:]]*"[^"]*"' /root/deploy/qqbot/qqbot.json | sed 's/.*: *"//;s/"//' > /sdcard/Download/gkey.txt
