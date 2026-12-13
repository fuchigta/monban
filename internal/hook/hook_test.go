package hook

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/spend"
	"github.com/fuchigta/monban/internal/state"
)

// fakeClock は Sleep で時刻を進める時計。
type fakeClock struct {
	now    time.Time
	slept  []time.Duration
	onWake func() // 起きるたびに呼ばれる（状態を変えるため）
}

func (c *fakeClock) Now() time.Time { return c.now }

func (c *fakeClock) Sleep(_ context.Context, d time.Duration) error {
	c.slept = append(c.slept, d)
	c.now = c.now.Add(d)
	if c.onWake != nil {
		c.onWake()
	}
	return nil
}

// fakeSource は呼ばれた回数と fresh 指定を記録する。
type fakeSource struct {
	info   litellm.KeyInfo
	err    error
	calls  int
	fresh  []bool
	update func(calls int, s *fakeSource) // 呼ばれるたびに状態を変える
}

func (s *fakeSource) Get(_ context.Context, fresh bool) (litellm.KeyInfo, error) {
	s.calls++
	s.fresh = append(s.fresh, fresh)
	if s.update != nil {
		s.update(s.calls, s)
	}
	return s.info, s.err
}

func mustConfig(t *testing.T, toml string) *config.Config {
	t.Helper()
	cfg, err := config.Parse(toml)
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

func fp(v float64) *float64 { return &v }

// 2026-12-07 は月曜日。
var monday10 = time.Date(2026, 12, 7, 10, 0, 0, 0, time.UTC)

func newPre(cfg *config.Config, clk *fakeClock, src *fakeSource) *Pre {
	p := &Pre{
		Config:   cfg,
		Now:      clk.Now,
		Sleep:    clk.Sleep,
		Bypassed: func() bool { return false },
		MaxWait:  DefaultMaxWait,
	}
	if src != nil {
		p.Source = src
	}
	return p
}

func TestPreAllowsWithoutWindowsOrBudget(t *testing.T) {
	clk := &fakeClock{now: monday10}
	d := newPre(mustConfig(t, ""), clk, nil).Run(context.Background())
	if !d.Allow {
		t.Fatalf("want allow, got %+v", d)
	}
}

func TestPreWindowDeny(t *testing.T) {
	cfg := mustConfig(t, `
[[windows]]
start = "09:00"
end = "18:00"
on_window = "deny"
`)
	clk := &fakeClock{now: monday10}
	d := newPre(cfg, clk, nil).Run(context.Background())
	if d.Allow {
		t.Fatal("want deny")
	}
	if !strings.Contains(d.Reason, "18:00") {
		t.Errorf("reason should contain end time: %q", d.Reason)
	}
	if len(clk.slept) != 0 {
		t.Errorf("deny mode should not sleep: %v", clk.slept)
	}
}

func TestPreWindowSleepThenAllow(t *testing.T) {
	cfg := mustConfig(t, `
[[windows]]
start = "09:00"
end = "10:01"
`)
	clk := &fakeClock{now: monday10}
	d := newPre(cfg, clk, nil).Run(context.Background())
	if !d.Allow {
		t.Fatalf("want allow after window, got %+v", d)
	}
	if clk.now.Before(time.Date(2026, 12, 7, 10, 1, 0, 0, time.UTC)) {
		t.Errorf("should have slept until window end, now=%v", clk.now)
	}
	if len(clk.slept) != 2 || clk.slept[0] != 30*time.Second || clk.slept[1] != 30*time.Second {
		t.Errorf("slept = %v, want [30s 30s]", clk.slept)
	}
}

func TestPreWindowSleepThenBudgetCheck(t *testing.T) {
	cfg := mustConfig(t, `
[litellm]
base_url = "https://litellm.example.com"

[budget]
on_hard = "deny"

[[windows]]
start = "09:00"
end = "10:01"
`)
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 11, MaxBudget: fp(10)}}
	d := newPre(cfg, clk, src).Run(context.Background())
	if d.Allow {
		t.Fatal("budget should be checked after window ends")
	}
	if src.calls != 1 {
		t.Errorf("source calls = %d", src.calls)
	}
}

