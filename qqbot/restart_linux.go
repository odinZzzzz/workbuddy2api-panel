//go:build linux

package qqbot

import (
	"log"
	"os"
)

// restartProcess 在 Linux 手机上让 bot 自己退出，由外层 supervisor（supervise.sh）
// 拉起新进程。
//
// 为什么不用 syscall.Exec：Termux 是 proot 容器，Exec 替换进程后
// /proc/self/exe 会解析失败，新进程根本起不来 —— 实测 bot 直接永久下线
// （日志停在 tool: restart_self 之后，无新 listening 行）。
//
// 交给 supervisor 还有个好处：bot 意外 panic 崩溃也能自动拉回，散养才真的活得下去。
// 退出前调用方已经 sleep 了足够久，让「我这就重启」的回复先发完。
func restartProcess() error {
	log.Printf("[qqbot] [restart] 主动退出，等 supervisor 拉起新进程")
	os.Exit(0)
	return nil
}
