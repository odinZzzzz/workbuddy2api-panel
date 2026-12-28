package upstream

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestIsEmptyStreamError(t *testing.T) {
	if IsEmptyStreamError(errors.New("x")) {
		t.Error("普通错误不应判为空流")
	}
	if !IsEmptyStreamError(errEmptyStream) {
		t.Error("哨兵错误应判为空流")
	}
	if !IsEmptyStreamError(fmt.Errorf("wrap: %w", errEmptyStream)) {
		t.Error("包装后的哨兵错误应判为空流")
	}
}

func TestNum64(t *testing.T) {
	cases := []struct {
		v    any
		want float64
		ok   bool
	}{
		{float64(1.5), 1.5, true}, {int64(2), 2, true}, {int(3), 3, true},
		{"4", 0, false}, {nil, 0, false},
	}
	for _, c := range cases {
		got, ok := num64(c.v)
		if got != c.want || ok != c.ok {
			t.Errorf("num64(%v)=(%v,%v) want (%v,%v)", c.v, got, ok, c.want, c.ok)
		}
	}
}

func TestAttachHintToErrorFrame(t *testing.T) {
	in := `{"error":{"message":"m","code":500},"other":1}`
	out := attachHintToErrorFrame(in, "hint-x")
	var m map[string]any
	if err := json.Unmarshal([]byte(out), &m); err != nil {
		t.Fatalf("输出不是合法 JSON: %v (%s)", err, out)
	}
	e, _ := m["error"].(map[string]any)
	if e["gateway_hint"] != "hint-x" || e["message"] != "m" || m["other"].(float64) != 1 {
		t.Errorf("应只加 gateway_hint 不改原键: %s", out)
	}
	if got := attachHintToErrorFrame("not json", "h"); got != "not json" {
		t.Errorf("非 JSON 应原样返回: %q", got)
	}
	if got := attachHintToErrorFrame(`{"x":1}`, "h"); got != `{"x":1}` {
		t.Errorf("无 error 对象应原样返回: %q", got)
	}
}

func TestFinishOnlyFrame(t *testing.T) {
	src := map[string]any{"created": float64(123), "model": "m1", "id": "x"}
	f := finishOnlyFrame(src, "tool_calls")
	if f["object"] != "chat.completion.chunk" {
		t.Errorf("object=%v", f["object"])
	}
	chs := f["choices"].([]any)
	c := chs[0].(map[string]any)
	if c["finish_reason"] != "tool_calls" || c["index"] != 0 {
		t.Errorf("choices=%v", c)
	}
	if delta, _ := c["delta"].(map[string]any); len(delta) != 0 {
		t.Errorf("delta 应为空: %v", delta)
	}
	if f["created"] != float64(123) || f["model"] != "m1" {
		t.Errorf("created/model 应复制: %v", f)
	}
	if _, ok := f["id"]; ok {
		t.Error("id 不应被复制")
	}
}

func TestTruncationHelpers(t *testing.T) {
	cases := map[string]bool{
		"": false, "  ": false, `{"a":1}`: false, `{"a":`: true, `null`: false, `[]`: false, `1`: false,
	}
	for in, want := range cases {
		if got := isTruncatedArguments(in); got != want {
			t.Errorf("isTruncatedArguments(%q)=%v want %v", in, got, want)
		}
	}
	calls := []map[string]any{
		{"id": "a", "function": map[string]any{"name": "f", "arguments": `{"x":1}`}},
		{"id": "b", "function": map[string]any{"name": "f", "arguments": `{"x":`}},
		{"id": "c"},
		{"id": "d", "function": map[string]any{"name": "f", "arguments": ""}},
	}
	kept := dropTruncatedToolCalls(calls)
	if len(kept) != 3 {
		t.Fatalf("kept=%d want 3", len(kept))
	}
	for _, c := range kept {
		if c["id"] == "b" {
			t.Error("残缺参数的调用应被丢弃")
		}
	}
}

