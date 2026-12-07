package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/spend"
)

type fakeFetcher struct {
	info litellm.KeyInfo
	err  error
}

func (f *fakeFetcher) FetchKeyInfo(context.Context) (litellm.KeyInfo, error) { return f.info, f.err }

type testEnv struct {
	app     *App
	stdout  *bytes.Buffer
	stderr  *bytes.Buffer
	env     map[string]string
	dir     string
	fetcher *fakeFetcher
	slept   []time.Duration
}

// 2026-12-07 10:00 (月) ローカル時刻固定。
var testNow = time.Date(2026, 12, 7, 10, 0, 0, 0, time.Local)

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	dir := t.TempDir()
	te := &testEnv{
		stdout:  &bytes.Buffer{},
		stderr:  &bytes.Buffer{},
		env:     map[string]string{},
		dir:     dir,
		fetcher: &fakeFetcher{err: errors.New("no network in tests")},
	}
	now := testNow
	te.app = &App{
		Stdin:  strings.NewReader(`{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash"}`),
		Stdout: te.stdout,
		Stderr: te.stderr,
		Getenv: func(k string) string { return te.env[k] },
		Now:    func() time.Time { return now },
		Sleep: func(_ context.Context, d time.Duration) error {
			te.slept = append(te.slept, d)
			now = now.Add(d)
			return nil
		},
		Executable: func() (string, error) { return filepath.Join(dir, "bin", "monban"), nil },
		HomeDir:    func() (string, error) { return filepath.Join(dir, "home"), nil },
		Getwd:      func() (string, error) { return filepath.Join(dir, "proj"), nil },
		NewFetcher: func(string, string, time.Duration) spend.Fetcher { return te.fetcher },
		ConfigPath: filepath.Join(dir, "config", "config.toml"),
		StatePath:  filepath.Join(dir, "cache", "state.json"),
		Version:    "test",
	}
	return te
}

func (te *testEnv) writeConfig(t *testing.T, toml string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(te.app.ConfigPath), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(te.app.ConfigPath, []byte(toml), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fp(v float64) *float64 { return &v }

const (
	preNoDecisionJSON = `{"hookSpecificOutput":{"hookEventName":"PreToolUse"}}` + "\n"
	postNoopJSON      = `{"hookSpecificOutput":{"hookEventName":"PostToolUse"}}` + "\n"
)

// assertStdoutJSON は stdout が非空かつ有効な JSON で、want と一致することを確かめる。
func assertStdoutJSON(t *testing.T, stdout *bytes.Buffer, want string) {
	t.Helper()
	if stdout.Len() == 0 {
		t.Fatalf("stdout is empty")
	}
	if !json.Valid(stdout.Bytes()) {
		t.Fatalf("stdout is not valid JSON: %q", stdout)
	}
	if stdout.String() != want {
		t.Errorf("stdout = %q, want %q", stdout, want)
	}
}

func TestHookPreNoConfig(t *testing.T) {
	te := newTestEnv(t)
	if code := te.app.Run(context.Background(), []string{"hook", "pre"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	if te.stderr.Len() != 0 {
		t.Errorf("stderr=%q", te.stderr)
	}
}

func TestHookPostNoConfig(t *testing.T) {
	te := newTestEnv(t)
	te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`)
	if code := te.app.Run(context.Background(), []string{"hook", "post"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	assertStdoutJSON(t, te.stdout, postNoopJSON)
	if te.stderr.Len() != 0 {
		t.Errorf("stderr=%q", te.stderr)
	}
}

func TestHookPostInactiveNoopJSON(t *testing.T) {
	cases := []struct {
		name  string
		setup func(t *testing.T, te *testEnv)
	}{
		{"bypassed by MONBAN_OFF", func(t *testing.T, te *testEnv) {
			te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n")
			te.env["MONBAN_OFF"] = "1"
		}},
		{"invalid config", func(t *testing.T, te *testEnv) {
			te.writeConfig(t, "this is not toml = = =\n")
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			te := newTestEnv(t)
			tc.setup(t, te)
			te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`)
			if code := te.app.Run(context.Background(), []string{"hook", "post"}); code != 0 {
				t.Fatalf("exit %d", code)
			}
			assertStdoutJSON(t, te.stdout, postNoopJSON)
		})
	}
}

