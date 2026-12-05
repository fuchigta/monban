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

// StatusInput は statusline 1 行を組み立てるための材料。
type StatusInput struct {
	Config      *config.Config
	Bypassed    bool
	GuardActive bool
	// Info は予算情報。nil なら取得していない（予算チェックなし）か失敗。
	Info     *litellm.KeyInfo
	FetchErr error
	Now      time.Time
}

// FormatStatus は statusline の 1 行を返す。例: "monban $3.20/$10.00 32%"。
func FormatStatus(in StatusInput) string {
	if in.Bypassed {
		return "monban OFF"
	}
	if !in.GuardActive {
		return "monban idle"
	}
	parts := []string{"monban"}
	if in.Config.BudgetEnabled() {
		switch {
		case in.FetchErr != nil || in.Info == nil:
			parts = append(parts, "$?")
		default:
			th := guard.ComputeThresholds(in.Config.Budget, *in.Info)
			if th.HasHard {
				pct := 0.0
				if th.Hard > 0 {
					pct = math.Floor(in.Info.Spend / th.Hard * 100)
				}
				parts = append(parts, fmt.Sprintf("%s/%s %d%%", guard.FormatUSD(in.Info.Spend), guard.FormatUSD(th.Hard), int(pct)))
			} else {
				parts = append(parts, guard.FormatUSD(in.Info.Spend))
			}
			switch {
			case th.OverHard(in.Info.Spend):
				parts = append(parts, "⛔")
			case th.OverSoft(in.Info.Spend):
				parts = append(parts, "⚠")
			}
		}
	}
	if ws := guard.CheckWindows(in.Config.Windows, in.Now); ws.Active {
		parts = append(parts, "⏸ until "+guard.FormatClock(ws.Until, in.Now))
	}
	return strings.Join(parts, " ")
}
