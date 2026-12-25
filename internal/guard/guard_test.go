package guard

import (
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/litellm"
)

func mustWindows(t testing.TB, toml string) []config.Window {
	t.Helper()
	cfg, err := config.Parse(toml)
	if err != nil {
		t.Fatal(err)
	}
	return cfg.Windows
}

// 2026-12-07 は月曜日。
func at(day, hour, min int) time.Time {
	return time.Date(2026, 12, day, hour, min, 0, 0, time.UTC)
}

func TestCheckWindowsWeekdayDaytime(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
days = ["mon", "tue", "wed", "thu", "fri"]
start = "09:00"
end = "18:00"
`)
	tests := []struct {
		name   string
		now    time.Time
		active bool
		until  time.Time
	}{
		{"before start", at(7, 8, 59), false, time.Time{}},
		{"at start (inclusive)", at(7, 9, 0), true, at(7, 18, 0)},
		{"middle", at(7, 12, 30), true, at(7, 18, 0)},
		{"one minute before end", at(7, 17, 59), true, at(7, 18, 0)},
		{"at end (exclusive)", at(7, 18, 0), false, time.Time{}},
		{"friday", at(11, 10, 0), true, at(11, 18, 0)},
		{"saturday", at(12, 10, 0), false, time.Time{}},
		{"sunday", at(13, 10, 0), false, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckWindows(ws, tt.now)
			if got.Active != tt.active {
				t.Fatalf("Active = %v, want %v", got.Active, tt.active)
			}
			if !got.Until.Equal(tt.until) {
				t.Errorf("Until = %v, want %v", got.Until, tt.until)
			}
			if got.Deny {
				t.Errorf("Deny should be false for sleep window")
			}
		})
	}
}

func TestCheckWindowsOvernight(t *testing.T) {
	// 月曜開始の 22:00-06:00。火曜 05:00 は月曜開始分に含まれる。
	ws := mustWindows(t, `
[[windows]]
days = ["mon"]
start = "22:00"
end = "06:00"
on_window = "deny"
`)
	tests := []struct {
		name   string
		now    time.Time
		active bool
		until  time.Time
	}{
		{"monday before start", at(7, 21, 59), false, time.Time{}},
		{"monday at start", at(7, 22, 0), true, at(8, 6, 0)},
		{"monday 23:59", at(7, 23, 59), true, at(8, 6, 0)},
		{"tuesday midnight", at(8, 0, 0), true, at(8, 6, 0)},
		{"tuesday 05:59", at(8, 5, 59), true, at(8, 6, 0)},
		{"tuesday at end", at(8, 6, 0), false, time.Time{}},
		{"tuesday 22:00 (not a start day)", at(8, 22, 0), false, time.Time{}},
		{"monday early morning (sunday not a start day)", at(7, 3, 0), false, time.Time{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := CheckWindows(ws, tt.now)
			if got.Active != tt.active {
				t.Fatalf("Active = %v, want %v", got.Active, tt.active)
			}
			if !got.Until.Equal(tt.until) {
				t.Errorf("Until = %v, want %v", got.Until, tt.until)
			}
			if tt.active && !got.Deny {
				t.Errorf("Deny should be true")
			}
		})
	}
}

func TestCheckWindowsEveryDayAndEndOfDay(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
start = "20:00"
end = "24:00"
`)
	got := CheckWindows(ws, at(12, 23, 59)) // 土曜
	if !got.Active || !got.Until.Equal(at(13, 0, 0)) {
		t.Errorf("got %+v", got)
	}
	got = CheckWindows(ws, at(13, 0, 0))
	if got.Active {
		t.Errorf("00:00 should be outside: %+v", got)
	}
}

func TestCheckWindowsMultiple(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
start = "09:00"
end = "12:00"

[[windows]]
start = "10:00"
end = "15:00"
on_window = "deny"
`)
	got := CheckWindows(ws, at(7, 11, 0))
	if !got.Active || !got.Deny {
		t.Fatalf("got %+v", got)
	}
	if !got.Until.Equal(at(7, 15, 0)) {
		t.Errorf("Until should be latest end: %v", got.Until)
	}
	if got.Window.Start != "09:00" {
		t.Errorf("Window should be first match: %+v", got.Window)
	}
	if CheckWindows(nil, at(7, 11, 0)).Active {
		t.Error("no windows should never be active")
	}
}

func TestCheckWindowsUsesLocation(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
start = "09:00"
end = "18:00"
`)
	jst := time.FixedZone("JST", 9*3600)
	// UTC 01:00 = JST 10:00
	now := time.Date(2026, 12, 7, 1, 0, 0, 0, time.UTC).In(jst)
	got := CheckWindows(ws, now)
	if !got.Active {
		t.Fatal("should be active in JST")
	}
	if FormatClock(got.Until, now) != "18:00" {
		t.Errorf("FormatClock = %q", FormatClock(got.Until, now))
	}
}

func fp(v float64) *float64 { return &v }