func TestHookPreFailOpenNoDecisionJSON(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n")
	te.env["LITELLM_API_KEY"] = "sk-test"
	// fetcher はエラーを返す → 既定の fail_mode=open で許可。
	if code := te.app.Run(context.Background(), []string{"hook", "pre"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
}

func TestHookPostEmptyContextNoopJSON(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n")
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 1, MaxBudget: fp(10)}
	te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`)
	if code := te.app.Run(context.Background(), []string{"hook", "post"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	assertStdoutJSON(t, te.stdout, postNoopJSON)
}

const denyWindow = `
[[windows]]
start = "09:00"
end = "18:00"
on_window = "deny"
`

func TestHookPreWindowDenyJSON(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, denyWindow)
	if code := te.app.Run(context.Background(), []string{"hook", "pre"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	var out struct {
		HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(te.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", te.stdout)
	}
	h := out.HookSpecificOutput
	if h["hookEventName"] != "PreToolUse" || h["permissionDecision"] != "deny" || !strings.Contains(h["permissionDecisionReason"], "18:00") {
		t.Errorf("output = %v", h)
	}
}

func TestHookPreBypass(t *testing.T) {
	t.Run("env", func(t *testing.T) {
		te := newTestEnv(t)
		te.writeConfig(t, denyWindow)
		te.env["MONBAN_OFF"] = "1"
		te.app.Run(context.Background(), []string{"hook", "pre"})
		assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	})
	t.Run("off file", func(t *testing.T) {
		te := newTestEnv(t)
		te.writeConfig(t, denyWindow)
		if err := os.WriteFile(filepath.Join(filepath.Dir(te.app.ConfigPath), "off"), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		te.app.Run(context.Background(), []string{"hook", "pre"})
		assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	})
}

func TestHookPreRequireEnv(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, denyWindow+"\n[guard]\nrequire_env = \"MONBAN_GUARD\"\n")
	te.app.Run(context.Background(), []string{"hook", "pre"})
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	te.stdout.Reset()
	te.env["MONBAN_GUARD"] = "1"
	te.app.Run(context.Background(), []string{"hook", "pre"})
	if !strings.Contains(te.stdout.String(), `"deny"`) {
		t.Errorf("guard set: stdout = %q", te.stdout)
	}
}

func TestHookPreInvalidConfigFailsOpenQuietly(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[budget\n")
	if code := te.app.Run(context.Background(), []string{"hook", "pre"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	if te.stderr.Len() != 0 {
		t.Errorf("stderr=%q", te.stderr)
	}
}

func TestHookPreBudgetSleepThenAllow(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n")
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)}
	calls := 0
	te.app.NewFetcher = func(string, string, time.Duration) spend.Fetcher {
		return fetchFunc(func() (litellm.KeyInfo, error) {
			calls++
			if calls >= 3 {
				return litellm.KeyInfo{Spend: 0, MaxBudget: fp(10)}, nil
			}
			return te.fetcher.info, nil
		})
	}
	te.app.Run(context.Background(), []string{"hook", "pre"})
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	if len(te.slept) != 2 {
		t.Errorf("slept = %v", te.slept)
	}
}

type fetchFunc func() (litellm.KeyInfo, error)

func (f fetchFunc) FetchKeyInfo(context.Context) (litellm.KeyInfo, error) { return f() }

func TestHookPostWarnsOnce(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n")
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 9, MaxBudget: fp(10)}

	te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`)
	te.app.Run(context.Background(), []string{"hook", "post"})
	var out struct {
		HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(te.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", te.stdout)
	}
	if out.HookSpecificOutput["hookEventName"] != "PostToolUse" || !strings.Contains(out.HookSpecificOutput["additionalContext"], "締めに入ってください") {
		t.Errorf("output = %v", out)
	}

	te.stdout.Reset()
	te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PostToolUse"}`)
	te.app.Run(context.Background(), []string{"hook", "post"})
	// 2回目は警告を注入せず 無操作の正式形 JSON だけを返す。
	assertStdoutJSON(t, te.stdout, postNoopJSON)
}

func TestStatusline(t *testing.T) {
	te := newTestEnv(t)
	te.app.Run(context.Background(), []string{"statusline"})
	if te.stdout.String() != "\n" {
		t.Errorf("no config: %q", te.stdout)
	}

	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n")
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 3.2, MaxBudget: fp(10)}
	te.stdout.Reset()
	te.app.Run(context.Background(), []string{"statusline"})
	if te.stdout.String() != "monban $3.20/$10.00 32%\n" {
		t.Errorf("got %q", te.stdout)
	}

	te.env["MONBAN_OFF"] = "1"
	te.stdout.Reset()
	te.app.Run(context.Background(), []string{"statusline"})
	if te.stdout.String() != "monban OFF\n" {
		t.Errorf("got %q", te.stdout)
	}
}

