package gateway

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/yetone/magpie/internal/provider"
	"github.com/yetone/magpie/internal/settings"
	"github.com/yetone/magpie/internal/smartroute"
)

// 智能路由的候选答 400「您的积分已耗尽」：不能把这个错误回给网关，
// 要按账号/密钥顺序切下一个候选，并把失败模型放进冷却组。
func TestSmartGroupCreditsFailOverAndCool(t *testing.T) {
	fresh(t)
	const pid, model = "codearts-t", "speed"
	store := smartroute.Open()
	store.Get(pid, model, time.Now())
	store.ClearRest(pid, model)
	store.Get("smart-ok", "m1", time.Now())
	defer store.Forget(pid, model)
	defer store.Forget("smart-ok", "m1")

	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error_code":"TM.00001050","error_msg":"您的积分已耗尽，请关注活动积分领取活动或者[升级套餐]"}`)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"from-good","choices":[]}`)
	}))
	defer good.Close()
	badP := provider.Provider{ID: pid, Name: "CodeArts", Chat: bad.URL + "/v1", Key: "k-bad", Models: []string{model}}
	goodP := provider.Provider{ID: "smart-ok", Name: "OK", Chat: good.URL + "/v1", Key: "k-good", Models: []string{"m1"}}
	provider.DeleteGroup(smartGroupID)
	group := provider.Group{ID: smartGroupID, Name: "智能路由", Members: []string{pid + "/" + model, "smart-ok/m1"}}
	if err := provider.Save(badP); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(goodP); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	defer provider.DeleteGroup(group.ID)

	g0, m0, ok0 := provider.FindGroup("group/smart")
	t.Logf("group ok=%v id=%s members=%v resolved=%d", ok0, g0.ID, g0.Members, len(m0))
	s := New()
	if cs, _ := s.planGroup(group, []provider.Member{
		{ID: pid + "/" + model, Path: []string{pid + "/" + model}, Provider: badP, Model: model},
		{ID: "smart-ok/m1", Path: []string{"smart-ok/m1"}, Provider: goodP, Model: "m1"},
	}, provider.Chat); len(cs) != 2 {
		t.Fatalf("planned %d candidates, want 2", len(cs))
	}
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"group/smart","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "from-good") {
		b, _ := json.Marshal(rec.Body.String())
		t.Fatalf("status %d body %s, want 200 from-good", rec.Code, b)
	}
	snap := store.Snapshot(time.Now())
	for _, e := range snap {
		if e.Provider == pid && e.Model == model {
			if e.State != smartroute.Cooling {
				t.Fatalf("积分耗尽的候选状态 %s, want cooling", e.State)
			}
			return
		}
	}
	t.Fatal("积分耗尽的模型没有进智能路由冷却组")
}

