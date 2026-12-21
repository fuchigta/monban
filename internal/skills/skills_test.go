package skills

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
	"testing/fstest"
)

func newManager(t *testing.T, src fstest.MapFS) Manager {
	t.Helper()
	return Manager{Src: src, Dir: t.TempDir(), Version: "v-test"}
}

func srcV1() fstest.MapFS {
	return fstest.MapFS{
		"demo/SKILL.md":      {Data: []byte("---\nname: demo\n---\nv1\n")},
		"demo/ref/detail.md": {Data: []byte("detail v1\n")},
		"other/SKILL.md":     {Data: []byte("other\n")},
		"stray-file-at-root": {Data: []byte("not a skill\n")},
	}
}

func install(t *testing.T, m Manager, name string, force bool) Plan {
	t.Helper()
	p, err := m.PlanInstall(name, force)
	if err != nil {
		t.Fatalf("PlanInstall(%s): %v", name, err)
	}
	if err := m.Apply(p); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	return p
}

func readFile(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func summary(t *testing.T, m Manager, name string) string {
	t.Helper()
	st, err := m.Inspect(name)
	if err != nil {
		t.Fatal(err)
	}
	return st.Summary()
}

func TestNames(t *testing.T) {
	m := newManager(t, srcV1())
	names, err := m.Names()
	if err != nil || !reflect.DeepEqual(names, []string{"demo", "other"}) {
		t.Errorf("Names() = %v, %v", names, err)
	}
}

func TestInstallIsIdempotent(t *testing.T) {
	m := newManager(t, srcV1())
	if got := summary(t, m, "demo"); got != NotInstalled {
		t.Fatalf("before install: %s", got)
	}
	p := install(t, m, "demo", false)
	if !reflect.DeepEqual(p.Writes, []string{"SKILL.md", "ref/detail.md"}) || p.Manifest == nil {
		t.Errorf("first install plan = %+v", p)
	}
	if got := readFile(t, filepath.Join(m.Dir, "demo", "ref", "detail.md")); got != "detail v1\n" {
		t.Errorf("detail.md = %q", got)
	}
	if got := summary(t, m, "demo"); got != UpToDate {
		t.Errorf("after install: %s", got)
	}

	manifest := filepath.Join(m.Dir, "demo", ManifestName)
	before, _ := os.Stat(manifest)
	p = install(t, m, "demo", false)
	if !p.Empty() {
		t.Errorf("second install should be empty: %+v", p)
	}
	after, _ := os.Stat(manifest)
	if !before.ModTime().Equal(after.ModTime()) {
		t.Error("manifest should not be rewritten when nothing changed")
	}
	if _, err := os.Stat(filepath.Join(m.Dir, "other")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("installing demo must not touch other skills")
	}
}

func TestUpdateReplacesUnmodifiedAndRemovesObsolete(t *testing.T) {
	m := newManager(t, srcV1())
	install(t, m, "demo", false)

	m.Src = fstest.MapFS{
		"demo/SKILL.md": {Data: []byte("---\nname: demo\n---\nv2\n")},
		"demo/new.md":   {Data: []byte("new\n")},
	}
	st, _ := m.Inspect("demo")
	if st.Summary() != Outdated {
		t.Errorf("summary = %s, want outdated (%+v)", st.Summary(), st.Files)
	}
	want := []FileStatus{{"SKILL.md", FileOutdated}, {"new.md", FileMissing}, {"ref/detail.md", FileObsolete}}
	if !reflect.DeepEqual(st.Files, want) {
		t.Errorf("files = %+v, want %+v", st.Files, want)
	}
	p := install(t, m, "demo", false)
	if !reflect.DeepEqual(p.Writes, []string{"SKILL.md", "new.md"}) || !reflect.DeepEqual(p.Deletes, []string{"ref/detail.md"}) {
		t.Errorf("plan = %+v", p)
	}
	if _, err := os.Stat(filepath.Join(m.Dir, "demo", "ref")); !errors.Is(err, fs.ErrNotExist) {
		t.Error("emptied ref/ should be removed")
	}
	if got := summary(t, m, "demo"); got != UpToDate {
		t.Errorf("after update: %s", got)
	}
}

func TestInstallStopsOnUserEdits(t *testing.T) {
	m := newManager(t, srcV1())
	install(t, m, "demo", false)
	skill := filepath.Join(m.Dir, "demo", "SKILL.md")
	if err := os.WriteFile(skill, []byte("my edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	m.Src = fstest.MapFS{"demo/SKILL.md": {Data: []byte("v2\n")}, "demo/ref/detail.md": {Data: []byte("detail v1\n")}}
	if got := summary(t, m, "demo"); got != Modified {
		t.Errorf("summary = %s", got)
	}

	_, err := m.PlanInstall("demo", false)
	var ce *ConflictError
	if !errors.As(err, &ce) || !reflect.DeepEqual(ce.Files, []string{"SKILL.md"}) || !strings.Contains(err.Error(), "SKILL.md") {
		t.Fatalf("err = %v", err)
	}
	if got := readFile(t, skill); got != "my edit\n" {
		t.Errorf("user edit was overwritten: %q", got)
	}

	p := install(t, m, "demo", true)
	if !reflect.DeepEqual(p.Overwrites, []string{"SKILL.md"}) || readFile(t, skill) != "v2\n" {
		t.Errorf("force: plan=%+v content=%q", p, readFile(t, skill))
	}
}

func TestInstallStopsOnForeignFile(t *testing.T) {
	m := newManager(t, srcV1())
	dir := filepath.Join(m.Dir, "demo")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("someone else's skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	st, _ := m.Inspect("demo")
	if st.Managed || st.Files[0].State != FileForeign || st.Summary() != Modified {
		t.Errorf("status = %+v / %s", st, st.Summary())
	}
	var ce *ConflictError
	if _, err := m.PlanInstall("demo", false); !errors.As(err, &ce) {
		t.Fatalf("err = %v", err)
	}
	// 同梱版と同じ内容なら衝突ではなく、マニフェストを書いて管理下に入れる。
	m2 := newManager(t, srcV1())
	d2 := filepath.Join(m2.Dir, "demo")
	_ = os.MkdirAll(d2, 0o755)
	_ = os.WriteFile(filepath.Join(d2, "SKILL.md"), []byte("---\nname: demo\n---\nv1\n"), 0o644)
	p := install(t, m2, "demo", false)
	if !reflect.DeepEqual(p.Writes, []string{"ref/detail.md"}) || p.Manifest == nil {
		t.Errorf("adopt plan = %+v", p)
	}
}

func TestUpdateStopsOnEditedObsoleteFile(t *testing.T) {
	m := newManager(t, srcV1())
	install(t, m, "demo", false)
	detail := filepath.Join(m.Dir, "demo", "ref", "detail.md")
	_ = os.WriteFile(detail, []byte("my notes\n"), 0o644)
	m.Src = fstest.MapFS{"demo/SKILL.md": {Data: []byte("---\nname: demo\n---\nv1\n")}}
	var ce *ConflictError
	if _, err := m.PlanInstall("demo", false); !errors.As(err, &ce) || ce.Files[0] != "ref/detail.md" {
		t.Fatalf("err = %v", err)
	}
	install(t, m, "demo", true)
	if _, err := os.Stat(detail); !errors.Is(err, fs.ErrNotExist) {
		t.Error("force should delete the obsolete file")
	}
}

func TestUninstallRemovesOnlyOwnFiles(t *testing.T) {
	m := newManager(t, srcV1())
	install(t, m, "demo", false)
	dir := filepath.Join(m.Dir, "demo")
	mine := filepath.Join(dir, "ref", "mine.md")
	_ = os.WriteFile(mine, []byte("user file\n"), 0o644)

	p, err := m.PlanUninstall("demo", false)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(p.Deletes, []string{"SKILL.md", "ref/detail.md"}) {
		t.Errorf("deletes = %v", p.Deletes)
	}
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, mine); got != "user file\n" {
		t.Errorf("user file = %q", got)
	}
	for _, gone := range []string{"SKILL.md", "ref/detail.md", ManifestName} {
		if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(gone))); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s should be removed", gone)
		}
	}
	if got := summary(t, m, "demo"); got != NotInstalled {
		t.Errorf("after uninstall: %s", got)
	}

	// 残ったユーザーのファイルを消せば、もう一度入れて消したときにディレクトリごと消える。
	_ = os.Remove(mine)
	install(t, m, "demo", false)
	p, _ = m.PlanUninstall("demo", false)
	_ = m.Apply(p)
	if _, err := os.Stat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Error("empty skill directory should be removed")
	}
}

