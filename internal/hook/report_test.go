package hook

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/litellm"
)

func tp(t time.Time) *time.Time { return &t }

// reportFor は読み込み済みの設定で BuildReport を呼ぶ（バイパスなし・ガード成立）。
func reportFor(cfg *config.Config, info *litellm.KeyInfo, fetchErr error, now time.Time) Report {
	return BuildReport(StatusInput{
		ConfigPath:  "/cfg/config.toml",
		Config:      cfg,
		GuardActive: true,
		Info:        info,
		FetchErr:    fetchErr,
		Now:         now,
	})
}

func TestReportConfigProblems(t *testing.T) {
	tests := []struct {
		name       string
		in         StatusInput
		wantState  string
		wantStatus string
	}{
		{"not found", StatusInput{ConfigPath: "/x/config.toml", ConfigErr: config.ErrNotFound}, StateUnconfigured, "not_found"},
		{"path unavailable", StatusInput{ConfigErr: errors.New("no home")}, StateUnconfigured, "unavailable"},
		{"invalid", StatusInput{ConfigPath: "/x/config.toml", ConfigErr: errors.New("unknown keys: foo")}, StateConfigError, "invalid"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Now = monday10
			r := BuildReport(tc.in)
			if r.State != tc.wantState || r.Config.Status != tc.wantStatus || r.Config.Error != tc.in.ConfigErr.Error() {
				t.Errorf("state=%q config=%+v; want state %q status %q", r.State, r.Config, tc.wantState, tc.wantStatus)
			}
			if r.Budget.Status != BudgetNotChecked || r.Window.Status != WindowNotChecked || r.ResumeAt != nil {
				t.Errorf("budget=%q window=%q resume=%v", r.Budget.Status, r.Window.Status, r.ResumeAt)
			}
			if r.SchemaVersion != 1 {
				t.Errorf("schema_version = %d", r.SchemaVersion)
			}
		})
	}
}

func TestReportJSONShape(t *testing.T) {
	r := BuildReport(StatusInput{ConfigPath: "/x/config.toml", ConfigErr: config.ErrNotFound, Now: monday10.Add(1500 * time.Millisecond)})
	data, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"schema_version", "state", "resume_at", "now", "config", "budget", "window"} {
		if _, ok := m[k]; !ok {
			t.Errorf("key %q missing in %s", k, data)
		}
	}
	if m["now"] != "2026-12-07T10:00:01Z" {
		t.Errorf("now = %v, want truncated to seconds", m["now"])
	}
	budget := m["budget"].(map[string]any)
	for _, k := range []string{"spend_usd", "soft_limit_usd", "hard_limit_usd", "remaining_usd", "reset_at", "window_start"} {
		if v, ok := budget[k]; !ok || v != nil {
			t.Errorf("budget.%s = %v, %v; want explicit null", k, v, ok)
		}
	}
}

func TestReportBudget(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	reset := monday10.Add(5 * time.Hour)
	tests := []struct {
		name          string
		info          litellm.KeyInfo
		wantStatus    string
		wantState     string
		wantRemaining *float64
	}{
		{"ok", litellm.KeyInfo{Spend: 7.99, MaxBudget: fp(10)}, BudgetOK, StateNormal, fp(2.01)},
		{"near at soft exactly", litellm.KeyInfo{Spend: 8, MaxBudget: fp(10)}, BudgetNear, StateBudgetNear, fp(2)},
		{"exhausted at hard exactly", litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)}, BudgetExhausted, StateBudgetExhausted, fp(0)},
		{"remaining never negative", litellm.KeyInfo{Spend: 12.5, MaxBudget: fp(10)}, BudgetExhausted, StateBudgetExhausted, fp(0)},
		{"no limit", litellm.KeyInfo{Spend: 3}, BudgetNoLimit, StateNormal, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.info.BudgetResetAt = &reset
			r := reportFor(cfg, &tc.info, nil, monday10)
			b := r.Budget
			if b.Status != tc.wantStatus || r.State != tc.wantState {
				t.Fatalf("status=%q state=%q; want %q %q", b.Status, r.State, tc.wantStatus, tc.wantState)
			}
			if b.SpendUSD == nil || *b.SpendUSD != tc.info.Spend {
				t.Errorf("spend_usd = %v", b.SpendUSD)
			}
			if (b.RemainingUSD == nil) != (tc.wantRemaining == nil) || (b.RemainingUSD != nil && fmt.Sprintf("%.2f", *b.RemainingUSD) != fmt.Sprintf("%.2f", *tc.wantRemaining)) {
				t.Errorf("remaining_usd = %v, want %v", b.RemainingUSD, tc.wantRemaining)
			}
			if b.ResetAt == nil || !b.ResetAt.Equal(reset) {
				t.Errorf("reset_at = %v", b.ResetAt)
			}
			if b.OnHard != "sleep" || b.FailMode != "open" || b.Error != "" || b.WindowStart != nil {
				t.Errorf("budget = %+v", b)
			}
		})
	}
	r := reportFor(cfg, &litellm.KeyInfo{Spend: 1, MaxBudget: fp(10)}, nil, monday10)
	if *r.Budget.SoftLimitUSD != 8 || *r.Budget.HardLimitUSD != 10 {
		t.Errorf("limits = %v / %v", *r.Budget.SoftLimitUSD, *r.Budget.HardLimitUSD)
	}
}