// 即使是不可重试的普通 400，智能路由也只传成功响应：冷却当前候选后
// 换下一个，而不是把上游错误原文回给网关。
func TestSmartGroupAnyErrorFailOver(t *testing.T) {
	fresh(t)
	const pid, model = "plain-err", "m1"
	store := smartroute.Open()
	store.Get(pid, model, time.Now())
	store.ClearRest(pid, model)
	store.Get("smart-good", "m1", time.Now())
	defer store.Forget(pid, model)
	defer store.Forget("smart-good", "m1")
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(400)
		io.WriteString(w, `{"error":"invalid request"}`)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"from-good","choices":[]}`)
	}))
	defer good.Close()
	badP := provider.Provider{ID: pid, Chat: bad.URL + "/v1", Key: "k-bad", Models: []string{model}}
	goodP := provider.Provider{ID: "smart-good", Chat: good.URL + "/v1", Key: "k-good", Models: []string{"m1"}}
	provider.DeleteGroup(smartGroupID)
	group := provider.Group{ID: smartGroupID, Name: "智能路由", Members: []string{pid + "/" + model, "smart-good/m1"}}
	if err := provider.Save(badP); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(goodP); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	defer provider.DeleteGroup(group.ID)
	s := New()
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"group/smart","messages":[{"role":"user","content":"hi"}]}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "from-good") {
		t.Fatalf("status %d body %s, want 200 from-good", rec.Code, rec.Body.String())
	}
}

// 带图片的请求只发智能路由里支持图片的成员：纯文本模型直接跳过，
// 而不是把图片描述给它再试（用户：不支持类型的模型不试）。
func TestSmartGroupSkipsTextOnlyForImages(t *testing.T) {
	fresh(t)
	const pid, model = "text-only", "m"
	store := smartroute.Open()
	store.Get(pid, model, time.Now())
	store.ClearRest(pid, model)
	store.Get("sees-img", "m", time.Now())
	defer store.Forget(pid, model)
	defer store.Forget("sees-img", "m1")
	var mu sync.Mutex
	textServed := 0
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		textServed++
		mu.Unlock()
		io.WriteString(w, `{"id":"from-text","choices":[]}`)
	}))
	defer up.Close()
	see := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"from-see","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer see.Close()
	textP := provider.Provider{ID: pid, Chat: up.URL + "/v1", Key: "k-text", Models: []string{model}}
	seeP := provider.Provider{ID: "sees-img", Chat: see.URL + "/v1", Key: "k-see", Models: []string{"m1"}}
	provider.DeleteGroup(smartGroupID)
	group := provider.Group{ID: smartGroupID, Name: "智能路由", Members: []string{pid + "/" + model, "sees-img/m1"}}
	if err := provider.Save(textP); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(seeP); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	defer provider.DeleteGroup(group.ID)
	// 配一个图像识别模型：普通组会把图片描述给纯文本成员，智能路由按用户
	// 要求直接跳过纯文本候选。
	st := settings.Load()
	st.Vision = "sees-img/m1"
	if err := settings.Save(st); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		st := settings.Load()
		st.Vision = ""
		if err := settings.Save(st); err != nil {
			t.Fatal(err)
		}
	})
	s := New()
	// 目录里查不到的模型按"拒过一次图"计入纯文本：智能路由据此跳过它。
	s.refuseSight(pid, model)
	rec := httptest.NewRecorder()
	s.Handler().ServeHTTP(rec, httptest.NewRequest("POST", "/v1/chat/completions",
		strings.NewReader(`{"model":"group/smart","messages":[{"role":"user","content":[{"type":"text","text":"看这张图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,iVBORw0KGgoAAAANSUhEUg=="}}]}]}`)))
	if rec.Code != 200 || !strings.Contains(rec.Body.String(), "from-see") {
		t.Fatalf("status %d body %s, want 200 from-see", rec.Code, rec.Body.String())
	}
	mu.Lock()
	defer mu.Unlock()
	if textServed != 0 {
		t.Fatalf("纯文本候选被试了 %d 次，应该直接跳过", textServed)
	}
}

// 智能路由按请求的上下文大小跳过窗口不够的成员：请求过了某成员窗口的
// 九成就不问它（用户：超过上下文大小90%的模型自动跳过）。
func TestSmartGroupSkipsMemberOver90PercentOfItsWindow(t *testing.T) {
	fresh(t)
	const pid, model = "small-win", "m"
	store := smartroute.Open()
	store.Get(pid, model, time.Now())
	store.ClearRest(pid, model)
	store.Get("big-win", "m", time.Now())
	defer store.Forget(pid, model)
	defer store.Forget("big-win", "m1")
	small := &scripted{replies: []reply{{200, "", chatOK}}}
	big := &scripted{replies: []reply{{200, "", chatOK}}}
	roomyMember(t, pid, 2000, small)
	roomyMember(t, "big-win", 100000, big)
	provider.DeleteGroup(smartGroupID)
	group := provider.Group{ID: smartGroupID, Name: "智能路由", Members: []string{pid + "/" + model, "big-win/m"}}
	if err := provider.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	defer provider.DeleteGroup(group.ID)
	s := New()
	// 约 1700 token 的请求：小窗口成员 2000，过了八成没过九成，仍问它
	mid := strings.Repeat("word ", 1360)
	code, body := postAs(t, s, "", `{"model":"group/smart","messages":[{"role":"user","content":"`+mid+`"}]}`)
	if code != 200 || small.n != 1 {
		t.Fatalf("85%% of the window: %d %s (small %d, big %d)", code, body, small.n, big.n)
	}
	// 约 2200 token：过了九成，小窗口成员被跳过
	small.n, big.n = 0, 0
	past := strings.Repeat("word ", 1760)
	code, body = postAs(t, s, "", `{"model":"group/smart","messages":[{"role":"user","content":"`+past+`"}]}`)
	if code != 200 || small.n != 0 || big.n != 1 {
		t.Fatalf("past 90%% of the window: %d %s (small %d, big %d)", code, body, small.n, big.n)
	}
}

// 被跳过的模型要留下痕迹：页面据此把它显示成半透明。
func TestSmartGroupMarksSkippedMembers(t *testing.T) {
	fresh(t)
	const pid, model = "text-only", "m"
	store := smartroute.Open()
	store.Get(pid, model, time.Now())
	store.ClearRest(pid, model)
	store.Get("sees-img", "m", time.Now())
	defer store.Forget(pid, model)
	defer store.Forget("sees-img", "m")
	text := &scripted{replies: []reply{{200, "", chatOK}}}
	see := &scripted{replies: []reply{{200, "", chatOK}}}
	roomyMember(t, pid, 100000, text)
	roomyMember(t, "sees-img", 100000, see)
	provider.DeleteGroup(smartGroupID)
	group := provider.Group{ID: smartGroupID, Name: "智能路由", Members: []string{pid + "/" + model, "sees-img/m"}}
	if err := provider.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	defer provider.DeleteGroup(group.ID)
	s := New()
	s.refuseSight(pid, model)
	code, body := postAs(t, s, "", `{"model":"group/smart","messages":[{"role":"user","content":[{"type":"text","text":"看这张图"},{"type":"image_url","image_url":{"url":"data:image/png;base64,aGVsbG8="}}]}]}`)
	if code != 200 {
		t.Fatalf("%d %s", code, body)
	}
	for _, e := range store.Snapshot(time.Now()) {
		if e.Provider != pid || e.Model != model {
			continue
		}
		if !e.Skipped || e.SkipReason == "" {
			t.Fatalf("跳过的模型没有标记：skipped=%v reason=%q", e.Skipped, e.SkipReason)
		}
		return
	}
	t.Fatal("找不到被跳过的模型条目")
}

// HTTP 200 但正文是错误对象（上游把错误塞进成功响应）也算失败：
// 智能路由换下一个候选，不把这份错误回给网关。
func TestSmartGroupErrorInside200FailsOver(t *testing.T) {
	fresh(t)
	const pid, model = "quiet-err", "m"
	store := smartroute.Open()
	store.Get(pid, model, time.Now())
	store.ClearRest(pid, model)
	store.Get("ok-200", "m", time.Now())
	defer store.Forget(pid, model)
	defer store.Forget("ok-200", "m")
	bad := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		io.WriteString(w, `{"error":{"message":"您的积分已耗尽，请升级套餐","type":"invalid_request_error"}}`)
	}))
	defer bad.Close()
	good := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		io.WriteString(w, `{"id":"from-good","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer good.Close()
	badP := provider.Provider{ID: pid, Chat: bad.URL + "/v1", Key: "k-bad", Models: []string{model}}
	goodP := provider.Provider{ID: "ok-200", Chat: good.URL + "/v1", Key: "k-good", Models: []string{"m"}}
	provider.DeleteGroup(smartGroupID)
	group := provider.Group{ID: smartGroupID, Name: "智能路由", Members: []string{pid + "/" + model, "ok-200/m"}}
	if err := provider.Save(badP); err != nil {
		t.Fatal(err)
	}
	if err := provider.Save(goodP); err != nil {
		t.Fatal(err)
	}
	if err := provider.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	defer provider.DeleteGroup(group.ID)
	s := New()
	code, body := postAs(t, s, "", `{"model":"group/smart","messages":[{"role":"user","content":"hi"}]}`)
	if code != 200 || !strings.Contains(body, "from-good") {
		t.Fatalf("%d %s, want 200 from-good", code, body)
	}
}

