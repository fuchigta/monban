package hook

import (
	"errors"
	"testing"

	"github.com/fuchigta/monban/internal/litellm"
)

func TestFormatStatus(t *testing.T) {
	budgetCfg := mustConfig(t, "[litellm]\nbase_url = \"https://litellm.example.com\"")
	windowCfg := mustConfig(t, `
[litellm]
base_url = "https://litellm.example.com"
[[windows]]
start = "09:00"
end = "18:00"
`)
	noBudgetCfg := mustConfig(t, "")

	tests := []struct {
		name string
		in   StatusInput
		want string
	}{
		{"bypassed", StatusInput{Config: budgetCfg, Bypassed: true, GuardActive: true}, "monban OFF"},
		{"guard inactive", StatusInput{Config: budgetCfg, GuardActive: false}, "monban idle"},
		{"normal", StatusInput{Config: budgetCfg, GuardActive: true,
			Info: &litellm.KeyInfo{Spend: 3.2, MaxBudget: fp(10)}}, "monban $3.20/$10.00 32%"},
		{"soft", StatusInput{Config: budgetCfg, GuardActive: true,
			Info: &litellm.KeyInfo{Spend: 8.5, MaxBudget: fp(10)}}, "monban $8.50/$10.00 85% ⚠"},
		{"hard", StatusInput{Config: budgetCfg, GuardActive: true,
			Info: &litellm.KeyInfo{Spend: 10, MaxBudget: fp(10)}}, "monban $10.00/$10.00 100% ⛔"},
		{"no max budget", StatusInput{Config: budgetCfg, GuardActive: true,
			Info: &litellm.KeyInfo{Spend: 3.2}}, "monban $3.20"},
		{"fetch error", StatusInput{Config: budgetCfg, GuardActive: true, FetchErr: errors.New("x")}, "monban $?"},
		{"no budget config", StatusInput{Config: noBudgetCfg, GuardActive: true}, "monban"},
		{"in window", StatusInput{Config: windowCfg, GuardActive: true, Now: monday10,
			Info: &litellm.KeyInfo{Spend: 1, MaxBudget: fp(10)}}, "monban $1.00/$10.00 10% ⏸ until 18:00"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FormatStatus(tt.in); got != tt.want {
				t.Errorf("got %q, want %q", got, tt.want)
			}
		})
	}
}
