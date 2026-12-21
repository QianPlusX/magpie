package gateway

import (
	"net/http"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/smartroute"
)

// 智能路由是页面自己的一套规则：候选顺序（页面分数序）就是请求序，网关
// 组这一层不掺任何原版路由的判断——不按额度重排、不参与 Sink、不把休息
// 中的成员挪到最后。原版各组照旧，两边互不影响。
func TestSmartGroupKeepsListedOrder(t *testing.T) {
	forgetSinks(t)
	old := allowances
	defer func() { allowances = old }()
	// a 的额度二十天后才重置，b 的一小时后重置：原版 Smart 会把 b 提前
	settled := map[string]provider.Allowance{
		"late@x.com":  {{Used: 5, Span: 30 * 24 * time.Hour, Resets: time.Now().Add(20 * 24 * time.Hour)}},
		"early@x.com": {{Used: 5, Span: 30 * 24 * time.Hour, Resets: time.Now().Add(time.Hour)}},
	}
	allowances = func(string) map[string]provider.Allowance { return settled }
	mem := func(id, user string) provider.Member {
		return provider.Member{ID: id + "/m", Path: []string{id + "/m"},
			Provider: provider.Provider{ID: id, Chat: "http://127.0.0.1:1/v1", Key: "k-" + id,
				Account: &provider.Account{Agent: "workbuddy", User: user}},
			Model: "m"}
	}
	ms := []provider.Member{mem("a", "late@x.com"), mem("b", "early@x.com")}
	ids := func(cs []candidate) []string {
		var out []string
		for _, c := range cs {
			out = append(out, c.p.ID)
		}
		return out
	}
	s := &Server{}
	// 智能路由的成员本来就来自页面自己的 store，状态机也只认 store 里列着的
	// 模型：这两个假的模型先放进去，上一次跑剩的冷却先清掉
	for _, id := range []string{"a", "b"} {
		smartroute.Open().Get(id, "m", time.Now())
		smartroute.Open().ClearRest(id, "m")
		defer smartroute.Open().Forget(id, "m")
	}

	// a group of the user's, on Smart: the original rule still weighs it
	var pl planned
	var asides []candidate
	var wAsides []Weighed
	leveled := planLevel(provider.Group{ID: "g", Name: "G"}, ms, 0, provider.Chat, &pl, &asides, &wAsides, nil)
	if got := ids(leveled); len(got) != 2 || got[0] != "b" {
		t.Fatalf("original group order %v, want b first (b renews sooner)", got)
	}

	// the smart page's pool: the page's order stands, whoever renews sooner
	out, _ := s.planGroup(provider.Group{ID: smartGroupID, Name: "智能路由"}, ms, provider.Chat)
	if got := ids(out); len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("group/smart order %v, want a b as listed", got)
	}

	// Sink on and a member rate limited: the original rule sends it last and
	// keeps it in the list. The smart page's pool never sinks; a 429 on an
	// account is the shared rest table's business, not a routing rule, so that
	// account is skipped where it stands and the others keep their places.
	rate := []byte(`{"error":{"message":"Too many requests"}}`)
	if r := s.restAfter(out[0], 429, http.Header{}, rate); r.Why != failRate {
		t.Fatalf("rest: %s", r.Why)
	}
	rested(out[0].restKey())
	sunk, _ := s.planGroup(provider.Group{ID: smartGroupID, Name: "智能路由", Sink: true}, ms, provider.Chat)
	if got := ids(sunk); len(got) != 1 || got[0] != "b" {
		t.Fatalf("group/smart order %v after a 429, want just b", got)
	}
}

// 智能模式下任何模型名的请求都计划在 group/smart 上，按页面候选顺序，
// 不再直连 agent 配置里的旧模型（用户：选择智能路由后没有按候选选择）。
func TestSmartModeRoutesEveryAskToThePool(t *testing.T) {
	defer provider.SetSmartRouting(false)
	provider.SetSmartRouting(false)
	if got := smartAsked("freepi/hy4-flash"); got != "freepi/hy4-flash" {
		t.Fatalf("classic mode kept ? got %q", got)
	}
	provider.SetSmartRouting(true)
	for _, ask := range []string{"freepi/hy4-flash", "auto/x", "group/mix", "group/smart"} {
		if got := smartAsked(ask); got != "group/smart" {
			t.Fatalf("smart mode: %q planned on %q, want group/smart", ask, got)
		}
	}
}

// 智能路由按打分排序尝试：同一会话的下一轮也从头一个分高的开始，
// 不能因为上一轮是另一个模型回答就把它提前（用户：没有按照打分排序
// 结果尝试）。group/smart 的亲和为 off，affineAt 不应重排。
func TestSmartGroupKeepsScoreOrderAcrossTurns(t *testing.T) {
	mk := func(id string) candidate {
		return candidate{p: provider.Provider{ID: id, Chat: "http://127.0.0.1:1/v1", Key: "k-" + id}, model: "m"}
	}
	a, b := mk("alpha"), mk("beta")
	cs := []candidate{a, b}
	pl := planned{order: make([]Weighed, len(cs))}
	scope := provider.GroupPrefix + smartGroupID
	key := stickKeyOf(scope, http.Header{}, "conv-1")
	sticks.Lock()
	sticks.m[key] = stick{who: b.who(), model: b.model, at: time.Now()}
	sticks.Unlock()
	defer func() { sticks.Lock(); delete(sticks.m, key); sticks.Unlock() }()

	out, _, aff, _ := affineAt(key, scope, groupAffinity(provider.Group{ID: smartGroupID}), false, false, false, false, http.Header{}, provider.Chat, nil, cs, pl)
	if aff.Why != "off" {
		t.Fatalf("affinity %q, want off", aff.Why)
	}
	if len(out) != 2 || out[0].p.ID != "alpha" || out[1].p.ID != "beta" {
		t.Fatalf("order %s %s, want alpha beta as scored", out[0].p.ID, out[1].p.ID)
	}
}
