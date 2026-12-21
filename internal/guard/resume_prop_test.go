package guard

import (
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"pgregory.net/rapid"
)

// startsAt は t がいずれかの時間帯の出現の開始（曜日が合い、0 時からの分が start に一致し、秒以下が 0）か。
func startsAt(windows []config.Window, t time.Time) bool {
	if t.Second() != 0 || t.Nanosecond() != 0 {
		return false
	}
	for _, w := range windows {
		if w.DaySet[t.Weekday()] && t.Hour()*60+t.Minute() == w.StartMin {
			return true
		}
	}
	return false
}

// scanNextStart は after より後、limit 以前で最初の開始時刻を、1 分刻みの全走査で求める（実装とは別の求め方）。
func scanNextStart(windows []config.Window, after, limit time.Time) (time.Time, bool) {
	t := after.Truncate(time.Minute)
	if !t.After(after) {
		t = t.Add(time.Minute)
	}
	for ; !t.After(limit); t = t.Add(time.Minute) {
		if startsAt(windows, t) {
			return t, true
		}
	}
	return time.Time{}, false
}

// TestPropNextWindowStartMatchesScan は NextWindowStart が全走査と一致し、境界（after は含まない、
// limit は含む）を守ることを確かめる。境界は各ケースで見つかった開始時刻から導いて確かめる。
func TestPropNextWindowStartMatchesScan(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 3).Draw(t, "n")
		windows := make([]config.Window, n)
		for i := range windows {
			windows[i] = genWindow(t, "w")
		}
		after := genNow(t, windows)
		limit := after.Add(time.Duration(rapid.IntRange(0, 3*24*60).Draw(t, "limitMin")) * time.Minute)

		got, ok := NextWindowStart(windows, after, limit)
		want, wantOK := scanNextStart(windows, after, limit)
		if ok != wantOK || !got.Equal(want) {
			t.Fatalf("NextWindowStart(%v, %v) = %v, %v; scan = %v, %v (%+v)", after, limit, got, ok, want, wantOK, windows)
		}
		if !ok {
			return
		}
		// limit を開始時刻ちょうどにしても見つかり、1ns 手前にすると見つからない。
		if s, ok := NextWindowStart(windows, after, got); !ok || !s.Equal(got) {
			t.Fatalf("limit == start %v: got %v, %v", got, s, ok)
		}
		if s, ok := NextWindowStart(windows, after, got.Add(-time.Nanosecond)); ok {
			t.Fatalf("limit just before start %v: got %v", got, s)
		}
		// after を開始時刻ちょうどにするとその開始は含まず、1ns 手前なら含む。
		if s, ok := NextWindowStart(windows, got, limit); ok && !s.After(got) {
			t.Fatalf("after == start %v: got %v", got, s)
		}
		if s, ok := NextWindowStart(windows, got.Add(-time.Nanosecond), limit); !ok || !s.Equal(got) {
			t.Fatalf("after just before start %v: got %v, %v", got, s, ok)
		}
	})
}

// scanResume は from 以降で最初に時間帯の外になる時刻を求める（from 自身、または分の頭を 1 分刻みで走査）。
// from + 8 日より前に見つからなければ false。
func scanResume(windows []config.Window, from time.Time) (time.Time, bool) {
	limit := from.AddDate(0, 0, 8)
	if !CheckWindows(windows, from).Active {
		return from, true
	}
	for t := from.Truncate(time.Minute).Add(time.Minute); t.Before(limit); t = t.Add(time.Minute) {
		if !CheckWindows(windows, t).Active {
			return t, true
		}
	}
	return time.Time{}, false
}

// TestPropResumeAtMatchesScan は ResumeAt が全走査と一致することと、明ける時刻ちょうどから
// 求め直すとその時刻自身、1ns 手前からでも同じ時刻になることを確かめる。
func TestPropResumeAtMatchesScan(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		n := rapid.IntRange(0, 3).Draw(t, "n")
		windows := make([]config.Window, n)
		for i := range windows {
			windows[i] = genWindow(t, "w")
		}
		from := genNow(t, windows)

		got, ok := ResumeAt(windows, from)
		want, wantOK := scanResume(windows, from)
		if ok != wantOK || !got.Equal(want) {
			t.Fatalf("ResumeAt(%v) = %v, %v; scan = %v, %v (%+v)", from, got, ok, want, wantOK, windows)
		}
		if !ok || got.Equal(from) {
			return
		}
		if r, ok := ResumeAt(windows, got); !ok || !r.Equal(got) {
			t.Fatalf("ResumeAt(resume %v) = %v, %v; want itself", got, r, ok)
		}
		if r, ok := ResumeAt(windows, got.Add(-time.Nanosecond)); !ok || !r.Equal(got) {
			t.Fatalf("ResumeAt(resume-1ns %v) = %v, %v; want %v", got.Add(-time.Nanosecond), r, ok, got)
		}
	})
}
