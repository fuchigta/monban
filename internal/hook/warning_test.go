package hook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/spend"
	"github.com/fuchigta/monban/internal/state"
)

// 予算を確認できないとき、closed は止め、open は通す。open で警告するのは、直すまで続く失敗だけ。
func TestPreSourceErrorWarning(t *testing.T) {
	for _, tt := range []struct {
		name string
		err  error
		warn bool
	}{
		{"temporary", errors.New("down"), false},
		{"baseline not saved", fmt.Errorf("%w: read-only", spend.ErrBaselineNotSaved), true},
		{"cross origin", fmt.Errorf("GET: %w", litellm.ErrCrossOrigin), true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			for _, mode := range []string{"open", "closed"} {
				cfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"\n[budget]\nfail_mode = \""+mode+"\"")
				d := newPre(cfg, &fakeClock{now: monday10}, &fakeSource{err: tt.err}).Run(context.Background())
				if d.Allow != (mode == "open") {
					t.Errorf("%s: decision = %+v", mode, d)
				}
				if got, want := d.Warning != "", tt.warn && mode == "open"; got != want {
					t.Errorf("%s: warning = %q, want present %v", mode, d.Warning, want)
				}
			}
		})
	}
}

// 警告は systemMessage に入れ、判定の部分は警告が無いときと同じにする。
func TestWriteDecisionWarning(t *testing.T) {
	allow, deny := Allow(), Deny("理由")
	allow.Warning, deny.Warning = "注意", "注意"
	for _, tt := range []struct {
		d    Decision
		want string
	}{
		{allow, `{"systemMessage":"注意","hookSpecificOutput":{"hookEventName":"PreToolUse"}}`},
		{deny, `{"systemMessage":"注意","hookSpecificOutput":{"hookEventName":"PreToolUse","permissionDecision":"deny","permissionDecisionReason":"理由"}}`},
	} {
		var buf bytes.Buffer
		if err := WriteDecision(&buf, tt.d); err != nil {
			t.Fatal(err)
		}
		if buf.String() != tt.want+"\n" {
			t.Errorf("got  %swant %s", &buf, tt.want)
		}
	}
}

func TestFirstAnnounce(t *testing.T) {
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	now := time.Now()
	for i, want := range []bool{true, false} {
		if got := FirstAnnounce(store, "s1", "config", now); got != want {
			t.Errorf("call %d = %v, want %v", i, got, want)
		}
	}
	if !FirstAnnounce(store, "s2", "config", now) || !FirstAnnounce(store, "s1", "other", now) {
		t.Error("other sessions and topics should be announced separately")
	}
	unwritable := state.Store{}
	if !FirstAnnounce(unwritable, "s1", "config", now) || !FirstAnnounce(unwritable, "s1", "config", now) {
		t.Error("an unrecorded announcement should repeat")
	}
}

// 記録を消すと、そのセッションのその種類だけがまた初めての扱いになる。
func TestForgetAnnounce(t *testing.T) {
	store := state.Store{Path: filepath.Join(t.TempDir(), "state.json")}
	now := time.Now()
	ForgetAnnounce(store, "s1", "config")
	if _, err := os.Stat(store.Path); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("nothing to forget should not write state: %v", err)
	}
	for _, k := range [][2]string{{"s1", "config"}, {"s1", "budget"}, {"s2", "config"}} {
		FirstAnnounce(store, k[0], k[1], now)
	}
	ForgetAnnounce(store, "s1", "config")
	if FirstAnnounce(store, "s1", "budget", now) || FirstAnnounce(store, "s2", "config", now) {
		t.Error("other sessions and topics should stay announced")
	}
	if !FirstAnnounce(store, "s1", "config", now) {
		t.Error("a forgotten announcement should be first again")
	}
}

// BudgetOK は、予算を取得できたときだけ true にする。
func TestPreBudgetOK(t *testing.T) {
	const budget = "[litellm]\nbase_url = \"https://litellm.example.com\"\n[budget]\non_hard = \"deny\"\nhard_usd = 10.0\n"
	const closedNow = "[[windows]]\nstart = \"00:00\"\nend = \"24:00\"\non_window = \"deny\"\n"
	for _, tt := range []struct {
		name, toml string
		src        *fakeSource
		want       bool
	}{
		{"within budget", budget, &fakeSource{info: litellm.KeyInfo{Spend: 1}}, true},
		{"over hard limit", budget, &fakeSource{info: litellm.KeyInfo{Spend: 10}}, true},
		{"fetch failed", budget, &fakeSource{err: errors.New("down")}, false},
		{"not fetched", budget + closedNow, &fakeSource{}, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			d := newPre(mustConfig(t, tt.toml), &fakeClock{now: monday10}, tt.src).Run(context.Background())
			if d.BudgetOK != tt.want {
				t.Errorf("BudgetOK = %v, want %v (%+v)", d.BudgetOK, tt.want, d)
			}
		})
	}
}
