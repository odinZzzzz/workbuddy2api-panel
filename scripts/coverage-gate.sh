#!/usr/bin/env bash
# coverage-gate.sh — 全量测试 + 覆盖率闸门（CI / 本地同口径）。
#
# 背景：REVIEW.md「中期 6」= CI 要 go vet + 全量测试 + 覆盖率阈值（不达标不合并）。
# 本仓库有**两个独立 Go module**：根（网关+面板）与 qqbot/（QQ bot，自有 go.mod）——
# 只跑根模块的 `go test ./...` 不会覆盖 qqbot 的 76 个测试文件，所以两个 module 都测。
# 阈值固化成脚本：CI（ubuntu）与本地（Git Bash）跑同一条命令。
#
#   bash scripts/coverage-gate.sh
#   # Windows 本机（避免并行编译 OOM）：GOFLAGS=-p=1 bash scripts/coverage-gate.sh
#
# 阈值是下限（按 2026-12-28 实测值留了安全边际，实测覆盖见 REVIEW.md「覆盖率分布」）。
# 任一包低于阈值（或缺覆盖率输出）→ 非 0 退出（CI 失败）。
set -euo pipefail
cd "$(dirname "$0")/.."

# 根模块：格式「包路径（相对模块根）=最低覆盖率%」
THRESHOLDS=(
  "internal/panel=87"
  "internal/upstream=75"
  "internal/httpauth=90"
  "internal/livecfg=90"
  "internal/redisstore=85"
  "internal/pool=75"
  "internal/server=70"
  "internal/scheduler=70"
  "internal/tokenstore=70"
  "internal/reqlog=80"
  "internal/usage=80"
)

# qqbot 子模块（独立 go.mod）：包路径相对 qqbot 模块根（模块根包名即「qqbot」）
QQBOT_THRESHOLDS=(
  "qqbot=74"
)

log="$(mktemp)"
trap 'rm -f "$log"' EXIT

# 从 go test 输出抽「包=覆盖率%」：兼容 ok 行与无测试文件行两种形态
parse_cov() {
  awk '/coverage: [0-9.]+% of statements/ {
    pkg = ""; pct = "";
    for (i = 1; i <= NF; i++) {
      if ($i ~ /^github\.com\//) pkg = $i;
      if ($i == "coverage:") pct = $(i + 1);
    }
    gsub(/%/, "", pct);
    sub(/^github\.com\/[^\/]+\/[^\/]+\//, "", pkg);
    print pkg "=" pct;
  }' "$1"
}

# check_gate <cov 文本> <阈值...>：全部达标返回 0，否则返回 1
check_gate() {
  local cov="$1"
  shift
  local fail=0
  local t pkg min got
  for t in "$@"; do
    pkg="${t%%=*}"
    min="${t##*=}"
    got="$(printf '%s\n' "$cov" | awk -F= -v p="$pkg" '$1 == p { print $2; exit }')"
    if [ -z "$got" ]; then
      printf '  FAIL  %-24s 缺覆盖率输出（包被改名或测试未执行？）\n' "$pkg"
      fail=1
      continue
    fi
    if awk -v g="$got" -v m="$min" 'BEGIN { exit !(g + 0 >= m + 0) }'; then
      printf '  PASS  %-24s %6s%% >= %s%%\n' "$pkg" "$got" "$min"
    else
      printf '  FAIL  %-24s %6s%% <  %s%%\n' "$pkg" "$got" "$min"
      fail=1
    fi
  done
  return "$fail"
}

fail=0

echo "== 根模块：go test -cover ./... =="
go test -cover ./... | tee "$log"
echo
echo "== 覆盖率闸门（根模块） =="
check_gate "$(parse_cov "$log")" "${THRESHOLDS[@]}" || fail=1

# qqbot 是独立 module（自有 go.mod），根模块 ./... 不含它 —— 单独跑一遍
if [ -f qqbot/go.mod ]; then
  echo
  echo "== qqbot 子模块：cd qqbot && go test -cover ./... =="
  ( cd qqbot && go test -cover ./... ) | tee "$log"
  echo
  echo "== 覆盖率闸门（qqbot 子模块） =="
  check_gate "$(parse_cov "$log")" "${QQBOT_THRESHOLDS[@]}" || fail=1
fi

if [ "$fail" -ne 0 ]; then
  echo "覆盖率闸门: FAIL（有包低于阈值）"
  exit 1
fi
echo "覆盖率闸门: PASS"
