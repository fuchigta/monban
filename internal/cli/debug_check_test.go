package cli

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/fuchigta/monban/internal/litellm"
)

// MONBAN_DEBUG=1 のデバッグ出力は "monban: " 付きの 1 行ずつで、実際に起きた失敗
// （ここでは spend の取得失敗）だけを出し、"write: <nil>" のような失敗していない行を出さない。
func TestHookDebugLogOnlyReportsFailures(t *testing.T) {
	for _, event := range []string{"pre", "post"} {
		t.Run(event, func(t *testing.T) {
			te := newBudgetEnv(t, "", litellm.KeyInfo{})
			te.fetcher.err = errors.New("down")
			te.env["MONBAN_DEBUG"] = "1"
			runHook(t, te, event)
			if !strings.Contains(te.stderr.String(), "fetch failed") {
				t.Fatalf("debug log should report the fetch failure: %q", te.stderr)
			}
			for _, line := range strings.Split(strings.TrimSuffix(te.stderr.String(), "\n"), "\n") {
				if !strings.HasPrefix(line, "monban: ") {
					t.Errorf("debug line without prefix: %q", line)
				}
				if strings.Contains(line, "<nil>") {
					t.Errorf("debug log reports a non-error: %q", line)
				}
			}
		})
	}
}

func TestDebugLogDisabledByDefault(t *testing.T) {
	te := newBudgetEnv(t, "", litellm.KeyInfo{Spend: 9, MaxBudget: fp(10)})
	runHook(t, te, "post")
	if te.stderr.Len() != 0 {
		t.Errorf("stderr without MONBAN_DEBUG = %q", te.stderr)
	}
}

// 実行ファイルのパスが相対で返っても、settings.json には絶対パスで登録する。
func TestInitMakesExecutableAbsolute(t *testing.T) {
	te := newTestEnv(t)
	te.app.Executable = func() (string, error) { return filepath.Join("bin", "monban"), nil }
	settingsPath := filepath.Join(te.dir, "settings.json")
	if code := te.app.Run(context.Background(), []string{"init", "--settings", settingsPath}); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stderr)
	}
	abs, err := filepath.Abs(filepath.Join("bin", "monban"))
	if err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(settingsPath)
	if err != nil {
		t.Fatal(err)
	}
	// JSON 文字列としての表記（Windows の \ は \\ にエスケープされる）で探す。
	if want := strings.ReplaceAll(abs, `\`, `\\`); !strings.Contains(string(data), want) {
		t.Errorf("settings.json does not contain absolute exe path %q:\n%s", want, data)
	}
}

func runCheck(t *testing.T, te *testEnv) string {
	t.Helper()
	te.stdout.Reset()
	if code := te.app.Run(context.Background(), []string{"check"}); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stdout)
	}
	return te.stdout.String()
}

func assertContainsAll(t *testing.T, out string, wants ...string) {
	t.Helper()
	for _, want := range wants {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
}

func assertContainsNone(t *testing.T, out string, unwanted ...string) {
	t.Helper()
	for _, s := range unwanted {
		if strings.Contains(out, s) {
			t.Errorf("output should not contain %q:\n%s", s, out)
		}
	}
}

// check のバイパス・ガード・禁止時間帯の曜日・API キー環境変数の表示を、両方の分岐で確かめる。
func TestCheckReportsEachBranch(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n"+
		"[guard]\nrequire_env = \"MONBAN_GUARD\"\n"+
		"[[windows]]\ndays = [\"sat\"]\nstart = \"09:00\"\nend = \"18:00\"\n"+
		"[[windows]]\nstart = \"22:00\"\nend = \"23:00\"\n")
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 1}

	out := runCheck(t, te)
	assertContainsAll(t, out,
		"off なし",
		`ガード: MONBAN_GUARD="" → 無効`,
		"[sat] 09:00-18:00",
		"毎日 22:00-23:00",
		"環境変数 LITELLM_API_KEY が空です",
	)
	assertContainsNone(t, out, "off あり", "require_env 未設定", "[] 22:00", "LITELLM_API_KEY: 設定あり")

	if err := os.WriteFile(offFile(te.app.ConfigPath), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	te.env["LITELLM_API_KEY"] = "sk-test"
	out = runCheck(t, te)
	assertContainsAll(t, out, "off あり", "バイパス中", "環境変数 LITELLM_API_KEY: 設定あり")
	assertContainsNone(t, out, "off なし", "が空です")

	te.writeConfig(t, "")
	out = runCheck(t, te)
	assertContainsAll(t, out, "ガード: require_env 未設定")
	assertContainsNone(t, out, "ガード: =")
}
