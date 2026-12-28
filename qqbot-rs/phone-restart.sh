#!/system/bin/sh
# 用 .new 替换正在跑的旧二进制，重启 sidecar。
# RS_GATEWAY_KEY 由调用方在同一 shell 里 export 后 source 本脚本，绝不写进脚本文件。
OUT=/sdcard/Download/rs-restart.txt
: > "$OUT"
cd /root/deploy/qqbot-rs || exit 1
# 旧进程命令行是 './qqbot-rs --addr'（相对路径），绝对路径 pattern 匹配不到；
# 用 pkill -f 'qqbot-rs --addr' 覆盖，再按 PID 文件兜底。
pkill -f 'qqbot-rs --addr' 2>/dev/null
if [ -f /root/deploy/qqbot-rs/pid ]; then kill "$(cat /root/deploy/qqbot-rs/pid)" 2>/dev/null; fi
sleep 2
mv -f qqbot-rs.new qqbot-rs
chmod +x qqbot-rs
echo "KEY_SET=${RS_GATEWAY_KEY:+yes}" >> "$OUT"
# 除 key 外全部用回环默认值（与 Rust Env::from_env 一致），不依赖调用方 export。
# 只把唯一需要保密的 RS_GATEWAY_KEY 从交互 shell 带进来。
RS_GATEWAY="${RS_GATEWAY:-http://127.0.0.1:7863/v1}"
RS_MODEL="${RS_MODEL:-cn:deepseek-v4-flash}"
RS_CORDIS="${RS_CORDIS:-http://127.0.0.1:8091}"
RS_SELF="${RS_SELF:-http://127.0.0.1:8093}"
RS_AUTONOMY_INTERVAL="${RS_AUTONOMY_INTERVAL:-3600}"
RS_AUTONOMY_ROUNDS="${RS_AUTONOMY_ROUNDS:-3}"
RS_AUTONOMY_AUTO="${RS_AUTONOMY_AUTO:-1}"
setsid env RS_GATEWAY="$RS_GATEWAY" RS_GATEWAY_KEY="$RS_GATEWAY_KEY" RS_MODEL="$RS_MODEL" \
  RS_CORDIS="$RS_CORDIS" RS_SELF="$RS_SELF" \
  RS_AUTONOMY_INTERVAL="$RS_AUTONOMY_INTERVAL" RS_AUTONOMY_ROUNDS="$RS_AUTONOMY_ROUNDS" \
  RS_AUTONOMY_AUTO="$RS_AUTONOMY_AUTO" \
  ./qqbot-rs --addr 127.0.0.1:8093 --data ./data >> "$OUT" 2>&1 &
echo "PID=$!" >> "$OUT"
sleep 2
echo "=== ps ===" >> "$OUT"
ps aux | grep '[q]qbot-rs --addr' >> "$OUT" 2>&1
echo "=== done ===" >> "$OUT"
