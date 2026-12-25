package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/spend"
)

// フック応答の形状を経路ごとに確かめる。どの経路も exit 0 で、stdout は 1 行の JSON オブジェクトだけ。

const budgetConfig = "[litellm]\nbase_url = \"https://litellm.example.com\"\n"

// runHook は hook pre/post を実行し、終了コード 0 を確かめる。
func runHook(t *testing.T, te *testEnv, event string) {
	t.Helper()
	if code := te.app.Run(context.Background(), []string{"hook", event}); code != 0 {
		t.Fatalf("exit %d (stdout=%q stderr=%q)", code, te.stdout, te.stderr)
	}
}

// decodeHookOutput は stdout が 1 行の JSON オブジェクトで、トップレベルが hookSpecificOutput だけであることを確かめ、その中身を返す。
func decodeHookOutput(t *testing.T, stdout *bytes.Buffer) map[string]string {
	t.Helper()
	b := stdout.Bytes()
	if len(b) == 0 || b[len(b)-1] != '\n' || bytes.Count(b, []byte("\n")) != 1 {
		t.Fatalf("stdout must be exactly one JSON line: %q", b)
	}
	var top map[string]json.RawMessage
	if err := json.Unmarshal(b, &top); err != nil {
		t.Fatalf("stdout is not a JSON object: %q", b)
	}
	if len(top) != 1 || top["hookSpecificOutput"] == nil {
		t.Fatalf("top-level keys must be only hookSpecificOutput: %q", b)
	}
	var h map[string]string
	if err := json.Unmarshal(top["hookSpecificOutput"], &h); err != nil {
		t.Fatalf("hookSpecificOutput is not a string map: %q", b)
	}
	return h
}

// assertPreDeny は stdout が正式形の deny で、理由に substr を含むことを確かめる。
func assertPreDeny(t *testing.T, stdout *bytes.Buffer, substr string) {
	t.Helper()
	h := decodeHookOutput(t, stdout)
	if len(h) != 3 || h["hookEventName"] != "PreToolUse" || h["permissionDecision"] != "deny" ||
		!strings.Contains(h["permissionDecisionReason"], substr) {
		t.Errorf("want deny containing %q, got %v", substr, h)
	}
}

// assertPostContext は stdout が正式形の additionalContext 注入で、文面に substr を含むことを確かめる。
func assertPostContext(t *testing.T, stdout *bytes.Buffer, substr string) {
	t.Helper()
	h := decodeHookOutput(t, stdout)
	if len(h) != 2 || h["hookEventName"] != "PostToolUse" || !strings.Contains(h["additionalContext"], substr) {
		t.Errorf("want additionalContext containing %q, got %v", substr, h)
	}
}

// unsetUserDirs は os.UserConfigDir / os.UserCacheDir が失敗する環境にする。
func unsetUserDirs(t *testing.T) {
	t.Setenv("HOME", "")
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("XDG_CACHE_HOME", "")
	if _, err := os.UserConfigDir(); err == nil {
		t.Skip("os.UserConfigDir does not fail on this platform")
	}
	if _, err := os.UserCacheDir(); err == nil {
		t.Skip("os.UserCacheDir does not fail on this platform")
	}
}

type panicFetcher struct{}

func (panicFetcher) FetchKeyInfo(context.Context) (litellm.KeyInfo, error) { panic("boom") }

func TestHookPreConfigPathError(t *testing.T) {
	unsetUserDirs(t)
	te := newTestEnv(t)
	te.app.ConfigPath = ""
	runHook(t, te, "pre")
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
}

func TestHookPreBrokenStdin(t *testing.T) {
	for _, in := range []string{"", "not json", `{"session_id":`} {
		t.Run("no config/"+in, func(t *testing.T) {
			te := newTestEnv(t)
			te.app.Stdin = strings.NewReader(in)
			runHook(t, te, "pre")
			assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
		})
		t.Run("deny window/"+in, func(t *testing.T) {
			te := newTestEnv(t)
			te.writeConfig(t, denyWindow)
			te.app.Stdin = strings.NewReader(in)
			runHook(t, te, "pre")
			assertPreDeny(t, te.stdout, "禁止時間帯")
		})
	}
}

