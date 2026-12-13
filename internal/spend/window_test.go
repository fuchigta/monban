package spend

import (
	"context"
	"path/filepath"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/state"
)

var jst = time.FixedZone("JST", 9*60*60)

func jstAt(day, hour, min int) time.Time {
	return time.Date(2026, 12, day, hour, min, 0, 0, jst)
}

func fp(v float64) *float64 { return &v }

func TestLastResetAndNextReset(t *testing.T) {
	tests := []struct {
		name     string
		now      time.Time
		resetMin int
		wantLast time.Time
		wantNext time.Time
	}{
		{"midnight reset, daytime", jstAt(7, 10, 0), 0, jstAt(7, 0, 0), jstAt(8, 0, 0)},
		{"exactly at reset", jstAt(7, 0, 0), 0, jstAt(7, 0, 0), jstAt(8, 0, 0)},
		{"one minute before reset", jstAt(7, 23, 59), 0, jstAt(7, 0, 0), jstAt(8, 0, 0)},
		{"05:00 reset, before it", jstAt(7, 4, 59), 5 * 60, jstAt(6, 5, 0), jstAt(7, 5, 0)},
		{"05:00 reset, after it", jstAt(7, 5, 1), 5 * 60, jstAt(7, 5, 0), jstAt(8, 5, 0)},
		{"month end", time.Date(2026, 12, 31, 23, 0, 0, 0, jst), 0, jstAt(31, 0, 0), time.Date(2027, 1, 1, 0, 0, 0, 0, jst)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := LastReset(tt.now, tt.resetMin); !got.Equal(tt.wantLast) {
				t.Errorf("LastReset = %v, want %v", got, tt.wantLast)
			}
			if got := NextReset(tt.now, tt.resetMin); !got.Equal(tt.wantNext) {
				t.Errorf("NextReset = %v, want %v", got, tt.wantNext)
			}
		})
	}
}

