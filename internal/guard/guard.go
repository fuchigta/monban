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

// FetchFailedReason は予算を確認できず、fail_mode = closed で deny するときの理由。
func FetchFailedReason(err error) string {
	return fmt.Sprintf("[monban] 予算を確認できないため、fail_mode = closed によりツール実行を拒否しました: %v", err)
}

// BudgetOffWarning は直すまで予算を確認できない状態で、fail_mode = open で止めずに通すときのユーザー向けの警告。
func BudgetOffWarning(err error) string {
	return fmt.Sprintf("[monban] 予算の上限が効いていません（fail_mode = open のためツール実行は止めません）: %v", err)
}

// PlaintextKeyWarning は base_url が http:// で API キーが平文で流れるときのユーザー向けの警告。
const PlaintextKeyWarning = "[monban] litellm.base_url が http:// のため、API キーが暗号化されずに送られます。https:// を使ってください。"

// ConfigDenyReason は設定ファイルが不正で、fail_mode = closed 相当として deny するときの理由。
func ConfigDenyReason(path string, err error) string {
	return fmt.Sprintf("[monban] 設定ファイル %s を使えず、fail_mode = closed とみなしてツール実行を拒否しました。自分で直そうとせず、作業を止めてユーザーに設定の修正を依頼してください（確認は monban check）: %v", path, err)
}

// ConfigWarning は設定ファイルが不正で、fail_mode = open として止めずに通すときのユーザー向けの警告。
func ConfigWarning(path string, err error) string {
	return fmt.Sprintf("[monban] 設定ファイル %s を使えないため、予算と禁止時間帯のどちらも効いていません。monban check で確認して直してください: %v", path, err)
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
	return fmt.Sprintf("[monban] 予算のソフトリミットに達しました（spend %s%s / 上限 %s、ソフト閾値 %s、リセット予定 %s）。新しい作業は始めず、締めに入ってください。現在の作業を区切りのよいところでまとめ、変更内容と残作業を要約して終了してください。続きがある場合は monban status --json の resume_at を読み、その時刻に再開を予約してから止まってください。",
		FormatUSD(info.Spend), windowNote(info, now), limit, FormatUSD(t.Soft), resetText(info, now))
}

// resetText は予算のリセット予定を表示用にする。無ければ "未設定"。
func resetText(info litellm.KeyInfo, now time.Time) string {
	if r := ResetAt(info); r != nil {
		return FormatClock(*r, now)
	}
	return "未設定"
}

// windowEffect は禁止時間帯中のツール実行の扱いを説明する。
func windowEffect(deny bool) string {
	if deny {
		return "ツール実行は拒否されます"
	}
	return "ツール実行は明けるまで待たされます"
}

// resumeText は禁止時間帯が明ける時刻を表示用にする。resume が nil なら 8 日以内に明けない旨を返す。
func resumeText(resume *time.Time, now time.Time) string {
	if resume == nil {
		return "8 日以内には明けません"
	}
	return FormatClock(*resume, now) + " に明けます"
}

// WindowSoonNotice は禁止時間帯が迫っているときに PostToolUse で注入する文面。
// resume は時間帯が明ける時刻（連続した時間帯は最後の終了時刻）。8 日以内に明けなければ nil。
func WindowSoonNotice(start time.Time, resume *time.Time, deny bool, now time.Time) string {
	return fmt.Sprintf("[monban] %s から禁止時間帯に入り、%s（%s）。それまでに区切りのよいところで作業をまとめてコミットし、明ける時刻に再開を予約してから止まってください。大きな作業はこの時点から始めないでください。詳細は monban status --json で確認できます。",
		FormatClock(start, now), windowEffect(deny), resumeText(resume, now))
}

// WindowActiveNotice は禁止時間帯に入ったときに PostToolUse で注入する文面。
func WindowActiveNotice(resume *time.Time, deny bool, now time.Time) string {
	return fmt.Sprintf("[monban] 現在は禁止時間帯で、%s（%s）。新しい作業は始めず、変更をコミットして残作業を要約し、明ける時刻に再開を予約してから止まってください。詳細は monban status --json で確認できます。",
		windowEffect(deny), resumeText(resume, now))
}

// windowNote は集計ウィンドウがあれば「（01/02 00:00 からの集計）」のような注記を返す。
func windowNote(info litellm.KeyInfo, now time.Time) string {
	if info.Window == nil {
		return ""
	}
	return "（" + FormatClock(info.Window.Start, now) + " からの集計）"
}

// ResumeAt は from 以降で禁止時間帯から抜ける最初の時刻を返す。from が時間帯の外ならそのまま from。
// 時間帯が隙間なく続く（終了と同時に次が始まる・重なる）場合は、連続した時間帯をすべてたどった終了時刻になる。
// from から 8 日以内に抜けられなければ ok = false。時間帯は曜日ごとに毎週繰り返すので、7 日以上
// 隙間なく続く連なりは全曜日を覆って終わらない。有限の連なりは 7 日未満なので、8 日で打ち切れば足りる。
func ResumeAt(windows []config.Window, from time.Time) (t time.Time, ok bool) {
	limit := from.AddDate(0, 0, 8)
	t = from
	for t.Before(limit) {
		ws := CheckWindows(windows, t)
		if !ws.Active {
			return t, true
		}
		t = ws.Until
	}
	return time.Time{}, false
}

// NextWindowStart は after より後（after を含まない）、limit 以前（limit を含む）に始まる
// 禁止時間帯の出現のうち、最も早い開始時刻を返す。無ければ ok = false。
func NextWindowStart(windows []config.Window, after, limit time.Time) (start time.Time, ok bool) {
	y, m, d := after.Date()
	loc := after.Location()
	for off := 0; !ok; off++ {
		day := time.Date(y, m, d+off, 0, 0, 0, 0, loc)
		if day.After(limit) {
			break
		}
		for _, w := range windows {
			s := time.Date(y, m, d+off, 0, w.StartMin, 0, 0, loc)
			if !w.DaySet[day.Weekday()] || !s.After(after) || s.After(limit) {
				continue
			}
			if !ok || s.Before(start) {
				start, ok = s, true
			}
		}
	}
	return start, ok
}