func TestPreBypassDuringWindowSleep(t *testing.T) {
	cfg := mustConfig(t, `
[[windows]]
start = "09:00"
end = "18:00"
`)
	bypass := false
	clk := &fakeClock{now: monday10}
	clk.onWake = func() {
		if len(clk.slept) == 3 {
			bypass = true // off ファイルが置かれた
		}
	}
	p := newPre(cfg, clk, nil)
	p.Bypassed = func() bool { return bypass }
	d := p.Run(context.Background())
	if !d.Allow || len(clk.slept) != 3 {
		t.Fatalf("d=%+v slept=%v", d, clk.slept)
	}
}

func TestPreBudgetUnderLimitAllows(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 9.99, MaxBudget: fp(10)}}
	d := newPre(cfg, clk, src).Run(context.Background())
	if !d.Allow {
		t.Fatalf("want allow, got %+v", d)
	}
	if len(src.fresh) != 1 || src.fresh[0] {
		t.Errorf("first fetch should use cache: %v", src.fresh)
	}
}

func TestPreBudgetDeny(t *testing.T) {
	cfg := mustConfig(t, `
[litellm]
base_url = "https://litellm.example.com"
[budget]
on_hard = "deny"
`)
	reset := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 10, MaxBudget: fp(10), BudgetResetAt: &reset}}
	d := newPre(cfg, clk, src).Run(context.Background())
	if d.Allow {
		t.Fatal("want deny")
	}
	for _, want := range []string{"$10.00", "2026-12-08 00:00"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q missing %q", d.Reason, want)
		}
	}
}

func TestPreBudgetSleepUntilReset(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	reset := monday10.Add(90 * time.Second)
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 12, MaxBudget: fp(10), BudgetResetAt: &reset}}
	src.update = func(calls int, s *fakeSource) {
		// リセット時刻を過ぎた後の取得では spend が 0 に戻っている。
		if clk.now.After(reset) {
			s.info = litellm.KeyInfo{Spend: 0, MaxBudget: fp(10)}
		}
	}
	d := newPre(cfg, clk, src).Run(context.Background())
	if !d.Allow {
		t.Fatalf("want allow after reset, got %+v", d)
	}
	// 60s 待ち → リセット+30s まで残り 60s → 再取得で解除。
	want := []time.Duration{60 * time.Second, 60 * time.Second}
	if len(clk.slept) != len(want) || clk.slept[0] != want[0] || clk.slept[1] != want[1] {
		t.Errorf("slept = %v, want %v", clk.slept, want)
	}
	if len(src.fresh) != 3 || src.fresh[0] || !src.fresh[1] || !src.fresh[2] {
		t.Errorf("re-fetch during sleep should be fresh: %v", src.fresh)
	}
}

func TestPreBudgetRaisedWhileSleeping(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)}}
	src.update = func(calls int, s *fakeSource) {
		if calls == 3 {
			s.info.MaxBudget = fp(20) // 管理者が上限を引き上げた
		}
	}
	d := newPre(cfg, clk, src).Run(context.Background())
	if !d.Allow || src.calls != 3 {
		t.Fatalf("d=%+v calls=%d", d, src.calls)
	}
}

func TestPreBudgetSleepGivesUpAtMaxWait(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)}}
	p := newPre(cfg, clk, src)
	p.MaxWait = 150 * time.Second
	d := p.Run(context.Background())
	if d.Allow {
		t.Fatal("want deny at max wait")
	}
	if got := clk.now.Sub(monday10); got != 150*time.Second {
		t.Errorf("waited %v, want 150s", got)
	}
}

