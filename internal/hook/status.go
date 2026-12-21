package hook

import (
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/fuchigta/monban/internal/config"
	"github.com/fuchigta/monban/internal/guard"
	"github.com/fuchigta/monban/internal/litellm"
)

// StatusInput は statusline 1 行と monban status --json を組み立てるための材料。
type StatusInput struct {
	// ConfigPath は設定ファイルのパス（決められなければ空）。
	ConfigPath string
	// ConfigErr は設定を読めなかった理由（config.ErrNotFound を含む）。nil なら Config は読み込み済み。
	ConfigErr   error
	Config      *config.Config
	Bypassed    bool
	GuardActive bool
	// Info は予算情報。nil なら取得していない（予算チェックなし）か失敗。
	Info     *litellm.KeyInfo
	FetchErr error
	Now      time.Time
}

// FormatStatus は statusline の 1 行を返す。例: "monban $3.20/$10.00 32%"。in.Config は読み込み済みであること。
func FormatStatus(in StatusInput) string {
	if in.Bypassed {
		return "monban OFF"
	}
	if !in.GuardActive {
		return "monban idle"
	}
	parts := []string{"monban"}
	b := assessBudget(in.Config, in.Info, in.FetchErr)
	if b.enabled {
		parts = append(parts, budgetParts(b)...)
	}
	w := assessWindow(in.Config, in.Now)
	if w.status == WindowActive {
		until := "?"
		if w.until != nil {
			until = guard.FormatClock(*w.until, in.Now)
		}
		parts = append(parts, "⏸ until "+until)
	}
	return strings.Join(parts, " ")
}

// budgetParts は statusline の予算部分（"$3.20/$10.00 32%" と ⚠ / ⛔）。
func budgetParts(b budgetView) []string {
	if b.err != nil || b.info == nil {
		return []string{"$?"}
	}
	var parts []string
	if b.th.HasHard {
		pct := 0.0
		if b.th.Hard > 0 {
			pct = math.Floor(b.info.Spend / b.th.Hard * 100)
		}
		parts = append(parts, fmt.Sprintf("%s/%s %d%%", guard.FormatUSD(b.info.Spend), guard.FormatUSD(b.th.Hard), int(pct)))
	} else {
		parts = append(parts, guard.FormatUSD(b.info.Spend))
	}
	if st := b.status(); st == BudgetExhausted {
		parts = append(parts, "⛔")
	} else if st == BudgetNear {
		parts = append(parts, "⚠")
	}
	return parts
}
