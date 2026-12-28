package qqbot

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestSelfDiagnoseScopeAndHealth(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { w.Write([]byte(`{"data":{"online":true,"good":true}}`)) }))
	defer srv.Close()
	c := Default()
	c.MemoryFile = ""
	c.ArchivePath = ""
	c.GatewayBase = srv.URL + "/v1"
	c.OneBotAPI = srv.URL
	c.CordisHost = ""
	c.ChartFont = "missing-font"
	c.GatewayKey = "SECRET_NOT_IN_REPORT"
	b := New(c)
	if _, e := b.selfDiagnose(toolContext{ev: &Event{MessageType: "group", UserID: 941628696}}, json.RawMessage(`{}`)); e == nil {
		t.Fatal("group allowed")
	}
	if _, e := b.selfDiagnose(toolContext{ev: &Event{MessageType: "private", UserID: 42}}, json.RawMessage(`{}`)); e == nil {
		t.Fatal("non-admin allowed")
	}
	text, e := b.selfDiagnose(toolContext{ev: &Event{MessageType: "private", UserID: 941628696}}, json.RawMessage(`{}`))
	if e != nil {
		t.Fatal(e)
	}
	if strings.Contains(text, "SECRET") {
		t.Fatal("credential leak")
	}
	var report map[string]any
	if json.Unmarshal([]byte(text), &report) != nil {
		t.Fatal(text)
	}
	checks := report["checks"].(map[string]any)
	if checks["chart_font_usable"] != false {
		t.Fatal(checks)
	}
	if checks["onebot"].(map[string]any)["online"] != true {
		t.Fatal(checks)
	}
	if b.cfg().ChartFont != "missing-font" {
		t.Fatal("diagnosis mutated config")
	}
}
