package config

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func loadText(t *testing.T, text string) error {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err := Load(path)
	return err
}

func TestLoadInvalidError(t *testing.T) {
	const bad = "unknown_key = 1\n" // TOML としては正しいが不正な設定
	for _, tt := range []struct {
		name, text string
		closed     bool
		requireEnv string
	}{
		{"default is open", bad, false, ""},
		{"explicit open", bad + "[budget]\nfail_mode = \"open\"  # open | closed\n", false, ""},
		{"open, CRLF", bad + "[budget]\r\nfail_mode = \"open\"\r\n", false, ""},
		{"open, inline table", bad + "budget = { fail_mode = 'open' }\n", false, ""},
		{"closed", bad + "[budget]\nfail_mode = \"closed\"\n", true, ""},
		{"closed in comment only", bad + "# fail_mode = \"closed\"\n", false, ""},
		{"closed, syntax error elsewhere", "[budget\nfail_mode = \"closed\"\n", true, ""},
		{"open, syntax error elsewhere", "[budget\nfail_mode = \"open\"\n", false, ""},
		{"closed, missing quote", "[budget]\nfail_mode = \"closed\n", true, ""},
		{"closed, misspelled table", "[budgets]\nfail_mode = \"closed\"\n", true, ""},
		{"closed, misspelled key", "[budget]\nfailmode = \"closed\"\n", true, ""},
		{"misspelled value", "[budget]\nfail_mode = \"close\"\n", true, ""},
		{"wrong case", "[budget]\nfail_mode = \"Closed\"\n", true, ""},
		{"last value wins over an earlier open", "[budget]\nfail_mode = \"open\"\nfail_mode = \"x\"\n", true, ""},
		{"open with closed in another value", bad + "[litellm]\napi_key_env = \"CLOSED_KEY\"\n[budget]\nfail_mode = \"open\"\n", false, ""},
		{"open, inline table with a following key", bad + "budget = { fail_mode = \"open\", on_hard = \"deny\" }\n", false, ""},
		{"open followed by garbage", "[budget]\nfail_mode = \"open\" x\n", true, ""},
		{"open as a prefix", "[budget]\nfail_mode = \"opened\"\n", true, ""},
		{"closed after # in a string", bad + "budget = { window_reset = \"#\", fail_mode = \"closed\" }\n", true, ""},
		{"closed after # in a literal string", bad + "budget = { window_reset = '#', fail_mode = 'closed' }\n", true, ""},
		{"closed after # behind an escaped quote", bad + "budget = { window_reset = \"\\\"#\", fail_mode = \"closed\" }\n", true, ""},
		{"comment after a missing quote", "[budget]\nfail_mode = \"open  # open | closed\n", false, ""},
		{"quotes in a comment", bad + "# don't\n[budget]\nfail_mode = \"open\"  # \"closed\"\n", false, ""},
		{"UTF-16", "\xff\xfe[\x00b\x00u\x00d\x00g\x00e\x00t\x00]\x00", true, ""},
		{"require_env", bad + "[guard]\nrequire_env = \"MONBAN_GUARD\"\n", false, "MONBAN_GUARD"},
		{"require_env, syntax error", "[guard\nrequire_env='MONBAN_GUARD'\n", false, "MONBAN_GUARD"},
		{"require_env in comment", bad + "# require_env = \"MONBAN_GUARD\"\n", false, ""},
		{"require_env with #", bad + "[guard]\nrequire_env = \"A#B\"\n", false, "A#B"},
		{"require_env empty", bad + "[guard]\nrequire_env = \"\"\n", false, ""},
	} {
		t.Run(tt.name, func(t *testing.T) {
			var ie *InvalidError
			if err := loadText(t, tt.text); !errors.As(err, &ie) {
				t.Fatalf("err = %v, want *InvalidError", err)
			}
			if ie.Closed != tt.closed || ie.RequireEnv != tt.requireEnv {
				t.Errorf("Closed = %v, RequireEnv = %q; want %v, %q", ie.Closed, ie.RequireEnv, tt.closed, tt.requireEnv)
			}
			if ie.Error() != ie.Err.Error() || !errors.Is(ie, ie.Err) {
				t.Errorf("InvalidError should expose the cause: %v", ie)
			}
		})
	}
}

// ファイルがあるのに読めない（ここではディレクトリ）なら、中身が分からないので closed とみなす。
func TestLoadUnreadableIsClosed(t *testing.T) {
	_, err := Load(t.TempDir())
	var ie *InvalidError
	if !errors.As(err, &ie) || !ie.Closed {
		t.Errorf("err = %#v, want closed InvalidError", err)
	}
}

func TestPlaintextKey(t *testing.T) {
	for baseURL, want := range map[string]bool{
		"":                             false,
		"https://litellm.example.com":  false,
		"http://litellm.example.com":   true,
		"HTTP://litellm.example.com":   true,
		"http://192.168.0.10:4000":     true,
		"http://localhost.example.com": true,
		"http://localhost:4000":        false,
		"http://LOCALHOST":             false,
		"http://127.0.0.1:4000":        false,
		"http://127.1.2.3":             false,
		"http://[::1]:4000":            false,
		"http://%zz":                   false,
	} {
		if got := (LiteLLM{BaseURL: baseURL}).PlaintextKey(); got != want {
			t.Errorf("PlaintextKey(%q) = %v, want %v", baseURL, got, want)
		}
	}
}
