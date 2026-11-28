package gui

import (
	"encoding/json"
	"sync"
	"net/http"
	"strings"
	"time"

	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/smartroute"
)

// The smart routing page's own state: what each model answered last time,
// how often it failed in a row, and whether the user kept it out. The
// gateway writes it as it routes (internal/smartroute); this is the page's
// way in.
// smartrouteSnapshot is the store, with every model the providers page
// lists ensured an entry (so the page lists them all, untried).
func smartrouteSnapshot(now time.Time) []smartroute.SnapshotEntry {
	entries, _ := smartrouteEntries(now)
	return entries
}

// smartrouteEntries is the snapshot twice: the models the providers page
// ticked (the smart page's list), and every model ever measured — ticked or
// not, answered or failed — so the provider editor's chips can show what a
// past test found after a restart. Dropping the untested ones there is what
// made a test's red crosses vanish on relaunch.
func smartrouteEntries(now time.Time) (picked, measured []smartroute.SnapshotEntry) {
	store := smartroute.Open()
	refs := make([]smartroute.Ref, 0, 64)
	// 只列供应商那页勾上的模型：catalog 里还有没被选中的，
	// 它们既不参与路由，页面上也不该占地方
	on, onOk := checkedModels()
	for _, e := range provider.Catalog() {
		if e.Group != "" {
			continue // a routing group is not a model to measure
		}
		if onOk && !on[e.ID] {
			continue
		}
		refs = append(refs, smartroute.Ref{Provider: e.Provider.ID, Model: e.Model,
			Context: e.Context, Free: e.Free, Rate: e.Rate,
			Inputs: e.Inputs, Outputs: e.Outputs})
	}
	store.Ensure(refs)
	// 早先版本拿 catalog 的 "provider/model" 当裸模型名存过一批，拼出来是
	// "provider/provider/model"：只丢这种**双前缀**的。
	// 不能拿「名字里有 /」当判据 —— Cline 的 id 是 reflection/beam-free，
	// 一刀切会把真条目当垃圾滤掉；也不能只比「以 provider/ 开头」——
	// NVIDIA 的 id 本身就是 nvidia/nemotron-…，供应商 ID 也叫 nvidia，
	// 那样会把它们的检测记录全丢掉（重启后这两个模型就没有状态了）。
	out := store.Snapshot(now)
	// 网关自己的休息表（额度用尽、限流、积分）才是「现在能不能用」的真相：
	// 供应商额度用尽时请求在计划阶段就被拿掉了，智能路由的 store 只听见
	// 回答过什么，永远不知道，于是把歇着好几小时的模型写成「候选中」。
	for i := range out {
		e := &out[i]
		if e.State == smartroute.Excluded || e.State == smartroute.Disabled {
			continue // the user's own choice, and a model-level disable, stand
		}
		if until, ok := gateway.RestingFor(e.Provider, e.Model, now); ok && until.After(e.CoolingUntil) {
			e.State = smartroute.Cooling
			e.CoolingUntil = until
		}
	}
	measured = make([]smartroute.SnapshotEntry, 0, len(out))
	for _, e := range out {
		if strings.HasPrefix(e.Model, e.Provider+"/"+e.Provider+"/") {
			continue // the old double-prefixed leftovers
		}
		if e.LastTry.IsZero() && e.LastOK.IsZero() {
			continue // never measured: nothing to show
		}
		measured = append(measured, e)
		if onOk && !on[e.Provider+"/"+e.Model] {
			continue // not ticked on the providers page: it waits, unlisted
		}
		picked = append(picked, e)
	}
	return picked, measured
}

// smartGroupID is the routing group the smart router serves as one model:
// an agent calls "group/smart" like any model, and the gateway routes it
// over every model there is, fastest measured first. The models the page
// kept out are dropped by the gateway itself (dropSmartExcluded), so
// "不参与" holds for outside apps too.
const smartGroupID = "smart"

// checkedModels are the "provider/model" the providers page has ticked,
// read off its state (the only place the pick lives). Kept for a few
// seconds: the page asks four times a minute.
var (
	checkedMu  sync.Mutex
	checkedAt  time.Time
	checkedSet map[string]bool
)

