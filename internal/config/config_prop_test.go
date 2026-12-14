package config

import (
	"fmt"
	"testing"

	"pgregory.net/rapid"
)

// TestPropParseClockRoundTrip は 0..1439 の分を "HH:MM" に整形して ParseClock すると
// allow24 に関係なく元の分に戻ること、"24:00" は allow24 のときだけ 1440 になることを確かめる。
func TestPropParseClockRoundTrip(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		min := rapid.OneOf(
			rapid.SampledFrom([]int{0, 1, 59, 60, 719, 720, 1380, 1438, 1439}),
			rapid.IntRange(0, 1439),
		).Draw(t, "min")
		allow24 := rapid.Bool().Draw(t, "allow24")

		s := fmt.Sprintf("%02d:%02d", min/60, min%60)
		got, err := ParseClock(s, allow24)
		if err != nil {
			t.Fatalf("ParseClock(%q, %v) err = %v", s, allow24, err)
		}
		if got != min {
			t.Fatalf("ParseClock(%q, %v) = %d, want %d", s, allow24, got, min)
		}

		got, err = ParseClock("24:00", allow24)
		if allow24 {
			if err != nil || got != 1440 {
				t.Fatalf("ParseClock(\"24:00\", true) = %d, %v, want 1440", got, err)
			}
		} else if err == nil {
			t.Fatalf("ParseClock(\"24:00\", false) = %d, want error", got)
		}
	})
}

// TestPropParseClockAcceptsOnlyCanonical は任意の文字列について、ParseClock が成功したなら
// 戻り値が範囲内（allow24 なら 0..1440、そうでなければ 0..1439）に収まり、
// 入力が戻り値を "HH:MM" に整形した文字列と一致すること（厳密な形式だけを受け付けること）を確かめる。
func TestPropParseClockAcceptsOnlyCanonical(t *testing.T) {
	rapid.Check(t, func(t *rapid.T) {
		s := rapid.OneOf(
			// 形式は合っていて範囲外もあり得るもの（24:00、24:01、12:60、99:99 など）。
			rapid.StringMatching(`[0-9]{2}:[0-9]{2}`),
			rapid.SampledFrom([]string{"24:00", "24:01", "23:60", "00:00", "23:59", " 9:00", "9:00 ", "+1:00", "-1:00", "0900", "09:000", "０9:00"}),
			// 形式も崩れ得るもの。
			rapid.StringMatching(`[0-9: +\-a]{0,7}`),
		).Draw(t, "s")
		allow24 := rapid.Bool().Draw(t, "allow24")

		got, err := ParseClock(s, allow24)
		if err != nil {
			return
		}
		max := 1439
		if allow24 {
			max = 1440
		}
		if got < 0 || got > max {
			t.Fatalf("ParseClock(%q, %v) = %d, out of 0..%d", s, allow24, got, max)
		}
		if want := fmt.Sprintf("%02d:%02d", got/60, got%60); s != want {
			t.Fatalf("ParseClock(%q, %v) = %d, but canonical form is %q", s, allow24, got, want)
		}
	})
}
