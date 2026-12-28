package upstream

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestGlobalBaseDefaults(t *testing.T) {
	c := &Client{}
	if got := c.globalChatBase(); got != defaultGlobalBase {
		t.Errorf("默认 global chat base = %q", got)
	}
	if got := c.globalBillingBase(); got != defaultGlobalBase {
		t.Errorf("默认 global billing base = %q", got)
	}
	c2 := &Client{ChatBaseGlobal: "https://g.example", BillingBaseGlobal: "https://b.example"}
	if c2.globalChatBase() != "https://g.example" || c2.globalBillingBase() != "https://b.example" {
		t.Error("显式 global base 应覆盖默认")
	}
}

func TestGlobalEffortSnapshot(t *testing.T) {
	c := &Client{}
	if e, d := c.GlobalEffortSnapshot(); e != nil || d != nil {
		t.Errorf("空桶应返回 nil: %v %v", e, d)
	}
	c.efforts = map[string]map[string][]string{"global": {"m1": {"low", "high"}}}
	c.defaultEfforts = map[string]map[string]string{"global": {"m1": "high"}}
	e, d := c.GlobalEffortSnapshot()
	if len(e["m1"]) != 2 || d["m1"] != "high" {
		t.Errorf("snapshot = %v %v", e, d)
	}
	e["m2"] = []string{"x"} // 返回的是副本：新增键不应污染内部桶
	if e2, _ := c.GlobalEffortSnapshot(); e2["m2"] != nil {
		t.Error("snapshot 应为副本")
	}
}

func TestInjectGlobalChatHeaders(t *testing.T) {
	c := &Client{}
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	c.injectGlobalChatHeaders(req, &auth.Auth{UID: "g", Domain: "workbuddy.ai"})
	if req.Header.Get("X-No-Enterprise-Id") != "1" || req.Header.Get("X-Domain") != "www.workbuddy.ai" {
		t.Errorf("global 头缺失: %v", req.Header)
	}
	req2 := httptest.NewRequest(http.MethodGet, "/", nil)
	c.injectGlobalChatHeaders(req2, &auth.Auth{UID: "c"})
	if req2.Header.Get("X-No-Enterprise-Id") != "" || req2.Header.Get("X-Domain") != "" {
		t.Error("CN 账号不应注入 global 头")
	}
	req3 := httptest.NewRequest(http.MethodGet, "/", nil)
	c.injectGlobalChatHeaders(req3, nil) // 不 panic
}

func TestEnsureConsoleSystem(t *testing.T) {
	if got := ensureConsoleSystem(nil); got != nil {
		t.Errorf("nil 应原样返回: %v", got)
	}
	bad := []byte("not json")
	if string(ensureConsoleSystem(bad)) != "not json" {
		t.Error("非法 JSON 应原样返回")
	}
	noMsgs := []byte(`{"model":"x"}`)
	if string(ensureConsoleSystem(noMsgs)) != `{"model":"x"}` {
		t.Error("无 messages 应原样返回")
	}
	sys := []byte(`{"messages":[{"role":"system","content":"s"},{"role":"user","content":"u"}]}`)
	if string(ensureConsoleSystem(sys)) != string(sys) {
		t.Error("首条已是 system 应原样返回")
	}
	user := []byte(`{"messages":[{"role":"user","content":"u"}]}`)
	out := ensureConsoleSystem(user)
	var obj struct {
		Messages []map[string]any `json:"messages"`
	}
	if err := json.Unmarshal(out, &obj); err != nil {
		t.Fatalf("输出不是合法 JSON: %v", err)
	}
	if len(obj.Messages) != 2 || obj.Messages[0]["role"] != "system" || obj.Messages[0]["content"] != "You are a helpful assistant." {
		t.Errorf("应前置 system: %v", obj.Messages)
	}
}

type closeIdleSpy struct{ closed int }

func (s *closeIdleSpy) CloseIdleConnections() { s.closed++ }
func (s *closeIdleSpy) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, nil
}

func TestRoundTripCloseIdle(t *testing.T) {
	roundTripCloseIdle(nil) // 不 panic
	spy := &closeIdleSpy{}
	roundTripCloseIdle(spy)
	if spy.closed != 1 {
		t.Errorf("CloseIdleConnections 调用 %d 次", spy.closed)
	}
	roundTripCloseIdle(rtFunc(func(*http.Request) (*http.Response, error) { return nil, nil })) // 未实现接口，静默跳过
}

