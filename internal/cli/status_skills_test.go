package cli

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/fuchigta/monban/internal/hook"
	"github.com/fuchigta/monban/internal/litellm"
)

func runStatusJSON(t *testing.T, te *testEnv) hook.Report {
	t.Helper()
	if code := te.app.Run(context.Background(), []string{"status", "--json"}); code != 0 {
		t.Fatalf("exit %d, stderr=%s", code, te.stderr)
	}
	var r hook.Report
	if err := json.Unmarshal(te.stdout.Bytes(), &r); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, te.stdout)
	}
	return r
}

func TestStatusJSONWithoutConfig(t *testing.T) {
	te := newTestEnv(t)
	r := runStatusJSON(t, te)
	if r.State != hook.StateUnconfigured || r.Config.Status != "not_found" || r.Config.Path != te.app.ConfigPath {
		t.Errorf("report = %+v", r)
	}
}

func TestStatusJSONInvalidConfig(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[budget]\non_hard = \"maybe\"\n")
	r := runStatusJSON(t, te)
	if r.State != hook.StateConfigError || !strings.Contains(r.Config.Error, "on_hard") {
		t.Errorf("report = %+v", r)
	}
}

func TestStatusJSONBudgetAndWindow(t *testing.T) {
	te := newTestEnv(t)
	// testNow は月曜 10:00。10:20 から禁止時間帯。
	te.writeConfig(t, `
[litellm]
base_url = "https://litellm.example.com"
[[windows]]
start = "10:20"
end = "12:00"
`)
	te.env["LITELLM_API_KEY"] = "k"
	reset := testNow.Add(3 * time.Hour)
	te.fetcher.err = nil
	te.fetcher.info = litellm.KeyInfo{Spend: 8.5, MaxBudget: fp(10), BudgetResetAt: &reset}
	r := runStatusJSON(t, te)
	if r.State != hook.StateBudgetNear || r.Budget.Status != hook.BudgetNear || *r.Budget.RemainingUSD != 1.5 {
		t.Errorf("budget = %+v state=%q", r.Budget, r.State)
	}
	if r.Window.Status != hook.WindowSoon || !r.Window.NextStart.Equal(testNow.Add(20*time.Minute)) {
		t.Errorf("window = %+v", r.Window)
	}
	// ソフトリミット（リセット 13:00）と迫る禁止時間帯（明け 12:00）の遅い方。
	if r.ResumeAt == nil || !r.ResumeAt.Equal(reset) {
		t.Errorf("resume_at = %v, want %v", r.ResumeAt, reset)
	}
}

func TestStatusJSONFetchesEvenWhenBypassed(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n[guard]\nrequire_env = \"MONBAN_GUARD\"\n")
	te.env["MONBAN_OFF"] = "1"
	te.fetcher.err = errors.New("down")
	r := runStatusJSON(t, te)
	if r.State != hook.StateBypassed || r.Budget.Status != hook.BudgetUnavailable || r.Budget.Error != "down" {
		t.Errorf("report = %+v / %+v", r, r.Budget)
	}

	// statusline は従来どおり、バイパス中は取得しない。
	te.stdout.Reset()
	te.fetcher.err = errors.New("must not be called")
	if code := te.app.Run(context.Background(), []string{"status"}); code != 0 || te.stdout.String() != "monban OFF\n" {
		t.Errorf("status = %q (exit %d)", te.stdout, code)
	}
}

func TestStatusArgs(t *testing.T) {
	for _, args := range [][]string{{"status", "--bogus"}, {"status", "extra"}} {
		te := newTestEnv(t)
		if code := te.app.Run(context.Background(), args); code != 2 {
			t.Errorf("%v: exit %d", args, code)
		}
	}
}

func TestStatusConfigPathError(t *testing.T) {
	unsetUserDirs(t)
	te := newTestEnv(t)
	te.app.ConfigPath = ""
	r := runStatusJSON(t, te)
	if r.State != hook.StateUnconfigured || r.Config.Status != "unavailable" {
		t.Errorf("report = %+v", r)
	}
	te.stdout.Reset()
	if code := te.app.Run(context.Background(), []string{"statusline"}); code != 0 || te.stdout.String() != "\n" {
		t.Errorf("statusline = %q", te.stdout)
	}
}

func testSkillsFS() fstest.MapFS {
	return fstest.MapFS{
		"alpha/SKILL.md": {Data: []byte("alpha v1\n")},
		"beta/SKILL.md":  {Data: []byte("beta v1\n")},
	}
}

func runSkills(t *testing.T, te *testEnv, args ...string) int {
	t.Helper()
	te.stdout.Reset()
	te.stderr.Reset()
	return te.app.Run(context.Background(), append([]string{"skills"}, args...))
}

