// Package config は monban の設定ファイル (config.toml) の読み込みと検証を行う。
package config

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/BurntSushi/toml"
)

// モード値。
const (
	ModeSleep = "sleep"
	ModeDeny  = "deny"

	FailOpen   = "open"
	FailClosed = "closed"
)

// Config は config.toml の内容。
type Config struct {
	LiteLLM LiteLLM  `toml:"litellm"`
	Budget  Budget   `toml:"budget"`
	Windows []Window `toml:"windows"`
	Guard   Guard    `toml:"guard"`
	Notify  Notify   `toml:"notify"`
}

// LiteLLM は LiteLLM プロキシへの接続設定。
type LiteLLM struct {
	BaseURL   string `toml:"base_url"`
	APIKeyEnv string `toml:"api_key_env"`
}

// Budget は予算リミットの設定。
type Budget struct {
	SoftRatio       float64  `toml:"soft_ratio"`
	HardRatio       float64  `toml:"hard_ratio"`
	SoftUSD         *float64 `toml:"soft_usd"`
	HardUSD         *float64 `toml:"hard_usd"`
	OnHard          string   `toml:"on_hard"`
	FailMode        string   `toml:"fail_mode"`
	CacheTTLSeconds int      `toml:"cache_ttl_seconds"`
	// WindowReset は monban 側の集計ウィンドウのリセット時刻 "HH:MM"（ローカル時刻）。空なら使わない。
	WindowReset string `toml:"window_reset"`

	// WindowResetMin は Load 時に WindowReset から計算される 0 時からの分（0..1439）。
	WindowResetMin int `toml:"-"`
}

// HasWindow は monban 側の集計ウィンドウ（window_reset）を使う設定か。
func (b Budget) HasWindow() bool { return b.WindowReset != "" }

// CacheTTL は spend キャッシュの有効期間。
func (b Budget) CacheTTL() time.Duration {
	return time.Duration(b.CacheTTLSeconds) * time.Second
}

// Window は禁止時間帯。Days は開始時刻側の曜日。
type Window struct {
	Days     []string `toml:"days"`
	Start    string   `toml:"start"`
	End      string   `toml:"end"`
	OnWindow string   `toml:"on_window"`

	// 以下は Load 時に Days/Start/End から計算される。
	DaySet   [7]bool `toml:"-"` // time.Weekday でインデックス。Days が空なら全曜日 true。
	StartMin int     `toml:"-"` // 0..1439
	EndMin   int     `toml:"-"` // 0..1440 (24:00 = 1440)
}

// Overnight は終了時刻が開始時刻以前（日を跨ぐ）なら true。
func (w Window) Overnight() bool { return w.EndMin <= w.StartMin }

// Guard はセッション単位の有効化条件。
type Guard struct {
	RequireEnv string `toml:"require_env"`
}

// Notify は PostToolUse フックのアナウンスの設定。
type Notify struct {
	// WindowLeadMinutes は禁止時間帯の開始の何分前から「停止が迫っている」と知らせるか。0 なら知らせない。
	WindowLeadMinutes int `toml:"window_lead_minutes"`
}

// MaxWindowLeadMinutes は notify.window_lead_minutes の上限（24 時間）。
const MaxWindowLeadMinutes = 1440

// WindowLead は禁止時間帯の予告を始める開始前の長さ。0 なら予告しない。
func (n Notify) WindowLead() time.Duration {
	return time.Duration(n.WindowLeadMinutes) * time.Minute
}

func (n Notify) validate() error {
	if n.WindowLeadMinutes < 0 || n.WindowLeadMinutes > MaxWindowLeadMinutes {
		return fmt.Errorf("notify.window_lead_minutes must be 0..%d: %d", MaxWindowLeadMinutes, n.WindowLeadMinutes)
	}
	return nil
}

// PlaintextKey は API キーが暗号化されずにマシンの外へ流れる設定か。
// localhost とループバックアドレスは外に出ないので除く（net/http の環境変数によるプロキシも、この 2 つには使われない）。
func (l LiteLLM) PlaintextKey() bool {
	u, err := url.Parse(l.BaseURL)
	if err != nil || u.Scheme != "http" {
		return false
	}
	host := u.Hostname()
	return !strings.EqualFold(host, "localhost") && !net.ParseIP(host).IsLoopback()
}

