#!/bin/bash
# bot 的自愈 supervisor（Termux / proot 里跑）。
# 为什么需要：qqbot 的 restart_self 走 os.Exit(0) 主动退出（proot 下 syscall.Exec
# 起不来），必须有人把它拉回来；顺带覆盖意外 panic 崩溃。
#
# 用法：
#   supervise.sh start    后台常驻（setsid，脱离 Termux 会话）
#   supervise.sh stop     停止 bot + supervisor
#   supervise.sh status   看状态
#   supervise.sh run      前台跑循环（调试用）
cd "$(dirname "$0")" || exit 1

BOT=./qqbot
CFG=qqbot.json
LOG=qqbot.log
SUP_LOG=supervise.log
PID_FILE=supervise.pid

run_loop() {
  echo "$(date '+%F %T') [supervise] 启动，cd=$(pwd)" >> "$SUP_LOG"
  while true; do
    echo "$(date '+%F %T') [supervise] 拉起 $BOT -config $CFG" >> "$SUP_LOG"
    "$BOT" -config "$CFG" >> "$LOG" 2>&1
    code=$?
    echo "$(date '+%F %T') [supervise] bot 退出 code=$code，3 秒后重启" >> "$SUP_LOG"
    sleep 3
  done
}

case "${1:-start}" in
  run)
    run_loop
    ;;
  start)
    if [ -f "$PID_FILE" ] && kill -0 "$(cat "$PID_FILE" 2>/dev/null)" 2>/dev/null; then
      echo "已在运行，supervisor pid=$(cat "$PID_FILE")"
      exit 0
    fi
    pkill -f "qqbot -config" 2>/dev/null
    sleep 1
    setsid bash "$0" run >> "$SUP_LOG" 2>&1 < /dev/null &
    echo $! > "$PID_FILE"
    sleep 4
    echo "已启动，supervisor pid=$(cat "$PID_FILE")，日志=$SUP_LOG / $LOG"
    ;;
  stop)
    if [ -f "$PID_FILE" ]; then
      kill "$(cat "$PID_FILE" 2>/dev/null)" 2>/dev/null
      rm -f "$PID_FILE"
    fi
    pkill -f "qqbot -config" 2>/dev/null
    pkill -f "supervise.sh run" 2>/dev/null
    echo "已停止"
    ;;
  status)
    if [ -f "$PID_FILE" ] && kill -0 "$(cat "$PID_FILE" 2>/dev/null)" 2>/dev/null; then
      echo "supervisor 运行中 pid=$(cat "$PID_FILE")"
    else
      echo "supervisor 未运行"
    fi
    ps aux | grep "[q]qbot -config" | head -2
    ;;
  *)
    echo "用法：$0 {start|stop|status|run}"
    exit 1
    ;;
esac