func TestPreFailMode(t *testing.T) {
	tests := []struct {
		name      string
		failMode  string
		wantAllow bool
	}{
		{"open", "open", true},
		{"closed", "closed", false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n[budget]\nfail_mode = \""+tt.failMode+"\"")
			clk := &fakeClock{now: monday10}
			src := &fakeSource{err: errors.New("connection refused")}
			d := newPre(cfg, clk, src).Run(context.Background())
			if d.Allow != tt.wantAllow {
				t.Fatalf("Allow = %v, want %v", d.Allow, tt.wantAllow)
			}
			if !tt.wantAllow && !strings.Contains(d.Reason, "connection refused") {
				t.Errorf("reason = %q", d.Reason)
			}
		})
	}
}

func TestPreNoMaxBudgetNoGate(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n[budget]\non_hard = \"deny\"")
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 1e6}}
	if d := newPre(cfg, clk, src).Run(context.Background()); !d.Allow {
		t.Fatalf("no max_budget and no hard_usd should allow: %+v", d)
	}
}

func TestPreCanceledWhileSleeping(t *testing.T) {
	cfg := mustConfig(t, "[[windows]]\nstart = \"09:00\"\nend = \"18:00\"")
	clk := &fakeClock{now: monday10}
	p := newPre(cfg, clk, nil)
	p.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	if d := p.Run(context.Background()); d.Allow {
		t.Fatal("canceled sleep should deny")
	}
}

func TestPost(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 7, MaxBudget: fp(10)}}
	p := &Post{Config: cfg, Source: src, Store: store, Now: func() time.Time { return monday10 }}
	ctx := context.Background()

	if got := p.Run(ctx, "s1"); got != "" {
		t.Fatalf("below soft should not warn: %q", got)
	}

	src.info.Spend = 8
	got := p.Run(ctx, "s1")
	if !strings.Contains(got, "締めに入ってください") || !strings.Contains(got, "$8.00") || !strings.Contains(got, "$10.00") {
		t.Fatalf("warning = %q", got)
	}
	if got := p.Run(ctx, "s1"); got != "" {
		t.Errorf("second call in same session should not warn: %q", got)
	}
	if got := p.Run(ctx, "s2"); got == "" {
		t.Errorf("another session should be warned")
	}

	// spend がソフト閾値を下回ったら（リセット後）フラグが消える。
	src.info.Spend = 1
	if got := p.Run(ctx, "s1"); got != "" {
		t.Errorf("below soft should not warn: %q", got)
	}
	if _, ok := store.Load().Warned["s1"]; ok {
		t.Error("warned flag for s1 should be cleared")
	}
	src.info.Spend = 9
	if got := p.Run(ctx, "s1"); got == "" {
		t.Error("should warn again after flag was cleared")
	}
}

func TestPostPrunesOldFlags(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	_ = store.Update(func(s *state.State) {
		s.Warned = map[string]time.Time{"old": monday10.Add(-8 * 24 * time.Hour)}
	})
	src := &fakeSource{info: litellm.KeyInfo{Spend: 9, MaxBudget: fp(10)}}
	p := &Post{Config: cfg, Source: src, Store: store, Now: func() time.Time { return monday10 }}
	p.Run(context.Background(), "new")
	w := store.Load().Warned
	if _, ok := w["old"]; ok {
		t.Error("old flag should be pruned")
	}
	if _, ok := w["new"]; !ok {
		t.Error("new flag should be recorded")
	}
}

func TestPostFetchErrorIsSilent(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	p := &Post{Config: cfg, Source: &fakeSource{err: errors.New("down")},
		Store: state.Store{Path: filepath.Join(t.TempDir(), "s.json")}, Now: time.Now}
	if got := p.Run(context.Background(), "s"); got != "" {
		t.Errorf("got %q", got)
	}
}

func TestWriteDecisionDenyFormat(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteDecision(&buf, Deny("理由")); err != nil {
		t.Fatal(err)
	}
	want := `{"hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"理由"}}` + "\n"
	if buf.String() != want {
		t.Errorf("got  %s\nwant %s", buf.String(), want)
	}
}

