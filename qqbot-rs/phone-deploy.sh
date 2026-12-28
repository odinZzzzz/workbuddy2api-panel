#!/system/bin/sh
# 在 proot 内替换 qqbot-rs 并带凭据重启（凭据只通过环境变量传入，不写盘）
OUT=/sdcard/Download/rs-deploy.txt
: > "$OUT"
cp /sdcard/Download/qqbot-rs /root/deploy/qqbot-rs/qqbot-rs.new
chmod +x /root/deploy/qqbot-rs/qqbot-rs.new
echo "=== selftest new binary ===" >> "$OUT"
/root/deploy/qqbot-rs/qqbot-rs.new --selftest >> "$OUT" 2>&1
echo "SELFTEST_EXIT=$?" >> "$OUT"
echo "=== version ===" >> "$OUT"
/root/deploy/qqbot-rs/qqbot-rs.new --version >> "$OUT" 2>&1
echo "=== done ===" >> "$OUT"