func TestSkillsLifecycle(t *testing.T) {
	te := newTestEnv(t)
	te.app.SkillsFS = testSkillsFS()
	home := filepath.Join(te.dir, "home", ".claude", "skills")

	if code := runSkills(t, te, "update"); code != 0 || !strings.Contains(te.stdout.String(), "インストール済みのスキルはありません") {
		t.Errorf("update before install: exit %d, %s", code, te.stdout)
	}
	if code := runSkills(t, te, "install", "alpha"); code != 0 || !strings.Contains(te.stdout.String(), "alpha: "+filepath.Join(home, "alpha")+" に配置しました") {
		t.Fatalf("install: exit %d, %s%s", code, te.stdout, te.stderr)
	}
	if code := runSkills(t, te, "install", "alpha"); code != 0 || !strings.Contains(te.stdout.String(), "alpha: 最新です") {
		t.Errorf("reinstall: %s", te.stdout)
	}
	if code := runSkills(t, te, "list"); code != 0 || !strings.Contains(te.stdout.String(), "alpha: up_to_date") || !strings.Contains(te.stdout.String(), "beta: not_installed") {
		t.Errorf("list: %s", te.stdout)
	}

	// update は入れたもの（alpha）だけを対象にする。
	te.app.SkillsFS = fstest.MapFS{"alpha/SKILL.md": {Data: []byte("alpha v2\n")}, "beta/SKILL.md": {Data: []byte("beta v1\n")}}
	if code := runSkills(t, te, "update"); code != 0 || !strings.Contains(te.stdout.String(), "alpha: ") || strings.Contains(te.stdout.String(), "beta") {
		t.Errorf("update: %s", te.stdout)
	}
	if got, _ := os.ReadFile(filepath.Join(home, "alpha", "SKILL.md")); string(got) != "alpha v2\n" {
		t.Errorf("alpha = %q", got)
	}

	// 編集があると止まり、何も変えない（beta の追加も含めて）。
	_ = os.WriteFile(filepath.Join(home, "alpha", "SKILL.md"), []byte("edited\n"), 0o644)
	te.app.SkillsFS = fstest.MapFS{"alpha/SKILL.md": {Data: []byte("alpha v3\n")}, "beta/SKILL.md": {Data: []byte("beta v1\n")}}
	if code := runSkills(t, te, "install"); code != 1 || !strings.Contains(te.stderr.String(), "--force") {
		t.Errorf("install over edit: exit %d, %s", code, te.stderr)
	}
	if _, err := os.Stat(filepath.Join(home, "beta")); err == nil {
		t.Error("nothing should be written when a conflict stops the run")
	}
	if code := runSkills(t, te, "list"); code != 0 || !strings.Contains(te.stdout.String(), "SKILL.md: modified") {
		t.Errorf("list after edit: %s", te.stdout)
	}
	if code := runSkills(t, te, "install", "--force"); code != 0 || !strings.Contains(te.stderr.String(), "警告: alpha の SKILL.md") {
		t.Errorf("force install: exit %d, %s", code, te.stderr)
	}

	// uninstall はユーザーのファイルを残す。
	_ = os.WriteFile(filepath.Join(home, "beta", "notes.md"), []byte("mine\n"), 0o644)
	if code := runSkills(t, te, "uninstall"); code != 0 || !strings.Contains(te.stdout.String(), "残しています: [notes.md]") || strings.Count(te.stdout.String(), "残しています") != 1 {
		t.Errorf("uninstall: exit %d, %s", code, te.stdout)
	}
	if _, err := os.Stat(filepath.Join(home, "alpha")); err == nil {
		t.Error("alpha directory should be removed")
	}
	if code := runSkills(t, te, "uninstall", "beta"); code != 0 || !strings.Contains(te.stdout.String(), "monban が入れたものではない") {
		t.Errorf("uninstall unmanaged: %s", te.stdout)
	}
}

func TestSkillsTargetDirectories(t *testing.T) {
	te := newTestEnv(t)
	te.app.SkillsFS = testSkillsFS()
	custom := filepath.Join(te.dir, "custom")
	if code := runSkills(t, te, "install", "--dir", custom, "beta"); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stderr)
	}
	if _, err := os.Stat(filepath.Join(custom, "beta", "SKILL.md")); err != nil {
		t.Error(err)
	}
	if code := runSkills(t, te, "install", "--project", "beta"); code != 0 {
		t.Fatalf("exit %d: %s", code, te.stderr)
	}
	if _, err := os.Stat(filepath.Join(te.dir, "proj", ".claude", "skills", "beta", "SKILL.md")); err != nil {
		t.Error(err)
	}
}

func TestSkillsUsageErrors(t *testing.T) {
	tests := [][]string{
		{},
		{"bogus"},
		{"install", "--bogus"},
		{"install", "--dir", "x", "--project"},
		{"install", "no-such-skill"},
		{"update", "no-such-skill"},
	}
	for _, args := range tests {
		te := newTestEnv(t)
		te.app.SkillsFS = testSkillsFS()
		code := runSkills(t, te, args...)
		want := 2
		if len(args) == 2 && strings.HasSuffix(args[1], "no-such-skill") {
			want = 1
		}
		if code != want {
			t.Errorf("%v: exit %d, want %d (%s)", args, code, want, te.stderr)
		}
	}
	te := newTestEnv(t)
	te.app.SkillsFS = testSkillsFS()
	if code := runSkills(t, te, "list", "no-such-skill"); code != 1 {
		t.Errorf("list unknown: exit %d", code)
	}
	te.app.HomeDir = func() (string, error) { return "", errors.New("no home") }
	if code := runSkills(t, te, "list"); code != 1 || !strings.Contains(te.stderr.String(), "no home") {
		t.Errorf("home error: exit %d, %s", code, te.stderr)
	}
	te.app.Getwd = func() (string, error) { return "", errors.New("no wd") }
	if code := runSkills(t, te, "list", "--project"); code != 1 {
		t.Errorf("getwd error: exit %d", code)
	}
}

func TestSkillsDefaultUsesBundled(t *testing.T) {
	te := newTestEnv(t)
	if code := runSkills(t, te, "list"); code != 0 || !strings.Contains(te.stdout.String(), "monban: not_installed") {
		t.Errorf("list bundled: exit %d, %s", code, te.stdout)
	}
}
