package upstream

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestSoftRateResetLoc(t *testing.T) {
	loc := SoftRateResetLoc()
	if loc == nil {
		t.Fatal("SoftRateResetLoc 不应为 nil")
	}
	if _, off := time.Now().In(loc).Zone(); off != 8*3600 {
		t.Errorf("时区偏移 = %d, want 28800", off)
	}
}

func TestIsAllDigits(t *testing.T) {
	cases := map[string]bool{"": false, "123": true, "0": true, "12a": false, "１２３": false, " 1": false}
	for in, want := range cases {
		if got := isAllDigits(in); got != want {
			t.Errorf("isAllDigits(%q)=%v want %v", in, got, want)
		}
	}
}

func TestParseRetryNumber(t *testing.T) {
	if d, ok := parseRetryNumber("5", "Retry-After"); !ok || d != 5*time.Second {
		t.Errorf("Retry-After 5 → %v %v", d, ok)
	}
	if d, ok := parseRetryNumber("1500", "Retry-After-Ms"); !ok || d != 1500*time.Millisecond {
		t.Errorf("Retry-After-Ms 1500 → %v %v", d, ok)
	}
	if _, ok := parseRetryNumber("9999999999999999", "Retry-After"); ok {
		t.Error("超过 2h 上限的 Retry-After 应拒绝")
	}
	if _, ok := parseRetryNumber("9999999999999999", "Retry-After-Ms"); ok {
		t.Error("超过上限的 Retry-After-Ms 应拒绝")
	}
	if _, ok := parseRetryNumber("12345678901234567", "X-Ratelimit-Reset"); ok {
		t.Error("超过 16 位应拒绝")
	}
	future := time.Now().Add(30 * time.Second)
	if d, ok := parseRetryNumber(jsonInt(future.Unix()), "X-Ratelimit-Reset"); !ok || d <= 0 || d > time.Minute {
		t.Errorf("未来秒级 epoch → %v %v", d, ok)
	}
	if d, ok := parseRetryNumber(jsonInt(future.UnixMilli()), "X-Ratelimit-Reset"); !ok || d <= 0 {
		t.Errorf("未来毫秒 epoch → %v %v", d, ok)
	}
	past := time.Now().Add(-time.Hour)
	if d, ok := parseRetryNumber(jsonInt(past.Unix()), "X-Ratelimit-Reset"); !ok || d >= 0 {
		t.Errorf("过去 epoch 应返回负剩余量 → %v %v", d, ok)
	}
}

func jsonInt(n int64) string {
	b, _ := json.Marshal(n)
	return string(b)
}

func TestPromoClock(t *testing.T) {
	cases := []struct {
		in   string
		want int
		ok   bool
	}{
		{"09:30", 570, true}, {"9:5", 545, true}, {"24:00", 1440, true},
		{"25:00", -1, false}, {"09:61", -1, false}, {"bad", -1, false}, {"09", -1, false},
	}
	for _, c := range cases {
		got, ok := promoClock(c.in)
		if got != c.want || ok != c.ok {
			t.Errorf("promoClock(%q)=(%d,%v) want (%d,%v)", c.in, got, ok, c.want, c.ok)
		}
	}
}

func mustPromo(t *testing.T, raw string) *v3ModelPromotion {
	t.Helper()
	var p v3ModelPromotion
	if err := json.Unmarshal([]byte(raw), &p); err != nil {
		t.Fatalf("unmarshal promo: %v", err)
	}
	return &p
}

