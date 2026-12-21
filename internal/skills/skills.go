// Package skills はバイナリに同梱したエージェント用スキル（Claude Code の SKILL.md 形式）を
// スキルディレクトリ（既定は ~/.claude/skills）へ配置・更新・削除する。
//
// 配置したスキルのディレクトリには、入れたファイルとその sha256 を記録したマニフェスト
// （ManifestName）を置く。これにより次を区別する:
//   - 同梱版と同じ内容: 何もしない
//   - 前回入れた内容のまま（同梱版が新しい）: 更新してよい
//   - 前回入れた内容から変わっている（ユーザーが編集した）・monban が入れていない: 衝突として止まる
//
// 削除はマニフェストに記録したファイルだけを対象にし、ユーザーが足したファイルには触れない。
package skills

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
)

//go:embed all:bundled
var bundled embed.FS

// Bundled は同梱スキルの FS を返す。直下の各ディレクトリが 1 つのスキル。
func Bundled() fs.FS {
	sub, err := fs.Sub(bundled, "bundled")
	if err != nil {
		panic(err) // embed したディレクトリ名は固定なので起きない
	}
	return sub
}

// ManifestName は配置したスキルのディレクトリに置くマニフェストのファイル名。
const ManifestName = ".monban-manifest.json"

// Manifest は monban が配置したファイルの記録。
type Manifest struct {
	Skill string `json:"skill"`
	// Version は配置した monban のバージョン（参考情報。判定には使わない）。
	Version string `json:"monban_version"`
	// Files はスキルディレクトリからの相対パス（/ 区切り）→ 配置した内容の sha256。
	Files map[string]string `json:"files"`
}

// Manager はスキルの配置先と同梱元をまとめたもの。
type Manager struct {
	// Src は同梱スキルの FS（Bundled()）。テストでは fstest.MapFS に差し替える。
	Src fs.FS
	// Dir はスキルを置くディレクトリ（例: ~/.claude/skills）。
	Dir string
	// Version はマニフェストに記録する monban のバージョン。
	Version string
}

// Names は同梱スキルの名前を返す。
func (m Manager) Names() ([]string, error) {
	entries, err := fs.ReadDir(m.Src, ".")
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if e.IsDir() {
			names = append(names, e.Name())
		}
	}
	return names, nil
}

// ファイルの状態。
const (
	FileMissing    = "missing"  // 同梱されていて、配置先に無い
	FileCurrent    = "current"  // 配置先が同梱版と同じ
	FileOutdated   = "outdated" // 配置先は前回入れた内容のまま、同梱版が新しい
	FileModified   = "modified" // 前回入れた内容から変わっている（ユーザーが編集した）
	FileForeign    = "foreign"  // monban が入れていないファイルが同じ場所にあり、内容が違う
	FileObsolete   = "obsolete" // 前回入れたが同梱されなくなった（内容は入れたまま）
	FileObsoleteMd = "obsolete_modified"
	FileGone       = "gone" // 前回入れたが配置先から消えている
)

// FileStatus は 1 ファイルの状態。
type FileStatus struct {
	Path  string // スキルディレクトリからの相対パス（/ 区切り）
	State string
}

// conflict はユーザーの変更を上書き・削除することになる状態か。
func (f FileStatus) conflict() bool {
	return f.State == FileModified || f.State == FileForeign || f.State == FileObsoleteMd
}

// Status は 1 つのスキルの配置状態。
type Status struct {
	Name string
	Dir  string
	// Managed はマニフェストがある（monban が入れた）。
	Managed bool
	Files   []FileStatus

	bundled  map[string][]byte
	manifest *Manifest
}

// 集約した状態（Summary の値）。
const (
	NotInstalled = "not_installed"
	UpToDate     = "up_to_date"
	Outdated     = "outdated"
	Modified     = "modified"
)

// Summary はスキル全体の状態を 1 語で返す。衝突があれば modified、更新があれば outdated。
func (s Status) Summary() string {
	if !s.Managed && s.allIn(FileMissing) {
		return NotInstalled
	}
	outdated := !s.Managed
	for _, f := range s.Files {
		if f.conflict() {
			return Modified
		}
		if f.State != FileCurrent && f.State != FileGone {
			outdated = true
		}
	}
	if outdated {
		return Outdated
	}
	return UpToDate
}

func (s Status) allIn(state string) bool {
	for _, f := range s.Files {
		if f.State != state {
			return false
		}
	}
	return true
}