func TestNeedsRollover(t *testing.T) {
	tests := []struct {
		name     string
		cur      *state.Window
		now      time.Time
		resetMin int
		want     bool
	}{
		{"no window yet", nil, jstAt(7, 10, 0), 0, true},
		{"same day before reset", &state.Window{Start: jstAt(7, 1, 0)}, jstAt(7, 23, 59), 0, false},
		{"just before next reset", &state.Window{Start: jstAt(7, 1, 0)}, jstAt(7, 23, 59).Add(59 * time.Second), 0, false},
		{"exactly at next reset", &state.Window{Start: jstAt(7, 1, 0)}, jstAt(8, 0, 0), 0, true},
		{"after next reset", &state.Window{Start: jstAt(7, 1, 0)}, jstAt(8, 0, 1), 0, true},
		{"several days later", &state.Window{Start: jstAt(3, 12, 0)}, jstAt(7, 10, 0), 0, true},
		{"started at reset, same window", &state.Window{Start: jstAt(7, 0, 0)}, jstAt(7, 12, 0), 0, false},
		{"05:00 reset, started before it, now after it", &state.Window{Start: jstAt(7, 4, 0)}, jstAt(7, 5, 0), 5 * 60, true},
		{"05:00 reset, overnight within window", &state.Window{Start: jstAt(7, 6, 0)}, jstAt(8, 4, 59), 5 * 60, false},
		// state.json から読んだ Start は UTC でも、判定は now のロケーション（ローカル時刻）で行う。
		{"start stored in UTC", &state.Window{Start: jstAt(7, 1, 0).UTC()}, jstAt(7, 23, 0), 0, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := NeedsRollover(tt.cur, tt.now, tt.resetMin); got != tt.want {
				t.Errorf("NeedsRollover = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestCounter(t *testing.T) {
	v, name := Counter(litellm.KeyInfo{Spend: 3, TotalSpend: fp(120)})
	if v != 120 || name != "total_spend" {
		t.Errorf("with total_spend: %v %q", v, name)
	}
	v, name = Counter(litellm.KeyInfo{Spend: 3})
	if v != 3 || name != "spend" {
		t.Errorf("without total_spend: %v %q", v, name)
	}
}

func TestApplyWindow(t *testing.T) {
	start := jstAt(7, 0, 0)
	now := jstAt(7, 12, 0)
	tests := []struct {
		name        string
		cur         *state.Window
		counter     float64
		counterName string
		fetchedAt   time.Time
		wantNext    state.Window
		wantEff     float64
		wantChanged bool
	}{
		{
			name:        "normal",
			cur:         &state.Window{Start: start, Baseline: 100, Counter: "total_spend"},
			counter:     103.5,
			counterName: "total_spend",
			fetchedAt:   now,
			wantNext:    state.Window{Start: start, Baseline: 100, Counter: "total_spend"},
			wantEff:     3.5,
			wantChanged: false,
		},
		{
			name:        "first time: count from now",
			cur:         nil,
			counter:     100,
			counterName: "total_spend",
			fetchedAt:   now,
			wantNext:    state.Window{Start: now, Baseline: 100, Counter: "total_spend"},
			wantEff:     0,
			wantChanged: true,
		},
		{
			name:        "after reset time: new window",
			cur:         &state.Window{Start: jstAt(6, 9, 0), Baseline: 80, Counter: "total_spend"},
			counter:     100,
			counterName: "total_spend",
			fetchedAt:   now,
			wantNext:    state.Window{Start: now, Baseline: 100, Counter: "total_spend"},
			wantEff:     0,
			wantChanged: true,
		},
		{
			name:        "spend decreased (reset on LiteLLM side)",
			cur:         &state.Window{Start: start, Baseline: 50, Counter: "spend"},
			counter:     2,
			counterName: "spend",
			fetchedAt:   now,
			wantNext:    state.Window{Start: start, Baseline: 0, Counter: "spend"},
			wantEff:     2,
			wantChanged: true,
		},
		{
			name:        "no total_spend: spend is the counter",
			cur:         &state.Window{Start: start, Baseline: 40, Counter: "spend"},
			counter:     46,
			counterName: "spend",
			fetchedAt:   now,
			wantNext:    state.Window{Start: start, Baseline: 40, Counter: "spend"},
			wantEff:     6,
			wantChanged: false,
		},
		{
			name:        "value fetched before window start is stale, not a reset",
			cur:         &state.Window{Start: start.Add(time.Minute), Baseline: 100, Counter: "total_spend"},
			counter:     99,
			counterName: "total_spend",
			fetchedAt:   start.Add(30 * time.Second),
			wantNext:    state.Window{Start: start.Add(time.Minute), Baseline: 100, Counter: "total_spend"},
			wantEff:     0,
			wantChanged: false,
		},
		{
			name:        "counter equals baseline: nothing spent yet, not a reset",
			cur:         &state.Window{Start: start, Baseline: 100, Counter: "total_spend"},
			counter:     100,
			counterName: "total_spend",
			fetchedAt:   now,
			wantNext:    state.Window{Start: start, Baseline: 100, Counter: "total_spend"},
			wantEff:     0,
			wantChanged: false,
		},
		{
			name:        "counter kind changed: start over",
			cur:         &state.Window{Start: start, Baseline: 3, Counter: "spend"},
			counter:     500,
			counterName: "total_spend",
			fetchedAt:   now,
			wantNext:    state.Window{Start: now, Baseline: 500, Counter: "total_spend"},
			wantEff:     0,
			wantChanged: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			next, eff, changed := ApplyWindow(tt.cur, tt.counter, tt.counterName, tt.fetchedAt, now, 0)
			if !next.Start.Equal(tt.wantNext.Start) || next.Baseline != tt.wantNext.Baseline || next.Counter != tt.wantNext.Counter {
				t.Errorf("next = %+v, want %+v", next, tt.wantNext)
			}
			if eff != tt.wantEff {
				t.Errorf("eff = %v, want %v", eff, tt.wantEff)
			}
			if changed != tt.wantChanged {
				t.Errorf("changed = %v, want %v", changed, tt.wantChanged)
			}
		})
	}
}

func TestWindowedAcrossReset(t *testing.T) {
	now := jstAt(7, 10, 0)
	f := &fakeFetcher{info: litellm.KeyInfo{Spend: 100, TotalSpend: fp(100)}}
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	w := &Windowed{
		Cached: &Cached{
			Fetcher:  f,
			Store:    store,
			TTL:      time.Minute,
			CacheKey: "k1",
			Now:      func() time.Time { return now },
		},
		ResetMin: 0,
	}
	ctx := context.Background()

	// 初回: 今の total_spend がベースライン。
	got, err := w.Get(ctx, false)
	if err != nil {
		t.Fatal(err)
	}
	if got.Spend != 0 || got.Window == nil || got.Window.Baseline != 100 || got.Window.CounterName != "total_spend" {
		t.Fatalf("first Get = %+v window=%+v", got, got.Window)
	}
	if !got.Window.NextReset.Equal(jstAt(8, 0, 0)) {
		t.Errorf("NextReset = %v", got.Window.NextReset)
	}
	if ws := store.Load().Windows["k1"]; ws == nil || ws.Baseline != 100 {
		t.Fatalf("baseline not saved: %+v", ws)
	}

	// 同じウィンドウ内: 実効 = total_spend - ベースライン。
	f.info = litellm.KeyInfo{Spend: 107, TotalSpend: fp(107)}
	now = jstAt(7, 22, 0)
	got, _ = w.Get(ctx, false)
	if got.Spend != 7 {
		t.Errorf("in window: spend = %v, want 7", got.Spend)
	}

	// TTL 内のキャッシュでも、リセット時刻より前に取得したものは使わず取り直して新しいウィンドウを始める。
	f.info = litellm.KeyInfo{Spend: 108, TotalSpend: fp(108)}
	calls := f.calls
	now = jstAt(7, 22, 0).Add(30 * time.Second) // キャッシュはまだ有効
	if got, _ = w.Get(ctx, false); got.Spend != 7 || f.calls != calls {
		t.Errorf("within TTL should use cache: spend=%v calls=%d->%d", got.Spend, calls, f.calls)
	}
	now = jstAt(8, 0, 0).Add(-20 * time.Second)
	got, _ = w.Get(ctx, false) // 22:00 の取得から 2 時間経っているので取り直す
	if got.Spend != 8 {
		t.Errorf("before reset: spend = %v, want 8", got.Spend)
	}
	f.info = litellm.KeyInfo{Spend: 109, TotalSpend: fp(109)}
	calls = f.calls
	now = jstAt(8, 0, 0).Add(10 * time.Second) // 23:59:40 のキャッシュは TTL 内だがリセット前の値
	got, _ = w.Get(ctx, false)
	if f.calls != calls+1 {
		t.Errorf("rollover should fetch fresh: calls=%d->%d", calls, f.calls)
	}
	if got.Spend != 0 || got.Window.Baseline != 109 || !got.Window.Start.Equal(now) {
		t.Errorf("after reset: spend=%v window=%+v", got.Spend, got.Window)
	}
}

func TestWindowedFallsBackToSpend(t *testing.T) {
	now := jstAt(7, 10, 0)
	f := &fakeFetcher{info: litellm.KeyInfo{Spend: 30}}
	w := &Windowed{
		Cached: &Cached{
			Fetcher:  f,
			Store:    state.Store{Path: filepath.Join(t.TempDir(), "state.json")},
			CacheKey: "k1",
			Now:      func() time.Time { return now },
		},
	}
	ctx := context.Background()
	if got, _ := w.Get(ctx, false); got.Spend != 0 || got.Window.CounterName != "spend" {
		t.Fatalf("first Get = %+v window=%+v", got, got.Window)
	}

	f.info.Spend = 34
	now = now.Add(time.Hour)
	if got, _ := w.Get(ctx, false); got.Spend != 4 {
		t.Errorf("spend = %v, want 4", got.Spend)
	}

	// LiteLLM 側で spend がリセットされた: ベースラインを 0 に戻し、実効 = spend。
	f.info.Spend = 1.5
	now = now.Add(time.Hour)
	got, _ := w.Get(ctx, false)
	if got.Spend != 1.5 || got.Window.Baseline != 0 {
		t.Errorf("after LiteLLM reset: spend=%v window=%+v", got.Spend, got.Window)
	}
	if ws := w.Cached.Store.Load().Windows["k1"]; ws == nil || ws.Baseline != 0 {
		t.Errorf("baseline reset not saved: %+v", ws)
	}
}

func TestWindowedSeparatesKeys(t *testing.T) {
	now := jstAt(7, 10, 0)
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	a := &Windowed{Cached: &Cached{Fetcher: &fakeFetcher{info: litellm.KeyInfo{Spend: 10}}, Store: store, CacheKey: "a", Now: func() time.Time { return now }}}
	b := &Windowed{Cached: &Cached{Fetcher: &fakeFetcher{info: litellm.KeyInfo{Spend: 70}}, Store: store, CacheKey: "b", Now: func() time.Time { return now }}}
	ctx := context.Background()
	_, _ = a.Get(ctx, false)
	_, _ = b.Get(ctx, false)
	ws := store.Load().Windows
	if ws["a"] == nil || ws["a"].Baseline != 10 || ws["b"] == nil || ws["b"].Baseline != 70 {
		t.Errorf("windows = %+v", ws)
	}
}
