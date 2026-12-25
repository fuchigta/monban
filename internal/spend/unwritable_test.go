package spend

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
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

// readOnlyState は、読めるが Update は必ず失敗する state.json のパスと、その中身を書く関数を返す。
// ディレクトリの権限を落とす方法は root には効かないので、新しいファイルを作れない /proc/self/fd を使う。
func readOnlyState(t *testing.T) (path string, write func(*state.Window)) {
	t.Helper()
	if runtime.GOOS != "linux" {
		t.Skip("/proc/self/fd を前提にする")
	}
	real := filepath.Join(t.TempDir(), "state.json")
	f, err := os.Create(real)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { f.Close() })
	path = fmt.Sprintf("/proc/self/fd/%d", f.Fd())
	if (state.Store{Path: path}).Update(func(*state.State) {}) == nil {
		t.Fatal("state should not be writable")
	}
	return path, func(w *state.Window) {
		data, err := json.Marshal(state.State{Windows: map[string]*state.Window{"k1": w}})
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(real, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// 書き込めなくても、今のウィンドウのベースラインを読めるなら集計できるので、エラーにしない。
func TestWindowedReadOnlyStateWithBaseline(t *testing.T) {
	path, write := readOnlyState(t)
	now := jstAt(7, 10, 0)

	// 取得している間に、他のフックがウィンドウを保存した場合。
	got, err := windowedAt(path, now, fetcherFunc(func() litellm.KeyInfo {
		write(&state.Window{Start: jstAt(7, 1, 0), Baseline: 295, Counter: "spend"})
		return litellm.KeyInfo{Spend: 300}
	})).Get(context.Background(), false)
	if err != nil || got.Spend != 5 {
		t.Errorf("saved by another hook: spend = %v, err = %v; want 5", got.Spend, err)
	}

	// はじめから保存済みだった場合。
	got, err = windowedAt(path, now, &fakeFetcher{info: litellm.KeyInfo{Spend: 303}}).Get(context.Background(), false)
	if err != nil || got.Spend != 8 {
		t.Errorf("already saved: spend = %v, err = %v; want 8", got.Spend, err)
	}
}

// LiteLLM 側のリセットを検出したときは、保存できなくても次のフックが同じ判断をやり直せるので、
// エラーにせずカウンタ値を実効 spend にする。新しいウィンドウを始めるときはエラーにする。
func TestWindowedReadOnlyStateAfterCounterReset(t *testing.T) {
	path, write := readOnlyState(t)
	write(&state.Window{Start: jstAt(7, 1, 0), Baseline: 295, Counter: "spend"})
	for _, spend := range []float64{12, 12, 20} {
		got, err := windowedAt(path, jstAt(7, 10, 0), &fakeFetcher{info: litellm.KeyInfo{Spend: spend}}).Get(context.Background(), false)
		if err != nil || got.Spend != spend || got.Window == nil || got.Window.Baseline != 0 {
			t.Errorf("counter reset: info = %+v, err = %v; want spend %v with baseline 0", got, err, spend)
		}
	}

	total := 12.0
	for name, w := range map[string]*Windowed{
		"next window":     windowedAt(path, jstAt(8, 10, 0), &fakeFetcher{info: litellm.KeyInfo{Spend: 12}}),
		"counter changed": windowedAt(path, jstAt(7, 10, 0), &fakeFetcher{info: litellm.KeyInfo{TotalSpend: &total}}),
	} {
		if _, err := w.Get(context.Background(), false); !errors.Is(err, ErrBaselineNotSaved) {
			t.Errorf("%s: err = %v, want ErrBaselineNotSaved", name, err)
		}
	}
}
