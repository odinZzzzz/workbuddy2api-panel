#!/system/bin/sh
# 在 ZeroTermux proot Debian 内装好并自检 qqbot-rs，结果写到 /sdcard/Download/rs-result.txt
OUT=/sdcard/Download/rs-result.txt
: > "$OUT"
echo "=== uname ===" >> "$OUT"
uname -a >> "$OUT" 2>&1
mkdir -p /root/deploy/qqbot-rs/data
cp /sdcard/Download/qqbot-rs /root/deploy/qqbot-rs/qqbot-rs
chmod +x /root/deploy/qqbot-rs/qqbot-rs
echo "=== file ===" >> "$OUT"
ls -l /root/deploy/qqbot-rs/qqbot-rs >> "$OUT" 2>&1
echo "=== selftest ===" >> "$OUT"
/root/deploy/qqbot-rs/qqbot-rs --selftest >> "$OUT" 2>&1
echo "SELFTEST_EXIT=$?" >> "$OUT"
echo "=== version ===" >> "$OUT"
/root/deploy/qqbot-rs/qqbot-rs --version >> "$OUT" 2>&1
echo "=== done ===" >> "$OUT"
