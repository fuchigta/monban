package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/fuchigta/monban/internal/litellm"
)

// assertPreWarning は stdout が「判定なし + ユーザーへの警告」で、文面に substr を含むことを確かめる。
// 判定なしなので permissionDecision は含まない。
func assertPreWarning(t *testing.T, stdout *bytes.Buffer, substr string) {
	t.Helper()
	if bytes.Contains(stdout.Bytes(), []byte("permissionDecision")) {
		t.Fatalf("warning must not carry a decision: %q", stdout)
	}
	var out struct {
		SystemMessage      string            `json:"systemMessage"`
		HookSpecificOutput map[string]string `json:"hookSpecificOutput"`
	}
	if err := json.Unmarshal(stdout.Bytes(), &out); err != nil {
		t.Fatalf("stdout is not JSON: %q", stdout)
	}
	if !strings.Contains(out.SystemMessage, substr) || out.HookSpecificOutput["hookEventName"] != "PreToolUse" {
		t.Errorf("want warning containing %q, got %q", substr, stdout)
	}
}

func setSession(te *testEnv, id string) {
	te.stdout.Reset()
	te.app.Stdin = strings.NewReader(`{"session_id":"` + id + `","hook_event_name":"PreToolUse","tool_name":"Bash"}`)
}

// 不正な設定で fail_mode が closed でなければ、セッションごとに一度警告して通す。
func TestHookPreInvalidConfigWarnsOncePerSession(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, "[budget\n")
	for _, session := range []string{"s1", "s2"} {
		setSession(te, session)
		runHook(t, te, "pre")
		assertPreWarning(t, te.stdout, te.app.ConfigPath)
		setSession(te, session)
		runHook(t, te, "pre")
		assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	}
	if te.stderr.Len() != 0 {
		t.Errorf("stderr=%q", te.stderr)
	}
}

const brokenClosed = "unknown_key = 1\n[budget]\nfail_mode = \"closed\"\n"

func TestHookPreInvalidConfigClosedDenies(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, brokenClosed)
	for range 2 {
		setSession(te, "s1")
		runHook(t, te, "pre")
		assertPreDeny(t, te.stdout, "unknown keys: unknown_key")
	}
}

// 不正な設定で closed でも、バイパスと require_env は効く。
func TestHookPreInvalidConfigClosedRespectsScope(t *testing.T) {
	te := newTestEnv(t)
	te.writeConfig(t, brokenClosed+"[guard]\nrequire_env = \"MONBAN_GUARD\"\n")
	runHook(t, te, "pre")
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)

	te.env["MONBAN_GUARD"] = "1"
	setSession(te, "s1")
	runHook(t, te, "pre")
	assertPreDeny(t, te.stdout, "設定ファイル")

	te.env["MONBAN_OFF"] = "1"
	setSession(te, "s1")
	runHook(t, te, "pre")
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
}

func TestCheckInvalidConfigEffect(t *testing.T) {
	for text, want := range map[string]string{
		brokenClosed:        "ツール実行を拒否します",
		"unknown_key = 1\n": "警告だけで止めません",
	} {
		te := newTestEnv(t)
		te.writeConfig(t, text)
		if code := te.app.Run(context.Background(), []string{"check"}); code != 1 {
			t.Errorf("exit %d", code)
		}
		assertContainsAll(t, te.stdout.String(), want)
	}
}

// http:// の base_url は、pre フック（セッションごとに一度）と check で警告する。ループバックでは警告しない。
func TestPlaintextKeyWarning(t *testing.T) {
	newEnv := func(baseURL string, spend float64) *testEnv {
		te := newBudgetEnv(t, "", litellm.KeyInfo{Spend: spend, MaxBudget: fp(10)})
		te.writeConfig(t, "[litellm]\nbase_url = \""+baseURL+"\"\n[budget]\non_hard = \"deny\"\n")
		return te
	}
	const text = "暗号化されずに"

	te := newEnv("http://litellm.example.com", 1)
	runHook(t, te, "pre")
	assertPreWarning(t, te.stdout, text)
	setSession(te, "s1")
	runHook(t, te, "pre")
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	assertContainsAll(t, runCheck(t, te), text)

	te = newEnv("http://127.0.0.1:4000", 1)
	runHook(t, te, "pre")
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
	assertContainsNone(t, runCheck(t, te), text)

	// deny と重なっても、判定と警告の両方を伝える。
	te = newEnv("http://litellm.example.com", 10)
	runHook(t, te, "pre")
	if out := te.stdout.String(); !strings.Contains(out, `"deny"`) || !strings.Contains(out, text) {
		t.Errorf("want deny with warning: %s", out)
	}
}

// open で通すとき、一時的な失敗では警告せず、base_url を直すまで続く別オリジンへの転送では警告する。
func TestHookPreFailOpenWarnsOnlyOnPersistentFailure(t *testing.T) {
	te := newBudgetEnv(t, "", litellm.KeyInfo{})
	te.fetcher.err = errors.New("down")
	runHook(t, te, "pre")
	assertStdoutJSON(t, te.stdout, preNoDecisionJSON)

	te.fetcher.err = fmt.Errorf("GET /key/info: %w", litellm.ErrCrossOrigin)
	setSession(te, "s1")
	runHook(t, te, "pre")
	assertPreWarning(t, te.stdout, "予算の上限が効いていません")
}

// 警告の原因が直ったことを確かめたら記録を消し、同じセッションで再び起きたときにまた警告する。
func TestHookPreWarnsAgainAfterRecovery(t *testing.T) {
	const budget = "[budget]\non_hard = \"deny\"\n"
	const good = "[litellm]\nbase_url = \"https://litellm.example.com\"\n" + budget
	crossOrigin := fmt.Errorf("GET /key/info: %w", litellm.ErrCrossOrigin)
	for _, tt := range []struct {
		name, broken string
		err          error
		want         string
	}{
		{"config", "[budget\n", nil, "設定ファイル"},
		{"budget", good, crossOrigin, "予算の上限が効いていません"},
		{"plaintext key", "[litellm]\nbase_url = \"http://litellm.example.com\"\n" + budget, nil, "暗号化されずに"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			te := newBudgetEnv(t, "", litellm.KeyInfo{Spend: 1, MaxBudget: fp(10)})
			pre := func(config string, err error) {
				t.Helper()
				te.writeConfig(t, config)
				te.fetcher.err = err
				setSession(te, "s1")
				runHook(t, te, "pre")
			}
			const noCache = "cache_ttl_seconds = 0\n" // キャッシュが効くと取得の失敗が起きない
			broken := tt.broken + noCache
			for range 2 {
				pre(broken, tt.err)
				assertPreWarning(t, te.stdout, tt.want)
				pre(broken, tt.err)
				assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
				pre(good+noCache, nil)
				assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
			}
		})
	}
}

// 一時的な取得失敗では直ったと言えないので、予算の警告の記録を消さない。
func TestHookPreTemporaryFailureKeepsBudgetRecord(t *testing.T) {
	te := newBudgetEnv(t, "cache_ttl_seconds = 0\n", litellm.KeyInfo{})
	crossOrigin := fmt.Errorf("GET /key/info: %w", litellm.ErrCrossOrigin)
	for i, err := range []error{crossOrigin, errors.New("down"), crossOrigin} {
		te.fetcher.err = err
		setSession(te, "s1")
		runHook(t, te, "pre")
		if i == 0 {
			assertPreWarning(t, te.stdout, "予算の上限が効いていません")
		} else {
			assertStdoutJSON(t, te.stdout, preNoDecisionJSON)
		}
	}
}
