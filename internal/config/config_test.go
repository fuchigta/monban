package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestParseSample(t *testing.T) {
	cfg, err := Parse(Sample)
	if err != nil {
		t.Fatalf("Parse(Sample): %v", err)
	}
	if cfg.LiteLLM.BaseURL != "https://litellm.example.com" {
		t.Errorf("BaseURL = %q", cfg.LiteLLM.BaseURL)
	}
	if cfg.Budget.SoftRatio != 0.8 || cfg.Budget.HardRatio != 1.0 {
		t.Errorf("ratios = %v, %v", cfg.Budget.SoftRatio, cfg.Budget.HardRatio)
	}
	if cfg.Budget.SoftUSD != nil || cfg.Budget.HardUSD != nil {
		t.Errorf("usd should be unset")
	}
	if len(cfg.Windows) != 0 {
		t.Errorf("sample windows should be commented out, got %d", len(cfg.Windows))
	}
}

func TestParseFull(t *testing.T) {
	cfg, err := Parse(`
[litellm]
base_url = "https://litellm.example.com/"
api_key_env = "MY_KEY"

[budget]
soft_usd = 8.0
hard_usd = 10.0
on_hard = "deny"
fail_mode = "closed"
cache_ttl_seconds = 30

[[windows]]
days = ["Mon", "fri"]
start = "22:00"
end = "06:00"
on_window = "deny"

[[windows]]
start = "12:00"
end = "24:00"

[guard]
require_env = "MONBAN_GUARD"
`)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LiteLLM.BaseURL != "https://litellm.example.com" {
		t.Errorf("trailing slash should be trimmed: %q", cfg.LiteLLM.BaseURL)
	}
	if cfg.LiteLLM.APIKeyEnv != "MY_KEY" {
		t.Errorf("APIKeyEnv = %q", cfg.LiteLLM.APIKeyEnv)
	}
	if *cfg.Budget.SoftUSD != 8 || *cfg.Budget.HardUSD != 10 {
		t.Errorf("usd = %v %v", *cfg.Budget.SoftUSD, *cfg.Budget.HardUSD)
	}
	if cfg.Budget.CacheTTL() != 30*time.Second {
		t.Errorf("CacheTTL = %v", cfg.Budget.CacheTTL())
	}
	w := cfg.Windows[0]
	want := [7]bool{time.Monday: true, time.Friday: true}
	if w.DaySet != want {
		t.Errorf("DaySet = %v", w.DaySet)
	}
	if w.StartMin != 22*60 || w.EndMin != 6*60 || !w.Overnight() {
		t.Errorf("window0 = %d-%d overnight=%v", w.StartMin, w.EndMin, w.Overnight())
	}
	w = cfg.Windows[1]
	if w.OnWindow != ModeSleep {
		t.Errorf("default on_window = %q", w.OnWindow)
	}
	if w.DaySet != [7]bool{true, true, true, true, true, true, true} {
		t.Errorf("empty days should mean every day: %v", w.DaySet)
	}
	if w.EndMin != 1440 || w.Overnight() {
		t.Errorf("24:00 end = %d overnight=%v", w.EndMin, w.Overnight())
	}
	if cfg.Guard.RequireEnv != "MONBAN_GUARD" {
		t.Errorf("RequireEnv = %q", cfg.Guard.RequireEnv)
	}
}

func TestParseDefaultsWhenEmpty(t *testing.T) {
	cfg, err := Parse("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.BudgetEnabled() {
		t.Error("budget should be disabled without base_url")
	}
	if cfg.Budget.OnHard != ModeSleep || cfg.Budget.FailMode != FailOpen || cfg.Budget.CacheTTLSeconds != 60 {
		t.Errorf("defaults = %+v", cfg.Budget)
	}
	if cfg.LiteLLM.APIKeyEnv != "LITELLM_API_KEY" {
		t.Errorf("APIKeyEnv default = %q", cfg.LiteLLM.APIKeyEnv)
	}
}