func TestPromoActive(t *testing.T) {
	day := mustPromo(t, `{"enabled":true,"schedule":{"daily":[{"start":"09:00","end":"18:00"}]}}`)
	if promoActive(day, time.Date(2026, 12, 28, 10, 0, 0, 0, promoZone)) != true {
		t.Error("09:00-18:00 内的 10:00 应生效")
	}
	if promoActive(day, time.Date(2026, 12, 28, 8, 0, 0, 0, promoZone)) != false {
		t.Error("窗口外的 08:00 不应生效")
	}
	night := mustPromo(t, `{"enabled":true,"schedule":{"daily":[{"start":"23:00","end":"07:50"}]}}`)
	if promoActive(night, time.Date(2026, 12, 28, 1, 0, 0, 0, promoZone)) != true {
		t.Error("跨午夜窗口内的 01:00 应生效")
	}
	if promoActive(night, time.Date(2026, 12, 28, 12, 0, 0, 0, promoZone)) != false {
		t.Error("跨午夜窗口外的 12:00 不应生效")
	}
	disabled := mustPromo(t, `{"enabled":false}`)
	if promoActive(disabled, time.Now()) {
		t.Error("disabled 不应生效")
	}
	fullDay := mustPromo(t, `{"enabled":true}`)
	if !promoActive(fullDay, time.Now()) {
		t.Error("无 schedule 应全天生效")
	}
	bounded := mustPromo(t, `{"enabled":true,"schedule":{"validFrom":"2026-12-28T00:00:00+08:00","validUntil":"2026-12-29T00:00:00+08:00"}}`)
	if !promoActive(bounded, time.Date(2026, 12, 28, 12, 0, 0, 0, promoZone)) {
		t.Error("validFrom/validUntil 区间内应生效")
	}
	if promoActive(bounded, time.Date(2026, 12, 27, 12, 0, 0, 0, promoZone)) {
		t.Error("早于 validFrom 不应生效")
	}
	if promoActive(bounded, time.Date(2026, 12, 30, 12, 0, 0, 0, promoZone)) {
		t.Error("晚于 validUntil 不应生效")
	}
}

func TestEffortCatalog(t *testing.T) {
	if c := staticEffortCap("", "deepseek-v4.1-flash"); len(c.efforts) != 3 || c.defaultEffort != "high" {
		t.Errorf("cn 静态表: %+v", c)
	}
	if c := staticEffortCap("global", "deepseek-v4.1-flash"); len(c.efforts) != 1 || c.efforts[0] != "high" || c.defaultEffort != "" {
		t.Errorf("global 静态表: %+v", c)
	}
	if c := staticEffortCap("cn", "no-such-model"); len(c.efforts) != 0 || c.defaultEffort != "" {
		t.Errorf("未知模型应为零值: %+v", c)
	}

	if efforts, def := EffortListing("cn", "deepseek-v4.1-flash", nil, ""); len(efforts) != 3 || def != "high" {
		t.Errorf("静态兜底: %v %q", efforts, def)
	}
	if efforts, def := EffortListing("cn", "deepseek-v4.1-flash", []string{"low", "max"}, "max"); len(efforts) != 2 || def != "max" {
		t.Errorf("远端权威: %v %q", efforts, def)
	}
	if efforts, def := EffortListing("cn", "deepseek-v4.1-flash", []string{"low"}, "bogus"); len(efforts) != 1 || def != "" {
		t.Errorf("default 不在 efforts 内应为空: %v %q", efforts, def)
	}
	if efforts, def := EffortListing("cn", "no-such-model", nil, ""); efforts != nil || def != "" {
		t.Errorf("未知模型应返回 nil: %v %q", efforts, def)
	}
	if !containsEffort([]string{"a", "b"}, "b") || containsEffort([]string{"a"}, "b") {
		t.Error("containsEffort 精确匹配失败")
	}
}

func TestGlobalEffortMap(t *testing.T) {
	efforts, defs := globalEffortMap(nil, nil)
	if got := efforts["deepseek-v4.1-flash"]; len(got) != 1 || got[0] != "high" {
		t.Errorf("静态基线: %v", got)
	}
	efforts, defs = globalEffortMap(map[string][]string{"deepseek-v4.1-flash": {"low", "high"}, "new-model": {"x"}}, map[string]string{"deepseek-v4.1-flash": "low", "new-model": "x"})
	if got := efforts["deepseek-v4.1-flash"]; len(got) != 2 || got[0] != "low" {
		t.Errorf("远端应覆盖静态: %v", got)
	}
	if defs["deepseek-v4.1-flash"] != "low" || defs["new-model"] != "x" {
		t.Errorf("远端默认档应覆盖: %v", defs)
	}
	efforts, defs = globalEffortMap(map[string][]string{"deepseek-v4.1-flash": {}}, nil)
	if got := efforts["deepseek-v4.1-flash"]; len(got) != 1 || got[0] != "high" {
		t.Errorf("空远端不应覆盖静态: %v", got)
	}
	if defs["gpt-6-astra"] != "high" {
		t.Errorf("静态默认档缺失: %v", defs["gpt-6-astra"])
	}
}