func TestUsageCacheTokens(t *testing.T) {
	if _, ok := UsageCacheHitTokens(nil); ok {
		t.Error("nil usage 应 ok=false")
	}
	u := map[string]any{
		"prompt_tokens":           float64(100),
		"prompt_cache_hit_tokens": float64(40),
		"prompt_tokens_details":   map[string]any{"cached_tokens": float64(55)},
	}
	if hit, ok := UsageCacheHitTokens(u); !ok || hit != 55 {
		t.Errorf("prompt_tokens_details 优先: %v %v", hit, ok)
	}
	if miss, ok := UsageCacheMissTokens(map[string]any{"prompt_tokens": float64(100), "prompt_cache_hit_tokens": float64(40)}); !ok || miss != 60 {
		t.Errorf("推导 miss = 100-40: %v %v", miss, ok)
	}
	if miss, ok := UsageCacheMissTokens(map[string]any{"prompt_cache_miss_tokens": float64(12)}); !ok || miss != 12 {
		t.Errorf("显式 miss: %v %v", miss, ok)
	}
	if _, ok := UsageCacheMissTokens(map[string]any{"prompt_tokens": float64(10), "prompt_cache_hit_tokens": float64(20)}); ok {
		t.Error("负推导值应 ok=false")
	}
	if _, ok := UsageCacheMissTokens(nil); ok {
		t.Error("nil usage miss 应 ok=false")
	}
	for _, c := range []struct {
		v    any
		want float64
		ok   bool
	}{
		{float64(1), 1, true}, {int(2), 2, true}, {int64(3), 3, true}, {json.Number("4.5"), 4.5, true},
		{json.Number("bad"), 0, false}, {"5", 0, false},
	} {
		got, ok := usageNumber(map[string]any{"k": c.v}, "k")
		if got != c.want || ok != c.ok {
			t.Errorf("usageNumber(%v)=(%v,%v) want (%v,%v)", c.v, got, ok, c.want, c.ok)
		}
	}
	if _, ok := usageNumber(map[string]any{}, "k"); ok {
		t.Error("缺键应 ok=false")
	}
}

func TestTrialAlreadyErr(t *testing.T) {
	if !trialAlreadyErr("code=14051") || !trialAlreadyErr(`{"code":14051}`) {
		t.Error("14051 指纹应命中")
	}
	if trialAlreadyErr("other error") {
		t.Error("其他错误不应命中")
	}
}

func TestParseClaimReward(t *testing.T) {
	c, e, err := parseClaimReward(json.RawMessage(`{"already_claimed":false,"credit":5,"energy":2}`))
	if err != nil || c != 5 || e != 2 {
		t.Errorf("parseClaimReward = %d %d %v", c, e, err)
	}
	if _, _, err := parseClaimReward(json.RawMessage(`{bad`)); err == nil {
		t.Error("非法 JSON 应报错")
	}
}

func TestResolveGlobalModelsArray(t *testing.T) {
	if _, ok := resolveGlobalModelsArray(json.RawMessage(`[{"id":"a"}]`)); !ok {
		t.Error("数组 payload 应直接命中")
	}
	if arr, ok := resolveGlobalModelsArray(json.RawMessage(`{"models":[{"id":"a"}]}`)); !ok || string(arr) == "" {
		t.Error("models 键应命中")
	}
	if _, ok := resolveGlobalModelsArray(json.RawMessage(`{"data":{"result":[1,2]}}`)); !ok {
		t.Error("嵌套 data.result 应命中")
	}
	if _, ok := resolveGlobalModelsArray(json.RawMessage(`{"x":1}`)); ok {
		t.Error("无数组应 false")
	}
	if _, ok := resolveGlobalModelsArray(json.RawMessage(`not json`)); ok {
		t.Error("非法 JSON 应 false")
	}
}

func TestParseGlobalModelNames(t *testing.T) {
	raw := []byte(`{"code":0,"data":{"models":[
		{"id":"m1","maxInputTokens":1000,"maxOutputTokens":200,"reasoning":{"supportedEfforts":["low","high"],"defaultEffort":"high"}},
		{"modelId":"m2","disabled":false},
		{"id":"disabled-model","disabled":true}
	]}}`)
	names, infos, efforts, defaults, err := parseGlobalModelNames(raw)
	if err != nil {
		t.Fatalf("parse err: %v", err)
	}
	if len(names) != 2 || names[0] != "m1" || names[1] != "m2" {
		t.Errorf("names=%v", names)
	}
	if len(infos) != 2 || infos[0].ContextWindow != 1000 || infos[0].MaxTokens != 200 {
		t.Errorf("infos=%+v", infos)
	}
	if len(efforts["m1"]) != 2 || defaults["m1"] != "high" {
		t.Errorf("efforts=%v defaults=%v", efforts, defaults)
	}
	if _, _, _, _, err := parseGlobalModelNames([]byte(`{"code":5,"data":[]}`)); err == nil {
		t.Error("非 0 业务码应报错")
	}
	if _, _, _, _, err := parseGlobalModelNames([]byte(`{"code":0,"data":{"models":[]}}`)); err == nil {
		t.Error("空名单应报错")
	}
	if _, _, _, _, err := parseGlobalModelNames([]byte(`not json`)); err == nil {
		t.Error("非法 JSON 应报错")
	}
	// 窄表：字符串数组 → 仅 ID，infos nil（数组在信封 data 里）
	names, infos, _, _, err = parseGlobalModelNames([]byte(`{"code":0,"data":["a","b"]}`))
	if err != nil || len(names) != 2 || infos != nil {
		t.Errorf("窄表 names=%v infos=%v err=%v", names, infos, err)
	}
}