// 多账号模型有自己的路由：一个账号失败自动切下一个账号，错误不回到网关。
func TestSmartGroupSwitchesAccountInsideOneMember(t *testing.T) {
	fresh(t)
	const pid, model = "two-acct", "m"
	store := smartroute.Open()
	store.Get(pid, model, time.Now())
	store.ClearRest(pid, model)
	defer store.Forget(pid, model)
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		key := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		if key == "k-bad" {
			w.WriteHeader(400)
			io.WriteString(w, `{"error":{"message":"您的积分已耗尽，请升级套餐"}}`)
			return
		}
		io.WriteString(w, `{"id":"from-good","choices":[{"index":0,"message":{"role":"assistant","content":"ok"},"finish_reason":"stop"}]}`)
	}))
	defer up.Close()
	p := provider.Provider{ID: pid, Name: "Two", Chat: up.URL + "/v1", Key: "k-bad", KeyName: "Bad",
		Keys: []provider.KeyAccount{{Name: "Good", Key: "k-good"}}, Models: []string{model}}
	if err := provider.Save(p); err != nil {
		t.Fatal(err)
	}
	provider.DeleteGroup(smartGroupID)
	group := provider.Group{ID: smartGroupID, Name: "智能路由", Members: []string{pid + "/" + model}}
	if err := provider.SaveGroup(group); err != nil {
		t.Fatal(err)
	}
	defer provider.DeleteGroup(group.ID)
	s := New()
	code, body := postAs(t, s, "", `{"model":"group/smart","messages":[{"role":"user","content":"hi"}]}`)
	if code != 200 || !strings.Contains(body, "from-good") {
		t.Fatalf("%d %s, want 200 from-good", code, body)
	}
}