// Conflicts は衝突しているファイルの相対パスを返す。
func (s Status) Conflicts() []string {
	var r []string
	for _, f := range s.Files {
		if f.conflict() {
			r = append(r, f.Path)
		}
	}
	return r
}

// Inspect はスキル name の配置状態を調べる。name が同梱されていなければエラー。
func (m Manager) Inspect(name string) (Status, error) {
	st := Status{Name: name, Dir: filepath.Join(m.Dir, name)}
	files, err := m.bundledFiles(name)
	if err != nil {
		return st, err
	}
	st.bundled = files
	man, err := readManifest(st.Dir)
	if err != nil {
		return st, err
	}
	st.manifest, st.Managed = man, man != nil
	recorded := map[string]string{}
	if man != nil {
		recorded = man.Files
	}
	for _, p := range unionKeys(files, recorded) {
		state, err := fileState(st.Dir, p, files[p], recorded[p])
		if err != nil {
			return st, err
		}
		st.Files = append(st.Files, FileStatus{Path: p, State: state})
	}
	return st, nil
}

// fileState は 1 ファイルの状態を決める。content は同梱版（同梱されていなければ nil）、recorded は
// マニフェストに記録した sha256（記録が無ければ空）。
func fileState(dir, rel string, content []byte, recorded string) (string, error) {
	data, err := os.ReadFile(filepath.Join(dir, filepath.FromSlash(rel)))
	if errors.Is(err, fs.ErrNotExist) {
		if content == nil {
			return FileGone, nil
		}
		return FileMissing, nil
	}
	if err != nil {
		return "", err
	}
	disk := hash(data)
	if content == nil {
		if disk == recorded {
			return FileObsolete, nil
		}
		return FileObsoleteMd, nil
	}
	if disk == hash(content) {
		return FileCurrent, nil
	}
	if recorded == "" {
		return FileForeign, nil
	}
	if disk == recorded {
		return FileOutdated, nil
	}
	return FileModified, nil
}

// ConflictError は衝突があって操作を止めたことを表す。
type ConflictError struct {
	Skill string
	Files []string
}

func (e *ConflictError) Error() string {
	return fmt.Sprintf("%s: 編集された（または monban が入れていない）ファイルがあります: %s", e.Skill, strings.Join(e.Files, ", "))
}

// Plan は 1 つのスキルに対する変更の計画。
type Plan struct {
	Status
	Uninstall bool
	Writes    []string // 書き込む相対パス
	Deletes   []string // 削除する相対パス
	// Overwrites は force により上書き・削除する衝突ファイル。
	Overwrites []string
	// Manifest は書き込むマニフェスト（Uninstall なら nil で、マニフェストを消す）。
	Manifest *Manifest
}

// Empty は何も変更しない計画か。
func (p Plan) Empty() bool {
	return len(p.Writes) == 0 && len(p.Deletes) == 0 && !p.Uninstall && p.Manifest == nil
}

// PlanInstall はスキルを同梱版に揃える計画を作る。既に揃っていれば空の計画。
// 衝突があれば、force でない限り *ConflictError を返す。
func (m Manager) PlanInstall(name string, force bool) (Plan, error) {
	st, err := m.Inspect(name)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Status: st}
	if c := st.Conflicts(); len(c) > 0 {
		if !force {
			return p, &ConflictError{Skill: name, Files: c}
		}
		p.Overwrites = c
	}
	for _, f := range st.Files {
		switch f.State {
		case FileMissing, FileOutdated, FileModified, FileForeign:
			p.Writes = append(p.Writes, f.Path)
		case FileObsolete, FileObsoleteMd:
			p.Deletes = append(p.Deletes, f.Path)
		}
	}
	want := Manifest{Skill: name, Version: m.Version, Files: map[string]string{}}
	for rel, content := range st.bundled {
		want.Files[rel] = hash(content)
	}
	if len(p.Writes) > 0 || len(p.Deletes) > 0 || st.manifest == nil || !sameFiles(st.manifest.Files, want.Files) {
		p.Manifest = &want
	}
	return p, nil
}

