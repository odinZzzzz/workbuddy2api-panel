package upstream

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestFetchDocAndNilClient(t *testing.T) {
	resetModelCatalog()
	resetModelsDev()
	t.Cleanup(func() { resetModelCatalog(); resetModelsDev() })

	f := &modelsDevFetcher{}
	f.fetchDoc(nil, "") // nil client 拒绝，不 panic、不触网
	if f.doc != nil {
		t.Error("nil client 不应填充 doc")
	}

	body := `{"openai":{"models":{"gpt-5":{"limit":{"context":1000,"output":100}}}}}`
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	f.fetchDoc(srv.Client(), srv.URL)
	if f.doc == nil || f.doc["gpt-5"].Context != 1000 {
		t.Errorf("doc 应解析: %+v", f.doc)
	}

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusInternalServerError)
	}))
	defer bad.Close()
	f2 := &modelsDevFetcher{}
	f2.fetchDoc(bad.Client(), bad.URL)
	if f2.doc != nil {
		t.Error("非 200 不应填充 doc")
	}
}

func TestClaimGiftAndCompensation(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"code":0,"data":{"credit":5}}`))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}
	if got, err := c.ClaimGift(a); err != nil || got != 5 {
		t.Errorf("ClaimGift = %d %v", got, err)
	}
	if got, err := c.ClaimCompensation(a); err != nil || got != 5 {
		t.Errorf("ClaimCompensation = %d %v", got, err)
	}
}

func TestHeatmapYesterdayMissedAndUseMakeupCard(t *testing.T) {
	yesterday := time.Now().AddDate(0, 0, -1).Format("2006-01-02")
	var heatBody string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/activity/growth/heatmap"):
			_, _ = w.Write([]byte(heatBody))
		case strings.HasSuffix(r.URL.Path, "/activity/growth/makeup-cards/use"):
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}

	heatBody = `{"code":0,"data":{"cells":[{"date":"` + yesterday + `","score":0}]}}`
	if missed, err := c.HeatmapYesterdayMissed(a); err != nil || !missed {
		t.Errorf("score=0 应判漏签: %v %v", missed, err)
	}
	heatBody = `{"code":0,"data":{"cells":[{"date":"` + yesterday + `","score":3}]}}`
	if missed, err := c.HeatmapYesterdayMissed(a); err != nil || missed {
		t.Errorf("score>0 不应判漏签: %v %v", missed, err)
	}
	heatBody = `{"code":0,"data":{"cells":[]}}`
	if missed, err := c.HeatmapYesterdayMissed(a); err != nil || missed {
		t.Errorf("无昨日格子应 false: %v %v", missed, err)
	}
	if err := c.UseMakeupCard(a, yesterday); err != nil {
		t.Errorf("UseMakeupCard: %v", err)
	}
}

func TestClaimRewardWeb(t *testing.T) {
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), WebBaseCN: srv.URL}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}

	body = `{"code":0,"data":{"already_claimed":false,"credit":3,"energy":1}}`
	if credit, energy, err := c.ClaimReward(a, "chat_5"); err != nil || credit != 3 || energy != 1 {
		t.Errorf("ClaimReward = %d %d %v", credit, energy, err)
	}
	body = `{"code":0,"data":{"already_claimed":true,"credit":3,"energy":1}}`
	if credit, energy, err := c.ClaimReward(a, "chat_5"); err != nil || credit != 0 || energy != 0 {
		t.Errorf("已领应返回 0,0,nil: %d %d %v", credit, energy, err)
	}
}
