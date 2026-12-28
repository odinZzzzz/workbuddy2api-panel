package panel

import (
	"os"
	"strings"
	"testing"
)

// v1.22：1.19 合并上游前端时丢掉的「令牌 / API Key 管理」页必须一直挂在面板上。
// 后端 /panel/api/tokens 仍在；如果前端再被上游覆盖掉，这个测试会直接红。
func TestTokensViewWired(t *testing.T) {
	idx, err := os.ReadFile("index.html")
	if err != nil {
		t.Fatal(err)
	}
	html := string(idx)
	for _, want := range []string{
		`data-view="tokens"`, `id="view-tokens"`, `id="btnTokCreate"`, `id="tokBody"`,
		`id="tokName"`, `class="tok-form"`, `id="tokSearch"`, `id="btnTokReload"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("index.html 缺少 %s", want)
		}
	}
	jsb, err := os.ReadFile("app.js")
	if err != nil {
		t.Fatal(err)
	}
	js := string(jsb)
	for _, want := range []string{
		"function loadTokens()", "function renderTokens(", "tokens: '令牌'",
		"if (v === 'tokens') loadTokens();", "btnTokCreate", "data-tok",
	} {
		if !strings.Contains(js, want) {
			t.Errorf("app.js 缺少 %s", want)
		}
	}
}
