package state

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
)

func TestDefaultPath(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	t.Setenv("LocalAppData", dir)
	t.Setenv("HOME", dir)
	cacheDir, err := os.UserCacheDir()
	if err != nil {
		t.Skipf("UserCacheDir: %v", err)
	}
	got, err := DefaultPath()
	if err != nil {
		t.Fatal(err)
	}
	if want := filepath.Join(cacheDir, "monban", "state.json"); got != want {
		t.Errorf("DefaultPath = %q, want %q", got, want)
	}
}

func TestDefaultPathUserCacheDirError(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", "")
	t.Setenv("LocalAppData", "")
	t.Setenv("HOME", "")
	t.Setenv("home", "")
	if _, err := os.UserCacheDir(); err == nil {
		t.Skip("UserCacheDir does not fail on this platform")
	}
	if got, err := DefaultPath(); err == nil {
		t.Errorf("DefaultPath = %q, want error", got)
	}
}

// Update はディレクトリを作って書き込み、Load で読み戻せる。一時ファイルは残さない。
func TestUpdateAndLoadRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "nested", "monban")
	s := Store{Path: filepath.Join(dir, "state.json")}
	fetched := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)

	if err := s.Update(func(st *State) {
		st.Budget = &BudgetCache{Key: "k1", FetchedAt: fetched, KeyInfo: litellm.KeyInfo{Spend: 2.5}}
		st.Warned = map[string]time.Time{"s1": fetched}
	}); err != nil {
		t.Fatal(err)
	}
	// Update は直前の内容を読み直してから変更する。
	if err := s.Update(func(st *State) {
		st.Windows = map[string]*Window{"k1": {Start: fetched, Baseline: 100, Counter: "total_spend"}}
	}); err != nil {
		t.Fatal(err)
	}

	got := s.Load()
	if got.Budget == nil || got.Budget.Key != "k1" || !got.Budget.FetchedAt.Equal(fetched) || got.Budget.Spend != 2.5 {
		t.Errorf("Budget = %+v", got.Budget)
	}
	if w, ok := got.Warned["s1"]; !ok || !w.Equal(fetched) {
		t.Errorf("Warned = %v", got.Warned)
	}
	if w := got.Windows["k1"]; w == nil || w.Baseline != 100 || w.Counter != "total_spend" {
		t.Errorf("Windows = %v", got.Windows)
	}

	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "state.json" {
		names := make([]string, 0, len(entries))
		for _, e := range entries {
			names = append(names, e.Name())
		}
		t.Errorf("files in state dir = %v, want only state.json", names)
	}
}

func TestLoadMissingOrBrokenIsEmpty(t *testing.T) {
	dir := t.TempDir()
	if got := (Store{Path: filepath.Join(dir, "missing.json")}).Load(); got.Budget != nil || got.Windows != nil || got.Warned != nil {
		t.Errorf("missing file: %+v", got)
	}
	broken := filepath.Join(dir, "broken.json")
	if err := os.WriteFile(broken, []byte(`{"warned": {"s1": "2026-12-07T12:00:00Z"}, "budget": `), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := (Store{Path: broken}).Load(); got.Budget != nil || got.Windows != nil || got.Warned != nil {
		t.Errorf("broken file: %+v", got)
	}
}

func TestUpdateErrors(t *testing.T) {
	if err := (Store{}).Update(func(*State) {}); err == nil {
		t.Error("empty path should fail")
	}

	// 親ディレクトリの位置にファイルがあると MkdirAll が失敗する。
	dir := t.TempDir()
	blocker := filepath.Join(dir, "file")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := (Store{Path: filepath.Join(blocker, "sub", "state.json")}).Update(func(*State) {}); err == nil {
		t.Error("unreachable directory should fail")
	}

	// 書き込み先がディレクトリだと Rename が失敗し、一時ファイルは片付ける。
	target := filepath.Join(dir, "state.json")
	if err := os.MkdirAll(filepath.Join(target, "child"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := (Store{Path: target}).Update(func(*State) {}); err == nil {
		t.Error("rename onto a directory should fail")
	}
	matches, err := filepath.Glob(filepath.Join(dir, ".state-*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(matches) != 0 {
		t.Errorf("temp files left behind: %v", matches)
	}
}
