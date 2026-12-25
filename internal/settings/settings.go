// Package settings は Claude Code の settings.json に monban のフック設定を
// 冪等に組み込む／取り除く。monban に関係ないキーは生 JSON のまま、順序も保持する。
package settings

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
)

// Options は Apply の動作指定。
type Options struct {
	// Exe は monban バイナリのネイティブな絶対パス（クォートも変換もしない）。
	// 自分のエントリを見分けるのにも使うので、Uninstall でも渡す。
	Exe         string
	PreTimeout  int
	PostTimeout int
	Statusline  bool
	Force       bool
	Uninstall   bool
}

// Result は Apply の結果。
type Result struct {
	Data    []byte
	Changed bool
	// Created は InstallFile がファイルを新規作成したか（このときバックアップは無い）。
	Created  bool
	Warnings []string
}

// commandPath は exe を shell form の statusLine コマンドとして使える形にする。
// フックは exec form（シェルを介さない）なので使わない。statusLine は
// シェル経由で実行されるため、Windows ではスラッシュ区切りにし、
// 空白を含む場合はダブルクォートで囲む。
func commandPath(exe string) string {
	if runtime.GOOS == "windows" {
		exe = filepath.ToSlash(exe)
	}
	return QuoteIfNeeded(exe)
}

// QuoteIfNeeded は空白を含むパスをダブルクォートで囲む。
func QuoteIfNeeded(p string) string {
	if strings.ContainsAny(p, " \t") {
		return `"` + p + `"`
	}
	return p
}

// isMonbanBinary は path が monban のバイナリを指すとみなせるかを判定する。パスに "monban" を含むか、
// ファイル名が今動いているバイナリ exe と同じなら真（別名にしたバイナリを置き場所ごと移しても見分けられる）。
// Windows のファイル名は大文字小文字を区別しないので、比較では無視する。
func isMonbanBinary(path, exe string) bool {
	return strings.Contains(path, "monban") ||
		exe != "" && strings.EqualFold(filepath.Base(path), filepath.Base(exe))
}

// isMonbanHook は entry が monban の hook sub の exec form エントリ
// （command が monban バイナリ、args が ["hook", sub]）かを判定する。
func isMonbanHook(entry object, sub, exe string) bool {
	if !isMonbanBinary(entry.getString("command"), exe) {
		return false
	}
	raw, ok := entry.get("args")
	if !ok {
		return false
	}
	var args []string
	return json.Unmarshal(raw, &args) == nil && len(args) == 2 && args[0] == "hook" && args[1] == sub
}

// hookEntry は monban の exec form エントリを作る。base の他のキーは後ろに残す。
func hookEntry(base object, exe, sub string, timeout int) json.RawMessage {
	entry := object{}
	entry.setValue("type", "command")
	entry.setValue("command", exe)
	entry.setValue("args", []string{"hook", sub})
	entry.setValue("timeout", timeout)
	for _, m := range base {
		switch m.Key {
		case "type", "command", "args", "timeout":
		default:
			entry = append(entry, m)
		}
	}
	return entry.raw()
}

// isMonbanStatusCommand は statusLine のコマンド cmd が monban のものかを判定する。
func isMonbanStatusCommand(cmd, exe string) bool {
	if strings.Contains(cmd, "monban") && strings.Contains(cmd, "statusline") {
		return true
	}
	bin, ok := strings.CutSuffix(cmd, " statusline")
	return ok && isMonbanBinary(strings.Trim(bin, `"`), exe)
}

// Apply は settings.json の内容 orig（nil/空なら {} とみなす）に変更を適用する。
func Apply(orig []byte, opts Options) (Result, error) {
	var res Result
	src := bytes.TrimSpace(orig)
	if len(src) == 0 {
		src = []byte("{}")
	}
	root, err := parseObject(src)
	if err != nil {
		return res, fmt.Errorf("settings.json: %w", err)
	}

	var hooks object
	if raw, ok := root.get("hooks"); ok && string(bytes.TrimSpace(raw)) != "null" {
		if hooks, err = parseObject(raw); err != nil {
			return res, fmt.Errorf("settings.json hooks: %w", err)
		}
	}

	events := []struct {
		name, sub string
		timeout   int
	}{
		{"PreToolUse", "pre", opts.PreTimeout},
		{"PostToolUse", "post", opts.PostTimeout},
	}
	for _, ev := range events {
		if err := updateEvent(&hooks, ev.name, ev.sub, ev.timeout, opts); err != nil {
			return res, fmt.Errorf("settings.json hooks.%s: %w", ev.name, err)
		}
	}
	if len(hooks) == 0 {
		root.del("hooks")
	} else {
		root.set("hooks", hooks.raw())
	}

	if err := updateStatusLine(&root, opts, &res); err != nil {
		return res, err
	}

	newCompact, err := compact(root.raw())
	if err != nil {
		return res, err
	}
	oldCompact, err := compact(src)
	if err != nil {
		return res, err
	}
	res.Changed = !bytes.Equal(newCompact, oldCompact)
	var out bytes.Buffer
	if err := json.Indent(&out, root.raw(), "", "  "); err != nil {
		return res, err
	}
	out.WriteByte('\n')
	res.Data = out.Bytes()
	return res, nil
}

