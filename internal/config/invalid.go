package config

import (
	"regexp"
	"strings"
)

// InvalidError は設定ファイルがあるのに使えないことを表す。
// 設定全体は信用できないので、止めるかどうかに要る 2 項目だけを文面から読み取っておく。
type InvalidError struct {
	Err error
	// Closed は fail_mode = "closed" 相当として扱う（ツール実行を止める）べきなら true。
	Closed bool
	// RequireEnv は読み取れた guard.require_env。読み取れなければ空（全セッションが対象）。
	RequireEnv string
}

func (e *InvalidError) Error() string { return e.Err.Error() }

func (e *InvalidError) Unwrap() error { return e.Err }

var (
	// 引用符で囲まれた値の中の # をコメントと取り違えないよう、値も合わせて探す（1 行で閉じない引用符は値とみなさない）。
	stringOrCommentRe = regexp.MustCompile(`"(?:[^"\\\n]|\\.)*"|'[^'\n]*'|#[^\n]*`)
	failModeRe        = regexp.MustCompile(`\bfail_mode\b([^\n]*)`)
	// openValueRe は fail_mode の後ろが open だけか。インラインテーブルでは、後ろに別のキーが続いてよい。
	openValueRe  = regexp.MustCompile(`^[ \t="']*open["' \t\r]*(?:[,}]|$)`)
	requireEnvRe = regexp.MustCompile(`\brequire_env["']?[ \t]*=[ \t]*["']([^"'\n]+)["']`)
)

// newInvalidError は不正な設定の文面 data から InvalidError を作る。
//
// TOML として読めないことも、キーやテーブル名の書き間違いで値が別の場所にあることもあるので、構造を見ずに
// コメントを除いた文面で判断する。次のどれかなら Closed にする:
//   - fail_mode の値が "open" と読み取れない（"closed"、"close" など）
//   - fail_mode が無く、どこかに "closed" と書いてある（キー名を間違えた場合など）
//   - 文字として読めない（UTF-16 で保存したなど）
//
// どれでもなければ、fail_mode は open（既定値を含む）。
func newInvalidError(data string, err error) *InvalidError {
	text := stringOrCommentRe.ReplaceAllStringFunc(data, func(s string) string {
		if s[0] == '#' {
			return ""
		}
		return s
	})
	e := &InvalidError{Err: err, Closed: strings.Contains(text, "\x00")}
	modes := failModeRe.FindAllStringSubmatch(text, -1)
	if len(modes) == 0 && strings.Contains(strings.ToLower(text), FailClosed) {
		e.Closed = true
	}
	for _, m := range modes {
		if !openValueRe.MatchString(m[1]) {
			e.Closed = true
		}
	}
	if m := requireEnvRe.FindStringSubmatch(text); m != nil {
		e.RequireEnv = m[1]
	}
	return e
}
