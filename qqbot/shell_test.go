package qqbot

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// shell_test.go —— bot 的执行/检索/记方法能力。
//
// 这些工具给了 bot "手"，但边界必须是硬的：
// 超时要真的掐断、输出要截断、黑名单要拦、文件名不能逃逸。

func TestShellBlocksDestructive(t *testing.T) {
	cases := []string{
		"rm -rf /",
		"sudo rm -rf /*",
		"mkfs.ext4 /dev/block/sda",
		"dd if=/dev/zero of=/dev/sda",
		"reboot",
		"shutdown -h now",
	}
	for _, c := range cases {
		if !shellBlocked(c) {
			t.Errorf("应拦截: %s", c)
		}
	}
	// 正常探索命令不能被拦
	allow := []string{
		"ls -la",
		"python3 -m yt_dlp --version",
		"apt-get install -y curl",
		"rm -f /root/explore/tmp.txt",
		"curl -s https://example.com | head -5",
	}
	for _, c := range allow {
		if shellBlocked(c) {
			t.Errorf("不该拦截: %s", c)
		}
	}
}

func TestRunShellBasic(t *testing.T) {
	out, err := runShell("echo hello-from-bot", 10*time.Second)
	if err != nil {
		t.Fatalf("执行失败: %v", err)
	}
	if !strings.Contains(out, "hello-from-bot") {
		t.Errorf("输出不对: %q", out)
	}
}

// 非零退出不算工具失败——探索要看报错，不能一报错就吞掉。
func TestRunShellNonZeroIsNotError(t *testing.T) {
	out, err := runShell("exit 3", 10*time.Second)
	if err != nil {
		t.Fatalf("非零退出不应返回 error: %v", err)
	}
	if !strings.Contains(out, "exit 3") && !strings.Contains(out, "exit status 3") {
		t.Errorf("应带上退出码，got %q", out)
	}
}

func TestRunShellTimeout(t *testing.T) {
	slow := "sleep 8"
	if runtime.GOOS == "windows" {
		slow = "ping -n 10 127.0.0.1 >nul"
	}
	start := time.Now()
	out, err := runShell(slow, 1*time.Second)
	if err != nil {
		t.Fatalf("超时不应返回 error: %v", err)
	}
	if time.Since(start) > 5*time.Second {
		t.Errorf("超时没生效，跑了 %v", time.Since(start))
	}
	if !strings.Contains(out, "超时") {
		t.Errorf("应提示超时，got %q", out)
	}
}

func TestRunShellBlockedReturnsError(t *testing.T) {
	if _, err := runShell("rm -rf /", 5*time.Second); err == nil {
		t.Error("破坏性命令应返回 error")
	}
}

func TestClipOutput(t *testing.T) {
	short := "abc"
	if clipOutput(short) != short {
		t.Error("短输出不该改")
	}
	long := strings.Repeat("x", 10000)
	got := clipOutput(long)
	if len(got) >= len(long) {
		t.Errorf("长输出应被截断，got %d", len(got))
	}
	if !strings.Contains(got, "省略") {
		t.Error("截断处应有提示")
	}
}

// writeSolution 的文件名必须消毒，不能 ../ 逃逸出去。
func TestWriteSolutionSanitizesName(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer func() { _ = os.Chdir(old) }()

	path, err := writeSolution("../../evil/名字", "步骤一\n步骤二")
	if err != nil {
		t.Fatalf("写卡片失败: %v", err)
	}
	abs, _ := filepath.Abs(path)
	if !strings.HasPrefix(abs, dir) {
		t.Errorf("文件逃出了工作目录: %s", abs)
	}
	if !strings.HasSuffix(path, ".md") {
		t.Errorf("应是 md 卡片: %s", path)
	}
	raw, _ := os.ReadFile(path)
	if !strings.Contains(string(raw), "步骤一") {
		t.Errorf("内容没写进去: %q", string(raw))
	}
}