func TestReportBudgetUnavailableAndDisabled(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n[budget]\nfail_mode = \"closed\"")
	r := reportFor(cfg, nil, errors.New("connection refused"), monday10)
	if r.State != StateBudgetUnavailable || r.Budget.Status != BudgetUnavailable || r.Budget.Error != "connection refused" || r.Budget.FailMode != "closed" {
		t.Errorf("report = %+v", r)
	}
	if r.Budget.SpendUSD != nil {
		t.Errorf("spend should be null when unavailable")
	}

	r = reportFor(mustConfig(t, ""), nil, nil, monday10)
	if r.State != StateNormal || r.Budget.Status != BudgetDisabled || r.Budget.OnHard != "" {
		t.Errorf("disabled report = %+v", r.Budget)
	}
	r = reportFor(cfg, nil, nil, monday10)
	if r.Budget.Status != BudgetNotChecked {
		t.Errorf("not fetched: status = %q", r.Budget.Status)
	}
}

func TestReportBudgetWindowReset(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n[budget]\nhard_usd = 10.0\nwindow_reset = \"00:00\"")
	start := time.Date(2026, 12, 7, 0, 0, 5, 0, time.UTC)
	next := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	later := next.Add(48 * time.Hour)
	info := litellm.KeyInfo{Spend: 2, BudgetResetAt: &later, Window: &litellm.Window{Start: start, NextReset: next}}
	r := reportFor(cfg, &info, nil, monday10)
	if r.Budget.WindowStart == nil || !r.Budget.WindowStart.Equal(start) {
		t.Errorf("window_start = %v", r.Budget.WindowStart)
	}
	if r.Budget.ResetAt == nil || !r.Budget.ResetAt.Equal(next) {
		t.Errorf("reset_at = %v, want earlier of window reset and budget_reset_at", r.Budget.ResetAt)
	}
}

const weekdayWindows = `
[[windows]]
days = ["mon"]
start = "18:00"
end = "20:00"
on_window = "deny"

[[windows]]
days = ["mon"]
start = "20:00"
end = "22:00"

[[windows]]
days = ["tue"]
start = "09:00"
end = "10:00"
`

func TestReportWindow(t *testing.T) {
	cfg := mustConfig(t, weekdayWindows)
	at := func(day, h, m int) time.Time { return time.Date(2026, 12, day, h, m, 0, 0, time.UTC) }
	tests := []struct {
		name       string
		now        time.Time
		wantStatus string
		wantMode   string
		wantUntil  *time.Time
		wantStart  *time.Time
		wantEnd    *time.Time
		wantState  string
		wantResume *time.Time
	}{
		{"clear", at(7, 17, 29), WindowClear, "", nil, tp(at(7, 18, 0)), tp(at(7, 22, 0)), StateNormal, nil},
		{"soon at lead exactly", at(7, 17, 30), WindowSoon, "deny", nil, tp(at(7, 18, 0)), tp(at(7, 22, 0)), StateWindowSoon, tp(at(7, 22, 0))},
		{"active at start, chained until", at(7, 18, 0), WindowActive, "deny", tp(at(7, 22, 0)), tp(at(8, 9, 0)), tp(at(8, 10, 0)), StateWindowActive, tp(at(7, 22, 0))},
		{"active in second window is sleep", at(7, 21, 0), WindowActive, "sleep", tp(at(7, 22, 0)), tp(at(8, 9, 0)), tp(at(8, 10, 0)), StateWindowActive, tp(at(7, 22, 0))},
		{"at end is clear", at(7, 22, 0), WindowClear, "", nil, tp(at(8, 9, 0)), tp(at(8, 10, 0)), StateNormal, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			r := reportFor(cfg, nil, nil, tc.now)
			w := r.Window
			if w.Status != tc.wantStatus || w.Mode != tc.wantMode || r.State != tc.wantState || w.LeadMinutes != 30 {
				t.Errorf("window=%+v state=%q; want %q mode %q state %q", w, r.State, tc.wantStatus, tc.wantMode, tc.wantState)
			}
			for _, c := range []struct {
				name      string
				got, want *time.Time
			}{{"until", w.Until, tc.wantUntil}, {"next_start", w.NextStart, tc.wantStart}, {"next_end", w.NextEnd, tc.wantEnd}, {"resume_at", r.ResumeAt, tc.wantResume}} {
				if (c.got == nil) != (c.want == nil) || (c.got != nil && !c.got.Equal(*c.want)) {
					t.Errorf("%s = %v, want %v", c.name, c.got, c.want)
				}
			}
		})
	}
}

