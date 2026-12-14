package guard

import (
	"math"
	"reflect"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"pgregory.net/rapid"
)

// propZones は時刻の生成に使うタイムゾーン。DST のあるゾーンでは time.Date が存在しない時刻や
// 重複する時刻を正規化するため「HH:MM の分と曜日だけで決まる」という性質がそのままは成り立たない。
// そのため固定オフセット（端の +14:00 / -12:00 や 30 分・45 分ずれを含む）に絞る。
var propZones = []*time.Location{
	time.UTC,
	time.FixedZone("JST", 9*60*60),
	time.FixedZone("EST", -5*60*60),
	time.FixedZone("NPT", 5*60*60+45*60),
	time.FixedZone("MART", -(9*60*60 + 30*60)),
	time.FixedZone("LINT", 14*60*60),
	time.FixedZone("AoE", -12*60*60),
}

// propBaseDays は日付の起点。うるう日、月末、年末年始を含む。ここから 0..6 日ずらして全曜日を踏む。
var propBaseDays = [][3]int{
	{2024, 2, 27}, {2024, 2, 29}, {2025, 2, 28}, {2025, 12, 30}, {2026, 4, 30}, {2026, 12, 7},
}

// genWindow は検証済みの設定と同じ形の時間帯を生成する（StartMin 0..1439、EndMin 0..1440、両者は異なる）。
func genWindow(t *rapid.T, label string) config.Window {
	var days [7]bool
	if rapid.Bool().Draw(t, label+".alldays") {
		for i := range days {
			days[i] = true
		}
	} else {
		for i := range days {
			days[i] = rapid.Bool().Draw(t, label+".day")
		}
	}
	start := rapid.OneOf(
		rapid.SampledFrom([]int{0, 1, 540, 1320, 1439}),
		rapid.IntRange(0, 1439),
	).Draw(t, label+".start")
	end := rapid.OneOf(
		rapid.SampledFrom([]int{0, 1, 360, 1080, 1439, 1440}),
		rapid.IntRange(0, 1440),
	).Filter(func(e int) bool { return e != start }).Draw(t, label+".end")
	mode := rapid.SampledFrom([]string{config.ModeSleep, config.ModeDeny}).Draw(t, label+".mode")
	return config.Window{DaySet: days, StartMin: start, EndMin: end, OnWindow: mode}
}

// genNow は windows の開始・終了の前後（境界）を踏みやすい時刻を生成する。
func genNow(t *rapid.T, windows []config.Window) time.Time {
	loc := rapid.SampledFrom(propZones).Draw(t, "zone")
	base := rapid.SampledFrom(propBaseDays).Draw(t, "base")
	day := base[2] + rapid.IntRange(0, 6).Draw(t, "dayOffset")

	edges := []int{0, 1439}
	for _, w := range windows {
		edges = append(edges, w.StartMin, w.StartMin-1, w.EndMin, w.EndMin-1)
	}
	min := rapid.OneOf(rapid.SampledFrom(edges), rapid.IntRange(0, 1439)).Draw(t, "min")
	min = (min + 1440) % 1440 // -1 や 1440 を 0..1439 に収める
	// 分の頭と分の終わり直前の両方を踏む。
	sub := rapid.SampledFrom([]time.Duration{0, time.Nanosecond, 30 * time.Second, time.Minute - time.Nanosecond}).Draw(t, "sub")

	return time.Date(base[0], time.Month(base[1]), day, 0, min, 0, 0, loc).Add(sub)
}

