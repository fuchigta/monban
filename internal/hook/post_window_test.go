package hook

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/state"
	"pgregory.net/rapid"
)

// newWindowPost は予算チェックなしの Post を返す。now を書き換えると時計が進む。
func newWindowPost(t testing.TB, cfg *config.Config, now *time.Time) *Post {
	t.Helper()
	return &Post{
		Config: cfg,
		Store:  state.Store{Path: filepath.Join(t.TempDir(), "state.json")},
		Now:    func() time.Time { return *now },
	}
}

func TestPostWindowNoticeOncePerSessionAndOccurrence(t *testing.T) {
	cfg := mustConfig(t, weekdayWindows)
	now := time.Date(2026, 12, 7, 17, 29, 0, 0, time.UTC)
	p := newWindowPost(t, cfg, &now)
	ctx := context.Background()

	if got := p.Run(ctx, "s1"); got != "" {
		t.Fatalf("31 minutes before start should be silent: %q", got)
	}
	now = now.Add(time.Minute) // 17:30 = 開始の 30 分前ちょうど
	got := p.Run(ctx, "s1")
	if !strings.Contains(got, "18:00 から禁止時間帯") || !strings.Contains(got, "22:00 に明けます") || !strings.Contains(got, "拒否されます") {
		t.Fatalf("soon notice = %q", got)
	}
	if got := p.Run(ctx, "s1"); got != "" {
		t.Errorf("second call should be silent: %q", got)
	}
	if got := p.Run(ctx, "s2"); got == "" {
		t.Errorf("another session should be told")
	}

	// 時間帯に入っても、予告済みの同じ時間帯（同じ明ける時刻）なら繰り返さない。
	now = time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	if got := p.Run(ctx, "s1"); got != "" {
		t.Errorf("entering an announced window should be silent: %q", got)
	}
	// 予告を受けていないセッションには、入ったことを知らせる。
	if got := p.Run(ctx, "s3"); !strings.Contains(got, "現在は禁止時間帯") || !strings.Contains(got, "22:00 に明けます") {
		t.Errorf("active notice = %q", got)
	}

	// 翌日の別の時間帯は別に知らせる。
	now = time.Date(2026, 12, 8, 8, 45, 0, 0, time.UTC)
	if got := p.Run(ctx, "s1"); !strings.Contains(got, "09:00 から禁止時間帯") || !strings.Contains(got, "明けるまで待たされます") {
		t.Errorf("next window notice = %q", got)
	}
}

func TestPostWindowNoticeDisabledByLeadZero(t *testing.T) {
	cfg := mustConfig(t, weekdayWindows+"\n[notify]\nwindow_lead_minutes = 0\n")
	for _, now := range []time.Time{
		time.Date(2026, 12, 7, 17, 59, 0, 0, time.UTC),
		time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC),
	} {
		p := newWindowPost(t, cfg, &now)
		if got := p.Run(context.Background(), "s1"); got != "" {
			t.Errorf("lead 0 at %v: %q", now, got)
		}
	}
}

func TestPostWindowNoticeNeverEnding(t *testing.T) {
	cfg := mustConfig(t, "[[windows]]\nstart = \"00:00\"\nend = \"24:00\"\n")
	now := monday10
	p := newWindowPost(t, cfg, &now)
	if got := p.Run(context.Background(), "s1"); !strings.Contains(got, "8 日以内には明けません") {
		t.Errorf("notice = %q", got)
	}
	if got := p.Run(context.Background(), "s1"); got != "" {
		t.Errorf("second call should be silent: %q", got)
	}
}

