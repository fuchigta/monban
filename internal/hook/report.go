package hook

import (
	"errors"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/guard"
	"github.com/fuchigta/monban/internal/litellm"
)

// ReportSchemaVersion は monban status --json の形式の版。項目の意味を変えたり消したりしたら上げる。
//
//	2: config_error でフックが何もしないとは限らなくなった（fail_mode が closed 相当ならツール実行を拒否する）。
const ReportSchemaVersion = 2

// Report の state。上から順に優先する（複数当てはまるときは先のもの）。
const (
	StateUnconfigured      = "unconfigured"       // 設定ファイルが無い（フックは何もしない）
	StateConfigError       = "config_error"       // 設定ファイルが不正（fail_mode が closed 相当なら拒否、それ以外は警告だけ）
	StateBypassed          = "bypassed"           // MONBAN_OFF=1 か off ファイル（フックは何もしない）
	StateInactive          = "inactive"           // guard.require_env が不成立（このセッションには効かない）
	StateWindowActive      = "window_active"      // 禁止時間帯の中
	StateBudgetExhausted   = "budget_exhausted"   // ハードリミット到達
	StateBudgetNear        = "budget_near"        // ソフトリミット到達
	StateWindowSoon        = "window_soon"        // 禁止時間帯の開始が notify.window_lead_minutes 以内
	StateBudgetUnavailable = "budget_unavailable" // 予算を確認できない（fail_mode に従う）
	StateNormal            = "normal"
)

// budget.status / window.status の値。
const (
	BudgetDisabled    = "disabled"    // litellm.base_url が未設定
	BudgetNotChecked  = "not_checked" // 設定を読めない・このセッションでは取得しない
	BudgetUnavailable = "unavailable" // 取得に失敗、または window_reset の集計のベースラインを保存できない
	BudgetExhausted   = "exhausted"
	BudgetNear        = "near"
	BudgetNoLimit     = "no_limit" // ハード閾値が無い（max_budget も hard_usd も無い）
	BudgetOK          = "ok"

	WindowNotChecked = "not_checked" // 設定を読めない
	WindowNone       = "none"        // 禁止時間帯の設定が無い
	WindowClear      = "clear"       // 時間帯の外で、開始も迫っていない
	WindowSoon       = "soon"
	WindowActive     = "active"
)

// Report は monban status --json の出力。時刻はすべて RFC 3339（ローカル時刻のオフセット付き）。
type Report struct {
	SchemaVersion int    `json:"schema_version"`
	State         string `json:"state"`
	// ResumeAt は「今止めたら再開してよい時刻」。禁止時間帯の中・ハードリミット到達なら、すべてが
	// 解ける時刻（遅い方）。ソフトリミット到達・禁止時間帯が迫っているなら、予算のリセット時刻・
	// 時間帯が明ける時刻（遅い方）。該当しないか、時刻が分からなければ null。
	ResumeAt *time.Time   `json:"resume_at"`
	Now      time.Time    `json:"now"`
	Config   ReportConfig `json:"config"`
	Budget   ReportBudget `json:"budget"`
	Window   ReportWindow `json:"window"`
}

// ReportConfig は設定ファイルの状態。
type ReportConfig struct {
	Path string `json:"path"`
	// Status は ok / not_found / invalid / unavailable（パスを決められない）。
	Status string `json:"status"`
	Error  string `json:"error,omitempty"`
}

// ReportBudget は予算の状態。金額は USD。
type ReportBudget struct {
	Status       string   `json:"status"`
	SpendUSD     *float64 `json:"spend_usd"`
	SoftLimitUSD *float64 `json:"soft_limit_usd"`
	HardLimitUSD *float64 `json:"hard_limit_usd"`
	// RemainingUSD はハード閾値までの残り（0 未満にはしない）。ハード閾値が無ければ null。
	RemainingUSD *float64 `json:"remaining_usd"`
	// ResetAt は spend がリセットされる時刻（LiteLLM の budget_reset_at と window_reset の早い方）。
	ResetAt *time.Time `json:"reset_at"`
	// WindowStart は monban 側の集計（window_reset）の開始時刻。使っていなければ null。
	WindowStart *time.Time `json:"window_start"`
	OnHard      string     `json:"on_hard,omitempty"`
	FailMode    string     `json:"fail_mode,omitempty"`
	Error       string     `json:"error,omitempty"`
}

