#!/bin/bash
# 探 NapCat 当前登录状态 + 找密码登录入口（WebUI / HTTP API / 配置）
OUT=/sdcard/Download/nc-login-inspect.txt
: > "$OUT"
echo "TIME=$(date '+%F %T %Z')" >> "$OUT"
echo "=== 8092 get_status ===" >> "$OUT"
curl -s -m 4 http://127.0.0.1:8092/get_status >> "$OUT" 2>&1
echo "" >> "$OUT"
echo "=== nc.log tail 25 ===" >> "$OUT"
tail -25 /root/nc.log >> "$OUT" 2>&1
echo "=== WebUI 端口/token (last 6) ===" >> "$OUT"
grep -aE 'WebUi|Login Token|Current WebUi' /root/nc.log | tail -6 >> "$OUT" 2>&1
echo "=== 登录相关日志 (last 10) ===" >> "$OUT"
grep -aE '快速登录|密码|扫码|请扫描|登录失败|登录成功|onQRCode|Sign|sign' /root/nc.log | tail -10 >> "$OUT" 2>&1
echo "=== NapCat 根目录 ===" >> "$OUT"
ls -la /root/NapCat.linux.arm64/ >> "$OUT" 2>&1 | head -40
echo "=== version / package.json ===" >> "$OUT"
cat /root/NapCat.linux.arm64/package.json >> "$OUT" 2>&1 | head -30
echo "=== onebot config ===" >> "$OUT"
cat /root/NapCat.linux.arm64/config/onebot11_3467208422.json >> "$OUT" 2>&1 | head -40
echo "=== 登录态保存目录 ===" >> "$OUT"
ls -la /root/.config/QQ /root/NapCat.linux.arm64/data /root/.local/share/QQ 2>&1 | head -30 >> "$OUT"
echo "=== napcat.mjs 里的登录 API 字符串 ===" >> "$OUT"
grep -aoE '(QQLogin|passwordLogin|password_login|loginWithPassword|/api/[A-Za-z/]*[Ll]ogin[A-Za-z/]*|quickLogin|getQuickLogin|setQuickLogin|credential|uin.{0,10}password)' /root/NapCat.linux.arm64/napcat.mjs 2>/dev/null | sort -u | head -40 >> "$OUT"
echo "=== WebUI 静态文件里的登录接口 ===" >> "$OUT"
grep -raoE '/api/[A-Za-z0-9_/]*[Ll]ogin[A-Za-z0-9_/]*' /root/NapCat.linux.arm64/static /root/NapCat.linux.arm64/webui 2>/dev/null | sort -u | head -30 >> "$OUT"
echo DONE >> "$OUT"