func TestUninstallStopsOnUserEdits(t *testing.T) {
	m := newManager(t, srcV1())
	install(t, m, "demo", false)
	skill := filepath.Join(m.Dir, "demo", "SKILL.md")
	_ = os.WriteFile(skill, []byte("edited\n"), 0o644)
	_ = os.Remove(filepath.Join(m.Dir, "demo", "ref", "detail.md"))

	var ce *ConflictError
	if _, err := m.PlanUninstall("demo", false); !errors.As(err, &ce) || !reflect.DeepEqual(ce.Files, []string{"SKILL.md"}) {
		t.Fatalf("err = %v", err)
	}
	p, err := m.PlanUninstall("demo", true)
	if err != nil || !reflect.DeepEqual(p.Deletes, []string{"SKILL.md"}) || !reflect.DeepEqual(p.Overwrites, []string{"SKILL.md"}) {
		t.Fatalf("force plan = %+v, %v", p, err)
	}
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(skill); !errors.Is(err, fs.ErrNotExist) {
		t.Error("force should remove the edited file")
	}
}

func TestUninstallIgnoresUnmanaged(t *testing.T) {
	m := newManager(t, srcV1())
	dir := filepath.Join(m.Dir, "demo")
	_ = os.MkdirAll(dir, 0o755)
	_ = os.WriteFile(filepath.Join(dir, "SKILL.md"), []byte("not ours\n"), 0o644)
	p, err := m.PlanUninstall("demo", true)
	if err != nil || !p.Empty() || p.Managed {
		t.Fatalf("plan = %+v, %v", p, err)
	}
	if err := m.Apply(p); err != nil {
		t.Fatal(err)
	}
	if got := readFile(t, filepath.Join(dir, "SKILL.md")); got != "not ours\n" {
		t.Errorf("unmanaged file touched: %q", got)
	}
}