func TestParseGlobalModelLoose(t *testing.T) {
	mi, ok := parseGlobalModelLoose(map[string]any{
		"modelId": "x1", "name": "X1", "contextWindow": float64(100), "maxTokens": float64(20),
		"supportsImages": true, "reasoning": map[string]any{"effort": "high"},
	})
	if !ok || mi.ID != "x1" || mi.ContextWindow != 100 || mi.MaxTokens != 20 || !mi.SupportsImages || mi.DefaultEffort != "high" {
		t.Errorf("loose parse: %+v %v", mi, ok)
	}
	if _, ok := parseGlobalModelLoose(map[string]any{"id": "d", "disabled": true}); ok {
		t.Error("disabled 应剔除")
	}
	if _, ok := parseGlobalModelLoose(map[string]any{"name": ""}); ok {
		t.Error("无 id 应 false")
	}
	if mi, ok := parseGlobalModelLoose(map[string]any{"name": "n-only"}); !ok || mi.ID != "n-only" {
		t.Errorf("name 兜底 id: %+v %v", mi, ok)
	}
}

func TestParseModelsDevDoc(t *testing.T) {
	raw := []byte(`{
		"openai": {"models": {"gpt-5": {"limit": {"context": 1000, "output": 100}}, "openai/gpt-6": {"limit": {"context": 2000, "output": 200}}, "bad": {"limit": {"context": 0, "output": 10}}, "nolimit": {}}},
		"other": {"models": {"gpt-5": {"limit": {"context": 900, "output": 90}}}},
		"zai": {"models": {"glm-5": {"limit": {"context": 500, "output": 50}}}}
	}`)
	doc, err := parseModelsDevDoc(raw)
	if err != nil {
		t.Fatalf("parse err: %v", err)
	}
	if doc["gpt-5"].Context != 1000 || doc["gpt-5"].Output != 100 {
		t.Errorf("vendor 源应胜出: %+v", doc["gpt-5"])
	}
	if doc["gpt-6"].Context != 2000 {
		t.Errorf("provider 前缀应剥离: %+v", doc["gpt-6"])
	}
	if _, ok := doc["bad"]; ok {
		t.Error("context<=0 应丢弃")
	}
	if _, ok := doc["nolimit"]; ok {
		t.Error("无 limit 应丢弃")
	}
	if doc["glm-5"].Context != 500 {
		t.Errorf("zai glm-5: %+v", doc["glm-5"])
	}
	if _, err := parseModelsDevDoc([]byte("not json")); err == nil {
		t.Error("非法 JSON 应报错")
	}
}

func TestBackfillMissesAndModelCatalogPut(t *testing.T) {
	resetModelCatalog()
	resetModelsDev()
	t.Cleanup(func() { resetModelCatalog(); resetModelsDev() })

	f := &modelsDevFetcher{
		doc:       map[string]modelsDevEntry{"missed-model": {Context: 1234, Output: 56}},
		negatives: map[string]time.Time{"missed-model": time.Now(), "still-missing": time.Now()},
	}
	f.backfillMisses()
	if e, ok := modelCatalogGet("missed-model"); !ok || e.ContextLength != 1234 || e.MaxOutputTokens != 56 {
		t.Errorf("回流应写 model.json: %+v %v", e, ok)
	}
	if _, ok := modelCatalogGet("still-missing"); ok {
		t.Error("仍查不到的不应写缓存")
	}
	if _, ok := f.negatives["missed-model"]; ok {
		t.Error("回流成功应清负缓存")
	}
	if _, ok := f.negatives["still-missing"]; !ok {
		t.Error("仍查不到的保留负缓存")
	}
	(&modelsDevFetcher{negatives: map[string]time.Time{"x": time.Now()}}).backfillMisses() // doc nil → no-op

	modelCatalogPut("m-put", 100, 10)
	if e, ok := modelCatalogGet("m-put"); !ok || e.Source != "modelsdev" || e.FetchedAt == "" {
		t.Errorf("modelCatalogPut: %+v %v", e, ok)
	}
}