// Bing 的 HTML 解析：给一段真实结构的片段，验证能提出标题/链接/摘要。
func TestBingParse(t *testing.T) {
	htmlFrag := `<html><body><ul id="b_results">
<li class="b_algo"><h2><a href="https://example.com/a" h="ID=SERP">抖音 &amp; 视频下载</a></h2>
<div class="b_caption"><p class="b_lineclamp2">一个  关于<strong>抖音</strong>的方案</p></div></li>
<li class="b_algo"><h2><a href="https://github.com/x/y">GitHub 项目</a></h2>
<div class="b_caption"><p>repo 说明</p></div></li>
</ul></body></html>`

	blocks := reBingBlock.FindAllString(htmlFrag, -1)
	if len(blocks) != 2 {
		t.Fatalf("应解析出 2 个结果块，got %d", len(blocks))
	}
	m := reBingLink.FindStringSubmatch(blocks[0])
	if m == nil {
		t.Fatal("没提到主链接")
	}
	if m[1] != "https://example.com/a" {
		t.Errorf("链接不对: %s", m[1])
	}
	title := stripHTML(m[2])
	if title != "抖音 & 视频下载" {
		t.Errorf("标题应解实体并去标签，got %q", title)
	}
	sm := reBingSnip.FindStringSubmatch(blocks[0])
	if sm == nil {
		t.Fatal("没提到摘要")
	}
	snip := stripHTML(sm[1])
	if strings.Contains(snip, "  ") {
		t.Errorf("空白应被压实，got %q", snip)
	}
	if !strings.Contains(snip, "抖音") {
		t.Errorf("摘要内容不对: %q", snip)
	}
}

// 轮数用尽时不能再回 "……"：至少把最后一条工具结果压成一句给用户。
func TestLastToolSnippet(t *testing.T) {
	msgs := []chatMsg{
		{Role: "system", Content: "sys"},
		{Role: "tool", Content: "第一条结果"},
		{Role: "assistant", Content: "我要再试"},
		{Role: "tool", Content: "curl: (7) Failed to connect\n  to ttwid.bytedance.com"},
	}
	got := lastToolSnippet(msgs)
	if !strings.Contains(got, "Failed to connect") {
		t.Errorf("应取最后一条工具结果并压成一行，got %q", got)
	}
	if strings.Contains(got, "\n") {
		t.Errorf("换行应被压掉，got %q", got)
	}
	if lastToolSnippet(nil) != "" {
		t.Error("空对话应返回空串")
	}
	if lastToolSnippet([]chatMsg{{Role: "assistant", Content: "x"}}) != "" {
		t.Error("没有 tool 消息时应返回空串")
	}
}

// 聊天和探索的分流：闲聊不能进工具循环（否则一句「哈哈哈」也要 90 秒），
// 但带任务信号/链接/确定性查询词的必须给工具，否则答不出真数据。
func TestNeedsTools(t *testing.T) {
	// 纯闲聊 → false
	chat := []string{
		"在吗", "哈哈哈", "你真烦", "行吧", "哦", "晚安", "我恨啊",
		"今天好累", "你觉得我帅吗", "cnm",
	}
	for _, c := range chat {
		if needsTools(c, false) {
			t.Errorf("闲聊不该给工具: %q", c)
		}
	}

	// 要动手 / 查真值 → true
	task := []string{
		"帮我下载这个", "研究下抖音怎么下", "今天密码多少", "M700 改枪码",
		"看看行情", "把文件压缩一下", "怎么弄这个报错", "试试 curl",
		"https://v.douyin.com/xxx/", "www.example.com", "截屏发我",
		"解析一下这个链接", "跑个脚本",
		// 自进化：漏这些词模型就看不到 deepseek_code/plugin_write（实测回「……」）
		"自己写一个插件，装到插件引擎里", "给插件引擎加个工具", "看看现在有哪些插件",
		"把插件重载一下", "重启自己", "重启你自己，现在",
		// 手机 / MIUI app 交互（plugin__mui-phone__*）：漏判模型看不到工具表
		"打开微信", "点一下那个按钮", "帮我切到相机", "看看现在屏幕上是什么",
		"把设置页截屏发我", "锁屏没", "前台是哪个 app", "滑到下一页",
	}
	for _, c := range task {
		if !needsTools(c, false) {
			t.Errorf("任务句应该给工具: %q", c)
		}
	}

	// 被 @ 就当任务
	if !needsTools("在吗", true) {
		t.Error("@ 了它应该给工具")
	}
	// 空串
	if needsTools("   ", false) {
		t.Error("空串不该给工具")
	}
}