// BudgetEnabled は予算チェックを行う設定か（base_url が設定されているか）。
func (c *Config) BudgetEnabled() bool { return c.LiteLLM.BaseURL != "" }

// Default はデフォルト値を埋めた Config を返す。
func Default() Config {
	return Config{
		LiteLLM: LiteLLM{APIKeyEnv: "LITELLM_API_KEY"},
		Budget: Budget{
			SoftRatio:       0.8,
			HardRatio:       1.0,
			OnHard:          ModeSleep,
			FailMode:        FailOpen,
			CacheTTLSeconds: 60,
		},
		Notify: Notify{WindowLeadMinutes: 30},
	}
}

// ErrNotFound は設定ファイルが存在しないことを表す。
var ErrNotFound = errors.New("config file not found")

// Path は設定ファイルのパスを返す。MONBAN_CONFIG があればそれを使う。
func Path(getenv func(string) string) (string, error) {
	if p := getenv("MONBAN_CONFIG"); p != "" {
		return p, nil
	}
	dir, err := os.UserConfigDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(dir, "monban", "config.toml"), nil
}

// Load は path の設定ファイルを読み込み検証する。存在しなければ ErrNotFound、読めない・不正なら *InvalidError。
func Load(path string) (*Config, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil, ErrNotFound
		}
		// 何が書いてあるか分からないので、closed とみなす。
		return nil, &InvalidError{Err: err, Closed: true}
	}
	cfg, err := Parse(string(data))
	if err != nil {
		return nil, newInvalidError(string(data), err)
	}
	return cfg, nil
}

// Parse は TOML 文字列を読み込み検証する。
func Parse(data string) (*Config, error) {
	cfg := Default()
	md, err := toml.Decode(data, &cfg)
	if err != nil {
		return nil, err
	}
	if undec := md.Undecoded(); len(undec) > 0 {
		keys := make([]string, 0, len(undec))
		for _, k := range undec {
			keys = append(keys, k.String())
		}
		sort.Strings(keys)
		return nil, fmt.Errorf("unknown keys: %s", strings.Join(keys, ", "))
	}
	if err := cfg.validate(); err != nil {
		return nil, err
	}
	return &cfg, nil
}

func (c *Config) validate() error {
	var errs []error

	c.LiteLLM.BaseURL = strings.TrimRight(strings.TrimSpace(c.LiteLLM.BaseURL), "/")
	if c.LiteLLM.BaseURL != "" {
		u, err := url.Parse(c.LiteLLM.BaseURL)
		if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
			errs = append(errs, fmt.Errorf("litellm.base_url must be an http(s) URL: %q", c.LiteLLM.BaseURL))
		}
	}
	if c.LiteLLM.APIKeyEnv == "" {
		errs = append(errs, errors.New("litellm.api_key_env must not be empty"))
	}

	b := &c.Budget
	if b.SoftRatio <= 0 {
		errs = append(errs, fmt.Errorf("budget.soft_ratio must be > 0: %v", b.SoftRatio))
	}
	if b.HardRatio <= 0 {
		errs = append(errs, fmt.Errorf("budget.hard_ratio must be > 0: %v", b.HardRatio))
	}
	if b.SoftUSD != nil && *b.SoftUSD <= 0 {
		errs = append(errs, fmt.Errorf("budget.soft_usd must be > 0: %v", *b.SoftUSD))
	}
	if b.HardUSD != nil && *b.HardUSD <= 0 {
		errs = append(errs, fmt.Errorf("budget.hard_usd must be > 0: %v", *b.HardUSD))
	}
	if b.OnHard != ModeSleep && b.OnHard != ModeDeny {
		errs = append(errs, fmt.Errorf("budget.on_hard must be %q or %q: %q", ModeSleep, ModeDeny, b.OnHard))
	}
	if b.FailMode != FailOpen && b.FailMode != FailClosed {
		errs = append(errs, fmt.Errorf("budget.fail_mode must be %q or %q: %q", FailOpen, FailClosed, b.FailMode))
	}
	if b.CacheTTLSeconds < 0 {
		errs = append(errs, fmt.Errorf("budget.cache_ttl_seconds must be >= 0: %d", b.CacheTTLSeconds))
	}
	if b.WindowReset != "" {
		m, err := ParseClock(b.WindowReset, false)
		if err != nil {
			errs = append(errs, fmt.Errorf("budget.window_reset: %w", err))
		}
		b.WindowResetMin = m
	}

	if err := c.Notify.validate(); err != nil {
		errs = append(errs, err)
	}

	for i := range c.Windows {
		if err := c.Windows[i].prepare(); err != nil {
			errs = append(errs, fmt.Errorf("windows[%d]: %w", i, err))
		}
	}
	return errors.Join(errs...)
}

