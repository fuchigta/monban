package settings

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const bin = "/opt/bin/monban"

func installOpts() Options {
	return Options{Exe: bin, PreTimeout: 43200, PostTimeout: 60}
}

type parsedHook struct {
	Type    string   `json:"type"`
	Command string   `json:"command"`
	Args    []string `json:"args"`
	Timeout int      `json:"timeout"`
}

// isExecForm は h が monban の hook sub を exec form で起動するエントリかを返す。
func isExecForm(h parsedHook, sub string, timeout int) bool {
	return h.Type == "command" && h.Command == bin && len(h.Args) == 2 &&
		h.Args[0] == "hook" && h.Args[1] == sub && h.Timeout == timeout
}

type hookGroup struct {
	Matcher string       `json:"matcher"`
	Hooks   []parsedHook `json:"hooks"`
}

type parsed struct {
	Hooks      map[string][]hookGroup `json:"hooks"`
	StatusLine *struct {
		Type    string `json:"type"`
		Command string `json:"command"`
		Padding int    `json:"padding"`
	} `json:"statusLine"`
}

func parse(t *testing.T, data []byte) parsed {
	t.Helper()
	var p parsed
	if err := json.Unmarshal(data, &p); err != nil {
		t.Fatalf("invalid JSON: %v\n%s", err, data)
	}
	return p
}

func countCommand(p parsed, event, cmd string) int {
	n := 0
	for _, g := range p.Hooks[event] {
		for _, h := range g.Hooks {
			if h.Command == cmd {
				n++
			}
		}
	}
	return n
}

func TestApplyFresh(t *testing.T) {
	res, err := Apply(nil, installOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Error("should be changed")
	}
	p := parse(t, res.Data)
	pre := p.Hooks["PreToolUse"]
	if len(pre) != 1 || pre[0].Matcher != "*" || len(pre[0].Hooks) != 1 {
		t.Fatalf("PreToolUse = %+v", pre)
	}
	if !isExecForm(pre[0].Hooks[0], "pre", 43200) {
		t.Errorf("pre hook = %+v", pre[0].Hooks[0])
	}
	post := p.Hooks["PostToolUse"]
	if len(post) != 1 || !isExecForm(post[0].Hooks[0], "post", 60) {
		t.Errorf("PostToolUse = %+v", post)
	}
	if p.StatusLine != nil {
		t.Error("statusLine should not be set without --statusline")
	}
}

func TestApplyIdempotent(t *testing.T) {
	first, err := Apply([]byte(`{"model": "opus"}`), installOpts())
	if err != nil {
		t.Fatal(err)
	}
	second, err := Apply(first.Data, installOpts())
	if err != nil {
		t.Fatal(err)
	}
	if second.Changed {
		t.Errorf("second apply should not change:\n%s", second.Data)
	}
	if string(first.Data) != string(second.Data) {
		t.Errorf("output differs:\n%s\n---\n%s", first.Data, second.Data)
	}
	p := parse(t, second.Data)
	if n := countCommand(p, "PreToolUse", bin); n != 1 {
		t.Errorf("pre entries = %d", n)
	}
}

func TestApplyPreservesOtherKeysAndOrder(t *testing.T) {
	orig := `{
  "permissions": {"allow": ["Bash(ls:*)"], "deny": []},
  "env": {"FOO": "a && b <c>"},
  "hooks": {
    "PreToolUse": [
      {"matcher": "Bash", "hooks": [{"type": "command", "command": "other-tool check", "timeout": 5}]}
    ],
    "Stop": [{"hooks": [{"type": "command", "command": "notify-send done"}]}]
  },
  "model": "opus"
}`
	res, err := Apply([]byte(orig), installOpts())
	if err != nil {
		t.Fatal(err)
	}
	out := string(res.Data)
	// トップレベルのキー順序が保たれている。
	iPerm, iEnv, iHooks, iModel := strings.Index(out, `"permissions"`), strings.Index(out, `"env"`), strings.Index(out, `"hooks"`), strings.Index(out, `"model"`)
	if !(iPerm < iEnv && iEnv < iHooks && iHooks < iModel) {
		t.Errorf("key order changed:\n%s", out)
	}
	// HTML エスケープされていない。
	if !strings.Contains(out, `"a && b <c>"`) {
		t.Errorf("value should be preserved verbatim:\n%s", out)
	}

	var generic map[string]json.RawMessage
	if err := json.Unmarshal(res.Data, &generic); err != nil {
		t.Fatal(err)
	}
	var perms struct {
		Allow []string `json:"allow"`
	}
	_ = json.Unmarshal(generic["permissions"], &perms)
	if len(perms.Allow) != 1 || perms.Allow[0] != "Bash(ls:*)" {
		t.Errorf("permissions = %s", generic["permissions"])
	}

	p := parse(t, res.Data)
	pre := p.Hooks["PreToolUse"]
	if len(pre) != 2 || pre[0].Matcher != "Bash" || pre[0].Hooks[0].Command != "other-tool check" {
		t.Errorf("existing PreToolUse group should be kept first: %+v", pre)
	}
	if !isExecForm(pre[1].Hooks[0], "pre", 43200) {
		t.Errorf("monban group should be appended: %+v", pre)
	}
	if len(p.Hooks["Stop"]) != 1 {
		t.Errorf("Stop hooks should be kept: %+v", p.Hooks["Stop"])
	}
}