// PlanUninstall はマニフェストに記録したファイルを消す計画を作る。monban が入れていなければ空の計画。
// 記録した内容から変わっているファイルがあれば、force でない限り *ConflictError を返す。
func (m Manager) PlanUninstall(name string, force bool) (Plan, error) {
	st, err := m.Inspect(name)
	if err != nil {
		return Plan{}, err
	}
	p := Plan{Status: st}
	if !st.Managed {
		return p, nil
	}
	p.Uninstall = true
	var conflicts []string
	for _, f := range st.Files {
		_, recorded := st.manifest.Files[f.Path]
		if !recorded || f.State == FileGone || f.State == FileMissing {
			continue
		}
		if f.State == FileModified || f.State == FileObsoleteMd {
			conflicts = append(conflicts, f.Path)
		}
		p.Deletes = append(p.Deletes, f.Path)
	}
	if len(conflicts) > 0 && !force {
		return p, &ConflictError{Skill: name, Files: conflicts}
	}
	p.Overwrites = conflicts
	return p, nil
}

// Apply は計画を実行する。
func (m Manager) Apply(p Plan) error {
	for _, rel := range p.Writes {
		dst := filepath.Join(p.Dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return err
		}
		if err := os.WriteFile(dst, p.bundled[rel], 0o644); err != nil {
			return err
		}
	}
	for _, rel := range p.Deletes {
		if err := removeFile(filepath.Join(p.Dir, filepath.FromSlash(rel))); err != nil {
			return err
		}
	}
	if p.Uninstall {
		if err := removeFile(filepath.Join(p.Dir, ManifestName)); err != nil {
			return err
		}
	}
	pruneEmptyDirs(p.Dir, p.Deletes)
	if p.Uninstall {
		return nil
	}
	if p.Manifest == nil {
		return nil
	}
	data, err := json.MarshalIndent(p.Manifest, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(p.Dir, 0o755); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(p.Dir, ManifestName), append(data, '\n'), 0o644)
}

func removeFile(p string) error {
	if err := os.Remove(p); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

// pruneEmptyDirs は削除したファイルのあったディレクトリを、空なら深い順に消す（スキルのディレクトリ自身も含む。
// 更新では SKILL.md とマニフェストが残るので消えない）。空でなければ（ユーザーが置いたファイルがあれば）残す。
func pruneEmptyDirs(skillDir string, deleted []string) {
	dirs := map[string]bool{".": true}
	for _, rel := range deleted {
		for d := path.Dir(rel); d != "."; d = path.Dir(d) {
			dirs[d] = true
		}
	}
	list := make([]string, 0, len(dirs))
	for d := range dirs {
		list = append(list, d)
	}
	// 深いディレクトリから消す（スキルのディレクトリ自身 "." は最後）。
	sort.Slice(list, func(i, j int) bool { return depth(list[i]) > depth(list[j]) })
	for _, d := range list {
		_ = os.Remove(filepath.Join(skillDir, filepath.FromSlash(d)))
	}
}

// depth はスキルディレクトリからの深さ。"." が 0、"a" が 1、"a/b" が 2。
func depth(rel string) int {
	if rel == "." {
		return 0
	}
	return strings.Count(rel, "/") + 1
}

func (m Manager) bundledFiles(name string) (map[string][]byte, error) {
	if !fs.ValidPath(name) || strings.Contains(name, "/") {
		return nil, fmt.Errorf("invalid skill name %q", name)
	}
	if fi, err := fs.Stat(m.Src, name); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("unknown skill %q", name)
	}
	files := map[string][]byte{}
	err := fs.WalkDir(m.Src, name, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := fs.ReadFile(m.Src, p)
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(p, name+"/")] = data
		return nil
	})
	return files, err
}

// readManifest はマニフェストを読む。無ければ nil。記録されたパスは検証し、スキルの外を指すものは拒否する。
func readManifest(dir string) (*Manifest, error) {
	data, err := os.ReadFile(filepath.Join(dir, ManifestName))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var man Manifest
	if err := json.Unmarshal(data, &man); err != nil {
		return nil, fmt.Errorf("%s: %w", filepath.Join(dir, ManifestName), err)
	}
	for rel := range man.Files {
		if !fs.ValidPath(rel) || rel == "." || rel == ManifestName {
			return nil, fmt.Errorf("%s: invalid path %q", filepath.Join(dir, ManifestName), rel)
		}
	}
	if man.Files == nil {
		man.Files = map[string]string{}
	}
	return &man, nil
}

func hash(data []byte) string {
	sum := sha256.Sum256(data)
	return hex.EncodeToString(sum[:])
}

func unionKeys(a map[string][]byte, b map[string]string) []string {
	set := map[string]bool{}
	for k := range a {
		set[k] = true
	}
	for k := range b {
		set[k] = true
	}
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func sameFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}