func TestInitTwiceAndUninstall(t *testing.T) {
	te := newTestEnv(t)
	settingsPath := filepath.Join(te.dir, "settings.json")
	if err := os.WriteFile(settingsPath, []byte(`{"model":"opus"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"init", "--settings", settingsPath, "--statusline"}
	if code := te.app.Run(context.Background(), args); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stderr)
	}
	first, _ := os.ReadFile(settingsPath)
	if !strings.Contains(te.stdout.String(), "サンプル設定を作成しました") {
		t.Errorf("should create sample config: %s", te.stdout)
	}
	if _, err := os.Stat(te.app.ConfigPath); err != nil {
		t.Errorf("config not created: %v", err)
	}

	te.stdout.Reset()
	if code := te.app.Run(context.Background(), args); code != 0 {
		t.Fatalf("exit %d", code)
	}
	second, _ := os.ReadFile(settingsPath)
	if string(first) != string(second) {
		t.Errorf("second init changed settings:\n%s\n---\n%s", first, second)
	}
	if !strings.Contains(te.stdout.String(), "変更不要") || !strings.Contains(te.stdout.String(), "既存のため") {
		t.Errorf("stdout = %s", te.stdout)
	}
	exe := filepath.Join(te.dir, "bin", "monban")
	var written struct {
		Hooks map[string][]struct {
			Hooks []struct {
				Command string   `json:"command"`
				Args    []string `json:"args"`
			} `json:"hooks"`
		} `json:"hooks"`
	}
	if err := json.Unmarshal(second, &written); err != nil {
		t.Fatal(err)
	}
	for event, sub := range map[string]string{"PreToolUse": "pre", "PostToolUse": "post"} {
		groups := written.Hooks[event]
		if len(groups) != 1 || len(groups[0].Hooks) != 1 {
			t.Fatalf("%s = %+v", event, groups)
		}
		h := groups[0].Hooks[0]
		// exec form: ネイティブパスをそのまま command に、サブコマンドは args に。
		if h.Command != exe || len(h.Args) != 2 || h.Args[0] != "hook" || h.Args[1] != sub {
			t.Errorf("%s hook = %+v", event, h)
		}
	}

	if code := te.app.Run(context.Background(), []string{"init", "--settings", settingsPath, "--uninstall"}); code != 0 {
		t.Fatalf("exit %d", code)
	}
	after, _ := os.ReadFile(settingsPath)
	if strings.Contains(string(after), "monban") {
		t.Errorf("uninstall left monban: %s", after)
	}
}

func TestInitProjectDefaultPath(t *testing.T) {
	te := newTestEnv(t)
	if code := te.app.Run(context.Background(), []string{"init", "--project"}); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stderr)
	}
	if _, err := os.Stat(filepath.Join(te.dir, "proj", ".claude", "settings.json")); err != nil {
		t.Error(err)
	}
	if code := te.app.Run(context.Background(), []string{"init"}); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stderr)
	}
	if _, err := os.Stat(filepath.Join(te.dir, "home", ".claude", "settings.json")); err != nil {
		t.Error(err)
	}
	if code := te.app.Run(context.Background(), []string{"init", "--project", "--settings", "x"}); code != 2 {
		t.Errorf("conflicting flags exit = %d", code)
	}
}

func TestCheck(t *testing.T) {
	te := newTestEnv(t)
	if code := te.app.Run(context.Background(), []string{"check"}); code == 0 {
		t.Error("missing config should be non-zero")
	}

	te.writeConfig(t, "[budget]\non_hard = \"nope\"\n")
	te.stdout.Reset()
	if code := te.app.Run(context.Background(), []string{"check"}); code == 0 {
		t.Errorf("invalid config should be non-zero: %s", te.stdout)
	}

	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n"+denyWindow)
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 3, MaxBudget: fp(10)}
	te.stdout.Reset()
	if code := te.app.Run(context.Background(), []string{"check"}); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stdout)
	}
	for _, want := range []string{"spend=$3.00", "max_budget=$10.00", "禁止時間帯内", "予算内"} {
		if !strings.Contains(te.stdout.String(), want) {
			t.Errorf("check output missing %q:\n%s", want, te.stdout)
		}
	}
	if strings.Contains(te.stdout.String(), "sk-test") {
		t.Error("check must not print the API key")
	}
}

func TestVersionAndUnknown(t *testing.T) {
	for _, arg := range []string{"version", "--version"} {
		te := newTestEnv(t)
		if code := te.app.Run(context.Background(), []string{arg}); code != 0 || te.stdout.String() != "monban test\n" {
			t.Errorf("%s: code=%d out=%q", arg, code, te.stdout)
		}
	}
	te := newTestEnv(t)
	if code := te.app.Run(context.Background(), []string{"bogus"}); code != 2 {
		t.Errorf("unknown command exit = %d", code)
	}
	if code := te.app.Run(context.Background(), []string{"hook", "middle"}); code != 2 {
		t.Errorf("unknown hook exit = %d", code)
	}
}

const windowConfig = `
[litellm]
base_url = "https://litellm.example.com"
[budget]
soft_usd = 8.0
hard_usd = 10.0
on_hard = "deny"
window_reset = "00:00"
`

func TestHookPreWindowResetDenyThenAllow(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, windowConfig)
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 300, TotalSpend: fp(300)}

	// 10:00 初回: 累計 $300 がベースライン。生涯の累計では止めない。
	te.app.Run(context.Background(), []string{"hook", "pre"})
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	te.stdout.Reset()

	// 同じ日の 20:00 に累計 $312 → ウィンドウ内 $12 で deny。
	te.app.Now = func() time.Time { return time.Date(2026, 12, 7, 20, 0, 0, 0, time.Local) }
	te.fetcher.info = litellm.KeyInfo{Spend: 312, TotalSpend: fp(312)}
	te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash"}`)
	te.app.Run(context.Background(), []string{"hook", "pre"})
	var out struct {
		HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(te.stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", te.stdout)
	}
	if out.HookSpecificOutput["permissionDecision"] != "deny" || !strings.Contains(out.HookSpecificOutput["permissionDecisionReason"], "$12.00") {
		t.Errorf("output = %v", out)
	}

	// 翌日 00:00 を過ぎたら新しいウィンドウで許可。
	te.app.Now = func() time.Time { return time.Date(2026, 12, 8, 0, 0, 10, 0, time.Local) }
	te.stdout.Reset()
	te.app.Stdin = strings.NewReader(`{"session_id":"s1","hook_event_name":"PreToolUse","tool_name":"Bash"}`)
	te.app.Run(context.Background(), []string{"hook", "pre"})
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
}

func TestCheckWindowReset(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, windowConfig)
	te.env["LITELLM_API_KEY"] = "sk-test"
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 300, TotalSpend: fp(300)}
	if code := te.app.Run(context.Background(), []string{"check"}); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stdout)
	}
	for _, want := range []string{"集計ウィンドウ: 毎日 00:00", "total_spend=$300.00", "ベースライン $300.00", "次回リセット 2026-12-08 00:00", "ウィンドウ内 spend=$0.00", "予算内"} {
		if !strings.Contains(te.stdout.String(), want) {
			t.Errorf("check output missing %q:\n%s", want, te.stdout)
		}
	}

	// ratio だけで max_budget も無い: 予算ゲートなし。
	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n[budget]\nwindow_reset = \"00:00\"\n")
	te.stdout.Reset()
	if code := te.app.Run(context.Background(), []string{"check"}); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stdout)
	}
	if !strings.Contains(te.stdout.String(), "予算ゲートはありません") {
		t.Errorf("should report no gate:\n%s", te.stdout)
	}

	te.writeConfig(t, "[budget]\nwindow_reset = \"24:00\"\n")
	te.stdout.Reset()
	if code := te.app.Run(context.Background(), []string{"check"}); code == 0 || !strings.Contains(te.stdout.String(), "window_reset") {
		t.Errorf("24:00 should be rejected: code=%d\n%s", code, te.stdout)
	}
}
