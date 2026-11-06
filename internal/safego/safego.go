// Package safego 提供带 panic 保护的 goroutine 启动器。
//
// 为什么需要：Go 里 goroutine 内的 panic 若没有 recover，会**终止整个进程**。
// 本项目有大量后台常驻循环（持久化、空闲回收、调度、缓存刷新），其中任何一次
// 意外 panic（nil 解引用、切片越界、map 并发写）都会让网关整体挂掉——而不是
// 只让那个后台任务失败。
//
// 用法：
//
//	safego.Go("pool persist", func() { ... })
//
// 注意 recover 只应包住"不该让进程死"的后台任务；请求处理路径上的 panic 仍应
// 交给上层（那里有 HTTP 中间件的 recover 与更完整的上下文）。
package safego

import (
	"log"
	"runtime/debug"
)

// Go 启动一个带 recover 的 goroutine。what 用于日志定位（写清"哪个后台任务"）。
func Go(what string, fn func()) {
	go func() {
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[safego] panic in %s: %v\n%s", what, r, debug.Stack())
			}
		}()
		fn()
	}()
}

// Recover 供**已经自己启动 goroutine**（带参数、需要 defer wg.Done 等）的调用方
// 在函数体第一行使用：
//
//	go func(k taskKind) {
//		defer safego.Recover("scheduler " + k.String())
//		defer wg.Done()
//		...
//	}(kind)
//
// 注意 defer 是后进先出：Recover 要**先**注册（写在最前），才会在最后执行，
// 这样即使 wg.Done 之类的 defer 里再 panic 也能兜住。
func Recover(what string) {
	if r := recover(); r != nil {
		log.Printf("[safego] panic in %s: %v\n%s", what, r, debug.Stack())
	}
}
