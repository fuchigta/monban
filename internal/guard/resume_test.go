package guard

import (
	"strings"
	"testing"
	"time"
)

func TestResumeAt(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
days = ["mon"]
start = "09:00"
end = "12:00"

[[windows]]
days = ["mon"]
start = "12:00"
end = "13:00"

[[windows]]
days = ["mon"]
start = "12:30"
end = "14:00"

[[windows]]
days = ["tue"]
start = "22:00"
end = "02:00"
`)
	tests := []struct {
		name string
		from time.Time
		want time.Time
	}{
		{"outside returns from itself", at(7, 8, 59), at(7, 8, 59)},
		{"at end of chain is outside", at(7, 14, 0), at(7, 14, 0)},
		{"start of chain follows adjacent and overlapping windows", at(7, 9, 0), at(7, 14, 0)},
		{"inside the overlapping part", at(7, 12, 45), at(7, 14, 0)},
		{"overnight window ends next day", at(8, 23, 0), at(9, 2, 0)},
		{"just before overnight end", at(9, 1, 59), at(9, 2, 0)},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := ResumeAt(ws, tc.from)
			if !ok || !got.Equal(tc.want) {
				t.Errorf("ResumeAt(%v) = %v, %v; want %v, true", tc.from, got, ok, tc.want)
			}
		})
	}
}

func TestResumeAtNeverEnds(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
start = "00:00"
end = "24:00"
`)
	if got, ok := ResumeAt(ws, at(7, 10, 0)); ok {
		t.Errorf("all-day every-day window should not resume, got %v", got)
	}
}

// TestResumeAtLongChain は 6 日以上隙間なく続く時間帯の連なりもたどれることを確かめる。
// 月 10:00 から日曜の終わりまで続き、次の月曜 00:00 に明ける（月曜の時間帯は 10:00 開始なので）。
func TestResumeAtLongChain(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
days = ["mon"]
start = "10:00"
end = "24:00"

[[windows]]
days = ["tue", "wed", "thu", "fri", "sat", "sun"]
start = "00:00"
end = "24:00"
`)
	got, ok := ResumeAt(ws, at(7, 10, 0))
	if want := at(14, 0, 0); !ok || !got.Equal(want) {
		t.Errorf("ResumeAt = %v, %v; want %v, true", got, ok, want)
	}
}

func TestNextWindowStart(t *testing.T) {
	ws := mustWindows(t, `
[[windows]]
days = ["mon", "wed"]
start = "18:00"
end = "20:00"

[[windows]]
days = ["mon"]
start = "09:00"
end = "10:00"
`)
	week := at(7, 0, 0).AddDate(0, 0, 8)
	tests := []struct {
		name   string
		after  time.Time
		limit  time.Time
		want   time.Time
		wantOK bool
	}{
		{"earliest of the same day", at(7, 0, 0), week, at(7, 9, 0), true},
		{"start itself is excluded", at(7, 9, 0), week, at(7, 18, 0), true},
		{"just before start", at(7, 9, 0).Add(-time.Nanosecond), week, at(7, 9, 0), true},
		{"skips days without windows", at(7, 18, 0), week, at(9, 18, 0), true},
		{"limit exactly at start is included", at(7, 10, 0), at(7, 18, 0), at(7, 18, 0), true},
		{"limit just before start", at(7, 10, 0), at(7, 18, 0).Add(-time.Nanosecond), time.Time{}, false},
		{"next week", at(9, 18, 0), week.AddDate(0, 0, 7), at(14, 9, 0), true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := NextWindowStart(ws, tc.after, tc.limit)
			if ok != tc.wantOK || !got.Equal(tc.want) {
				t.Errorf("NextWindowStart(%v, %v) = %v, %v; want %v, %v", tc.after, tc.limit, got, ok, tc.want, tc.wantOK)
			}
		})
	}
	if got, ok := NextWindowStart(nil, at(7, 0, 0), week); ok {
		t.Errorf("no windows: got %v", got)
	}
}

func TestWindowNotices(t *testing.T) {
	now := at(7, 17, 40)
	resume := at(8, 6, 0)
	soon := WindowSoonNotice(at(7, 18, 0), &resume, false, now)
	for _, want := range []string{"[monban]", "18:00 から禁止時間帯", "明けるまで待たされます", "12/08 06:00 に明けます", "再開を予約", "monban status --json"} {
		if !strings.Contains(soon, want) {
			t.Errorf("soon notice %q does not contain %q", soon, want)
		}
	}
	if s := WindowSoonNotice(at(7, 18, 0), nil, true, now); !strings.Contains(s, "拒否されます") || !strings.Contains(s, "8 日以内には明けません") {
		t.Errorf("deny / indefinite soon notice = %q", s)
	}
	active := WindowActiveNotice(&resume, true, now)
	for _, want := range []string{"現在は禁止時間帯", "拒否されます", "12/08 06:00 に明けます", "再開を予約"} {
		if !strings.Contains(active, want) {
			t.Errorf("active notice %q does not contain %q", active, want)
		}
	}
}