func checkedModels() (map[string]bool, bool) {
	checkedMu.Lock()
	defer checkedMu.Unlock()
	if checkedSet != nil && time.Since(checkedAt) < 10*time.Second {
		return checkedSet, true
	}
	set := provider.PickedByUser()
	checkedSet, checkedAt = set, time.Now()
	return set, true
}


// ensureSmartGroup keeps that group in step with the catalog: members are
// every model, in the order the smart page ranks them. Saved only when the
// set of models changes, so the file isn't rewritten as latencies drift.
func ensureSmartGroup(now time.Time) {
	entries := smartrouteSnapshot(now)
	members := make([]string, 0, len(entries))
	for _, e := range entries {
		if e.State == smartroute.Excluded {
			continue // kept out of the smart router means out of the group too
		}
		// Entry.ID is already "provider/model"; prefixing the provider
		// again made members that name no model ("no usable member")
		members = append(members, e.Provider+"/"+e.Model)
	}
	if len(members) == 0 {
		return
	}
	// FindGroup takes the catalog id ("group/<id>"), not the bare group id
	if g, _, ok := provider.FindGroup(provider.GroupPrefix + smartGroupID); ok {
		if sameOrder(g.Members, members) {
			return
		}
		// 成员没变、只是分数把顺序改了：60 秒内不重复写盘，
		// 免得每轮诊断都把 providers.json 重写一次
		if sameMembers(g.Members, members) && time.Since(lastGroupWrite) < time.Minute {
			return
		}
		// 只改成员：group/smart 的顺序由网关的 planSmart 按这里写的顺序
		// 逐个试，不借原版任何 routing（空 routing 也不会被合池重排）。
		g.Members = members
		_ = provider.SaveGroup(g)
		lastGroupWrite = time.Now()
		return
	}
	_ = provider.SaveGroup(provider.Group{ID: smartGroupID, Name: "智能路由", Members: members})
	lastGroupWrite = time.Now()
}

// lastGroupWrite: when the smart group was last rewritten, so a reordering
// from a fresh latency reading doesn't write the file every few seconds.
var lastGroupWrite time.Time

// sameOrder: same models in the same order — the request asks them in this
// order, so a reordering has to reach the file.
func sameOrder(have, want []string) bool {
	if len(have) != len(want) {
		return false
	}
	for i := range have {
		if have[i] != want[i] {
			return false
		}
	}
	return true
}

// sameMembers: same set of models, order ignored.
func sameMembers(have, want []string) bool {
	if len(have) != len(want) {
		return false
	}
	seen := make(map[string]bool, len(have))
	for _, m := range have {
		seen[m] = true
	}
	for _, m := range want {
		if !seen[m] {
			return false
		}
	}
	return true
}

