package gui

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"time"

	"github.com/yetone/magpie/internal/catalog"
	"github.com/yetone/magpie/internal/gateway"
	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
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

// smartrouteEntries is the snapshot twice: the models the smart router serves
// (the smart page's list), and every model ever measured — served or not,
// answered or failed — so the provider editor's chips can show what a past
// test found after a restart. Dropping the untested ones there is what made
// a test's red crosses vanish on relaunch.
//
// 智能路由是独立的一套规则，不是原版路由组：它的模型清单只来自用户勾上
// 的模型 + 供应商自身能提供的模型（见 smartRouteModelRefs），不读路由组、
// 不被分组归并影响；即使同名模型分属两个供应商也各算各的
// （provider/model 幂等去重）。
func smartrouteEntries(now time.Time) (picked, measured []smartroute.SnapshotEntry) {
	store := smartroute.Open()
	refs := smartRouteModelRefs()
	store.Ensure(refs)
	// 早先版本拿 catalog 的 "provider/model" 当裸模型名存过一批，拼出来是
	// "provider/provider/model"：只丢这种**双前缀**的。
	// 不能拿「名字里有 /」当判据 —— Cline 的 id 是 reflection/beam-free，
	// 一刀切会把真条目当垃圾滤掉；也不能只比「以 provider/ 开头」——
	// NVIDIA 的 id 本身就是 nvidia/nemotron-…，供应商 ID 也叫 nvidia，
	// 那样会把它们的检测记录全丢掉（重启后这两个模型就没有状态了）。
	out := store.Snapshot(now)
	// 供应商列表没给出窗口的模型（自定义中转、models.dev 不认识的 id）：
	// 回填 /api/providers 时从目录兜底一次，别让上下文一直空着
	for i := range out {
		e := &out[i]
		if e.Context > 0 {
			continue
		}
		if n := catalog.ContextOf(e.Model); n > 0 {
			store.SetContext(e.Provider, e.Model, n)
			e.Context = n
		}
	}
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
	listed := make(map[string]bool, len(refs))
	for _, r := range refs {
		listed[r.Provider+"/"+r.Model] = true
	}
	measured = make([]smartroute.SnapshotEntry, 0, len(out))
	for _, e := range out {
		if strings.HasPrefix(e.Model, e.Provider+"/"+e.Provider+"/") {
			continue // the old double-prefixed leftovers
		}
		tested := !(e.LastTry.IsZero() && e.LastOK.IsZero())
		if tested {
			measured = append(measured, e) // provider 编辑器回填用：只含测过的
		}
		if !listed[e.Provider+"/"+e.Model] {
			continue // 不在智能路由清单里的模型（已取消勾选或供应商关闭）只留检测记录
		}
		// 勾选但还没测的模型也要出现在智能路由里（检测中），否则页面看不到它
		picked = append(picked, e)
	}
	return picked, measured
}