func TestApplyUpdatesExistingEntryInPlace(t *testing.T) {
	orig := `{"hooks": {"PreToolUse": [
  {"matcher": "*", "hooks": [{"type": "command", "command": "/old/path/monban hook pre", "timeout": 100}]},
  {"matcher": "Bash", "hooks": [{"type": "command", "command": "other"}]}
]}}`
	res, err := Apply([]byte(orig), installOpts())
	if err != nil {
		t.Fatal(err)
	}
	pre := parse(t, res.Data).Hooks["PreToolUse"]
	if len(pre) != 2 {
		t.Fatalf("PreToolUse = %+v", pre)
	}
	if !isExecForm(pre[0].Hooks[0], "pre", 43200) {
		t.Errorf("should update in place: %+v", pre[0])
	}
	if pre[1].Hooks[0].Command != "other" {
		t.Errorf("other group changed: %+v", pre[1])
	}
}

func TestApplyRemovesDuplicates(t *testing.T) {
	orig := `{"hooks": {"PreToolUse": [
  {"matcher": "*", "hooks": [{"type": "command", "command": "monban hook pre"}]},
  {"matcher": "*", "hooks": [{"type": "command", "command": "monban hook pre"}]},
  {"matcher": "Bash", "hooks": [{"type": "command", "command": "other"}, {"type": "command", "command": "monban hook pre"}]}
]}}`
	res, err := Apply([]byte(orig), installOpts())
	if err != nil {
		t.Fatal(err)
	}
	p := parse(t, res.Data)
	pre := p.Hooks["PreToolUse"]
	if len(pre) != 2 {
		t.Fatalf("PreToolUse = %+v", pre)
	}
	if !isExecForm(pre[0].Hooks[0], "pre", 43200) {
		t.Errorf("first group should be updated: %+v", pre[0])
	}
	if len(pre[1].Hooks) != 1 || pre[1].Hooks[0].Command != "other" {
		t.Errorf("monban entry should be removed from mixed group: %+v", pre[1])
	}
}

func TestApplyUninstall(t *testing.T) {
	installed, err := Apply([]byte(`{"model":"opus","hooks":{"Stop":[{"hooks":[{"type":"command","command":"x"}]}]}}`),
		Options{Exe: bin, PreTimeout: 43200, PostTimeout: 60, Statusline: true})
	if err != nil {
		t.Fatal(err)
	}
	res, err := Apply(installed.Data, Options{Uninstall: true})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Error("should be changed")
	}
	p := parse(t, res.Data)
	if _, ok := p.Hooks["PreToolUse"]; ok {
		t.Errorf("PreToolUse should be removed: %s", res.Data)
	}
	if _, ok := p.Hooks["PostToolUse"]; ok {
		t.Errorf("PostToolUse should be removed: %s", res.Data)
	}
	if len(p.Hooks["Stop"]) != 1 {
		t.Errorf("Stop should remain: %s", res.Data)
	}
	if p.StatusLine != nil {
		t.Errorf("monban statusLine should be removed: %s", res.Data)
	}
	if !strings.Contains(string(res.Data), `"model": "opus"`) {
		t.Errorf("model should remain: %s", res.Data)
	}

	again, _ := Apply(res.Data, Options{Uninstall: true})
	if again.Changed {
		t.Error("second uninstall should not change")
	}
}

func TestApplyUninstallRemovesEmptyHooks(t *testing.T) {
	installed, _ := Apply([]byte(`{"model":"opus"}`), installOpts())
	res, err := Apply(installed.Data, Options{Uninstall: true})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(res.Data), "hooks") {
		t.Errorf("empty hooks object should be removed: %s", res.Data)
	}
}

func TestApplyUninstallKeepsOtherStatusLine(t *testing.T) {
	orig := `{"statusLine":{"type":"command","command":"ccstatus"}}`
	res, err := Apply([]byte(orig), Options{Uninstall: true})
	if err != nil {
		t.Fatal(err)
	}
	if res.Changed {
		t.Errorf("should not touch other statusLine: %s", res.Data)
	}
}

