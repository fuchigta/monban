// Package hook は PreToolUse / PostToolUse フックと statusline の振る舞いを実装する。
// 時計・sleep・spend 取得・バイパス判定は注入可能で、テストではフェイクを使う。
package hook

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"strings"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/guard"
	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/spend"
	"github.com/fuchigta/monban/internal/state"
)

// 待機間隔など。
const (
	WindowPollInterval = 30 * time.Second
	BudgetPollInterval = 60 * time.Second
	BudgetResetMargin  = 30 * time.Second
	// PreHookTimeout は init が設定する PreToolUse の timeout（秒）。
	PreHookTimeout = 43200
	// PostHookTimeout は init が設定する PostToolUse の timeout（秒）。
	PostHookTimeout = 60
	// DefaultMaxWait は pre フックが sleep で待つ上限。フック timeout で殺されると
	// Claude Code はツールを実行してしまうため、その前に自分で deny する。
	DefaultMaxWait = (PreHookTimeout - 300) * time.Second
)

// Input は Claude Code から stdin で渡されるフック JSON のうち使う部分。
type Input struct {
	SessionID     string `json:"session_id"`
	HookEventName string `json:"hook_event_name"`
	ToolName      string `json:"tool_name"`
}

// ReadInput は stdin のフック JSON を読む。壊れていてもゼロ値で続行できるよう、エラーは返すだけ。
func ReadInput(r io.Reader) (Input, error) {
	var in Input
	data, err := io.ReadAll(io.LimitReader(r, 16<<20))
	if err != nil {
		return in, err
	}
	err = json.Unmarshal(data, &in)
	return in, err
}

// Decision は pre フックの判定。
type Decision struct {
	Allow  bool
	Reason string
	// Warning はユーザーに見せる警告（空なら出さない）。判定には影響しない。
	Warning string
	// BudgetOK は最後の予算の取得に成功したか（取得していなければ false）。
	BudgetOK bool
}

// Allow は許可の判定。
func Allow() Decision { return Decision{Allow: true} }

// Deny は理由付きの拒否判定。
func Deny(reason string) Decision { return Decision{Reason: reason} }

// Pre は PreToolUse フックの判定器。
type Pre struct {
	Config *config.Config
	// Source は nil なら予算チェックをしない。
	Source   spend.Source
	Now      func() time.Time
	Sleep    func(ctx context.Context, d time.Duration) error
	Bypassed func() bool
	MaxWait  time.Duration
	Logf     func(format string, args ...any)
}

// Run は禁止時間帯 → 予算の順に判定し、sleep モードでは解除まで待つ。
func (p *Pre) Run(ctx context.Context) (d Decision) {
	budgetOK := false
	defer func() { d.BudgetOK = budgetOK }()
	start := p.Now()
	fresh := false
	for {
		if p.Bypassed() {
			p.logf("bypass detected; allow")
			return Allow()
		}
		now := p.Now()
		waited := now.Sub(start)

		ws := guard.CheckWindows(p.Config.Windows, now)
		if ws.Active {
			if ws.Deny {
				return Deny(guard.WindowDenyReason(ws, now))
			}
			if waited >= p.MaxWait {
				return Deny(guard.TimeoutReason("禁止時間帯", waited))
			}
			wait := min(WindowPollInterval, ws.Until.Sub(now), p.MaxWait-waited)
			p.logf("in forbidden window until %s; sleeping %s", ws.Until.Format(time.RFC3339), wait)
			if err := p.sleep(ctx, wait); err != nil {
				return Deny("[monban] 待機中に中断されました: " + err.Error())
			}
			continue
		}

		if p.Source == nil {
			return Allow()
		}
		info, err := p.Source.Get(ctx, fresh)
		budgetOK = err == nil
		if err != nil {
			return p.onSourceError(err)
		}
		th := guard.ComputeThresholds(p.Config.Budget, info)
		if !th.OverHard(info.Spend) {
			return Allow()
		}
		if p.Config.Budget.OnHard == config.ModeDeny {
			return Deny(guard.BudgetDenyReason(info, th, now))
		}
		if waited >= p.MaxWait {
			return Deny(guard.TimeoutReason("予算ハードリミット", waited))
		}
		wait := min(guard.BudgetWait(info, now, BudgetPollInterval, BudgetResetMargin), p.MaxWait-waited)
		p.logf("over hard limit (spend %.2f >= %.2f); sleeping %s", info.Spend, th.Hard, wait)
		if err := p.sleep(ctx, wait); err != nil {
			return Deny("[monban] 待機中に中断されました: " + err.Error())
		}
		fresh = true
	}
}