var dayNames = map[string]time.Weekday{
	"sun": time.Sunday, "mon": time.Monday, "tue": time.Tuesday, "wed": time.Wednesday,
	"thu": time.Thursday, "fri": time.Friday, "sat": time.Saturday,
}

func (w *Window) prepare() error {
	if w.OnWindow == "" {
		w.OnWindow = ModeSleep
	}
	if w.OnWindow != ModeSleep && w.OnWindow != ModeDeny {
		return fmt.Errorf("on_window must be %q or %q: %q", ModeSleep, ModeDeny, w.OnWindow)
	}
	w.DaySet = [7]bool{}
	if len(w.Days) == 0 {
		for i := range w.DaySet {
			w.DaySet[i] = true
		}
	}
	for _, d := range w.Days {
		wd, ok := dayNames[strings.ToLower(strings.TrimSpace(d))]
		if !ok {
			return fmt.Errorf("unknown day %q (use mon, tue, wed, thu, fri, sat, sun)", d)
		}
		w.DaySet[wd] = true
	}
	var err error
	if w.StartMin, err = ParseClock(w.Start, false); err != nil {
		return fmt.Errorf("start: %w", err)
	}
	if w.EndMin, err = ParseClock(w.End, true); err != nil {
		return fmt.Errorf("end: %w", err)
	}
	if w.StartMin == w.EndMin {
		return fmt.Errorf("start and end must differ: %s-%s", w.Start, w.End)
	}
	return nil
}

// ParseClock は "HH:MM" を 0 時からの分に変換する。allow24 なら "24:00" を許す。
func ParseClock(s string, allow24 bool) (int, error) {
	if len(s) != 5 || s[2] != ':' || !isDigit(s[0]) || !isDigit(s[1]) || !isDigit(s[3]) || !isDigit(s[4]) {
		return 0, fmt.Errorf("time must be HH:MM: %q", s)
	}
	h := int(s[0]-'0')*10 + int(s[1]-'0')
	m := int(s[3]-'0')*10 + int(s[4]-'0')
	if allow24 && h == 24 && m == 0 {
		return 1440, nil
	}
	if h > 23 || m > 59 {
		return 0, fmt.Errorf("time out of range: %q", s)
	}
	return h*60 + m, nil
}

// Sample は monban init が生成するサンプル設定。
const Sample = `# monban 設定ファイル
# 詳細は https://github.com/fuchigta/monban を参照。

[litellm]
# LiteLLM プロキシの URL（プレースホルダ。実際の URL に書き換えてください）
base_url = "https://litellm.example.com"
# API キーを読む環境変数名（キー自体はここに書かない）
api_key_env = "LITELLM_API_KEY"

[budget]
soft_ratio = 0.8
hard_ratio = 1.0
# soft_usd = 8.0    # 絶対額。設定時は ratio より優先
# hard_usd = 10.0
on_hard = "sleep"        # sleep | deny
fail_mode = "open"       # open | closed（予算を確認できないとき・この設定ファイルが不正なとき）
cache_ttl_seconds = 60
# window_reset = "00:00"  # monban 側の日毎集計。毎日この時刻（ローカル時刻）にリセット
#                         # LiteLLM のキーに max_budget / budget_duration を設定できないときに
#                         # soft_usd / hard_usd と組み合わせて使う

# 禁止時間帯（ローカル時刻）。複数書ける。days は開始時刻側の曜日。
# [[windows]]
# days = ["mon", "tue", "wed", "thu", "fri"]
# start = "09:00"
# end = "18:00"
# on_window = "sleep"      # sleep | deny

[guard]
# require_env = "MONBAN_GUARD"  # 設定時、その環境変数が "1" のセッションだけ有効

[notify]
# 禁止時間帯の開始の何分前から PostToolUse で「停止が迫っている」と知らせるか（0 で知らせない）
window_lead_minutes = 30
`

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