func TestApplyStatusLine(t *testing.T) {
	opts := installOpts()
	opts.Statusline = true
	res, err := Apply(nil, opts)
	if err != nil {
		t.Fatal(err)
	}
	p := parse(t, res.Data)
	if p.StatusLine == nil || p.StatusLine.Type != "command" || p.StatusLine.Command != bin+" statusline" {
		t.Errorf("statusLine = %+v", p.StatusLine)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings = %v", res.Warnings)
	}
}

func TestApplyStatusLineExistingOther(t *testing.T) {
	orig := `{"statusLine":{"type":"command","command":"ccstatus","padding":1}}`
	opts := installOpts()
	opts.Statusline = true

	res, err := Apply([]byte(orig), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 1 {
		t.Errorf("want a warning, got %v", res.Warnings)
	}
	if p := parse(t, res.Data); p.StatusLine.Command != "ccstatus" {
		t.Errorf("other statusLine should be kept without --force: %+v", p.StatusLine)
	}

	opts.Force = true
	res, err = Apply([]byte(orig), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("no warning with --force: %v", res.Warnings)
	}
	p := parse(t, res.Data)
	if p.StatusLine.Command != bin+" statusline" || p.StatusLine.Padding != 0 {
		t.Errorf("--force should replace statusLine entirely: %+v", p.StatusLine)
	}
}

func TestApplyStatusLineExistingMonbanUpdated(t *testing.T) {
	orig := `{"statusLine":{"type":"command","command":"/old/monban statusline","padding":2}}`
	opts := installOpts()
	opts.Statusline = true
	res, err := Apply([]byte(orig), opts)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Warnings) != 0 {
		t.Errorf("warnings = %v", res.Warnings)
	}
	p := parse(t, res.Data)
	if p.StatusLine.Command != bin+" statusline" || p.StatusLine.Padding != 2 {
		t.Errorf("statusLine = %+v", p.StatusLine)
	}
}

func TestApplyInvalidJSON(t *testing.T) {
	for _, in := range []string{`[1,2]`, `{"a":`, `{"hooks": []}`} {
		if _, err := Apply([]byte(in), installOpts()); err == nil {
			t.Errorf("Apply(%q) should fail", in)
		}
	}
}

func TestApplyMigratesShellFormToExecForm(t *testing.T) {
	// v0.1.x までの init が書いた shell form（クォート付きパスを含む）。
	orig := `{"model": "opus", "hooks": {
  "PreToolUse": [
    {"matcher": "*", "hooks": [{"type": "command", "command": "\"/Users/a b/monban\" hook pre", "timeout": 43200}]},
    {"matcher": "Bash", "hooks": [{"type": "command", "command": "other-tool check"}]}
  ],
  "PostToolUse": [
    {"matcher": "*", "hooks": [{"type": "command", "command": "C:/Tools/monban.exe hook post", "timeout": 60, "statusMessage": "x"}]}
  ]
}}`
	res, err := Apply([]byte(orig), installOpts())
	if err != nil {
		t.Fatal(err)
	}
	if !res.Changed {
		t.Error("should be changed")
	}
	p := parse(t, res.Data)
	pre := p.Hooks["PreToolUse"]
	if len(pre) != 2 || len(pre[0].Hooks) != 1 || !isExecForm(pre[0].Hooks[0], "pre", 43200) {
		t.Fatalf("PreToolUse should be migrated in place: %+v", pre)
	}
	if pre[1].Hooks[0].Command != "other-tool check" {
		t.Errorf("other hook changed: %+v", pre[1])
	}
	post := p.Hooks["PostToolUse"]
	if len(post) != 1 || len(post[0].Hooks) != 1 || !isExecForm(post[0].Hooks[0], "post", 60) {
		t.Fatalf("PostToolUse should be migrated: %+v", post)
	}
	if strings.Contains(string(res.Data), "hook pre\"") || strings.Contains(string(res.Data), "hook post\"") {
		t.Errorf("shell form should not remain: %s", res.Data)
	}
	// monban エントリの未知のキーは保持する。
	if !strings.Contains(string(res.Data), `"statusMessage": "x"`) {
		t.Errorf("extra keys should be kept: %s", res.Data)
	}

	again, err := Apply(res.Data, installOpts())
	if err != nil {
		t.Fatal(err)
	}
	if again.Changed {
		t.Errorf("re-apply after migration should not change:\n%s", again.Data)
	}
}

func TestApplyMixedFormsDeduplicated(t *testing.T) {
	// 旧 shell form と新 exec form が混在していても 1 つにまとまる。
	orig := `{"hooks": {"PreToolUse": [
  {"matcher": "*", "hooks": [{"type": "command", "command": "/old/monban hook pre"}]},
  {"matcher": "*", "hooks": [{"type": "command", "command": "/new/monban", "args": ["hook", "pre"]}]}
]}}`
	res, err := Apply([]byte(orig), installOpts())
	if err != nil {
		t.Fatal(err)
	}
	pre := parse(t, res.Data).Hooks["PreToolUse"]
	if len(pre) != 1 || len(pre[0].Hooks) != 1 || !isExecForm(pre[0].Hooks[0], "pre", 43200) {
		t.Errorf("PreToolUse = %+v", pre)
	}
}