func TestStreakAndLotteryMethods(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case strings.HasSuffix(r.URL.Path, "/activity/growth/streak"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"streak":{"days":5},"makeup_cards":{"balance":2,"max":3},"redemption_status":{"tier_7d_status":"locked","remaining_days":2}}}`))
		case strings.HasSuffix(r.URL.Path, "/activity/growth/redeem"):
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		case strings.HasSuffix(r.URL.Path, "/activity/growth/lottery/summary"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"chances":3,"module":{"enabled":true}}}`))
		case strings.HasSuffix(r.URL.Path, "/activity/growth/lottery/draw"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"prize":"credit"}}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}

	sf, err := c.GrowthStreakFull(a)
	if err != nil || sf.Streak.Days != 5 || sf.MakeupCards.Balance != 2 {
		t.Errorf("GrowthStreakFull = %+v %v", sf, err)
	}
	if err := c.GrowthRedeemTier(a, "7d"); err != nil {
		t.Errorf("GrowthRedeemTier: %v", err)
	}
	if ch, err := c.LotteryChances(a); err != nil || ch != 3 {
		t.Errorf("LotteryChances = %d %v", ch, err)
	}
	if draw, err := c.LotteryDraw(a); err != nil || !strings.Contains(string(draw), "credit") {
		t.Errorf("LotteryDraw = %s %v", draw, err)
	}
}

func TestClaimTrialAndAcceptTasks(t *testing.T) {
	var status int
	var body string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if status != 0 {
			w.WriteHeader(status)
		}
		_, _ = w.Write([]byte(body))
	}))
	defer srv.Close()

	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL, BillingBaseGlobal: srv.URL, GlobalEnabled: true}
	cn := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}
	if _, err := c.ClaimTrial(cn); err == nil {
		t.Error("CN 账号 ClaimTrial 应报错")
	}
	g := &auth.Auth{UID: "g1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999, Domain: "workbuddy.ai"}
	status, body = 0, `{"code":0,"data":{}}`
	if claimed, err := c.ClaimTrial(g); err != nil || !claimed {
		t.Errorf("global ClaimTrial = %v %v", claimed, err)
	}
	status, body = 0, `{"code":14051,"msg":"already claimed"}`
	if claimed, err := c.ClaimTrial(g); err != nil || claimed {
		t.Errorf("14051 应幂等: %v %v", claimed, err)
	}
	status, body = 400, `{"code":500,"msg":"boom"}`
	if _, err := c.ClaimTrial(g); err == nil {
		t.Error("其他错误应上报")
	}

	status, body = 0, `{"code":0,"data":{}}`
	if err := c.AcceptTasks(cn, []string{"c1"}); err != nil {
		t.Errorf("AcceptTasks: %v", err)
	}
}

func TestMPTaskMethods(t *testing.T) {
	var sawMP bool
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		sawMP = r.Header.Get("X-Client-Platform") == "miniprogram"
		switch {
		case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"tasks":[{"task_code":"Sequential_Tasks_1","target":1,"current":0,"accept_status":"not_accepted"}]}}`))
		case strings.HasSuffix(r.URL.Path, "/v2/activity/growth/tasks/accept"):
			_, _ = w.Write([]byte(`{"code":0,"data":{}}`))
		case strings.HasSuffix(r.URL.Path, "/claim"):
			_, _ = w.Write([]byte(`{"code":0,"data":{"already_claimed":false,"credit":7,"energy":3}}`))
		default:
			http.Error(w, "not found", http.StatusNotFound)
		}
	}))
	defer srv.Close()
	c := &Client{HTTP: srv.Client(), ChatBaseCN: srv.URL, BillingBaseCN: srv.URL}
	a := &auth.Auth{UID: "u1", AccessToken: "at", RefreshToken: "rt", ExpiresAt: 9999999999}

	tasks, err := c.ListTasksMP(a)
	if err != nil || len(tasks) != 1 || tasks[0].TaskCode != "Sequential_Tasks_1" || !sawMP {
		t.Errorf("ListTasksMP = %v err=%v sawMP=%v", tasks, err, sawMP)
	}
	if err := c.AcceptTasksMP(a, []string{"Sequential_Tasks_1"}); err != nil || !sawMP {
		t.Errorf("AcceptTasksMP err=%v sawMP=%v", err, sawMP)
	}
	credit, energy, err := c.ClaimRewardMP(a, "Sequential_Tasks_1")
	if err != nil || credit != 7 || energy != 3 || !sawMP {
		t.Errorf("ClaimRewardMP = %d %d %v sawMP=%v", credit, energy, err, sawMP)
	}
}
