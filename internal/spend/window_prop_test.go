package spend

import (
	"math"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/state"
	"pgregory.net/rapid"
)

// propZones は時刻の生成に使うタイムゾーン。DST のあるゾーンではリセット間隔が 23 / 25 時間になる日や
// 存在しない時刻があり、「間隔はちょうど 24 時間」「時刻は resetMin ちょうど」がそのままは成り立たないため、
// 固定オフセット（端の +14:00 / -12:00 や 30 分・45 分ずれを含む）に絞る。
var propZones = []*time.Location{
	time.UTC,
	jst,
	time.FixedZone("EST", -5*60*60),
	time.FixedZone("NPT", 5*60*60+45*60),
	time.FixedZone("MART", -(9*60*60 + 30*60)),
	time.FixedZone("LINT", 14*60*60),
	time.FixedZone("AoE", -12*60*60),
}

// genResetMin は window_reset の分（0..1439）を 0 時・日付の変わり目付近を踏みやすく生成する。
func genResetMin(t *rapid.T) int {
	return rapid.OneOf(
		rapid.SampledFrom([]int{0, 1, 300, 1439}),
		rapid.IntRange(0, 1439),
	).Draw(t, "resetMin")
}

// genTimeNear は loc の時刻を、うるう日・月末・年末年始の付近で、分 aroundMin の前後を踏みやすく生成する。
func genTimeNear(t *rapid.T, label string, loc *time.Location, aroundMin int) time.Time {
	base := rapid.SampledFrom([][3]int{
		{2024, 2, 28}, {2024, 2, 29}, {2025, 2, 28}, {2025, 12, 31}, {2026, 4, 30}, {2026, 12, 7},
	}).Draw(t, label+".base")
	day := base[2] + rapid.IntRange(-1, 1).Draw(t, label+".dayOffset")
	min := rapid.OneOf(
		rapid.SampledFrom([]int{aroundMin - 1, aroundMin, aroundMin + 1, 0, 1439}),
		rapid.IntRange(0, 1439),
	).Draw(t, label+".min")
	sub := rapid.SampledFrom([]time.Duration{0, time.Nanosecond, 30 * time.Second, time.Minute - time.Nanosecond}).Draw(t, label+".sub")
	return time.Date(base[0], time.Month(base[1]), day, 0, min, 0, 0, loc).Add(sub)
}

// TestPropResetBounds は LastReset(now) <= now < NextReset(now) で、両者が resetMin ちょうどの時刻・
// now と同じロケーション・ちょうど 24 時間間隔であり、リセット時刻ちょうどの LastReset はその時刻自身、
// LastReset の次のリセットが NextReset(now) であることを確かめる。
func TestPropResetBounds(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		loc := rapid.SampledFrom(propZones).Draw(t, "zone")
		resetMin := genResetMin(t)
		now := genTimeNear(t, "now", loc, resetMin)

		last := LastReset(now, resetMin)
		next := NextReset(now, resetMin)

		if last.After(now) || !now.Before(next) {
			t.Fatalf("now=%v resetMin=%d: want LastReset %v <= now < NextReset %v", now, resetMin, last, next)
		}
		if d := next.Sub(last); d != 24*time.Hour {
			t.Fatalf("now=%v resetMin=%d: NextReset - LastReset = %v, want 24h", now, resetMin, d)
		}
		for _, r := range []time.Time{last, next} {
			if r.Location() != now.Location() {
				t.Fatalf("now=%v: reset %v has location %v", now, r, r.Location())
			}
			if r.Hour()*60+r.Minute() != resetMin || r.Second() != 0 || r.Nanosecond() != 0 {
				t.Fatalf("now=%v resetMin=%d: reset %v is not at the reset clock", now, resetMin, r)
			}
		}
		// リセット時刻ちょうどは新しいウィンドウ側（開始を含む）。now がちょうどの時刻を引く確率は低いので、
		// 得られたリセット時刻自身でも毎回確かめる。
		if got := LastReset(last, resetMin); !got.Equal(last) {
			t.Fatalf("resetMin=%d: LastReset(%v) = %v, want itself", resetMin, last, got)
		}
		if got := NextReset(last, resetMin); !got.Equal(next) {
			t.Fatalf("now=%v resetMin=%d: NextReset(LastReset) = %v, want %v", now, resetMin, got, next)
		}
	})
}