// smartRouteModelRefs 是智能路由要跟踪的模型集合，只认供应商自己的
// 勾选模型（provider.PickedByUser），不从路由组或 Catalog 的分组结果推导。
// 每个勾选的 provider/model 都精确成一条，不同供应商同名模型互不影响；
// 完整的上下文/倍率/模态从该供应商的 Exposed 模型里找，找不到（插件列表
// 刚刷新等）仍保留最小条目，避免「勾了却没识别」。
func smartRouteModelRefs() []smartroute.Ref {
	on := provider.PickedByUser()
	byProvider := make(map[string]provider.Provider, 16)
	for _, p := range provider.All() {
		if p.Off {
			continue
		}
		byProvider[p.ID] = p
	}
	seen := make(map[string]bool, len(on))
	refs := make([]smartroute.Ref, 0, len(on)+16)
	for ref := range on {
		pid, model, ok := strings.Cut(ref, "/")
		if !ok || pid == "" || model == "" || seen[ref] {
			continue
		}
		seen[ref] = true
		r := smartroute.Ref{Provider: pid, Model: model}
		// 供应商自己的列表没给出窗口（插件目录未刷新、供应商已关闭）时用
		// 目录里的值，页面上的上下文不能因此留空
		r.Context = catalog.ContextOf(model)
		if p, ok := byProvider[pid]; ok {
			for _, m := range p.KeptExposed() {
				if m.ID != model {
					continue
				}
				if w := p.WindowIn(m, settings.Shared()); w > 0 {
					r.Context = w
				}
				r.Free = m.Free
				r.Rate = m.Rate
				r.Inputs = provider.InputsOf(m)
				r.Outputs = m.OutputModalities
				break
			}
		}
		refs = append(refs, r)
	}
	return refs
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
	// 启动时按已保存的路由模式生效：智能模式与原版路由组互斥。
	provider.SetSmartRouting(smartroute.Mode() == smartroute.ModeSmart)
	mux.HandleFunc("GET /api/smartroute/mode", func(rw http.ResponseWriter, r *http.Request) {
		writeJSON(rw, map[string]any{"mode": smartroute.Mode()})
	})
	mux.HandleFunc("POST /api/smartroute/mode", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Mode string `json:"mode"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(rw, "invalid body", http.StatusBadRequest)
			return
		}
		mode := smartroute.SetMode(in.Mode)
		provider.SetSmartRouting(mode == smartroute.ModeSmart)
		writeJSON(rw, map[string]any{"mode": mode})
	})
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

	// 结束冷却：把 RestUntil/DisabledUntil 清掉，模型立刻回到诊断中。
	// 不带 provider/model 时一键结束所有冷却中/已禁用模型的冷却。
	mux.HandleFunc("POST /api/smartroute/reset", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Provider string `json:"provider"`
			Model    string `json:"model"`
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		now := time.Now()
		store := smartroute.Open()
		gw := served.Load()
		targets := make([]smartroute.SnapshotEntry, 0)
		if in.Provider != "" && in.Model != "" {
			targets = append(targets, smartroute.SnapshotEntry{Entry: &smartroute.Entry{Provider: in.Provider, Model: in.Model}})
		} else if in.Provider != "" || in.Model != "" {
			http.Error(rw, "provider and model are needed", http.StatusBadRequest)
			return
		} else {
			// 一键结束全部：不管当前是什么状态，清掉每个模型的冷却/禁用记录，
			// 再把网关休息表整个清空（不分批，一次结束全部）
			for _, e := range smartrouteSnapshot(now) {
				targets = append(targets, e)
			}
			if gw != nil {
				gw.UnrestEverything(now)
			}
		}
		for _, t := range targets {
			store.ClearRest(t.Provider, t.Model)
			// 页面上「冷却中」的模型有些是网关在休息（额度用尽、限流）：只清
			// store 的话，下一次轮询它又回来了，「结束冷却」像没反应一样
			if gw != nil {
				gw.UnrestModel(t.Provider, t.Model, now)
			}
		}
		writeJSON(rw, map[string]any{"now": now.UnixMilli(), "entries": smartrouteSnapshot(now)})
	})

	// 模型测试结果：供应商页「测试模型」/右键单测的结果持久化，重启后
	// 仍能显示上次的测试结果、速度与上下文（不再只活在页面内存 modelTests 里）。
	mux.HandleFunc("POST /api/smartroute/testresult", func(rw http.ResponseWriter, r *http.Request) {
		var in struct {
			Results []struct {
				Provider string  `json:"provider"`
				Model    string  `json:"model"`
				OK       bool    `json:"ok"`
				TPS      float64 `json:"tps"`
				Millis   int64   `json:"ms"`
				Error    string  `json:"error"`
			} `json:"results"`
		}
		if json.NewDecoder(r.Body).Decode(&in) != nil {
			http.Error(rw, "invalid body", http.StatusBadRequest)
			return
		}
		store := smartroute.Open()
		for _, x := range in.Results {
			if x.Provider == "" || x.Model == "" {
				continue
			}
			if x.OK {
				store.Succeeded(x.Provider, x.Model, "", 0, x.TPS, float64(x.Millis))
			} else {
				store.Failed(x.Provider, x.Model, "", smartroute.Failure{
					Kind:   smartroute.KindUnknown,
					Reason: x.Error,
				})
			}
		}
		now := time.Now()
		_, measured := smartrouteEntries(now)
		writeJSON(rw, map[string]any{
			"now":      now.UnixMilli(),
			"entries":  smartrouteSnapshot(now),
			"measured": measured,
		})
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
