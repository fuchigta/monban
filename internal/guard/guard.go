// Package guard は禁止時間帯と予算閾値の判定を行う純粋関数を集めたもの。
// 時計と spend は引数で受け取り、I/O は行わない。
package guard

import (
	"fmt"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/litellm"
)

// WindowStatus は禁止時間帯の判定結果。
type WindowStatus struct {
	Active bool
	// Until は該当している時間帯のうち最も遅い終了時刻。
	Until time.Time
	// Deny は該当している時間帯に on_window = "deny" のものがあれば true。
	Deny bool
	// Window は該当している最初の時間帯。
	Window config.Window
}

// CheckWindows は now（ローカル時刻）が禁止時間帯に入っているかを判定する。
// 開始時刻を含み、終了時刻を含まない。日を跨ぐ時間帯の曜日は開始日の曜日で判定する。
func CheckWindows(windows []config.Window, now time.Time) WindowStatus {
	var st WindowStatus
	for _, w := range windows {
		end, ok := windowEnd(w, now)
		if !ok {
			continue
		}
		if !st.Active {
			st.Active = true
			st.Window = w
		}
		if end.After(st.Until) {
			st.Until = end
		}
		if w.OnWindow == config.ModeDeny {
			st.Deny = true
		}
	}
	return st
}

// windowEnd は now を含む w の出現（今日開始または昨日開始）があればその終了時刻を返す。
func windowEnd(w config.Window, now time.Time) (time.Time, bool) {
	y, m, d := now.Date()
	loc := now.Location()
	for back := 0; back <= 1; back++ {
		startDay := time.Date(y, m, d-back, 0, 0, 0, 0, loc)
		if !w.DaySet[startDay.Weekday()] {
			continue
		}
		start := time.Date(y, m, d-back, 0, w.StartMin, 0, 0, loc)
		endDay := d - back
		if w.Overnight() {
			endDay++
		}
		end := time.Date(y, m, endDay, 0, w.EndMin, 0, 0, loc)
		if !now.Before(start) && now.Before(end) {
			return end, true
		}
	}
	return time.Time{}, false
}

// Thresholds は予算の閾値（USD）。Has* が false ならその閾値は無い。
type Thresholds struct {
	Soft, Hard       float64
	HasSoft, HasHard bool
}

// ComputeThresholds は設定と /key/info の結果から閾値を求める。
// 絶対額 (soft_usd / hard_usd) があれば ratio より優先し、
// 無ければ max_budget * ratio。max_budget が無ければ ratio による閾値は無い。
func ComputeThresholds(b config.Budget, info litellm.KeyInfo) Thresholds {
	var t Thresholds
	if b.HardUSD != nil {
		t.Hard, t.HasHard = *b.HardUSD, true
	} else if info.MaxBudget != nil && *info.MaxBudget > 0 {
		t.Hard, t.HasHard = *info.MaxBudget*b.HardRatio, true
	}
	if b.SoftUSD != nil {
		t.Soft, t.HasSoft = *b.SoftUSD, true
	} else if info.MaxBudget != nil && *info.MaxBudget > 0 {
		t.Soft, t.HasSoft = *info.MaxBudget*b.SoftRatio, true
	}
	return t
}

// OverHard は spend がハード閾値以上なら true。
func (t Thresholds) OverHard(spend float64) bool { return t.HasHard && spend >= t.Hard }

// OverSoft は spend がソフト閾値以上なら true。
func (t Thresholds) OverSoft(spend float64) bool { return t.HasSoft && spend >= t.Soft }

// AllowOnFetchError は予算情報の取得に失敗したとき許可するか（fail_mode）。
func AllowOnFetchError(b config.Budget) bool { return b.FailMode != config.FailClosed }

// ResetAt は spend が次にリセットされる日時。LiteLLM の budget_reset_at と
// monban の集計ウィンドウの次回リセットのうち早い方。どちらも無ければ nil。
func ResetAt(info litellm.KeyInfo) *time.Time {
	r := info.BudgetResetAt
	if info.Window != nil && (r == nil || info.Window.NextReset.Before(*r)) {
		r = &info.Window.NextReset
	}
	return r
}

