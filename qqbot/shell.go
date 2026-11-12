package qqbot

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
)

// shell.go —— 给 bot 一个能真正干活的终端。
//
// 为什么要这个：之前 24 个工具全是"确定性查询"（密码/改枪码/热榜），
// 碰到没做过的事（下载抖音、转格式、装个包）它只能说自己不会。
// 用户的要求是「散养」——那就得给它手，不能只给手册。
//
// 边界（不是限制它的探索，是防止它把自己玩坏）：
//   - 工作目录固定在 ExploreDir，相对路径都从这里起
//   - 硬超时 120s，输出截断 6000 字节（超了给头部 + 尾部，中间省略）
//   - 只拦几条真的会把手机搞到不可恢复的命令（见 shellDeny）
//   - 并发 1：同一时刻只跑一条，避免它自己跟自己抢 CPU/IO
var shellMu sync.Mutex

// ExploreDir bot 的探索工作区。所有相对路径落在这里。
const ExploreDir = "/root/explore"

// shellDeny 只拦"不可逆且会伤到宿主"的几条。别的一概放行——
// 用户要的是散养，不是加一堆审批。容器本身是 proot，破坏力有限。
var shellDeny = []string{
	"rm -rf /",
	"rm -rf /*",
	"mkfs",
	"dd if=/dev/zero of=/dev/",
	"> /dev/sda",
	"> /dev/mmcblk",
	"reboot",
	"shutdown",
	"poweroff",
	":(){",
}

func shellBlocked(cmd string) bool {
	c := strings.ToLower(cmd)
	for _, d := range shellDeny {
		if strings.Contains(c, d) {
			return true
		}
	}
	return false
}

// runShell 执行一条命令，返回合并后的输出。
func runShell(command string, timeout time.Duration) (string, error) {
	command = strings.TrimSpace(command)
	if command == "" {
		return "", fmt.Errorf("空命令")
	}
	if shellBlocked(command) {
		return "", fmt.Errorf("这条命令被拦了（会伤到宿主，换别的办法）")
	}

	shellMu.Lock()
	defer shellMu.Unlock()

	_ = os.MkdirAll(ExploreDir, 0o755)

	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()

	c := newShellCmd(ctx, command)
	c.Dir = ExploreDir
	// Linux（生产）显式给一条干净的 PATH；Windows（只用于跑测试）保留原 PATH，
	// 否则连 ping/cmd 内置命令都找不到。
	if runtime.GOOS == "windows" {
		c.Env = os.Environ()
	} else {
		c.Env = append(os.Environ(),
			"PATH=/usr/local/sbin:/usr/local/bin:/usr/sbin:/usr/bin:/sbin:/bin",
			"LANG=C.UTF-8",
			"DEBIAN_FRONTEND=noninteractive",
		)
	}
	// 超时后光 Kill 父进程不够：bash -lc / cmd /C 会派生真正的命令，
	// 子进程还攥着 stdout 管道，c.Run() 会一直等到它自己结束（实测 1s 超时跑了 9s）。
	// Cancel + WaitDelay 让 ctx 到点后强杀并限时回收。
	c.Cancel = func() error { return c.Process.Kill() }
	c.WaitDelay = 2 * time.Second
	var buf bytes.Buffer
	c.Stdout = &buf
	c.Stderr = &buf

	err := c.Run()
	out := buf.String()
	if ctx.Err() == context.DeadlineExceeded {
		return clipOutput(out) + fmt.Sprintf("\n[超时 %s 被掐断]", timeout), nil
	}
	if err != nil {
		// 非零退出不算工具失败——探索本来就要看报错。
		out = clipOutput(out)
		if out == "" {
			out = "(无输出)"
		}
		return out + fmt.Sprintf("\n[exit %v]", err), nil
	}
	return clipOutput(out), nil
}

// newShellCmd 选一个可用的 shell。
// 生产是手机容器（Linux，有 /bin/bash）；测试在 Windows 上跑，
// 用 cmd 让同一套用例两边都能验证超时/退出码逻辑。
func newShellCmd(ctx context.Context, command string) *exec.Cmd {
	if runtime.GOOS == "windows" {
		return exec.CommandContext(ctx, "cmd", "/C", command)
	}
	if _, err := os.Stat("/bin/bash"); err == nil {
		return exec.CommandContext(ctx, "/bin/bash", "-lc", command)
	}
	return exec.CommandContext(ctx, "/bin/sh", "-c", command)
}

// clipOutput 头 4000 + 尾 2000，中间省略。够看报错和关键行。
func clipOutput(s string) string {
	const head, tail = 4000, 2000
	if len(s) <= head+tail {
		return strings.TrimRight(s, "\n")
	}
	return strings.TrimRight(s[:head], "\n") +
		fmt.Sprintf("\n...（省略 %d 字节）...\n", len(s)-head-tail) +
		strings.TrimLeft(s[len(s)-tail:], "\n")
}

// SaveSolutionDir 探索成功后的方法卡片存放处（kb 目录，bot 自己写、热加载生效）。
func solutionDir() string {
	return "kb"
}

// writeSolution 把一条"试成功的方法"落成 kb 卡片。
// 用独立文件而不是覆盖汇总卡，避免它把已有的卡片改坏。
func writeSolution(name, body string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" {
		return "", fmt.Errorf("需要 name")
	}
	// 文件名消毒：只留中文/字母/数字/短横，避免 ../ 逃逸
	var b strings.Builder
	for _, r := range name {
		switch {
		case r >= '0' && r <= '9', r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z',
			r == '-', r == '_', r >= 0x4e00 && r <= 0x9fff:
			b.WriteRune(r)
		default:
			b.WriteRune('-')
		}
	}
	fn := strings.Trim(b.String(), "-")
	if fn == "" {
		fn = "solution"
	}
	dir := solutionDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return "", err
	}
	path := filepath.Join(dir, "方法-"+fn+".md")
	content := "# " + name + "\n\n" + strings.TrimSpace(body) + "\n"
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		return "", err
	}
	return path, nil
}