func TestApplyExecFormDetectionUsesArgs(t *testing.T) {
	// args が hook pre でない monban エントリは PreToolUse の monban フックとみなさない。
	orig := `{"hooks": {"PreToolUse": [
  {"matcher": "Bash", "hooks": [{"type": "command", "command": "/opt/bin/monban", "args": ["check"]}]}
]}}`
	res, err := Apply([]byte(orig), installOpts())
	if err != nil {
		t.Fatal(err)
	}
	pre := parse(t, res.Data).Hooks["PreToolUse"]
	if len(pre) != 2 || len(pre[0].Hooks[0].Args) != 1 || pre[0].Hooks[0].Args[0] != "check" || !isExecForm(pre[1].Hooks[0], "pre", 43200) {
		t.Errorf("PreToolUse = %+v", pre)
	}
}

func TestApplyUninstallBothForms(t *testing.T) {
	orig := `{"hooks": {
  "PreToolUse": [
    {"matcher": "*", "hooks": [{"type": "command", "command": "/old/monban hook pre"}]},
    {"matcher": "*", "hooks": [{"type": "command", "command": "/new/monban", "args": ["hook", "pre"]}]},
    {"matcher": "Bash", "hooks": [{"type": "command", "command": "other"}]}
  ],
  "PostToolUse": [
    {"matcher": "*", "hooks": [{"type": "command", "command": "/new/monban", "args": ["hook", "post"]}, {"type": "command", "command": "/old/monban hook post"}]}
  ]
}}`
	res, err := Apply([]byte(orig), Options{Uninstall: true})
	if err != nil {
		t.Fatal(err)
	}
	p := parse(t, res.Data)
	pre := p.Hooks["PreToolUse"]
	if len(pre) != 1 || pre[0].Hooks[0].Command != "other" {
		t.Errorf("PreToolUse = %+v", pre)
	}
	if _, ok := p.Hooks["PostToolUse"]; ok {
		t.Errorf("PostToolUse should be removed: %s", res.Data)
	}
	if strings.Contains(string(res.Data), "monban") {
		t.Errorf("uninstall left monban: %s", res.Data)
	}
}

func TestApplyExecFormKeepsNativePath(t *testing.T) {
	// exec form ではクォートもスラッシュ変換もしない。
	exe := `C:\Program Files\monban\monban.exe`
	res, err := Apply(nil, Options{Exe: exe, PreTimeout: 1, PostTimeout: 1})
	if err != nil {
		t.Fatal(err)
	}
	pre := parse(t, res.Data).Hooks["PreToolUse"]
	if len(pre) != 1 || pre[0].Hooks[0].Command != exe {
		t.Errorf("command = %+v", pre)
	}
}

func TestQuoteIfNeeded(t *testing.T) {
	if got := QuoteIfNeeded("/usr/local/bin/monban"); got != "/usr/local/bin/monban" {
		t.Errorf("got %q", got)
	}
	if got := QuoteIfNeeded("/Users/a b/monban"); got != `"/Users/a b/monban"` {
		t.Errorf("got %q", got)
	}
}

func TestInstallFileBackup(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "settings.json")
	orig := []byte(`{"model": "opus"}`)
	if err := os.WriteFile(path, orig, 0o644); err != nil {
		t.Fatal(err)
	}

	res, err := InstallFile(path, installOpts())
	if err != nil || !res.Changed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	bak, err := os.ReadFile(path + ".bak")
	if err != nil || string(bak) != string(orig) {
		t.Fatalf("backup = %q, %v", bak, err)
	}

	// 変更がなければバックアップを書き換えない。
	if err := os.Remove(path + ".bak"); err != nil {
		t.Fatal(err)
	}
	res, err = InstallFile(path, installOpts())
	if err != nil || res.Changed {
		t.Fatalf("res=%+v err=%v", res, err)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Error("no backup should be written when unchanged")
	}
}

func TestInstallFileCreatesNew(t *testing.T) {
	path := filepath.Join(t.TempDir(), ".claude", "settings.json")
	if _, err := InstallFile(path, installOpts()); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path + ".bak"); !os.IsNotExist(err) {
		t.Error("no backup for new file")
	}
}

func TestInstallFileUninstallMissing(t *testing.T) {
	path := filepath.Join(t.TempDir(), "settings.json")
	if _, err := InstallFile(path, Options{Uninstall: true}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Error("uninstall should not create a file")
	}
}
