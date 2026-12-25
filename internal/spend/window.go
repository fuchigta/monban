package spend

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/state"
)

// ErrBaselineNotSaved は新しい集計ウィンドウのベースラインを state.json に保存できないことを表す。
// 保存できないと次のフックがまた今の累計から数え始め、実効 spend がいつまでも 0 付近になって上限が効かない。
var ErrBaselineNotSaved = errors.New("window_reset の集計のベースラインを state.json に保存できません")

// Windowed は monban 側の集計ウィンドウ（budget.window_reset）を適用する Source。
// 返す KeyInfo の Spend はウィンドウ内の実効 spend（カウンタ − ベースライン）で、Window に詳細が入る。
type Windowed struct {
	Cached *Cached
	// ResetMin は毎日のリセット時刻（0 時からの分、ローカル時刻）。
	ResetMin int
}

// Get はカウンタを取得し、必要ならウィンドウを更新して実効 spend を返す。
// 新しいウィンドウを保存できなければ ErrBaselineNotSaved を返す（扱いは fail_mode に従う）。
// LiteLLM 側のリセットを検出しただけなら、保存できなくても次のフックが同じ判断をやり直せるので、計算した値を返す。
func (w *Windowed) Get(ctx context.Context, fresh bool) (litellm.KeyInfo, error) {
	c := w.Cached
	now := c.Now()
	cur := c.Store.Load().Windows[c.CacheKey]
	// ウィンドウを切り替えるときはベースラインを最新値にするため取り直す。
	// リセット時刻より前に取得したキャッシュも使わない。
	fresh = fresh || NeedsRollover(cur, now, w.ResetMin)
	info, fetchedAt, err := c.get(ctx, fresh, LastReset(now, w.ResetMin))
	if err != nil {
		return litellm.KeyInfo{}, err
	}
	counter, name := Counter(info)

	started := startsWindow(cur, name, now, w.ResetMin)
	win, eff, changed := ApplyWindow(cur, counter, name, fetchedAt, now, w.ResetMin)
	// 書き込みは変化があるときだけ（毎回のフックで state.json を書かない）。
	if changed {
		save := func() error {
			return c.Store.Update(func(s *state.State) {
				// 他のフックプロセスが先に更新しているかもしれないので、読み直した値で計算し直す。
				latest := s.Windows[c.CacheKey]
				started = startsWindow(latest, name, now, w.ResetMin)
				win, eff, changed = ApplyWindow(latest, counter, name, fetchedAt, now, w.ResetMin)
				if !changed {
					return
				}
				if s.Windows == nil {
					s.Windows = map[string]*state.Window{}
				}
				s.Windows[c.CacheKey] = &win
			})
		}
		if save() != nil {
			// 並行するフックとの競合で失敗しただけなら、やり直せば保存できるか、相手が保存したウィンドウを使える。
			if err := save(); err != nil && started {
				return litellm.KeyInfo{}, fmt.Errorf("%w: %w", ErrBaselineNotSaved, err)
			}
		}
	}

	info.Spend = eff
	info.Window = &litellm.Window{
		Start:       win.Start,
		NextReset:   NextReset(win.Start.In(now.Location()), w.ResetMin),
		Counter:     counter,
		CounterName: name,
		Baseline:    win.Baseline,
	}
	return info, nil
}

// Counter は実効 spend の計算に使うカウンタを返す。total_spend があればそれ、無ければ spend。
func Counter(info litellm.KeyInfo) (float64, string) {
	if info.TotalSpend != nil {
		return *info.TotalSpend, "total_spend"
	}
	return info.Spend, "spend"
}

// LastReset は now 以前で最も新しいリセット時刻（now と同じロケーション）。
func LastReset(now time.Time, resetMin int) time.Time {
	y, m, d := now.Date()
	t := time.Date(y, m, d, 0, resetMin, 0, 0, now.Location())
	if t.After(now) {
		t = time.Date(y, m, d-1, 0, resetMin, 0, 0, now.Location())
	}
	return t
}

// NextReset は t より後で最初のリセット時刻（t と同じロケーション）。
func NextReset(t time.Time, resetMin int) time.Time {
	y, m, d := t.Date()
	r := time.Date(y, m, d, 0, resetMin, 0, 0, t.Location())
	if !r.After(t) {
		r = time.Date(y, m, d+1, 0, resetMin, 0, 0, t.Location())
	}
	return r
}

// NeedsRollover は新しいウィンドウを始める必要があるか。
// 未記録、または now がウィンドウ開始後の最初のリセット時刻以降なら true。
func NeedsRollover(cur *state.Window, now time.Time, resetMin int) bool {
	if cur == nil {
		return true
	}
	return !now.Before(NextReset(cur.Start.In(now.Location()), resetMin))
}

// startsWindow は、カウンタ name の値で新しいウィンドウを始めるか（未記録・リセット時刻を過ぎた・カウンタの種類が変わった）。
func startsWindow(cur *state.Window, name string, now time.Time, resetMin int) bool {
	return NeedsRollover(cur, now, resetMin) || cur.Counter != name
}

// ApplyWindow は現在のウィンドウ cur とカウンタ値から、次のウィンドウ状態と実効 spend を求める。
// fetchedAt はカウンタ値を取得した時刻。changed が true なら state を書き換える必要がある。
//
//   - 未記録・リセット時刻を過ぎた・カウンタの種類が変わった: 今の値をベースラインに新しいウィンドウを始める（実効 0）。
//   - カウンタ >= ベースライン: 実効 = カウンタ − ベースライン。
//   - カウンタ < ベースライン で、ウィンドウ開始より前に取得した値: 古いキャッシュなので実効 0（state は変えない）。
//   - カウンタ < ベースライン で、それ以外: LiteLLM 側でリセットされたとみなし、ベースラインを 0 にする（実効 = カウンタ）。
func ApplyWindow(cur *state.Window, counter float64, name string, fetchedAt, now time.Time, resetMin int) (next state.Window, eff float64, changed bool) {
	if startsWindow(cur, name, now, resetMin) {
		return state.Window{Start: fetchedAt, Baseline: counter, Counter: name}, 0, true
	}
	if counter >= cur.Baseline {
		return *cur, counter - cur.Baseline, false
	}
	if fetchedAt.Before(cur.Start) {
		return *cur, 0, false
	}
	next = *cur
	next.Baseline = 0
	return next, counter, true
}
