package hook

import (
	"bytes"
	"context"
	"errors"
	"fmt"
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
