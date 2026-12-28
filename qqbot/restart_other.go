//go:build !linux

package qqbot

import "fmt"

// restartProcess 自重启只在 Linux 手机上生效；Windows/开发机上返回明确说明，
// 这样 go build ./... 在本机也能过，不会因 syscall.Exec 编译失败。
func restartProcess() error {
	return fmt.Errorf("自重启仅在 Linux 手机上可用")
}