func compact(b []byte) ([]byte, error) {
	var buf bytes.Buffer
	err := json.Compact(&buf, b)
	return buf.Bytes(), err
}

// updateEvent は hooks[event] の monban エントリを opts.Exe の exec form に更新する。
// opts.Uninstall なら monban エントリを取り除く。
// 既存の monban エントリが単独のグループにあればその場で更新し、重複は取り除く。
func updateEvent(hooks *object, event, sub string, timeout int, opts Options) error {
	var groups []json.RawMessage
	if raw, ok := hooks.get(event); ok && string(bytes.TrimSpace(raw)) != "null" {
		var err error
		if groups, err = parseArray(raw); err != nil {
			return err
		}
	}

	found := false
	var out []json.RawMessage
	for _, graw := range groups {
		group, err := parseObject(graw)
		if err != nil {
			// オブジェクトでないグループには触らない。
			out = append(out, graw)
			continue
		}
		hraw, ok := group.get("hooks")
		if !ok {
			out = append(out, graw)
			continue
		}
		entries, err := parseArray(hraw)
		if err != nil {
			out = append(out, graw)
			continue
		}
		var keep []json.RawMessage
		monbanCount := 0
		for _, eraw := range entries {
			entry, err := parseObject(eraw)
			if err != nil || !isMonbanHook(entry, sub, opts.Exe) {
				keep = append(keep, eraw)
				continue
			}
			monbanCount++
		}
		if monbanCount == 0 {
			out = append(out, graw)
			continue
		}
		if !opts.Uninstall && !found && len(keep) == 0 && monbanCount == 1 {
			// 単独の monban エントリ: その場で更新して位置を保つ。
			entry, _ := parseObject(entries[0])
			group.setValue("matcher", "*")
			group.set("hooks", arrayRaw([]json.RawMessage{hookEntry(entry, opts.Exe, sub, timeout)}))
			out = append(out, group.raw())
			found = true
			continue
		}
		if len(keep) == 0 {
			continue // monban だけのグループは丸ごと削除
		}
		group.set("hooks", arrayRaw(keep))
		out = append(out, group.raw())
	}

	if !opts.Uninstall && !found {
		group := object{}
		group.setValue("matcher", "*")
		group.set("hooks", arrayRaw([]json.RawMessage{hookEntry(nil, opts.Exe, sub, timeout)}))
		out = append(out, group.raw())
	}

	if len(out) == 0 {
		hooks.del(event)
	} else {
		hooks.set(event, arrayRaw(out))
	}
	return nil
}

func updateStatusLine(root *object, opts Options, res *Result) error {
	raw, exists := root.get("statusLine")
	exists = exists && string(bytes.TrimSpace(raw)) != "null"
	var current object
	isMonban := false
	if exists {
		if obj, err := parseObject(raw); err == nil {
			current = obj
			isMonban = isMonbanStatusCommand(obj.getString("command"), opts.Exe)
		}
	}

	if opts.Uninstall {
		if isMonban {
			root.del("statusLine")
		}
		return nil
	}
	if !opts.Statusline {
		return nil
	}
	if exists && !isMonban && !opts.Force {
		res.Warnings = append(res.Warnings,
			"statusLine は既に別のコマンドが設定されているため変更しませんでした（上書きするには --force）")
		return nil
	}
	sl := object{}
	if isMonban {
		sl = current // padding など他のキーは保持
	}
	sl.setValue("type", "command")
	sl.setValue("command", commandPath(opts.Exe)+" statusline")
	root.set("statusLine", sl.raw())
	return nil
}

// InstallFile は path の settings.json に Apply を適用し、変更があれば
// path+".bak" にバックアップしてから書き込む。
func InstallFile(path string, opts Options) (Result, error) {
	orig, err := os.ReadFile(path)
	existed := err == nil
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	if !existed && opts.Uninstall {
		return Result{}, nil
	}
	res, err := Apply(orig, opts)
	if err != nil {
		return res, err
	}
	if !res.Changed {
		return res, nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return res, err
	}
	perm := os.FileMode(0o644)
	if existed {
		if fi, err := os.Stat(path); err == nil {
			perm = fi.Mode().Perm()
		}
		if err := os.WriteFile(path+".bak", orig, perm); err != nil {
			return res, fmt.Errorf("backup: %w", err)
		}
	}
	if err := os.WriteFile(path, res.Data, perm); err != nil {
		return res, err
	}
	res.Created = !existed
	return res, nil
}