func TestPostBudgetAndWindowNoticesTogether(t *testing.T) {
	cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n"+weekdayWindows)
	now := time.Date(2026, 12, 7, 17, 45, 0, 0, time.UTC)
	p := newWindowPost(t, cfg, &now)
	reset := time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)
	p.Source = &fakeSource{info: litellm.KeyInfo{Spend: 9, MaxBudget: fp(10), BudgetResetAt: &reset}}
	got := p.Run(context.Background(), "s1")
	parts := strings.Split(got, "\n\n")
	if len(parts) != 2 || !strings.Contains(parts[0], "ソフトリミット") || !strings.Contains(parts[0], "リセット予定 12/08 00:00") || !strings.Contains(parts[1], "禁止時間帯") {
		t.Errorf("notices = %q", got)
	}
	st := p.Store.Load()
	if _, ok := st.Warned["s1"]; !ok || len(st.Announced) != 1 {
		t.Errorf("state = %+v", st)
	}
}

func TestPostAnnouncedPrunedAfterRetention(t *testing.T) {
	cfg := mustConfig(t, weekdayWindows)
	now := time.Date(2026, 12, 7, 18, 0, 0, 0, time.UTC)
	p := newWindowPost(t, cfg, &now)
	_ = p.Store.Update(func(s *state.State) {
		s.Announced = map[string]time.Time{
			"old":  now.Add(-warnedRetention - time.Nanosecond),
			"edge": now.Add(-warnedRetention),
		}
	})
	p.Run(context.Background(), "s1")
	a := p.Store.Load().Announced
	if _, ok := a["old"]; ok {
		t.Error("old record should be pruned")
	}
	if _, ok := a["edge"]; !ok {
		t.Error("record exactly at retention should be kept")
	}
	if len(a) != 2 {
		t.Errorf("announced = %v", a)
	}
}

// TestPropPostWindowLeadBoundary は、生成した開始時刻と予告の分数から境界を導き、各ケースで
// 「開始 − 予告 の 1ns 前は黙る」「ちょうどで予告する」「開始ちょうどは時間帯の中（新しいセッションには突入を知らせる）」
// 「予告したセッションには突入を繰り返さない」を確かめる。
func TestPropPostWindowLeadBoundary(t *testing.T) {
	dir := t.TempDir()
	rapid.Check(t, func(rt *rapid.T) {
		startMin := rapid.IntRange(0, 1439).Draw(rt, "start")
		length := rapid.IntRange(1, 600).Draw(rt, "length")
		lead := rapid.OneOf(rapid.SampledFrom([]int{1, 30, 1440}), rapid.IntRange(1, 1440)).Draw(rt, "lead")
		endMin := (startMin + length) % 1440
		if endMin == startMin {
			endMin = (endMin + 1) % 1440
		}
		cfg, err := config.Parse(fmt.Sprintf("[[windows]]\ndays = [\"wed\"]\nstart = %q\nend = %q\n[notify]\nwindow_lead_minutes = %d\n",
			clock(startMin), clock(endMin), lead))
		if err != nil {
			rt.Fatal(err)
		}
		// 2026-12-09 は水曜日。
		start := time.Date(2026, 12, 9, 0, startMin, 0, 0, time.UTC)
		f, err := os.CreateTemp(dir, "state-*.json")
		if err != nil {
			rt.Fatal(err)
		}
		f.Close()
		now := start.Add(-time.Duration(lead)*time.Minute - time.Nanosecond)
		p := &Post{Config: cfg, Store: state.Store{Path: f.Name()}, Now: func() time.Time { return now }}
		ctx := context.Background()

		if got := p.Run(ctx, "s"); got != "" {
			rt.Fatalf("1ns before lead (%v): %q", now, got)
		}
		now = now.Add(time.Nanosecond)
		if got := p.Run(ctx, "s"); !strings.Contains(got, "から禁止時間帯に入り") {
			rt.Fatalf("at lead exactly (%v): %q", now, got)
		}
		now = start
		if got := p.Run(ctx, "s"); got != "" {
			rt.Fatalf("announced session at start (%v): %q", now, got)
		}
		if got := p.Run(ctx, "fresh"); !strings.Contains(got, "現在は禁止時間帯") {
			rt.Fatalf("fresh session at start (%v): %q", now, got)
		}
	})
}

func clock(min int) string { return fmt.Sprintf("%02d:%02d", min/60, min%60) }