// 許可は permissionDecision を含まない「判定なし」の形にする。"allow" は権限プロンプトを飛ばして自動承認してしまう。
func TestWriteDecisionAllowIsNoDecision(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteDecision(&buf, Allow()); err != nil {
		t.Fatal(err)
	}
	if !json.Valid(buf.Bytes()) {
		t.Fatalf("allow output is not valid JSON: %q", buf.String())
	}
	want := `{"hookSpecificOutput":{"hookEventName":"PreToolUse"}}` + "\n"
	if buf.String() != want {
		t.Errorf("got  %s\nwant %s", buf.String(), want)
	}
}

func TestWriteAdditionalContextFormat(t *testing.T) {
	var buf bytes.Buffer
	if err := WriteAdditionalContext(&buf, "警告 <&>"); err != nil {
		t.Fatal(err)
	}
	var got map[string]map[string]string
	if err := json.Unmarshal(buf.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	h := got["hookSpecificOutput"]
	if h["hookEventName"] != "PostToolUse" || h["additionalContext"] != "警告 <&>" || len(h) != 2 {
		t.Errorf("got %v", got)
	}

	buf.Reset()
	if err := WriteAdditionalContext(&buf, ""); err != nil {
		t.Fatal(err)
	}
	const noop = `{"hookSpecificOutput":{"hookEventName":"PostToolUse"}}` + "\n"
	if !json.Valid(buf.Bytes()) || buf.String() != noop {
		t.Errorf("empty context should write %q, got %q", noop, buf.String())
	}

	buf.Reset()
	if err := WritePostNoop(&buf); err != nil {
		t.Fatal(err)
	}
	if buf.String() != noop {
		t.Errorf("WritePostNoop wrote %q, want %q", buf.String(), noop)
	}
}

func TestReadInput(t *testing.T) {
	in, err := ReadInput(strings.NewReader(`{"session_id":"abc","hook_event_name":"PreToolUse","tool_name":"Bash","tool_input":{"command":"ls"}}`))
	if err != nil || in.SessionID != "abc" || in.ToolName != "Bash" {
		t.Errorf("in=%+v err=%v", in, err)
	}
	if _, err := ReadInput(strings.NewReader("garbage")); err == nil {
		t.Error("garbage should error")
	}
}

// fakeFetcher は LiteLLM の代わり。total_spend を返す。
type fakeFetcher struct {
	total float64
	calls int
}

func (f *fakeFetcher) FetchKeyInfo(context.Context) (litellm.KeyInfo, error) {
	f.calls++
	total := f.total
	return litellm.KeyInfo{Spend: total, TotalSpend: &total}, nil
}

const windowConfigDeny = `
[litellm]
base_url = "https://litellm.example.com"
[budget]
hard_usd = 10.0
on_hard = "deny"
window_reset = "00:00"
`

func TestPreWindowResetDenyThenAllowAfterReset(t *testing.T) {
	cfg := mustConfig(t, windowConfigDeny)
	clk := &fakeClock{now: monday10}
	f := &fakeFetcher{total: 100}
	src := &spend.Windowed{
		Cached: &spend.Cached{
			Fetcher:  f,
			Store:    state.Store{Path: filepath.Join(t.TempDir(), "state.json")},
			TTL:      time.Minute,
			CacheKey: "k",
			Now:      clk.Now,
		},
		ResetMin: cfg.Budget.WindowResetMin,
	}
	p := newPre(cfg, clk, nil)
	p.Source = src

	// 10:00 初回: 累計 $100 がベースラインになり、ウィンドウ内は $0。
	if d := p.Run(context.Background()); !d.Allow {
		t.Fatalf("first call should allow: %+v", d)
	}

	// 18:00 累計 $109.99: ウィンドウ内 $9.99 なので許可。
	clk.now = time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	f.total = 109.99
	if d := p.Run(context.Background()); !d.Allow {
		t.Fatalf("$9.99 in window should allow: %+v", d)
	}

	// 20:00 累計 $111: ウィンドウ内 $11 >= $10 なので deny。累計は生涯上限として扱わない。
	clk.now = time.Date(2026, 12, 7, 20, 0, 0, 0, time.UTC)
	f.total = 111
	d := p.Run(context.Background())
	if d.Allow {
		t.Fatal("$11 in window should deny")
	}
	for _, want := range []string{"$11.00", "$10.00", "2026-12-08 00:00"} {
		if !strings.Contains(d.Reason, want) {
			t.Errorf("reason %q missing %q", d.Reason, want)
		}
	}

	// 翌 00:01: リセット時刻を過ぎたので新しいウィンドウ（累計は $111 のまま）で許可。
	clk.now = time.Date(2026, 12, 8, 0, 1, 0, 0, time.UTC)
	if d := p.Run(context.Background()); !d.Allow {
		t.Fatalf("after window reset should allow: %+v", d)
	}
	if len(clk.slept) != 0 {
		t.Errorf("deny mode should not sleep: %v", clk.slept)
	}
}

func TestPreWindowResetSleepUntilReset(t *testing.T) {
	cfg := mustConfig(t, `
[litellm]
base_url = "https://litellm.example.com"
[budget]
hard_usd = 10.0
window_reset = "00:00"
`)
	clk := &fakeClock{now: time.Date(2026, 12, 7, 23, 58, 0, 0, time.UTC)}
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	_ = store.Update(func(s *state.State) {
		s.Windows = map[string]*state.Window{
			"k": {Start: time.Date(2026, 12, 7, 0, 0, 5, 0, time.UTC), Baseline: 100, Counter: "total_spend"},
		}
	})
	f := &fakeFetcher{total: 112} // ウィンドウ内 $12。LiteLLM 側の budget_reset_at は無い。
	p := newPre(cfg, clk, nil)
	p.Source = &spend.Windowed{
		Cached:   &spend.Cached{Fetcher: f, Store: store, TTL: time.Minute, CacheKey: "k", Now: clk.Now},
		ResetMin: cfg.Budget.WindowResetMin,
	}
	d := p.Run(context.Background())
	if !d.Allow {
		t.Fatalf("should resume after window reset: %+v", d)
	}
	// 23:58 → 60s → 23:59 → 60s → 00:00 の再取得でリセット時刻を過ぎたので新しいウィンドウ。
	want := []time.Duration{60 * time.Second, 60 * time.Second}
	if len(clk.slept) != len(want) || clk.slept[0] != want[0] || clk.slept[1] != want[1] {
		t.Errorf("slept = %v, want %v", clk.slept, want)
	}
	ws := store.Load().Windows["k"]
	if ws == nil || ws.Baseline != 112 || !ws.Start.Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("window after reset = %+v", ws)
	}
}

