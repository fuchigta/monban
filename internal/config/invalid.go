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
	commentRe    = regexp.MustCompile(`#[^\n]*`)
	failModeRe   = regexp.MustCompile(`\bfail_mode\b([^\n]*)`)
	requireEnvRe = regexp.MustCompile(`\brequire_env["']?[ \t]*=[ \t]*["']([^"'\n]+)["']`)
)

// newInvalidError は不正な設定の文面 data から InvalidError を作る。
//
// TOML として読めないことも、キーやテーブル名の書き間違いで値が別の場所にあることもあるので、構造を見ずに
// コメントを除いた文面で判断する。closed の意図が少しでも読み取れれば Closed にする:
//   - "closed" と書いてある（fail_mode のキー名を間違えた場合も含む）
//   - fail_mode の値が "open" と読み取れない（"close" など）
//   - 文字として読めない（UTF-16 で保存したなど）
//
// どれでもなければ、fail_mode は open（既定値を含む）。
func newInvalidError(data string, err error) *InvalidError {
	text := commentRe.ReplaceAllString(data, "")
	e := &InvalidError{
		Err:    err,
		Closed: strings.Contains(text, "\x00") || strings.Contains(strings.ToLower(text), FailClosed),
	}
	for _, m := range failModeRe.FindAllStringSubmatch(text, -1) {
		if strings.Trim(m[1], " \t\r=\"',}") != FailOpen {
			e.Closed = true
		}
	}
	if m := requireEnvRe.FindStringSubmatch(text); m != nil {
		e.RequireEnv = m[1]
	}
	return e
}
