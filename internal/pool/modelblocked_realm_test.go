package pool

import (
	"testing"

	"github.com/linguo2625469/workbuddy2api-panel/internal/auth"
)

// ModelBlockedRealm 只看指定域：CN 全被模型冷却挡住时，global 的同名模型不受影响；
// 跨域汇总也不该把它算成全池阻塞。
func TestModelBlockedRealmIsolatesRealms(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "cn1", AccessToken: "at", ExpiresAt: 9999999999})
	p.Add(&auth.Auth{UID: "cn2", AccessToken: "at", ExpiresAt: 9999999999})
	p.Add(&auth.Auth{UID: "gl1", AccessToken: "at", ExpiresAt: 9999999999, Domain: "user.workbuddy.ai"})

	p.BlockModelBackoff("cn1", "hy3", "11102 model [hy3] service info not found")
	if st := p.ModelBlockedRealm("cn", "hy3"); st.Blocked {
		t.Fatalf("cn2 还能用，不该判 CN 整域阻塞: %+v", st)
	}
	p.BlockModelBackoff("cn2", "hy3", "11102 model [hy3] service info not found")
	st := p.ModelBlockedRealm("cn", "hy3")
	if !st.Blocked || st.Count != 2 {
		t.Fatalf("CN 两个号都被挡应 Blocked/Count=2，得到 %+v", st)
	}
	if st := p.ModelBlockedRealm("global", "hy3"); st.Blocked {
		t.Fatalf("global 账号没被挡，不该判 global 阻塞: %+v", st)
	}
	if st := p.ModelBlocked("hy3"); st.Blocked {
		t.Fatalf("跨域仍有一个 global 可用号，全池口径不应 Blocked: %+v", st)
	}
	// 空 realm 退回全池口径（兼容旧调用）
	if st := p.ModelBlockedRealm("", "hy3"); st.Blocked {
		t.Fatalf("空 realm 应退回 ModelBlocked 口径: %+v", st)
	}
}

// 11103「Backend [x] is not supported」同样走 BlockModelBackoff：不冷却整号，只避让该模型。
func TestModelUnsupportedBackoffDoesNotCoolAccount(t *testing.T) {
	p := New("")
	p.Add(&auth.Auth{UID: "gl1", AccessToken: "at", ExpiresAt: 9999999999, Domain: "user.workbuddy.ai"})
	p.BlockModelBackoff("gl1", "hy-image-3.5", "11103 model backend unsupported")
	st, _ := p.Status("gl1")
	if st.Cooling || st.Disabled {
		t.Fatalf("模型级不支持不应冷却/禁用账号: %+v", st)
	}
	if mb := p.ModelBlockedRealm("global", "hy-image-3.5"); !mb.Blocked {
		t.Fatalf("唯一账号已被模型冷却挡住，应 Blocked: %+v", mb)
	}
	if mb := p.ModelBlockedRealm("global", "glm-5.3"); mb.Blocked {
		t.Fatalf("其它模型不受影响: %+v", mb)
	}
}