func TestComputeThresholds(t *testing.T) {
	tests := []struct {
		name     string
		budget   config.Budget
		info     litellm.KeyInfo
		want     Thresholds
		overHard bool
		overSoft bool
	}{
		{
			name:     "ratio below soft",
			budget:   config.Budget{SoftRatio: 0.8, HardRatio: 1.0},
			info:     litellm.KeyInfo{Spend: 7.99, MaxBudget: fp(10)},
			want:     Thresholds{Soft: 8, Hard: 10, HasSoft: true, HasHard: true},
			overHard: false, overSoft: false,
		},
		{
			name:     "ratio at soft",
			budget:   config.Budget{SoftRatio: 0.8, HardRatio: 1.0},
			info:     litellm.KeyInfo{Spend: 8, MaxBudget: fp(10)},
			want:     Thresholds{Soft: 8, Hard: 10, HasSoft: true, HasHard: true},
			overHard: false, overSoft: true,
		},
		{
			name:     "ratio at hard",
			budget:   config.Budget{SoftRatio: 0.8, HardRatio: 1.0},
			info:     litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)},
			want:     Thresholds{Soft: 8, Hard: 10, HasSoft: true, HasHard: true},
			overHard: true, overSoft: true,
		},
		{
			name:     "hard ratio below 1",
			budget:   config.Budget{SoftRatio: 0.5, HardRatio: 0.9},
			info:     litellm.KeyInfo{Spend: 9, MaxBudget: fp(10)},
			want:     Thresholds{Soft: 5, Hard: 9, HasSoft: true, HasHard: true},
			overHard: true, overSoft: true,
		},
		{
			name:     "usd overrides ratio",
			budget:   config.Budget{SoftRatio: 0.8, HardRatio: 1.0, SoftUSD: fp(3), HardUSD: fp(5)},
			info:     litellm.KeyInfo{Spend: 5, MaxBudget: fp(100)},
			want:     Thresholds{Soft: 3, Hard: 5, HasSoft: true, HasHard: true},
			overHard: true, overSoft: true,
		},
		{
			name:     "usd without max_budget",
			budget:   config.Budget{SoftRatio: 0.8, HardRatio: 1.0, HardUSD: fp(5)},
			info:     litellm.KeyInfo{Spend: 4},
			want:     Thresholds{Hard: 5, HasHard: true},
			overHard: false, overSoft: false,
		},
		{
			name:     "no max_budget and no usd: no gate",
			budget:   config.Budget{SoftRatio: 0.8, HardRatio: 1.0},
			info:     litellm.KeyInfo{Spend: 1000},
			want:     Thresholds{},
			overHard: false, overSoft: false,
		},
		{
			name:     "max_budget zero treated as none",
			budget:   config.Budget{SoftRatio: 0.8, HardRatio: 1.0},
			info:     litellm.KeyInfo{Spend: 1000, MaxBudget: fp(0)},
			want:     Thresholds{},
			overHard: false, overSoft: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ComputeThresholds(tt.budget, tt.info)
			if got != tt.want {
				t.Errorf("ComputeThresholds = %+v, want %+v", got, tt.want)
			}
			if got.OverHard(tt.info.Spend) != tt.overHard {
				t.Errorf("OverHard = %v, want %v", got.OverHard(tt.info.Spend), tt.overHard)
			}
			if got.OverSoft(tt.info.Spend) != tt.overSoft {
				t.Errorf("OverSoft = %v, want %v", got.OverSoft(tt.info.Spend), tt.overSoft)
			}
		})
	}
}

func TestAllowOnFetchError(t *testing.T) {
	if !AllowOnFetchError(config.Budget{FailMode: config.FailOpen}) {
		t.Error("open should allow")
	}
	if AllowOnFetchError(config.Budget{FailMode: config.FailClosed}) {
		t.Error("closed should deny")
	}
}

