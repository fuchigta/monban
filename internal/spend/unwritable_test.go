package spend

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/state"
)

func windowedAt(path string, now time.Time, f Fetcher) *Windowed {
	return &Windowed{Cached: &Cached{
		Fetcher:  f,
		Store:    state.Store{Path: path},
		CacheKey: "k1",
		Now:      func() time.Time { return now },
	}}
}

// ベースラインを保存できないと次のフックがまた 0 から数えるので、実効 0 を返さずエラーにする。
func TestWindowedUnsavedBaselineIsError(t *testing.T) {
	blocker := filepath.Join(t.TempDir(), "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	f := &fakeFetcher{info: litellm.KeyInfo{Spend: 300}}
	for name, path := range map[string]string{
		"unwritable directory": filepath.Join(blocker, "state.json"),
		"unknown state path":   "",
	} {
		t.Run(name, func(t *testing.T) {
			_, err := windowedAt(path, jstAt(7, 10, 0), f).Get(context.Background(), false)
			if !errors.Is(err, ErrBaselineNotSaved) {
				t.Errorf("err = %v, want ErrBaselineNotSaved", err)
			}
		})
	}
}

type fetcherFunc func() litellm.KeyInfo

func (f fetcherFunc) FetchKeyInfo(context.Context) (litellm.KeyInfo, error) { return f(), nil }

// 書き込めなくても、今のウィンドウのベースラインを読めるなら集計できるので、エラーにしない。
func TestWindowedReadOnlyStateWithBaseline(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "state.json")
	now := jstAt(7, 10, 0)
	saveThenLock := func() {
		if err := (state.Store{Path: path}).Update(func(s *state.State) {
			s.Windows = map[string]*state.Window{"k1": {Start: jstAt(7, 1, 0), Baseline: 295, Counter: "spend"}}
		}); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(dir, 0o500); err != nil {
			t.Fatal(err)
		}
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	// 取得している間に、他のフックがウィンドウを保存した場合。
	w := windowedAt(path, now, fetcherFunc(func() litellm.KeyInfo {
		saveThenLock()
		return litellm.KeyInfo{Spend: 300}
	}))
	got, err := w.Get(context.Background(), false)
	if w.Cached.Store.Update(func(*state.State) {}) == nil {
		t.Skip("この環境ではディレクトリを書き込み禁止にできない（Windows・root）")
	}
	if err != nil || got.Spend != 5 {
		t.Errorf("saved by another hook: spend = %v, err = %v; want 5", got.Spend, err)
	}

	// はじめから保存済みだった場合。
	got, err = windowedAt(path, now, &fakeFetcher{info: litellm.KeyInfo{Spend: 303}}).Get(context.Background(), false)
	if err != nil || got.Spend != 8 {
		t.Errorf("already saved: spend = %v, err = %v; want 8", got.Spend, err)
	}
}