// BudgetWait は sleep モードで次に予算を再確認するまでの待ち時間を返す。
// 基本は interval ごとに再取得し、リセット時刻（ResetAt）+ margin がそれより早ければそこまで待つ。
func BudgetWait(info litellm.KeyInfo, now time.Time, interval, margin time.Duration) time.Duration {
	if r := ResetAt(info); r != nil {
		untilReset := r.Add(margin).Sub(now)
		if untilReset > 0 && untilReset < interval {
			return untilReset
		}
	}
	return interval
}

// FormatUSD は金額を "$1.23" 形式にする。
func FormatUSD(v float64) string { return fmt.Sprintf("$%.2f", v) }

// FormatClock は t を now のロケーションで表示する。同じ日なら "15:04"、違えば "01/02 15:04"。
func FormatClock(t, now time.Time) string {
	t = t.In(now.Location())
	ty, tm, td := t.Date()
	ny, nm, nd := now.Date()
	if ty == ny && tm == nm && td == nd {
		return t.Format("15:04")
	}
	return t.Format("01/02 15:04")
}

// WindowDenyReason は禁止時間帯で deny するときの理由。
func WindowDenyReason(ws WindowStatus, now time.Time) string {
	return fmt.Sprintf("[monban] 現在は禁止時間帯（%s-%s）のため、%s までツールを実行できません。作業を中断し、時間帯が明けてから再開してください。",
		ws.Window.Start, ws.Window.End, FormatClock(ws.Until, now))
}

// BudgetDenyReason は予算ハードリミットで deny するときの理由。
func BudgetDenyReason(info litellm.KeyInfo, t Thresholds, now time.Time) string {
	reset := "未設定"
	if r := ResetAt(info); r != nil {
		reset = r.In(now.Location()).Format("2006-01-02 15:04 MST")
	}
	return fmt.Sprintf("[monban] 予算のハードリミットに達しました（spend %s%s / 上限 %s、リセット予定 %s）。これ以上ツールを実行できません。作業を中断してください。",
		FormatUSD(info.Spend), windowNote(info, now), FormatUSD(t.Hard), reset)
}

// FetchFailedReason は fail_mode = closed で deny するときの理由。
func FetchFailedReason(err error) string {
	return fmt.Sprintf("[monban] LiteLLM から予算情報を取得できないため、fail_mode = closed によりツール実行を拒否しました: %v", err)
}

// InternalErrorReason は判定中の内部エラー（panic）で fail_mode = closed により deny するときの理由。
func InternalErrorReason(v any) string {
	return fmt.Sprintf("[monban] 内部エラーのため、fail_mode = closed によりツール実行を拒否しました: %v", v)
}

// TimeoutReason は sleep が上限時間に達して deny するときの理由。
func TimeoutReason(what string, waited time.Duration) string {
	return fmt.Sprintf("[monban] %s の解除を %s 待ちましたが解除されないため、ツール実行を拒否しました。", what, waited.Round(time.Minute))
}

// SoftWarning は予算ソフトリミット到達時に PostToolUse で注入する文面。
func SoftWarning(info litellm.KeyInfo, t Thresholds, now time.Time) string {
	limit := "なし"
	if t.HasHard {
		limit = FormatUSD(t.Hard)
	}
	return fmt.Sprintf("[monban] 予算のソフトリミットに達しました（spend %s%s / 上限 %s、ソフト閾値 %s）。新しい作業は始めず、締めに入ってください。現在の作業を区切りのよいところでまとめ、変更内容と残作業を要約して終了してください。",
		FormatUSD(info.Spend), windowNote(info, now), limit, FormatUSD(t.Soft))
}

// windowNote は集計ウィンドウがあれば「（01/02 00:00 からの集計）」のような注記を返す。
func windowNote(info litellm.KeyInfo, now time.Time) string {
	if info.Window == nil {
		return ""
	}
	return "（" + FormatClock(info.Window.Start, now) + " からの集計）"
}
