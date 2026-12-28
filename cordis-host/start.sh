#!/bin/sh
# 手机启动脚本：用 node22（/root/node22/bin/node）跑 Cordis 宿主。
# 用法：start.sh {start|stop|restart|status}
set -u

BASE=/root/cordis
HOST_FILE="$BASE/host.mjs"
PID_FILE="$BASE/cordis-host.pid"
LOG_FILE="$BASE/cordis-host.log"
NODE22=/root/node22/bin/node

is_running() {
  pid="$1"
  [ -n "$pid" ] && kill -0 "$pid" 2>/dev/null
}

read_pid() {
  [ -f "$PID_FILE" ] || return 1
  pid="$(cat "$PID_FILE" 2>/dev/null || true)"
  case "$pid" in
    ''|*[!0-9]*) return 1 ;;
  esac
  printf '%s\n' "$pid"
}

start_host() {
  if [ ! -x "$NODE22" ]; then echo "找不到 node22：$NODE22（先装）"; exit 1; fi
  if [ ! -f "$HOST_FILE" ]; then echo "找不到宿主：$HOST_FILE"; exit 1; fi
  command -v setsid >/dev/null 2>&1 || { echo "系统缺少 setsid"; exit 1; }

  pid="$(read_pid 2>/dev/null || true)"
  if is_running "$pid"; then echo "已经在运行，pid=$pid"; return 0; fi
  rm -f "$PID_FILE"

  cd "$BASE" || exit 1
  # 关键：把 /root/node22/bin 放最前，宿主里 execFile('claude') 才能找到 CLI；
  # NODE_OPTIONS 给 1.5G 堆（内存放大），不设 --unhandled-rejections=warn 的坑。
  export PATH="/root/node22/bin:$PATH"
  export NODE_OPTIONS="--max-old-space-size=1536"
  setsid "$NODE22" "$HOST_FILE" >> "$LOG_FILE" 2>&1 < /dev/null &
  pid=$!
  printf '%s\n' "$pid" > "$PID_FILE"
  sleep 1

  if is_running "$pid"; then echo "已启动，pid=$pid，日志=$LOG_FILE"; return 0; fi
  rm -f "$PID_FILE"
  echo "启动失败，最近日志："
  tail -n 20 "$LOG_FILE" 2>/dev/null || true
  exit 1
}

stop_host() {
  pid="$(read_pid 2>/dev/null || true)"
  if [ -z "$pid" ]; then echo "未运行"; rm -f "$PID_FILE"; return 0; fi
  if ! is_running "$pid"; then echo "进程不存在，清理 pid 文件"; rm -f "$PID_FILE"; return 0; fi
  kill "$pid" 2>/dev/null || true
  i=0
  while is_running "$pid" && [ "$i" -lt 10 ]; do sleep 1; i=$((i + 1)); done
  if is_running "$pid"; then echo "普通退出超时，SIGKILL pid=$pid"; kill -9 "$pid" 2>/dev/null || true; sleep 1; fi
  if is_running "$pid"; then echo "停止失败，pid=$pid"; exit 1; fi
  rm -f "$PID_FILE"
  echo "已停止，pid=$pid"
}

status_host() {
  pid="$(read_pid 2>/dev/null || true)"
  if is_running "$pid"; then echo "运行中，pid=$pid"; return 0; fi
  if [ -n "$pid" ]; then echo "未运行（pid 文件残留：$pid）"; return 1; fi
  echo "未运行"; return 1
}

case "${1:-start}" in
  start) start_host ;;
  stop) stop_host ;;
  restart) stop_host; start_host ;;
  status) status_host ;;
  *) echo "用法：$0 {start|stop|restart|status}"; exit 1 ;;
esac
