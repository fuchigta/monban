package cli

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// 新規作成では無い .bak を案内せず、既存の更新では案内した .bak が実在する。
func TestInitReportsBackupOnlyWhenMade(t *testing.T) {
	te := newTestEnv(t)
	path := filepath.Join(te.dir, "settings.json")
	run := func(args ...string) string {
		te.stdout.Reset()
		if code := te.app.Run(context.Background(), append([]string{"init", "--settings", path}, args...)); code != 0 {
			t.Fatalf("exit %d: %s", code, te.stderr)
		}
		return te.stdout.String()
	}
	out := run()
	assertContainsAll(t, out, path+" を新規作成しました")
	assertContainsNone(t, out, ".bak")

	assertContainsAll(t, run("--statusline"), path+" を更新しました", path+".bak")
	if _, err := os.Stat(path + ".bak"); err != nil {
		t.Error(err)
	}
}

// バイナリ名に monban を含まなくても init は冪等で、--uninstall で消える。
func TestInitRenamedBinary(t *testing.T) {
	te := newTestEnv(t)
	base := t.TempDir() // テスト名のディレクトリに "monban" は入らない
	te.app.Executable = func() (string, error) { return filepath.Join(base, "gate"), nil }
	path := filepath.Join(te.dir, "settings.json")
	run := func(args ...string) string {
		if code := te.app.Run(context.Background(), append([]string{"init", "--settings", path}, args...)); code != 0 {
			t.Fatalf("exit %d: %s", code, te.stderr)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	first := run("--statusline")
	if second := run("--statusline"); second != first {
		t.Errorf("second init changed settings:\n%s", second)
	}
	if after := run("--uninstall"); strings.TrimSpace(after) != "{}" {
		t.Errorf("uninstall left entries: %s", after)
	}
	if te.stderr.Len() != 0 {
		t.Errorf("stderr = %s", te.stderr)
	}
}