// ReportWindow は禁止時間帯の状態。
type ReportWindow struct {
	Status string `json:"status"`
	// Mode は status が active / soon のとき、その時間帯の扱い（sleep / deny）。
	Mode string `json:"mode,omitempty"`
	// Until は status が active のとき時間帯が明ける時刻（連続した時間帯は最後の終了）。8 日以内に明けなければ null。
	Until *time.Time `json:"until"`
	// NextStart / NextEnd は次に始まる時間帯の開始と、それが明ける時刻（8 日先まで）。
	NextStart   *time.Time `json:"next_start"`
	NextEnd     *time.Time `json:"next_end"`
	LeadMinutes int        `json:"lead_minutes"`
}

// budgetView は予算の評価結果。statusline・status --json・post フックで共用する。
type budgetView struct {
	enabled bool
	info    *litellm.KeyInfo
	err     error
	th      guard.Thresholds
}

func assessBudget(cfg *config.Config, info *litellm.KeyInfo, err error) budgetView {
	b := budgetView{enabled: cfg.BudgetEnabled(), info: info, err: err}
	if info != nil {
		b.th = guard.ComputeThresholds(cfg.Budget, *info)
	}
	return b
}

func (b budgetView) status() string {
	if !b.enabled {
		return BudgetDisabled
	}
	if b.err != nil {
		return BudgetUnavailable
	}
	if b.info == nil {
		return BudgetNotChecked
	}
	if b.th.OverHard(b.info.Spend) {
		return BudgetExhausted
	}
	if b.th.OverSoft(b.info.Spend) {
		return BudgetNear
	}
	if !b.th.HasHard {
		return BudgetNoLimit
	}
	return BudgetOK
}

// windowView は禁止時間帯の評価結果。
type windowView struct {
	status    string
	deny      bool
	until     *time.Time
	nextStart *time.Time
	nextEnd   *time.Time
}

// assessWindow は now 時点の禁止時間帯の状態を求める。soon は開始までが notify.window_lead_minutes 以内
// （ちょうどを含む）のとき。
func assessWindow(cfg *config.Config, now time.Time) windowView {
	if len(cfg.Windows) == 0 {
		return windowView{status: WindowNone}
	}
	v := windowView{status: WindowClear}
	from := now
	if ws := guard.CheckWindows(cfg.Windows, now); ws.Active {
		v.status, v.deny = WindowActive, ws.Deny
		v.until = resumePtr(cfg.Windows, now)
		if v.until == nil {
			return v
		}
		from = *v.until
	}
	start, ok := guard.NextWindowStart(cfg.Windows, from, now.AddDate(0, 0, 8))
	if !ok {
		return v
	}
	v.nextStart = &start
	v.nextEnd = resumePtr(cfg.Windows, start)
	if v.status == WindowClear && start.Sub(now) <= cfg.Notify.WindowLead() {
		v.status = WindowSoon
		v.deny = guard.CheckWindows(cfg.Windows, start).Deny
	}
	return v
}

func resumePtr(windows []config.Window, from time.Time) *time.Time {
	t, ok := guard.ResumeAt(windows, from)
	if !ok {
		return nil
	}
	return &t
}

// mode は active / soon のときの時間帯の扱い。それ以外は空。
func (v windowView) mode() string {
	if v.status != WindowActive && v.status != WindowSoon {
		return ""
	}
	if v.deny {
		return config.ModeDeny
	}
	return config.ModeSleep
}