func TestInspectErrors(t *testing.T) {
	m := newManager(t, srcV1())
	for _, name := range []string{"missing", "../demo", "demo/ref", "stray-file-at-root"} {
		if _, err := m.Inspect(name); err == nil {
			t.Errorf("Inspect(%q) should fail", name)
		}
	}
	dir := filepath.Join(m.Dir, "demo")
	_ = os.MkdirAll(dir, 0o755)
	for _, bad := range []string{`{`, `{"files":{"../escape":"x"}}`, `{"files":{".":"x"}}`, `{"files":{"` + ManifestName + `":"x"}}`} {
		_ = os.WriteFile(filepath.Join(dir, ManifestName), []byte(bad), 0o644)
		if _, err := m.Inspect("demo"); err == nil {
			t.Errorf("manifest %s should be rejected", bad)
		}
	}
	_ = os.WriteFile(filepath.Join(dir, ManifestName), []byte(`{"skill":"demo"}`), 0o644)
	st, err := m.Inspect("demo")
	if err != nil || !st.Managed {
		t.Errorf("manifest without files: %+v, %v", st, err)
	}
}

func TestPruneEmptyDirsDeepestFirst(t *testing.T) {
	root := t.TempDir()
	skill := filepath.Join(root, "s")
	if err := os.MkdirAll(filepath.Join(skill, "a", "b", "c"), 0o755); err != nil {
		t.Fatal(err)
	}
	_ = os.MkdirAll(filepath.Join(skill, "x"), 0o755)
	pruneEmptyDirs(skill, []string{"a/b/c/f.md", "x/g.md"})
	if _, err := os.Stat(skill); !errors.Is(err, fs.ErrNotExist) {
		t.Error("all emptied directories including the skill directory should be removed")
	}
	if depth(".") != 0 || depth("a") != 1 || depth("a/b") != 2 {
		t.Errorf("depth = %d %d %d", depth("."), depth("a"), depth("a/b"))
	}
}