func TestParseErrors(t *testing.T) {
	tests := []struct {
		name, toml, want string
	}{
		{"unknown key", "[budget]\non_hardd = \"deny\"", "unknown keys: budget.on_hardd"},
		{"bad on_hard", "[budget]\non_hard = \"stop\"", "budget.on_hard"},
		{"bad fail_mode", "[budget]\nfail_mode = \"maybe\"", "budget.fail_mode"},
		{"zero ratio", "[budget]\nhard_ratio = 0.0", "budget.hard_ratio"},
		{"negative usd", "[budget]\nhard_usd = -1.0", "budget.hard_usd"},
		{"bad url", "[litellm]\nbase_url = \"litellm.example.com\"", "base_url"},
		{"bad day", "[[windows]]\ndays = [\"monday\"]\nstart = \"09:00\"\nend = \"18:00\"", "unknown day"},
		{"bad start", "[[windows]]\nstart = \"9:00\"\nend = \"18:00\"", "windows[0]: start"},
		{"bad end", "[[windows]]\nstart = \"09:00\"\nend = \"25:00\"", "windows[0]: end"},
		{"same start end", "[[windows]]\nstart = \"09:00\"\nend = \"09:00\"", "must differ"},
		{"bad on_window", "[[windows]]\nstart = \"09:00\"\nend = \"18:00\"\non_window = \"wait\"", "on_window"},
		{"window_reset 24:00", "[budget]\nwindow_reset = \"24:00\"", "budget.window_reset"},
		{"window_reset out of range", "[budget]\nwindow_reset = \"23:60\"", "budget.window_reset"},
		{"window_reset no zero pad", "[budget]\nwindow_reset = \"7:00\"", "budget.window_reset"},
		{"window_reset garbage", "[budget]\nwindow_reset = \"midnight\"", "budget.window_reset"},
		{"syntax", "[budget\n", "toml"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := Parse(tt.toml)
			if err == nil {
				t.Fatal("expected error")
			}
			if !strings.Contains(err.Error(), tt.want) {
				t.Errorf("error %q does not contain %q", err, tt.want)
			}
		})
	}
}

func TestParseClock(t *testing.T) {
	tests := []struct {
		in      string
		allow24 bool
		want    int
		wantErr bool
	}{
		{"00:00", false, 0, false},
		{"09:30", false, 570, false},
		{"23:59", false, 1439, false},
		{"24:00", true, 1440, false},
		{"24:00", false, 0, true},
		{"24:01", true, 0, true},
		{"12:60", false, 0, true},
		{"9:00", false, 0, true},
		{"+1:00", false, 0, true},
		{"0900", false, 0, true},
		{"", false, 0, true},
	}
	for _, tt := range tests {
		got, err := ParseClock(tt.in, tt.allow24)
		if (err != nil) != tt.wantErr {
			t.Errorf("ParseClock(%q, %v) err = %v, wantErr %v", tt.in, tt.allow24, err, tt.wantErr)
			continue
		}
		if got != tt.want {
			t.Errorf("ParseClock(%q, %v) = %d, want %d", tt.in, tt.allow24, got, tt.want)
		}
	}
}

func TestLoadNotFound(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "nope.toml"))
	if !errors.Is(err, ErrNotFound) {
		t.Fatalf("err = %v, want ErrNotFound", err)
	}
}

func TestLoadFile(t *testing.T) {
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(Sample), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(p); err != nil {
		t.Fatal(err)
	}
}

func TestPathEnvOverride(t *testing.T) {
	got, err := Path(func(k string) string {
		if k == "MONBAN_CONFIG" {
			return "/x/y.toml"
		}
		return ""
	})
	if err != nil || got != "/x/y.toml" {
		t.Fatalf("Path = %q, %v", got, err)
	}
}

func TestParseWholeDayWindow(t *testing.T) {
	cfg, err := Parse("[[windows]]\ndays = [\"sat\"]\nstart = \"00:00\"\nend = \"24:00\"")
	if err != nil {
		t.Fatal(err)
	}
	w := cfg.Windows[0]
	if w.StartMin != 0 || w.EndMin != 1440 || w.Overnight() {
		t.Errorf("whole day window = %d-%d overnight=%v", w.StartMin, w.EndMin, w.Overnight())
	}
}

func TestParseWindowReset(t *testing.T) {
	tests := []struct {
		in   string
		want int
	}{
		{"00:00", 0},
		{"05:30", 330},
		{"23:59", 1439},
	}
	for _, tt := range tests {
		cfg, err := Parse("[budget]\nhard_usd = 10.0\nwindow_reset = \"" + tt.in + "\"")
		if err != nil {
			t.Fatalf("%s: %v", tt.in, err)
		}
		if !cfg.Budget.HasWindow() || cfg.Budget.WindowResetMin != tt.want {
			t.Errorf("%s: HasWindow=%v WindowResetMin=%d, want %d", tt.in, cfg.Budget.HasWindow(), cfg.Budget.WindowResetMin, tt.want)
		}
	}

	cfg, err := Parse("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Budget.HasWindow() {
		t.Error("window_reset should be off by default")
	}
}