// BuildReport は monban status --json の内容を組み立てる。
// in.ConfigErr が nil なら in.Config は読み込み済みの設定。
func BuildReport(in StatusInput) Report {
	r := Report{
		SchemaVersion: ReportSchemaVersion,
		Now:           in.Now.Truncate(time.Second),
		Config:        reportConfig(in),
		Budget:        ReportBudget{Status: BudgetNotChecked},
		Window:        ReportWindow{Status: WindowNotChecked},
	}
	if in.ConfigErr != nil {
		r.State = StateConfigError
		if r.Config.Status != "invalid" {
			r.State = StateUnconfigured
		}
		return r
	}
	b := assessBudget(in.Config, in.Info, in.FetchErr)
	w := assessWindow(in.Config, in.Now)
	r.Budget = reportBudget(in, b)
	r.Window = reportWindow(in.Config, w)
	r.State = reportState(in, b.status(), w.status)
	r.ResumeAt = resumeAt(r.State, r.Budget, w)
	return r
}

func reportConfig(in StatusInput) ReportConfig {
	c := ReportConfig{Path: in.ConfigPath, Status: "ok"}
	if in.ConfigErr == nil {
		return c
	}
	c.Error = in.ConfigErr.Error()
	c.Status = "invalid"
	if errors.Is(in.ConfigErr, config.ErrNotFound) {
		c.Status = "not_found"
	}
	if in.ConfigPath == "" {
		c.Status = "unavailable"
	}
	return c
}

func reportBudget(in StatusInput, b budgetView) ReportBudget {
	rb := ReportBudget{Status: b.status()}
	if !b.enabled {
		return rb
	}
	rb.OnHard, rb.FailMode = in.Config.Budget.OnHard, in.Config.Budget.FailMode
	if b.err != nil {
		rb.Error = b.err.Error()
	}
	if b.info == nil {
		return rb
	}
	spend := b.info.Spend
	rb.SpendUSD = &spend
	if b.th.HasSoft {
		rb.SoftLimitUSD = &b.th.Soft
	}
	if b.th.HasHard {
		remaining := max(b.th.Hard-spend, 0)
		rb.HardLimitUSD, rb.RemainingUSD = &b.th.Hard, &remaining
	}
	rb.ResetAt = guard.ResetAt(*b.info)
	if b.info.Window != nil {
		rb.WindowStart = &b.info.Window.Start
	}
	return rb
}

func reportWindow(cfg *config.Config, w windowView) ReportWindow {
	return ReportWindow{
		Status:      w.status,
		Mode:        w.mode(),
		Until:       w.until,
		NextStart:   w.nextStart,
		NextEnd:     w.nextEnd,
		LeadMinutes: cfg.Notify.WindowLeadMinutes,
	}
}

// reportState は優先順位（State* の並び）に従って state を決める。
func reportState(in StatusInput, budget, window string) string {
	order := []struct {
		hit   bool
		state string
	}{
		{in.Bypassed, StateBypassed},
		{!in.GuardActive, StateInactive},
		{window == WindowActive, StateWindowActive},
		{budget == BudgetExhausted, StateBudgetExhausted},
		{budget == BudgetNear, StateBudgetNear},
		{window == WindowSoon, StateWindowSoon},
		{budget == BudgetUnavailable, StateBudgetUnavailable},
	}
	for _, o := range order {
		if o.hit {
			return o.state
		}
	}
	return StateNormal
}

// resumeAt は Report.ResumeAt を求める。止める理由になっている制約がすべて解ける時刻（遅い方）。
// 制約のどれかの解ける時刻が分からなければ nil。
func resumeAt(state string, b ReportBudget, w windowView) *time.Time {
	var ts []*time.Time
	switch state {
	case StateWindowActive, StateBudgetExhausted:
		if w.status == WindowActive {
			ts = append(ts, w.until)
		}
		if b.Status == BudgetExhausted {
			ts = append(ts, b.ResetAt)
		}
	case StateBudgetNear, StateWindowSoon:
		if b.Status == BudgetNear {
			ts = append(ts, b.ResetAt)
		}
		if w.status == WindowSoon {
			ts = append(ts, w.nextEnd)
		}
	}
	return latest(ts)
}

// latest は ts の中で最も遅い時刻を返す。空か、nil を含めば nil。
func latest(ts []*time.Time) *time.Time {
	var r *time.Time
	for _, t := range ts {
		if t == nil {
			return nil
		}
		if r == nil || t.After(*r) {
			r = t
		}
	}
	return r
}