func sleepWindow(end string) string {
	return "[[windows]]\nstart = \"09:00\"\nend = \"" + end + "\"\non_window = \"sleep\"\n"
}

func TestHookPreWindowSleepThenNoDecision(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, sleepWindow("10:30"))
	runHook(t, te, "pre")
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	if len(te.slept) == 0 {
		t.Errorf("should have slept")
	}
}

func TestHookPreWindowSleepGivesUp(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, sleepWindow("18:00"))
	te.app.MaxWait = time.Hour
	runHook(t, te, "pre")
	assertPreDeny(t, te.stdout, "禁止時間帯 の解除を")
}

func TestHookPreWindowSleepInterrupted(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, sleepWindow("18:00"))
	te.app.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	runHook(t, te, "pre")
	assertPreDeny(t, te.stdout, "中断されました")
}

func newBudgetEnv(t *testing.T, extra string, info litellm.KeyInfo) *testEnv {
	t.Helper()
	te := newTestEnv(t)
	te.writeConfig(t, budgetConfig+"\n[budget]\n"+extra)
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = info
	return te
}

func TestHookPreBudgetHardDeny(t *testing.T) {
	te := newBudgetEnv(t, "on_hard = \"deny\"\n", litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)})
	runHook(t, te, "pre")
	assertPreDeny(t, te.stdout, "ハードリミットに達しました")
}

func TestHookPreBudgetSleepGivesUp(t *testing.T) {
	te := newBudgetEnv(t, "on_hard = \"sleep\"\n", litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)})
	te.app.MaxWait = 3 * time.Minute
	runHook(t, te, "pre")
	assertPreDeny(t, te.stdout, "予算ハードリミット の解除を")
}

func TestHookPreBudgetSleepInterrupted(t *testing.T) {
	te := newBudgetEnv(t, "on_hard = \"sleep\"\n", litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)})
	te.app.Sleep = func(context.Context, time.Duration) error { return context.Canceled }
	runHook(t, te, "pre")
	assertPreDeny(t, te.stdout, "中断されました")
}

func TestHookPreFailClosedDeny(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, budgetConfig+"\n[budget]\nfail_mode = \"closed\"\n")
	te.env["LITELLM_API_KEY"] = "sk-test"
	runHook(t, te, "pre")
	assertPreDeny(t, te.stdout, "no network in tests")
}

func TestHookPanicRecovered(t *testing.T) {
	cases := []struct {
		name, event, failMode string
		check                 func(t *testing.T, stdout *bytes.Buffer)
	}{
		{"pre fail open", "pre", "open", func(t *testing.T, b *bytes.Buffer) { assertStdoutJSON(t, b, preNoDecisionJSON) }},
		{"pre fail closed", "pre", "closed", func(t *testing.T, b *bytes.Buffer) { assertPreDeny(t, b, "内部エラー") }},
		{"post", "post", "closed", func(t *testing.T, b *bytes.Buffer) { assertStdoutJSON(t, b, postNoopJSON) }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			te.writeConfig(t, budgetConfig+"\n[budget]\nfail_mode = \""+tc.failMode+"\"\n")
			te.env["LITELLM_API_KEY"] = "sk-test"
			te.app.NewFetcher = func(string, string, time.Duration) spend.Fetcher { return panicFetcher{} }
			runHook(t, te, tc.event)
			tc.check(t, te.stdout)
			if !strings.Contains(te.stderr.String(), "panic in hook "+tc.event+": boom") {
				t.Errorf("stderr = %q", te.stderr)
			}
		})
	}
}