// TestPropCheckWindowsSingleMatchesSpec は時間帯 1 件の判定が仕様どおりであることを確かめる。
// 仕様: 開始を含み終了を含まない。日を跨ぐ時間帯の曜日は開始日の曜日で判定する。
// Until はその出現の終了時刻（日跨ぎで開始日が今日なら翌日の終了時刻）。Deny は on_window = "deny" かつ該当中。
// 期待値は時刻の「0 時からの分」と曜日だけから、実装とは別の書き方（0 時 + 分）で求める。
func TestPropCheckWindowsSingleMatchesSpec(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		w := genWindow(t, "w")
		gen := genNow(t, []config.Window{w})
		// 生成した時刻に加え、その日の開始時刻ちょうど（開始を含む境界）でも毎回確かめる。
		genMidnight := time.Date(gen.Year(), gen.Month(), gen.Day(), 0, 0, 0, 0, gen.Location())
		startToday := genMidnight.Add(time.Duration(w.StartMin) * time.Minute)

		for _, now := range []time.Time{gen, startToday} {
			midnight := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, now.Location())
			m := now.Hour()*60 + now.Minute()
			today := now.Weekday()
			yesterday := (today + 6) % 7

			wantActive := false
			var wantUntil time.Time
			if w.EndMin > w.StartMin {
				if w.DaySet[today] && m >= w.StartMin && m < w.EndMin {
					wantActive = true
					wantUntil = midnight.Add(time.Duration(w.EndMin) * time.Minute)
				}
			} else {
				switch {
				case w.DaySet[today] && m >= w.StartMin:
					wantActive = true
					wantUntil = midnight.AddDate(0, 0, 1).Add(time.Duration(w.EndMin) * time.Minute)
				case w.DaySet[yesterday] && m < w.EndMin:
					wantActive = true
					wantUntil = midnight.Add(time.Duration(w.EndMin) * time.Minute)
				}
			}
			wantDeny := wantActive && w.OnWindow == config.ModeDeny

			got := CheckWindows([]config.Window{w}, now)
			if got.Active != wantActive || !got.Until.Equal(wantUntil) || got.Deny != wantDeny {
				t.Fatalf("CheckWindows(%+v, %v) = {Active:%v Until:%v Deny:%v}, want {Active:%v Until:%v Deny:%v}",
					w, now, got.Active, got.Until, got.Deny, wantActive, wantUntil, wantDeny)
			}
			if got.Active && !got.Until.After(now) {
				t.Fatalf("Active but Until %v is not after now %v", got.Until, now)
			}
		}
	})
}

// TestPropCheckWindowsCombinesSingles は複数の時間帯の判定が 1 件ずつの判定の合成になることを確かめる。
// Active / Deny はいずれかの時間帯で true なら true、Until は該当した時間帯の終了時刻の最大、
// Window は該当した最初の時間帯。Active / Deny / Until は any / max なので、時間帯を追加しても
// true から false に戻らず Until も早まらない（単調性）、並び順にもよらない、ことがここから従う。
func TestPropCheckWindowsCombinesSingles(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 4).Draw(t, "n")
		windows := make([]config.Window, n)
		for i := range windows {
			windows[i] = genWindow(t, "w")
		}
		now := genNow(t, windows)

		var want WindowStatus
		for _, w := range windows {
			single := CheckWindows([]config.Window{w}, now)
			if !single.Active {
				continue
			}
			if !want.Active {
				want.Active = true
				want.Window = w
			}
			if single.Until.After(want.Until) {
				want.Until = single.Until
			}
			want.Deny = want.Deny || single.Deny
		}

		got := CheckWindows(windows, now)
		if got.Active != want.Active || got.Deny != want.Deny || !got.Until.Equal(want.Until) || !reflect.DeepEqual(got.Window, want.Window) {
			t.Fatalf("CheckWindows(%+v, %v) = %+v, want %+v", windows, now, got, want)
		}
	})
}

// TestPropThresholdsMonotonic は OverHard / OverSoft が spend について単調で、閾値ちょうどで true、
// 閾値未満で false、閾値が無ければ常に false であることを確かめる。
func TestPropThresholdsMonotonic(t *testing.T) {
	genLimit := rapid.OneOf(
		rapid.SampledFrom([]float64{0.01, 1, 8, 10, 100}),
		rapid.Float64Range(0.000001, 1000),
	)
	rapid.Check(t, func(t *rapid.T) {
		th := Thresholds{
			Soft:    genLimit.Draw(t, "soft"),
			Hard:    genLimit.Draw(t, "hard"),
			HasSoft: rapid.Bool().Draw(t, "hasSoft"),
			HasHard: rapid.Bool().Draw(t, "hasHard"),
		}
		// 閾値ちょうど・その直前を踏む。
		a := rapid.OneOf(
			rapid.SampledFrom([]float64{0, th.Soft, th.Hard, math.Nextafter(th.Soft, 0), math.Nextafter(th.Hard, 0)}),
			rapid.Float64Range(0, 2000),
		).Draw(t, "a")
		b := a + rapid.OneOf(rapid.Just(0.0), rapid.Float64Range(0, 1000)).Draw(t, "delta")

		check := func(name string, over func(float64) bool, has bool, limit float64) {
			if over(a) && !over(b) {
				t.Fatalf("%s(%v) = true but %s(%v) = false (%+v)", name, a, name, b, th)
			}
			if !has && (over(a) || over(b) || over(limit)) {
				t.Fatalf("%s is true without threshold (%+v, a=%v, b=%v)", name, th, a, b)
			}
			if has && !over(limit) {
				t.Fatalf("%s(%v) = false at the threshold (%+v)", name, limit, th)
			}
			if a < limit && over(a) {
				t.Fatalf("%s(%v) = true below the threshold (%+v)", name, a, th)
			}
		}
		check("OverHard", th.OverHard, th.HasHard, th.Hard)
		check("OverSoft", th.OverSoft, th.HasSoft, th.Soft)
	})
}
