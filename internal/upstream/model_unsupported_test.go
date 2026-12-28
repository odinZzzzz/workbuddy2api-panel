package upstream

import "testing"

func TestClassifyModelUnsupported(t *testing.T) {
	body := `{"code":11103,"msg":"Backend [maas] is not supported","requestId":"x","displayMsg":{"en":"Model configuration error. Please switch models"}}`
	if !IsModelUnsupported(400, body) {
		t.Fatal("11103 / Backend [maas] is not supported 应命中 IsModelUnsupported")
	}
	if k := Classify(400, body); k != ErrModelUnsupported {
		t.Fatalf("Classify 应归 ErrModelUnsupported，得到 %v", k)
	}
	if k := Classify(400, `{"code":11102,"msg":"model [x] service info not found"}`); k != ErrModelBlocked {
		t.Fatalf("11102 仍归 ErrModelBlocked，得到 %v", k)
	}
	if IsModelUnsupported(400, `{"code":0,"msg":"ok"}`) {
		t.Fatal("正常响应不应命中")
	}
	if h := GatewayHint(ErrModelUnsupported, body, HintContext{}); h == "" {
		t.Error("ErrModelUnsupported 应有 gateway_hint")
	}
}