// TestBundledSkills は同梱スキルが Claude Code のスキル形式に沿っていることを確かめる:
// SKILL.md の 1 行目が frontmatter の開始、name がディレクトリ名と一致、description があり 1536 文字以内、
// 本文は 500 行以内、本文から参照する補助ファイルが同梱されている。
func TestBundledSkills(t *testing.T) {
	src := Bundled()
	names, err := Manager{Src: src}.Names()
	if err != nil || len(names) == 0 {
		t.Fatalf("Names() = %v, %v", names, err)
	}
	link := regexp.MustCompile(`\]\(([^)#:]+\.md)\)`)
	for _, name := range names {
		data, err := fs.ReadFile(src, name+"/SKILL.md")
		if err != nil {
			t.Fatal(err)
		}
		text := string(data)
		if !strings.HasPrefix(text, "---\n") {
			t.Fatalf("%s: SKILL.md must start with frontmatter", name)
		}
		end := strings.Index(text[4:], "\n---\n")
		if end < 0 {
			t.Fatalf("%s: frontmatter is not closed", name)
		}
		fields := map[string]string{}
		for _, line := range strings.Split(text[4:4+end], "\n") {
			k, v, ok := strings.Cut(line, ": ")
			if !ok {
				t.Fatalf("%s: unexpected frontmatter line %q", name, line)
			}
			fields[k] = v
		}
		if fields["name"] != name {
			t.Errorf("%s: name = %q", name, fields["name"])
		}
		if d := fields["description"]; d == "" || len([]rune(d)) > 1536 || strings.ContainsAny(d, "\"'") {
			t.Errorf("%s: description must be non-empty, <= 1536 chars, and need no YAML quoting: %q", name, d)
		}
		if n := strings.Count(text, "\n"); n > 500 {
			t.Errorf("%s: SKILL.md has %d lines (> 500)", name, n)
		}
		for _, m := range link.FindAllStringSubmatch(text, -1) {
			if _, err := fs.Stat(src, name+"/"+m[1]); err != nil {
				t.Errorf("%s: linked file %s is not bundled", name, m[1])
			}
		}
	}
}

// TestStaleManifestIsRewritten は、ファイルが同梱版どおりでもマニフェストの記録が古ければ書き直すことを確かめる。
func TestStaleManifestIsRewritten(t *testing.T) {
	m := newManager(t, srcV1())
	install(t, m, "demo", false)
	manifest := filepath.Join(m.Dir, "demo", ManifestName)
	_ = os.WriteFile(manifest, []byte(`{"skill":"demo","files":{"SKILL.md":"0000","ref/detail.md":"0000"}}`), 0o644)
	p, err := m.PlanInstall("demo", false)
	if err != nil {
		t.Fatal(err)
	}
	if len(p.Writes) != 0 || p.Manifest == nil || p.Manifest.Files["SKILL.md"] == "0000" {
		t.Errorf("plan = %+v", p)
	}
}

func TestRemoveFile(t *testing.T) {
	dir := t.TempDir()
	if err := removeFile(filepath.Join(dir, "missing")); err != nil {
		t.Errorf("missing file: %v", err)
	}
	full := filepath.Join(dir, "full")
	_ = os.MkdirAll(filepath.Join(full, "x"), 0o755)
	if err := removeFile(full); err == nil {
		t.Error("removing a non-empty directory should report the error")
	}
}