func TestContextCatalog(t *testing.T) {
	if got := ContextWindowListing("glm-5.2", 0); got != 1000000 {
		t.Errorf("静态表 glm-5.2 = %d", got)
	}
	if got := ContextWindowListing("glm-5.2", 5000); got != 5000 {
		t.Errorf("远端应权威: %d", got)
	}
	if got := ContextWindowListing("no-such-model", 0); got != DefaultContextWindow {
		t.Errorf("未知模型应兜底 DefaultContextWindow: %d", got)
	}
	if got, ok := MaxOutputTokensListing("glm-5.2", 0); !ok || got != 131072 {
		t.Errorf("静态表 glm-5.2 max output = %d %v", got, ok)
	}
	if got, ok := MaxOutputTokensListing("glm-5.2", 100); !ok || got != 100 {
		t.Errorf("远端应权威: %d %v", got, ok)
	}
	if got, ok := MaxOutputTokensListing("kimi-k2.8-preview", 0); ok || got != 0 {
		t.Errorf("输出未知应省略: %d %v", got, ok)
	}
	if got, ok := MaxOutputTokensListing("no-such-model", 0); ok || got != 0 {
		t.Errorf("未知模型应省略: %d %v", got, ok)
	}
}

func TestInNightWindow(t *testing.T) {
	for _, h := range []int{23, 0, 7} {
		if !InNightWindow(time.Date(2026, 12, 28, h, 0, 0, 0, time.Local)) {
			t.Errorf("%02d:00 应在夜间窗口内", h)
		}
	}
	for _, h := range []int{8, 12, 22} {
		if InNightWindow(time.Date(2026, 12, 28, h, 0, 0, 0, time.Local)) {
			t.Errorf("%02d:00 不应在夜间窗口内", h)
		}
	}
}

func TestExtractAndMergeEfforts(t *testing.T) {
	infos := []ModelInfo{
		{ID: "", Efforts: []string{"x"}},
		{ID: "m1", Efforts: []string{"low", "high"}, DefaultEffort: "high"},
		{ID: "m2"},
	}
	names, out, efforts, defaults := extractEfforts(infos)
	if len(names) != 2 || names[0] != "m1" || names[1] != "m2" || len(out) != 2 {
		t.Errorf("names=%v out=%d", names, len(out))
	}
	if len(efforts) != 1 || len(efforts["m1"]) != 2 || defaults["m1"] != "high" {
		t.Errorf("efforts=%v defaults=%v", efforts, defaults)
	}

	primary := map[string][]string{"m1": {"low"}}
	if got := mergeEffortBuckets(primary, nil); got["m1"][0] != "low" {
		t.Errorf("secondary 空应返回 primary")
	}
	got := mergeEffortBuckets(primary, map[string][]string{"m1": {"x"}, "m2": {"y"}})
	if len(got["m1"]) != 1 || got["m1"][0] != "low" || got["m2"][0] != "y" {
		t.Errorf("主路应权威、只补缺失: %v", got)
	}
	got2 := mergeEffortBuckets(nil, map[string][]string{"m3": {"z"}})
	if got2["m3"][0] != "z" {
		t.Errorf("primary nil 时应新建: %v", got2)
	}

	pd := map[string]string{"m1": "high"}
	gd := mergeEffortDefaults(pd, map[string]string{"m1": "low", "m2": "x"})
	if gd["m1"] != "high" || gd["m2"] != "x" {
		t.Errorf("defaults 合并: %v", gd)
	}
	if got := mergeEffortDefaults(nil, map[string]string{"m4": "y"}); got["m4"] != "y" {
		t.Errorf("defaults primary nil: %v", got)
	}
}

func TestBlackcatNeed(t *testing.T) {
	body := `{"code":0,"data":{"tasks":[{"task_code":"black_cat","target":3,"current":1,"accept_status":"accepted"}]}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks") {
			_, _ = w.Write([]byte(body))
			return
		}
		http.Error(w, "not found", http.StatusNotFound)
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}

	if need, err := c.BlackcatNeed(a); err != nil || need != 2 {
		t.Errorf("BlackcatNeed = %d %v, want 2 nil", need, err)
	}
	body = `{"code":0,"data":{"tasks":[{"task_code":"black_cat","target":3,"current":3,"accept_status":"claimed"}]}}`
	if need, err := c.BlackcatNeed(a); err != nil || need != 0 {
		t.Errorf("已 claim 应返回 0: %d %v", need, err)
	}
	body = `{"code":0,"data":{"tasks":[]}}`
	if need, err := c.BlackcatNeed(a); err != nil || need != 0 {
		t.Errorf("无任务应返回 0: %d %v", need, err)
	}
}