// TestPropApplyWindow は counter >= 0・ベースライン >= 0 の範囲で、実効 spend が 0 <= eff <= counter に収まること、
// ロールオーバー（未記録・リセット時刻到達・カウンタの種類変更）では今の値をベースラインに新しいウィンドウを始めて
// eff = 0・changed = true になること、それ以外ではウィンドウの開始とカウンタの種類が保たれることを確かめる。
func TestPropApplyWindow(t *testing.T) {
	names := []string{"spend", "total_spend"}
	rapid.Check(t, func(t *rapid.T) {
		loc := rapid.SampledFrom(propZones).Draw(t, "zone")
		resetMin := genResetMin(t)

		var cur *state.Window
		var now time.Time
		if rapid.IntRange(0, 4).Draw(t, "hasCur") == 0 {
			now = genTimeNear(t, "now", loc, resetMin)
		} else {
			start := genTimeNear(t, "start", loc, resetMin)
			// state.json から読んだ開始時刻は now と別のロケーションのことがある。
			if rapid.Bool().Draw(t, "startUTC") {
				start = start.UTC()
			}
			cur = &state.Window{
				Start:    start,
				Baseline: rapid.OneOf(rapid.SampledFrom([]float64{0, 1.5, 10}), rapid.Float64Range(0, 100)).Draw(t, "baseline"),
				Counter:  rapid.SampledFrom(names).Draw(t, "curCounter"),
			}
			// 開始後の最初のリセット時刻の前後を踏む。
			first := NextReset(start.In(loc), resetMin).Sub(start)
			offset := rapid.OneOf(
				rapid.SampledFrom([]time.Duration{first - time.Nanosecond, first, first + time.Nanosecond, 0, -time.Minute}),
				rapid.Map(rapid.Int64Range(int64(-time.Hour), int64(50*time.Hour)), func(v int64) time.Duration { return time.Duration(v) }),
			).Draw(t, "offset")
			now = start.Add(offset).In(loc)
		}

		fetchedAt := now
		if cur != nil {
			fetchedAt = rapid.SampledFrom([]time.Time{now, now.Add(-time.Minute), cur.Start, cur.Start.Add(-time.Nanosecond)}).Draw(t, "fetchedAt")
		}
		candidates := []float64{0, 3}
		if cur != nil {
			candidates = append(candidates, cur.Baseline, math.Nextafter(cur.Baseline, 0), cur.Baseline+1)
		}
		counter := rapid.OneOf(rapid.SampledFrom(candidates), rapid.Float64Range(0, 200)).Draw(t, "counter")
		name := rapid.SampledFrom(names).Draw(t, "counterName")

		next, eff, changed := ApplyWindow(cur, counter, name, fetchedAt, now, resetMin)

		if eff < 0 || eff > counter {
			t.Fatalf("eff = %v, want 0 <= eff <= counter %v (cur=%+v)", eff, counter, cur)
		}
		rollover := cur == nil || NeedsRollover(cur, now, resetMin) || cur.Counter != name
		if rollover {
			want := state.Window{Start: fetchedAt, Baseline: counter, Counter: name}
			if eff != 0 || !changed || next != want {
				t.Fatalf("rollover: got (%+v, %v, %v), want (%+v, 0, true)", next, eff, changed, want)
			}
			return
		}
		if !next.Start.Equal(cur.Start) || next.Counter != cur.Counter {
			t.Fatalf("no rollover but window changed: cur=%+v next=%+v", *cur, next)
		}
		if !changed && next != *cur {
			t.Fatalf("changed = false but next %+v != cur %+v", next, *cur)
		}
		if counter == cur.Baseline && (eff != 0 || changed) {
			t.Fatalf("counter equals baseline %v: got eff=%v changed=%v, want 0, false", counter, eff, changed)
		}
	})
}