func TestPreWindowResetBypassWhileSleeping(t *testing.T) {
	cfg := mustConfig(t, `
[litellm]
base_url = "https://litellm.example.com"
[budget]
hard_usd = 10.0
window_reset = "00:00"
`)
	clk := &fakeClock{now: monday10}
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	_ = store.Update(func(s *state.State) {
		s.Windows = map[string]*state.Window{"k": {Start: time.Date(2026, 12, 7, 0, 0, 0, 0, time.UTC), Baseline: 0, Counter: "total_spend"}}
	})
	bypass := false
	clk.onWake = func() {
		if len(clk.slept) == 2 {
			bypass = true
		}
	}
	p := newPre(cfg, clk, nil)
	p.Source = &spend.Windowed{
		Cached:   &spend.Cached{Fetcher: &fakeFetcher{total: 50}, Store: store, TTL: time.Minute, CacheKey: "k", Now: clk.Now},
		ResetMin: cfg.Budget.WindowResetMin,
	}
	p.Bypassed = func() bool { return bypass }
	d := p.Run(context.Background())
	if !d.Allow || len(clk.slept) != 2 || clk.slept[0] != 60*time.Second {
		t.Fatalf("d=%+v slept=%v", d, clk.slept)
	}
}

func TestPostWindowWarningUsesEffectiveSpend(t *testing.T) {
	cfg := mustConfig(t, `
[litellm]
base_url = "https://litellm.example.com"
[budget]
soft_usd = 8.0
hard_usd = 10.0
window_reset = "00:00"
`)
	now := monday10
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	f := &fakeFetcher{total: 500}
	p := &Post{
		Config: cfg,
		Source: &spend.Windowed{
			Cached:   &spend.Cached{Fetcher: f, Store: store, CacheKey: "k", Now: func() time.Time { return now }},
			ResetMin: cfg.Budget.WindowResetMin,
		},
		Store: store,
		Now:   func() time.Time { return now },
	}
	ctx := context.Background()
	if got := p.Run(ctx, "s1"); got != "" {
		t.Fatalf("lifetime $500 must not count: %q", got)
	}
	f.total = 508.5
	got := p.Run(ctx, "s1")
	if !strings.Contains(got, "$8.50") || !strings.Contains(got, "からの集計") {
		t.Errorf("warning = %q", got)
	}
}