// 0 や負値を拒否する検証の境界。0 を受け付けると比率・金額ではすべてのリクエストが
// 閾値超えになり、cache_ttl_seconds = 0（キャッシュ無効）は正当な設定として通る必要がある。
func TestParseValidationBoundaries(t *testing.T) {
	for _, tt := range []struct{ toml, want string }{
		{"[budget]\nsoft_ratio = 0.0", "budget.soft_ratio"},
		{"[budget]\nsoft_usd = 0.0", "budget.soft_usd"},
		{"[budget]\nhard_usd = 0.0", "budget.hard_usd"},
		{"[budget]\ncache_ttl_seconds = -1", "budget.cache_ttl_seconds"},
	} {
		_, err := Parse(tt.toml)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("Parse(%q) err = %v, want containing %q", tt.toml, err, tt.want)
		}
	}

	cfg, err := Parse("[budget]\ncache_ttl_seconds = 0")
	if err != nil {
		t.Fatalf("cache_ttl_seconds = 0 should be accepted: %v", err)
	}
	if cfg.Budget.CacheTTLSeconds != 0 {
		t.Errorf("CacheTTLSeconds = %d, want 0", cfg.Budget.CacheTTLSeconds)
	}
}

func TestParseAcceptsHTTPBaseURL(t *testing.T) {
	cfg, err := Parse("[litellm]\nbase_url = \"http://localhost:4000\"")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.LiteLLM.BaseURL != "http://localhost:4000" {
		t.Errorf("BaseURL = %q", cfg.LiteLLM.BaseURL)
	}
}

// 終了が開始「以前」なら日を跨ぐ扱い（開始 = 終了は Parse が拒否するが、Overnight の定義としては true）。
func TestWindowOvernight(t *testing.T) {
	for _, tt := range []struct {
		start, end int
		want       bool
	}{
		{540, 1080, false},
		{1320, 360, true},
		{540, 540, true},
	} {
		if got := (Window{StartMin: tt.start, EndMin: tt.end}).Overnight(); got != tt.want {
			t.Errorf("Overnight(%d-%d) = %v, want %v", tt.start, tt.end, got, tt.want)
		}
	}
}

func TestPathDefault(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CONFIG_HOME", dir)
	t.Setenv("AppData", dir)
	t.Setenv("HOME", dir)
	want, err := os.UserConfigDir()
	if err != nil {
		t.Skipf("UserConfigDir: %v", err)
	}
	got, err := Path(func(string) string { return "" })
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(want, "monban", "config.toml"); got != want {
		t.Errorf("Path = %q, want %q", got, want)
	}
}

func TestPathUserConfigDirError(t *testing.T) {
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("AppData", "")
	t.Setenv("HOME", "")
	t.Setenv("home", "")
	if _, err := os.UserConfigDir(); err == nil {
		t.Skip("UserConfigDir does not fail on this platform")
	}
	if got, err := Path(func(string) string { return "" }); err == nil {
		t.Errorf("Path = %q, want error", got)
	}
}

func TestNotifyWindowLead(t *testing.T) {
	cfg, err := Parse("")
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Notify.WindowLeadMinutes != 30 || cfg.Notify.WindowLead() != 30*time.Minute {
		t.Errorf("default window_lead_minutes = %d (%v), want 30", cfg.Notify.WindowLeadMinutes, cfg.Notify.WindowLead())
	}
	sample, err := Parse(Sample)
	if err != nil {
		t.Fatal(err)
	}
	if sample.Notify.WindowLeadMinutes != 30 {
		t.Errorf("sample window_lead_minutes = %d, want 30", sample.Notify.WindowLeadMinutes)
	}

	tests := []struct {
		value   string
		want    int
		wantErr bool
	}{
		{"0", 0, false},
		{"1", 1, false},
		{"1440", 1440, false},
		{"-1", 0, true},
		{"1441", 0, true},
	}
	for _, tc := range tests {
		t.Run(tc.value, func(t *testing.T) {
			cfg, err := Parse("[notify]\nwindow_lead_minutes = " + tc.value + "\n")
			if tc.wantErr {
				if err == nil || !strings.Contains(err.Error(), "notify.window_lead_minutes") {
					t.Errorf("err = %v, want notify.window_lead_minutes error", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Notify.WindowLeadMinutes != tc.want {
				t.Errorf("window_lead_minutes = %d, want %d", cfg.Notify.WindowLeadMinutes, tc.want)
			}
		})
	}
	if _, err := Parse("[notify]\nunknown = 1\n"); err == nil || !strings.Contains(err.Error(), "notify.unknown") {
		t.Errorf("unknown key in [notify]: err = %v", err)
	}
}