// onSourceError は予算を確認できないときの判定（fail_mode に従う）。
// 集計のベースラインを保存できない環境や別のオリジンへの転送は、LiteLLM の一時的な不調と違って直すまで上限が効かないので、
// open でも警告する。
func (p *Pre) onSourceError(err error) Decision {
	if !guard.AllowOnFetchError(p.Config.Budget) {
		return Deny(guard.FetchFailedReason(err))
	}
	p.logf("fetch failed (fail_mode=open): %v", err)
	d := Allow()
	if errors.Is(err, spend.ErrBaselineNotSaved) || errors.Is(err, litellm.ErrCrossOrigin) {
		d.Warning = guard.BudgetOffWarning(err)
	}
	return d
}

func (p *Pre) sleep(ctx context.Context, d time.Duration) error {
	if d <= 0 {
		d = time.Second
	}
	return p.Sleep(ctx, d)
}

func (p *Pre) logf(format string, args ...any) {
	if p.Logf != nil {
		p.Logf(format, args...)
	}
}

// Post は PostToolUse フック。注入する additionalContext を返す（空なら注入しない）。
type Post struct {
	Config *config.Config
	// Source は nil なら予算のアナウンスをしない。
	Source spend.Source
	Store  state.Store
	Now    func() time.Time
	Logf   func(format string, args ...any)
}

// warnedRetention より古い警告済みフラグは掃除する。
const warnedRetention = 7 * 24 * time.Hour

// Run は予算と禁止時間帯のアナウンスを返す（無ければ空）。どちらもセッションごとに一度だけ:
//   - 予算: ソフトリミット到達で警告する。spend がソフト閾値を下回ると警告済みフラグを消し、再到達でまた警告する。
//   - 禁止時間帯: 開始が notify.window_lead_minutes 以内に迫ったとき、または時間帯に入ったときに知らせる。
//     同じ時間帯（明ける時刻が同じ）については、予告と突入を合わせて一度だけ。
func (p *Post) Run(ctx context.Context, sessionID string) string {
	var notes []string
	if s := p.budgetNotice(ctx, sessionID); s != "" {
		notes = append(notes, s)
	}
	if s := p.windowNotice(sessionID); s != "" {
		notes = append(notes, s)
	}
	return strings.Join(notes, "\n\n")
}

func (p *Post) budgetNotice(ctx context.Context, sessionID string) string {
	if p.Source == nil {
		return ""
	}
	info, err := p.Source.Get(ctx, false)
	if err != nil {
		if p.Logf != nil {
			p.Logf("fetch failed: %v", err)
		}
		return ""
	}
	th := guard.ComputeThresholds(p.Config.Budget, info)
	now := p.Now()
	over := th.OverSoft(info.Spend)
	st := p.Store.Load()
	_, warned := st.Warned[sessionID]

	switch {
	case over && !warned:
		_ = p.Store.Update(func(s *state.State) {
			s.Warned = markSeen(s.Warned, sessionID, now)
		})
		return guard.SoftWarning(info, th, now)
	case !over && warned:
		_ = p.Store.Update(func(s *state.State) {
			delete(s.Warned, sessionID)
		})
	}
	return ""
}

// windowNotice は禁止時間帯が迫っている・入ったことを、時間帯ごと・セッションごとに一度だけ知らせる。
func (p *Post) windowNotice(sessionID string) string {
	if p.Config.Notify.WindowLeadMinutes == 0 {
		return ""
	}
	now := p.Now()
	w := assessWindow(p.Config, now)
	var text string
	var resume *time.Time
	if w.status == WindowActive {
		resume = w.until
		text = guard.WindowActiveNotice(resume, w.deny, now)
	} else if w.status == WindowSoon {
		resume = w.nextEnd
		text = guard.WindowSoonNotice(*w.nextStart, resume, w.deny, now)
	} else {
		return ""
	}
	// 同じ時間帯は「明ける時刻」で識別する。予告の時点で求めた明ける時刻と、入ってから求めた明ける時刻は同じになる。
	if !FirstAnnounce(p.Store, sessionID, resumeKey(resume), now) {
		return ""
	}
	return text
}

// FirstAnnounce はセッション sessionID で topic を知らせるのが初めてかを返し、知らせたことを記録する。
// 記録できなければ、次も初めてとして扱う（知らせないより重複を選ぶ）。
func FirstAnnounce(store state.Store, sessionID, topic string, now time.Time) bool {
	key := sessionID + "|" + topic
	if _, seen := store.Load().Announced[key]; seen {
		return false
	}
	_ = store.Update(func(s *state.State) {
		s.Announced = markSeen(s.Announced, key, now)
	})
	return true
}