func smartrouteRoutes(mux *http.ServeMux) {
	// 供应商页勾了哪些，网关就只服务哪些
	provider.SetCheckedModels(checkedModels)
	startSmartrouteDiagnoser()
	go func() {
		// Settings asks for this whole state the first time it opens; the
		// cold pass over every plugin costs seconds on a phone, so pay it
		// here while nobody is waiting on it.
		time.Sleep(2 * time.Second)
		cachedSettings()
	}()
	startSmartrouteBusy()
	go func() {
		// the smart group has to exist before anyone opens the page:
		// the gateway page lists it, and outside apps call it
		ensureSmartGroup(time.Now())
		for range time.Tick(30 * time.Second) {
			ensureSmartGroup(time.Now())
		}
	}()
	mux.HandleFunc("GET /api/smartroute", func(rw http.ResponseWriter, r *http.Request) {
		now := time.Now()
		ensureSmartGroup(now)
		_, measured := smartrouteEntries(now)
		writeJSON(rw, map[string]any{
			"now":      now.UnixMilli(),
			"entries":  smartrouteSnapshot(now),
			"measured": measured,
		})
	})

	// 结束冷却：把 RestUntil/DisabledUntil 清掉，模型立刻回到诊断中
	mux.HandleFunc("POST /api/smartroute/reset", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Provider == "" || in.Model == "" {
			http.Error(rw, "provider and model are needed", http.StatusBadRequest)
			return
		}
		smartroute.Open().ClearRest(in.Provider, in.Model)
		now := time.Now()
		// 页面上「冷却中」的模型有些是网关在休息（额度用尽、限流）：只清
		// store 的话，下一次轮询它又回来了，「结束冷却」像没反应一样
		if gw := served.Load(); gw != nil {
			gw.UnrestModel(in.Provider, in.Model, now)
		}
		writeJSON(rw, map[string]any{"now": now.UnixMilli(), "entries": smartrouteSnapshot(now)})
	})
	mux.HandleFunc("POST /api/smartroute/toggle", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
			Excluded bool   `json:"excluded"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Provider == "" || in.Model == "" {
			http.Error(rw, "provider and model are needed", http.StatusBadRequest)
			return
		}
		// 重新参与不能直接回候选：先清掉旧测量，让诊断器下一轮重新测
		// 它（用户：未参与的模型点击重新参与是进入诊断组里）
		if in.Excluded {
			smartroute.Open().SetExcluded(in.Provider, in.Model, true)
		} else {
			smartroute.Open().ReDiagnose(in.Provider, in.Model)
		}
		now := time.Now()
		_, measured := smartrouteEntries(now)
		writeJSON(rw, map[string]any{
			"now":      now.UnixMilli(),
			"entries":  smartrouteSnapshot(now),
			"measured": measured,
		})
	})

	// 诊断：随便哪个模型按一下，都先忘掉测过的数再等下一轮探针
	mux.HandleFunc("POST /api/smartroute/diagnose", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Provider == "" || in.Model == "" {
			http.Error(rw, "provider and model are needed", http.StatusBadRequest)
			return
		}
		smartroute.Open().ReDiagnose(in.Provider, in.Model)
		now := time.Now()
		_, measured := smartrouteEntries(now)
		writeJSON(rw, map[string]any{
			"now":      now.UnixMilli(),
			"entries":  smartrouteSnapshot(now),
			"measured": measured,
		})
	})

	// 顶置：排在没有顶置的模型前面，组内仍按原来的分数排
	mux.HandleFunc("POST /api/smartroute/pin", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
			Pinned   bool   `json:"pinned"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil || in.Provider == "" || in.Model == "" {
			http.Error(rw, "provider and model are needed", http.StatusBadRequest)
			return
		}
		smartroute.Open().SetPinned(in.Provider, in.Model, in.Pinned)
		now := time.Now()
		_, measured := smartrouteEntries(now)
		writeJSON(rw, map[string]any{
			"now":      now.UnixMilli(),
			"entries":  smartrouteSnapshot(now),
			"measured": measured,
		})
	})
}

// startSmartrouteBusy keeps the page's 并发满 tab true: every few seconds it
// asks the gateway how many requests each provider has out, against the
// limit its keys or accounts carry, and tells the store.
func startSmartrouteBusy() {
	go func() {
		for {
			time.Sleep(3 * time.Second)
			syncSmartBusy()
		}
	}()
}

func syncSmartBusy() {
	gw := served.Load()
	if gw == nil {
		return
	}
	out := map[string]int{}    // requests in flight, by provider
	trying := map[string]int{} // and by the model a try is actually on
	for _, a := range gw.Active() {
		if a.Provider == "" {
			continue
		}
		out[a.Provider]++
		// a group's request is on one member at a time: 「回答中」 marks that
		// one, not every model of its provider (the user: 显示要对上顺序)
		if a.TryingProvider != "" && a.Trying != "" {
			trying[a.TryingProvider+"/"+a.Trying]++
		}
	}
	// 一个供应商的槽位可能拆在几条 lane 上：它自己的主 lane，以及每个
	// Key/账号各一条（provider#key、provider@user）。多账号供应商的请求
	// 全落在账号 lane 上，主 lane 里压根没有条目——只看不带 #@ 的那些，
	// 「并发满」对它们永远是 0。按供应商把各 lane 的上限加总。
	limit := map[string]int{}
	for who, ln := range gw.Lanes() {
		if ln.Limit <= 0 {
			continue
		}
		pid := who
		if i := strings.IndexAny(who, "#@"); i > 0 {
			pid = who[:i]
		}
		limit[pid] += ln.Limit
	}
	store := smartroute.Open()
	for _, p := range providersState().Providers {
		busy := limit[p.ID] > 0 && out[p.ID] >= limit[p.ID]
		for _, m := range p.Models {
			store.SetBusy(p.ID, m.ID, busy)
			store.SetAnswering(p.ID, m.ID, trying[p.ID+"/"+m.ID] > 0)
		}
	}
}