func TestBudgetWait(t *testing.T) {
	now := at(7, 12, 0)
	reset := at(7, 12, 0).Add(10 * time.Second)
	tests := []struct {
		name  string
		reset *time.Time
		want  time.Duration
	}{
		{"no reset", nil, time.Minute},
		{"reset soon", &reset, 40 * time.Second},
		{"reset far", func() *time.Time { r := at(8, 0, 0); return &r }(), time.Minute},
		{"reset passed", func() *time.Time { r := at(7, 11, 0); return &r }(), time.Minute},
	}
	for _, tt := range tests {
		got := BudgetWait(litellm.KeyInfo{BudgetResetAt: tt.reset}, now, time.Minute, 30*time.Second)
		if got != tt.want {
			t.Errorf("%s: BudgetWait = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestReasons(t *testing.T) {
	now := at(7, 12, 0)
	reset := at(8, 0, 0)
	r := BudgetDenyReason(litellm.KeyInfo{Spend: 10.5, BudgetResetAt: &reset}, Thresholds{Hard: 10, HasHard: true}, now)
	for _, want := range []string{"$10.50", "$10.00", "2026-12-08 00:00"} {
		if !strings.Contains(r, want) {
			t.Errorf("BudgetDenyReason %q missing %q", r, want)
		}
	}
	ws := WindowStatus{Active: true, Until: at(8, 6, 0), Window: config.Window{Start: "22:00", End: "06:00"}}
	r = WindowDenyReason(ws, at(7, 23, 0))
	if !strings.Contains(r, "12/08 06:00") || !strings.Contains(r, "22:00-06:00") {
		t.Errorf("WindowDenyReason = %q", r)
	}
	r = FetchFailedReason(errors.New("boom"))
	if !strings.Contains(r, "boom") || !strings.Contains(r, "closed") {
		t.Errorf("FetchFailedReason = %q", r)
	}
	r = SoftWarning(litellm.KeyInfo{Spend: 8.1}, Thresholds{Soft: 8, Hard: 10, HasSoft: true, HasHard: true}, time.Now())
	for _, want := range []string{"$8.10", "$10.00", "締めに入ってください"} {
		if !strings.Contains(r, want) {
			t.Errorf("SoftWarning %q missing %q", r, want)
		}
	}
}

// 設定や予算を確認できないときの文面は、原因を含み、止めたか止めていないかが分かる。
func TestFailureTexts(t *testing.T) {
	err := errors.New("boom")
	for name, tt := range map[string]struct {
		text  string
		wants []string
	}{
		"budget off":     {BudgetOffWarning(err), []string{"効いていません", "止めません", "boom"}},
		"config deny":    {ConfigDenyReason("/c.toml", err), []string{"/c.toml", "拒否しました", "ユーザーに", "boom"}},
		"config warning": {ConfigWarning("/c.toml", err), []string{"/c.toml", "どちらも効いていません", "boom"}},
		"internal error": {InternalErrorReason("boom"), []string{"内部エラー", "closed", "boom"}},
		"sleep gave up":  {TimeoutReason("予算", 90*time.Minute), []string{"予算 の解除を 1h30m0s 待ちました", "拒否しました"}},
	} {
		for _, want := range tt.wants {
			if !strings.Contains(tt.text, want) {
				t.Errorf("%s: %q missing %q", name, tt.text, want)
			}
		}
	}
}

func TestResetAt(t *testing.T) {
	litellmReset := at(8, 9, 0)
	windowEarly := &litellm.Window{NextReset: at(8, 0, 0)}
	windowLate := &litellm.Window{NextReset: at(8, 10, 0)}
	tests := []struct {
		name string
		info litellm.KeyInfo
		want *time.Time
	}{
		{"none", litellm.KeyInfo{}, nil},
		{"litellm only", litellm.KeyInfo{BudgetResetAt: &litellmReset}, &litellmReset},
		{"window only", litellm.KeyInfo{Window: windowEarly}, &windowEarly.NextReset},
		{"window earlier", litellm.KeyInfo{BudgetResetAt: &litellmReset, Window: windowEarly}, &windowEarly.NextReset},
		{"litellm earlier", litellm.KeyInfo{BudgetResetAt: &litellmReset, Window: windowLate}, &litellmReset},
	}
	for _, tt := range tests {
		got := ResetAt(tt.info)
		if (got == nil) != (tt.want == nil) || (got != nil && !got.Equal(*tt.want)) {
			t.Errorf("%s: ResetAt = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestBudgetWaitUsesWindowReset(t *testing.T) {
	now := at(7, 23, 59)
	info := litellm.KeyInfo{Window: &litellm.Window{NextReset: at(8, 0, 0)}}
	// 00:00 + 30s まで 90s あるので、まずは 60s。
	if got := BudgetWait(info, now, time.Minute, 30*time.Second); got != time.Minute {
		t.Errorf("BudgetWait = %v, want 1m", got)
	}
	// 00:00 + 30s まで 40s。
	if got := BudgetWait(info, now.Add(50*time.Second), time.Minute, 30*time.Second); got != 40*time.Second {
		t.Errorf("BudgetWait = %v, want 40s", got)
	}
}

func TestReasonsWithWindow(t *testing.T) {
	now := at(7, 12, 0)
	info := litellm.KeyInfo{
		Spend:  10.5,
		Window: &litellm.Window{Start: at(7, 0, 0), NextReset: at(8, 0, 0)},
	}
	th := Thresholds{Soft: 8, Hard: 10, HasSoft: true, HasHard: true}
	r := BudgetDenyReason(info, th, now)
	for _, want := range []string{"$10.50", "00:00 からの集計", "$10.00", "2026-12-08 00:00"} {
		if !strings.Contains(r, want) {
			t.Errorf("BudgetDenyReason %q missing %q", r, want)
		}
	}
	r = SoftWarning(info, th, now)
	for _, want := range []string{"$10.50", "00:00 からの集計", "締めに入ってください"} {
		if !strings.Contains(r, want) {
			t.Errorf("SoftWarning %q missing %q", r, want)
		}
	}
}

// リセット時刻 + margin がちょうど今なら、待ち時間 0 を返さず interval を返す。
func TestBudgetWaitResetJustNow(t *testing.T) {
	now := at(7, 12, 0)
	reset := now.Add(-30 * time.Second)
	if got := BudgetWait(litellm.KeyInfo{BudgetResetAt: &reset}, now, time.Minute, 30*time.Second); got != time.Minute {
		t.Errorf("BudgetWait = %v, want 1m", got)
	}
}
