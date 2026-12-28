package qqbot

import (
	"testing"
	"time"
)

// 让 bot 转交 PC 的 DSH 时，这几个词必须能触发「需要工具」，
// 否则模型看不到 plugin__dsh-call__*，会自己答「我碰不到你电脑」。
func TestNeedsTools_DshKeywords(t *testing.T) {
	cases := []string{
		"让 dsh 帮我查一下昨天的日志",
		"dsh 能干嘛",
		"用 DeepSeek Harness 跑一下测试",
		"电脑上那个目录有什么",
		"PC上帮我数一下文件",
		"本机现在内存多少",
	}
	for _, text := range cases {
		if !needsTools(text, false) {
			t.Errorf("needsTools(%q) 应为 true", text)
		}
	}

	// 纯闲聊不能被误判成需要工具（否则每条都白烧探索预算）
	if needsTools("哈哈", false) {
		t.Error(`needsTools("哈哈") 应为 false`)
	}
}

// 动态工具默认 30 秒；要让 DSH 跑完整回合必须能调大。
func TestDynamicTools_InvokeTimeout(t *testing.T) {
	d := NewDynamicTools("http://127.0.0.1:8091")
	if d.invokeTimeout != DefaultDynamicInvokeTimeout {
		t.Fatalf("默认应为 %v，实际 %v", DefaultDynamicInvokeTimeout, d.invokeTimeout)
	}
	if DefaultDynamicInvokeTimeout != 30*time.Second {
		t.Fatalf("默认值应为 30s，实际 %v", DefaultDynamicInvokeTimeout)
	}

	d.SetInvokeTimeout(300)
	if d.invokeTimeout != 300*time.Second {
		t.Fatalf("调大后应为 300s，实际 %v", d.invokeTimeout)
	}

	// <=0 视为「没配」，保持原值——把等待设成 0 会让所有调用立刻超时
	d.SetInvokeTimeout(0)
	if d.invokeTimeout != 300*time.Second {
		t.Fatalf("SetInvokeTimeout(0) 不应改动，实际 %v", d.invokeTimeout)
	}
	d.SetInvokeTimeout(-5)
	if d.invokeTimeout != 300*time.Second {
		t.Fatalf("SetInvokeTimeout(-5) 不应改动，实际 %v", d.invokeTimeout)
	}

	// nil 接收者不能 panic（桥可能没初始化就调）
	var nilD *DynamicTools
	nilD.SetInvokeTimeout(60)
}

// 配置默认值必须是 30，旧配置文件缺这个键时不能变成 0。
func TestConfig_DefaultCordisInvokeTimeout(t *testing.T) {
	c := Default()
	if c.CordisInvokeTimeoutSeconds != 30 {
		t.Fatalf("默认应为 30，实际 %d", c.CordisInvokeTimeoutSeconds)
	}
}