// state.json を書けなくても（キャッシュ・ウィンドウのベースライン・警告済みフラグ）応答の形は変わらない。
func TestHookStateUnwritable(t *testing.T) {
	setup := func(t *testing.T) *testEnv {
		te := newBudgetEnv(t, "hard_usd = 10.0\nsoft_usd = 5.0\nwindow_reset = \"00:00\"\n",
			litellm.KeyInfo{Spend: 300, TotalSpend: fp(300)})
		blocker := filepath.Join(te.dir, "blocker")
		if err := os.WriteFile(blocker, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		te.app.StatePath = filepath.Join(blocker, "state.json")
		return te
	}
	// window_reset の集計のベースラインを保存できなければ、fail_mode に従う。
	t.Run("pre, fail open", func(t *testing.T) {
		te := setup(t)
		for range 2 { // 知らせたことも記録できないので、毎回警告する
			te.stdout.Reset()
			runHook(t, te, "pre")
			assertPreWarning(t, te.stdout, "予算の上限が効いていません")
		}
	})
	t.Run("pre, fail closed", func(t *testing.T) {
		te := setup(t)
		te.writeConfig(t, budgetConfig+"\n[budget]\nhard_usd = 10.0\nwindow_reset = \"00:00\"\nfail_mode = \"closed\"\n")
		runHook(t, te, "pre")
		assertPreDeny(t, te.stdout, "集計のベースラインを state.json に保存できません")
	})
	t.Run("pre, no window_reset, fail closed", func(t *testing.T) {
		te := setup(t)
		te.writeConfig(t, budgetConfig+"\n[budget]\nhard_usd = 1000.0\nfail_mode = \"closed\"\n")
		runHook(t, te, "pre")
		assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	})
	t.Run("post soft warning", func(t *testing.T) {
		te := setup(t)
		te.writeConfig(t, budgetConfig+"\n[budget]\nhard_usd = 10.0\nsoft_usd = 5.0\n")
		te.fetcher.info = litellm.KeyInfo{Spend: 6}
		te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`)
		runHook(t, te, "post")
		assertPostContext(t, te.stdout, "ソフトリミット")
	})
}

func TestHookPostInactivePaths(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, te *testEnv)
	}{
		{"config path error", func(t *testing.T, te *testEnv) {
			unsetUserDirs(t)
			te.app.ConfigPath = ""
		}},
		{"off file", func(t *testing.T, te *testEnv) {
			te.writeConfig(t, budgetConfig)
			if err := os.WriteFile(filepath.Join(filepath.Dir(te.app.ConfigPath), "off"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
		}},
		{"guard inactive", func(t *testing.T, te *testEnv) {
			te.writeConfig(t, budgetConfig+"\n[budget]\nsoft_usd = 1.0\n\n[guard]\nrequire_env = \"MONBAN_GUARD\"\n")
			te.fetcher.err = nil // 先へ進めばソフト警告が出る状態にしておく
		}},
		{"state path error", func(t *testing.T, te *testEnv) {
			unsetUserDirs(t)
			te.writeConfig(t, budgetConfig+"\n[budget]\nsoft_usd = 1.0\n")
			te.app.StatePath = ""
			te.fetcher.err = nil // 先へ進めばソフト警告が出る状態にしておく
		}},
		{"fetch error", func(t *testing.T, te *testEnv) {
			te.writeConfig(t, budgetConfig+"\n[budget]\nsoft_usd = 1.0\n")
		}},
		{"broken stdin, no config", func(t *testing.T, te *testEnv) {
			te.app.Stdin = strings.NewReader("not json")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			te.env["LITELLM_API_KEY"] = "sk-test"
			te.fetcher.info = litellm.KeyInfo{Spend: 9}
			te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`)
			tc.setup(t, te)
			runHook(t, te, "post")
			assertStdoutJSON(t, te.stdout, postNoopJSON)
		})
	}
}

func TestHookPostBrokenStdinStillWarns(t *testing.T) {
	te := newBudgetEnv(t, "soft_usd = 5.0\n", litellm.KeyInfo{Spend: 6})
	te.app.Stdin = strings.NewReader("not json")
	runHook(t, te, "post")
	assertPostContext(t, te.stdout, "ソフトリミット")
}