func TestReportWindowNoneAndLeadZero(t *testing.T) {
	r := reportFor(mustConfig(t, ""), nil, nil, monday10)
	if r.Window.Status != WindowNone || r.Window.NextStart != nil {
		t.Errorf("no windows: %+v", r.Window)
	}
	cfg := mustConfig(t, weekdayWindows+"\n[notify]\nwindow_lead_minutes = 0\n")
	r = reportFor(cfg, nil, nil, time.Date(2026, 12, 7, 17, 59, 0, 0, time.UTC))
	if r.Window.Status != WindowClear || r.Window.LeadMinutes != 0 {
		t.Errorf("lead 0 should never be soon: %+v", r.Window)
	}
}

func TestReportWindowNeverEnds(t *testing.T) {
	cfg := mustConfig(t, "[[windows]]\nstart = \"00:00\"\nend = \"24:00\"\n")
	r := reportFor(cfg, nil, nil, monday10)
	if r.State != StateWindowActive || r.Window.Until != nil || r.Window.NextStart != nil || r.ResumeAt != nil {
		t.Errorf("report = %+v / %+v", r, r.Window)
	}
	if got := FormatStatus(StatusInput{Config: cfg, GuardActive: true, Now: monday10}); got != "monban ⏸ until ?" {
		t.Errorf("statusline = %q", got)
	}
}

// TestReportStatePriority は state の優先順位と、resume_at が止める理由の遅い方になることを確かめる。
func TestReportStatePriority(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n"+weekdayWindows)
	at := func(h, m int) time.Time { return time.Date(2026, 12, 7, h, m, 0, 0, time.UTC) }
	early, late := at(19, 0), at(23, 0)
	exhausted := func(reset *time.Time) *litellm.KeyInfo {
		return &litellm.KeyInfo{Spend: 10, MaxBudget: fp(10), BudgetResetAt: reset}
	}
	near := func(reset *time.Time) *litellm.KeyInfo {
		return &litellm.KeyInfo{Spend: 9, MaxBudget: fp(10), BudgetResetAt: reset}
	}
	tests := []struct {
		name       string
		in         StatusInput
		wantState  string
		wantResume *time.Time
	}{
		{"bypassed wins", StatusInput{Bypassed: true, GuardActive: true, Info: exhausted(&late), Now: at(18, 0)}, StateBypassed, nil},
		{"inactive", StatusInput{Info: exhausted(&late), Now: at(18, 0)}, StateInactive, nil},
		{"window and exhausted: later of both", StatusInput{GuardActive: true, Info: exhausted(&late), Now: at(18, 0)}, StateWindowActive, tp(late)},
		{"window and exhausted: window is later", StatusInput{GuardActive: true, Info: exhausted(&early), Now: at(18, 0)}, StateWindowActive, tp(at(22, 0))},
		{"exhausted without reset", StatusInput{GuardActive: true, Info: exhausted(nil), Now: at(12, 0)}, StateBudgetExhausted, nil},
		{"exhausted over soon", StatusInput{GuardActive: true, Info: exhausted(&early), Now: at(17, 45)}, StateBudgetExhausted, tp(early)},
		{"near and soon: later of both", StatusInput{GuardActive: true, Info: near(&late), Now: at(17, 45)}, StateBudgetNear, tp(late)},
		{"near and soon: window end later", StatusInput{GuardActive: true, Info: near(&early), Now: at(17, 45)}, StateBudgetNear, tp(at(22, 0))},
		{"near without reset", StatusInput{GuardActive: true, Info: near(nil), Now: at(12, 0)}, StateBudgetNear, nil},
		{"soon over unavailable", StatusInput{GuardActive: true, FetchErr: errors.New("down"), Now: at(17, 45)}, StateWindowSoon, tp(at(22, 0))},
		{"unavailable", StatusInput{GuardActive: true, FetchErr: errors.New("down"), Now: at(12, 0)}, StateBudgetUnavailable, nil},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			tc.in.Config = cfg
			r := BuildReport(tc.in)
			if r.State != tc.wantState {
				t.Errorf("state = %q, want %q", r.State, tc.wantState)
			}
			if (r.ResumeAt == nil) != (tc.wantResume == nil) || (r.ResumeAt != nil && !r.ResumeAt.Equal(*tc.wantResume)) {
				t.Errorf("resume_at = %v, want %v", r.ResumeAt, tc.wantResume)
			}
		})
	}
}