// ForgetAnnounce はセッション sessionID で topic を知らせた記録を消し、次の FirstAnnounce をまた初めてとして扱わせる。
// 記録が無ければ state.json に書かない。
func ForgetAnnounce(store state.Store, sessionID, topic string) {
	key := sessionID + "|" + topic
	if _, seen := store.Load().Announced[key]; !seen {
		return
	}
	_ = store.Update(func(s *state.State) { delete(s.Announced, key) })
}

func resumeKey(t *time.Time) string {
	if t == nil {
		return "none"
	}
	return t.UTC().Format(time.RFC3339)
}

// markSeen は m[key] = now を記録し、warnedRetention より古い記録を掃除する。
func markSeen(m map[string]time.Time, key string, now time.Time) map[string]time.Time {
	if m == nil {
		m = map[string]time.Time{}
	}
	for k, t := range m {
		if now.Sub(t) > warnedRetention {
			delete(m, k)
		}
	}
	m[key] = now
	return m
}

type preOutput struct {
	SystemMessage      string `json:"systemMessage,omitempty"`
	HookSpecificOutput struct {
		HookEventName            string `json:"hookEventName"`
		PermissionDecision       string `json:"permissionDecision"`
		PermissionDecisionReason string `json:"permissionDecisionReason"`
	} `json:"hookSpecificOutput"`
}

type postOutput struct {
	HookSpecificOutput struct {
		HookEventName     string `json:"hookEventName"`
		AdditionalContext string `json:"additionalContext"`
	} `json:"hookSpecificOutput"`
}

type postNoopOutput struct {
	HookSpecificOutput struct {
		HookEventName string `json:"hookEventName"`
	} `json:"hookSpecificOutput"`
}

type preNoDecisionOutput struct {
	SystemMessage      string `json:"systemMessage,omitempty"`
	HookSpecificOutput struct {
		HookEventName string `json:"hookEventName"`
	} `json:"hookSpecificOutput"`
}

// WriteDecision は pre フックの判定を stdout に書く。
// 許可（monban としては止めない）は permissionDecision を含まない WritePreNoDecision の応答にする。
// d.Warning は systemMessage（ユーザーに表示され、判定には影響しない）で伝える。
func WriteDecision(w io.Writer, d Decision) error {
	if d.Allow {
		return WritePreNoDecision(w, d.Warning)
	}
	var o preOutput
	o.SystemMessage = d.Warning
	o.HookSpecificOutput.HookEventName = "PreToolUse"
	o.HookSpecificOutput.PermissionDecision = "deny"
	o.HookSpecificOutput.PermissionDecisionReason = d.Reason
	return writeJSON(w, o)
}

// WritePreNoDecision は pre フックの「判定なし」の応答を書く。
// permissionDecision は任意のフィールドで、"allow" を返すと権限プロンプトを飛ばして自動承認してしまう。
// monban は止めるだけの門番なので、止めないときは {"hookSpecificOutput":{"hookEventName":"PreToolUse"}} を返し、
// 通常の権限フロー（allow/deny/ask ルールやユーザーへの確認）に委ねる。warning が空でなければ systemMessage に入れる。
func WritePreNoDecision(w io.Writer, warning string) error {
	var o preNoDecisionOutput
	o.SystemMessage = warning
	o.HookSpecificOutput.HookEventName = "PreToolUse"
	return writeJSON(w, o)
}

// WritePostNoop は post フックの何もしない応答を書く。
// hookSpecificOutput は hookEventName が必須で、PostToolUse 固有のフィールドはすべて任意のため、
// {"hookSpecificOutput":{"hookEventName":"PostToolUse"}} が無操作の正式形になる。
func WritePostNoop(w io.Writer) error {
	var o postNoopOutput
	o.HookSpecificOutput.HookEventName = "PostToolUse"
	return writeJSON(w, o)
}

// WriteAdditionalContext は post フックの注入文を stdout に書く。空なら WritePostNoop の無操作応答を書く。
func WriteAdditionalContext(w io.Writer, text string) error {
	if text == "" {
		return WritePostNoop(w)
	}
	var o postOutput
	o.HookSpecificOutput.HookEventName = "PostToolUse"
	o.HookSpecificOutput.AdditionalContext = text
	return writeJSON(w, o)
}

func writeJSON(w io.Writer, v any) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = w.Write(append(data, '\n'))
	return err
}

// RealSleep は ctx でキャンセル可能な sleep。
func RealSleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