// 禁止時間帯の待機は MaxWait の残りで切り詰め、ちょうど MaxWait に達したら追加で待たずに deny する。
func TestPreWindowSleepTrimmedToMaxWait(t *testing.T) {
	cfg := mustConfig(t, "[[windows]]\nstart = \"09:00\"\nend = \"18:00\"")
	clk := &fakeClock{now: monday10}
	p := newPre(cfg, clk, nil)
	p.MaxWait = 45 * time.Second
	if d := p.Run(context.Background()); d.Allow {
		t.Fatal("want deny at max wait")
	}
	want := []time.Duration{30 * time.Second, 15 * time.Second}
	if len(clk.slept) != len(want) || clk.slept[0] != want[0] || clk.slept[1] != want[1] {
		t.Errorf("slept %v, want %v", clk.slept, want)
	}
}

func TestPreBudgetSleepInterrupted(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	clk := &fakeClock{now: monday10}
	src := &fakeSource{info: litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)}}
	p := newPre(cfg, clk, src)
	p.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	d := p.Run(context.Background())
	if d.Allow || !strings.Contains(d.Reason, "待機中に中断されました: "+context.Canceled.Error()) {
		t.Fatalf("decision = %+v", d)
	}
}

// 0 以下の待機は 1 秒に切り上げる（0 で回すと取得を連打する）。
func TestPreSleepRoundsUpNonPositive(t *testing.T) {
	for _, d := range []time.Duration{0, -time.Second} {
		clk := &fakeClock{now: monday10}
		p := newPre(mustConfig(t, ""), clk, nil)
		if err := p.sleep(context.Background(), d); err != nil {
			t.Fatal(err)
		}
		if len(clk.slept) != 1 || clk.slept[0] != time.Second {
			t.Errorf("sleep(%v) slept %v, want [1s]", d, clk.slept)
		}
	}
}

// 警告済みフラグはちょうど保持期間（7 日）までは残し、それより古いものだけ消す。
func TestPostKeepsFlagAtRetentionBoundary(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	_ = store.Update(func(s *state.State) {
		s.Warned = map[string]time.Time{"edge": monday10.Add(-warnedRetention)}
	})
	src := &fakeSource{info: litellm.KeyInfo{Spend: 9, MaxBudget: fp(10)}}
	p := &Post{Config: cfg, Source: src, Store: store, Now: func() time.Time { return monday10 }}
	p.Run(context.Background(), "new")
	if _, ok := store.Load().Warned["edge"]; !ok {
		t.Error("flag exactly at the retention boundary should be kept")
	}
}
