package pool

import (
	"encoding/json"
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

func TestFlightStatsStatusTracksCNGlobalAndLimits(t *testing.T) {
	prev := auth.GlobalEnabled()
	auth.SetGlobalEnabled(true)
	t.Cleanup(func() { auth.SetGlobalEnabled(prev) })
	p := New("")
	p.Add(&auth.Auth{UID: "cn", Domain: "codebuddy.cn"})
	p.Add(&auth.Auth{UID: "global", Domain: "workbuddy.ai"})
	p.SetMaxInFlight(2)
	p.SetMaxInFlightGlobal(1)

	if !p.Acquire("cn") || !p.Acquire("cn") {
		t.Fatal("CN acquires should succeed up to limit")
	}
	if p.Acquire("cn") {
		t.Fatal("CN acquire over limit should fail")
	}
	if !p.Acquire("global") || p.Acquire("global") {
		t.Fatal("global should use its effective limit of 1")
	}

	cn, ok := p.Status("cn")
	if !ok || cn.Realm != "cn" || cn.InFlight != 2 || cn.InFlightPeak != 2 || cn.InFlightLimit != 2 {
		t.Fatalf("CN status=%+v ok=%v", cn, ok)
	}
	global, ok := p.Status("global")
	if !ok || global.Realm != "global" || global.InFlight != 1 || global.InFlightPeak != 1 || global.InFlightLimit != 1 {
		t.Fatalf("global status=%+v ok=%v", global, ok)
	}

	var fields map[string]any
	raw, err := json.Marshal(cn)
	if err != nil {
		t.Fatalf("marshal status: %v", err)
	}
	if err := json.Unmarshal(raw, &fields); err != nil {
		t.Fatalf("unmarshal status: %v", err)
	}
	if fields["in_flight_peak"] != float64(2) || fields["in_flight_limit"] != float64(2) {
		t.Fatalf("status JSON missing flight fields: %s", raw)
	}
}

func TestFlightStatsReleaseHotAdjustAndUnlimited(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "u1"})
	p.SetMaxInFlight(2)

	if !p.Acquire("u1") || !p.Acquire("u1") {
		t.Fatal("initial acquires should succeed")
	}
	p.Release("u1")
	p.Release("u1")
	p.Release("u1") // idempotent release
	st, _ := p.Status("u1")
	if st.InFlight != 0 || st.InFlightPeak != 2 || st.InFlightLimit != 2 {
		t.Fatalf("after release status=%+v", st)
	}

	p.SetMaxInFlight(1)
	st, _ = p.Status("u1")
	if st.InFlightLimit != 1 {
		t.Fatalf("hot-adjusted limit=%d, want 1", st.InFlightLimit)
	}
	if !p.Acquire("u1") || p.Acquire("u1") {
		t.Fatal("hot-adjusted limit should allow one and reject the next")
	}
	p.Release("u1")

	p.SetMaxInFlight(0)
	if !p.Acquire("u1") || !p.Acquire("u1") {
		t.Fatal("unlimited path should allow concurrent acquires")
	}
	st, _ = p.Status("u1")
	if st.InFlight != 2 || st.InFlightPeak != 2 || st.InFlightPeak < st.InFlight || st.InFlightLimit != 0 {
		t.Fatalf("unlimited status=%+v", st)
	}
	p.Release("u1")
	p.Release("u1")
}
