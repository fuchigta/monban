// Package litellm は LiteLLM プロキシの /key/info から予算情報を取得する。
package litellm

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// KeyInfo は予算判定に必要なキー情報。
type KeyInfo struct {
	Spend float64 `json:"spend"`
	// MaxBudget は nil なら上限なし。
	MaxBudget *float64 `json:"max_budget,omitempty"`
	// BudgetResetAt は nil ならリセット予定なし（または不明）。
	BudgetResetAt *time.Time `json:"budget_reset_at,omitempty"`
	// TotalSpend はリセットされない累計 spend。nil なら応答に無かった（古い LiteLLM など）。
	TotalSpend *float64 `json:"total_spend,omitempty"`

	// Window は monban 側の集計ウィンドウ（budget.window_reset 設定時のみ）。
	// LiteLLM の応答ではなく spend.Windowed が埋める。このとき Spend はウィンドウ内の実効 spend。
	Window *Window `json:"-"`
}

// Window は monban 側の集計ウィンドウの状態。
type Window struct {
	// Start はウィンドウ開始（ベースラインを記録した）日時。
	Start time.Time
	// NextReset は次にウィンドウをリセットする日時。
	NextReset time.Time
	// Counter は実効 spend の計算に使った LiteLLM の値（total_spend、無ければ spend）。
	Counter float64
	// CounterName は Counter の出どころ（"total_spend" か "spend"）。
	CounterName string
	// Baseline はウィンドウ開始時点の Counter。
	Baseline float64
}

// Client は LiteLLM の HTTP クライアント。
type Client struct {
	BaseURL string
	APIKey  string
	HTTP    *http.Client
}

type keyFields struct {
	Spend         *float64 `json:"spend"`
	MaxBudget     *float64 `json:"max_budget"`
	BudgetResetAt *string  `json:"budget_reset_at"`
	TotalSpend    *float64 `json:"total_spend"`
}

type keyInfoResponse struct {
	keyFields
	Info *keyFields `json:"info"`
}

// FetchKeyInfo は GET {BaseURL}/key/info を呼ぶ。
func (c *Client) FetchKeyInfo(ctx context.Context) (KeyInfo, error) {
	if c.APIKey == "" {
		return KeyInfo{}, errors.New("API key is empty")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(c.BaseURL, "/")+"/key/info", nil)
	if err != nil {
		return KeyInfo{}, err
	}
	req.Header.Set("Authorization", "Bearer "+c.APIKey)
	req.Header.Set("Accept", "application/json")
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return KeyInfo{}, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return KeyInfo{}, err
	}
	if resp.StatusCode != http.StatusOK {
		snippet := strings.TrimSpace(string(body))
		if len(snippet) > 200 {
			snippet = snippet[:200] + "..."
		}
		return KeyInfo{}, fmt.Errorf("GET /key/info: HTTP %d: %s", resp.StatusCode, snippet)
	}
	return ParseKeyInfo(body)
}

// ParseKeyInfo は /key/info のレスポンスを解釈する。
// フィールドはトップレベルと info オブジェクト内のどちらにあってもよい（info を優先）。
func ParseKeyInfo(body []byte) (KeyInfo, error) {
	var r keyInfoResponse
	if err := json.Unmarshal(body, &r); err != nil {
		return KeyInfo{}, fmt.Errorf("parse /key/info: %w", err)
	}
	f := r.keyFields
	if r.Info != nil {
		if r.Info.Spend != nil {
			f.Spend = r.Info.Spend
		}
		if r.Info.MaxBudget != nil {
			f.MaxBudget = r.Info.MaxBudget
		}
		if r.Info.BudgetResetAt != nil {
			f.BudgetResetAt = r.Info.BudgetResetAt
		}
		if r.Info.TotalSpend != nil {
			f.TotalSpend = r.Info.TotalSpend
		}
	}
	if f.Spend == nil {
		return KeyInfo{}, errors.New("parse /key/info: spend not found in response")
	}
	ki := KeyInfo{Spend: *f.Spend}
	if f.TotalSpend != nil {
		ts := *f.TotalSpend
		ki.TotalSpend = &ts
	}
	if f.MaxBudget != nil && *f.MaxBudget > 0 {
		mb := *f.MaxBudget
		ki.MaxBudget = &mb
	}
	if f.BudgetResetAt != nil && *f.BudgetResetAt != "" {
		if t, ok := parseTime(*f.BudgetResetAt); ok {
			ki.BudgetResetAt = &t
		}
	}
	return ki, nil
}

var timeLayouts = []string{
	time.RFC3339Nano,
	"2006-01-02 15:04:05.999999999Z07:00",
	"2006-01-02T15:04:05.999999999",
	"2006-01-02 15:04:05.999999999",
}

// parseTime は LiteLLM が返しうる日時表現を解釈する。タイムゾーンなしは UTC とみなす。
func parseTime(s string) (time.Time, bool) {
	for _, l := range timeLayouts {
		if t, err := time.Parse(l, s); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}
