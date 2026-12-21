package cli

import (
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"path/filepath"

	"github.com/fuchigta/monban/internal/skills"
)

const skillsUsage = `使い方:
  monban skills list      [--dir <path> | --project]
  monban skills install   [--dir <path> | --project] [--force] [<name>...]
  monban skills update    [--dir <path> | --project] [--force] [<name>...]
  monban skills uninstall [--dir <path> | --project] [--force] [<name>...]

  --dir      スキルを置くディレクトリ（既定は ~/.claude/skills）
  --project  ./.claude/skills を対象にする
  --force    編集されたファイル・monban が入れていないファイルも上書き・削除する
  <name>     対象のスキル（省略時: install / uninstall は同梱の全スキル、update はインストール済みのもの）
`

func (a *App) skills(args []string) int {
	if len(args) == 0 {
		fmt.Fprint(a.Stderr, skillsUsage)
		return 2
	}
	op := args[0]
	if op != "list" && op != "install" && op != "update" && op != "uninstall" {
		fmt.Fprintf(a.Stderr, "monban skills: unknown command %q\n\n%s", op, skillsUsage)
		return 2
	}
	fs := flag.NewFlagSet("skills "+op, flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	dir := fs.String("dir", "", "スキルを置くディレクトリ")
	project := fs.Bool("project", false, "./.claude/skills を対象にする")
	force := fs.Bool("force", false, "編集されたファイルも上書き・削除する")
	if err := fs.Parse(args[1:]); err != nil {
		return 2
	}
	if *dir != "" && *project {
		fmt.Fprintln(a.Stderr, "monban skills: --dir と --project は同時に指定できません")
		return 2
	}
	root, err := a.skillsDir(*dir, *project)
	if err != nil {
		fmt.Fprintf(a.Stderr, "monban skills: %v\n", err)
		return 1
	}
	src := a.SkillsFS
	if src == nil {
		src = skills.Bundled()
	}
	m := skills.Manager{Src: src, Dir: root, Version: a.Version}
	if op == "list" {
		return a.skillsList(m, fs.Args())
	}
	names, err := a.skillTargets(m, op, fs.Args())
	if err != nil {
		fmt.Fprintf(a.Stderr, "monban skills: %v\n", err)
		return 2
	}
	return a.skillsApply(m, op, names, *force)
}

func (a *App) skillsDir(dir string, project bool) (string, error) {
	if dir != "" {
		return filepath.Abs(dir)
	}
	if project {
		wd, err := a.Getwd()
		if err != nil {
			return "", err
		}
		return filepath.Join(wd, ".claude", "skills"), nil
	}
	home, err := a.HomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".claude", "skills"), nil
}

// skillTargets は操作対象のスキル名を決める。update で名前が無ければ、monban が入れたものだけ。
func (a *App) skillTargets(m skills.Manager, op string, names []string) ([]string, error) {
	if len(names) > 0 {
		return names, nil
	}
	all, err := m.Names()
	if err != nil || op != "update" {
		return all, err
	}
	var installed []string
	for _, n := range all {
		st, err := m.Inspect(n)
		if err != nil {
			return nil, err
		}
		if st.Managed {
			installed = append(installed, n)
		}
	}
	return installed, nil
}

func (a *App) skillsList(m skills.Manager, names []string) int {
	if len(names) == 0 {
		var err error
		if names, err = m.Names(); err != nil {
			fmt.Fprintf(a.Stderr, "monban skills: %v\n", err)
			return 1
		}
	}
	fmt.Fprintf(a.Stdout, "スキルの配置先: %s\n", m.Dir)
	for _, n := range names {
		st, err := m.Inspect(n)
		if err != nil {
			fmt.Fprintf(a.Stderr, "monban skills: %v\n", err)
			return 1
		}
		fmt.Fprintf(a.Stdout, "  %s: %s\n", n, st.Summary())
		for _, f := range st.Files {
			if f.State != skills.FileCurrent {
				fmt.Fprintf(a.Stdout, "    %s: %s\n", f.Path, f.State)
			}
		}
	}
	return 0
}

// skillsApply は全スキルの計画を先に作り、衝突が 1 つでもあれば何も書かずに止まる。
func (a *App) skillsApply(m skills.Manager, op string, names []string, force bool) int {
	if len(names) == 0 {
		fmt.Fprintln(a.Stdout, "インストール済みのスキルはありません（monban skills install で入れられます）")
		return 0
	}
	plans := make([]skills.Plan, 0, len(names))
	failed := false
	for _, n := range names {
		var p skills.Plan
		var err error
		if op == "uninstall" {
			p, err = m.PlanUninstall(n, force)
		} else {
			p, err = m.PlanInstall(n, force)
		}
		var conflict *skills.ConflictError
		if errors.As(err, &conflict) {
			fmt.Fprintf(a.Stderr, "monban skills %s: %v\n", op, err)
			failed = true
			continue
		}
		if err != nil {
			fmt.Fprintf(a.Stderr, "monban skills %s: %v\n", op, err)
			return 1
		}
		plans = append(plans, p)
	}
	if failed {
		fmt.Fprintln(a.Stderr, "何も変更していません。差分を確かめてから、上書き・削除してよければ --force を付けて再実行してください。")
		return 1
	}
	for _, p := range plans {
		if err := m.Apply(p); err != nil {
			fmt.Fprintf(a.Stderr, "monban skills %s: %s: %v\n", op, p.Name, err)
			return 1
		}
		a.reportPlan(op, p)
	}
	return 0
}

func (a *App) reportPlan(op string, p skills.Plan) {
	for _, f := range p.Overwrites {
		fmt.Fprintf(a.Stderr, "警告: %s の %s を --force により上書き・削除しました\n", p.Name, f)
	}
	if op != "uninstall" {
		if p.Empty() {
			fmt.Fprintf(a.Stdout, "%s: 最新です（%s）\n", p.Name, p.Dir)
			return
		}
		fmt.Fprintf(a.Stdout, "%s: %s に配置しました（書き込み %d 件、削除 %d 件）\n", p.Name, p.Dir, len(p.Writes), len(p.Deletes))
		return
	}
	if !p.Managed {
		fmt.Fprintf(a.Stdout, "%s: monban が入れたものではないため、何もしていません\n", p.Name)
		return
	}
	fmt.Fprintf(a.Stdout, "%s: %s から取り除きました\n", p.Name, p.Dir)
	if left := leftovers(p.Dir); len(left) > 0 {
		fmt.Fprintf(a.Stdout, "  monban が入れていないファイルは残しています: %v\n", left)
	}
}

// leftovers はアンインストール後のスキルディレクトリに残ったファイルを返す。
func leftovers(dir string) []string {
	var left []string
	_ = filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err == nil && !d.IsDir() {
			rel, _ := filepath.Rel(dir, p)
			left = append(left, filepath.ToSlash(rel))
		}
		return nil
	})
	return left
}
