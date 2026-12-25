// Package litellm は LiteLLM プロキシの /key/info から予算情報を取得する。
package litellm

import (
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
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
	hc := http.Client{}
	if c.HTTP != nil {
		hc = *c.HTTP
	}
	hc.CheckRedirect = checkRedirect
	resp, err := hc.Do(req)
	if err != nil {
		return KeyInfo{}, requestError(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		// 本文は接続先が自由に決められ、エラー文は deny の理由としてエージェントに渡るので含めない。
		return KeyInfo{}, fmt.Errorf("GET /key/info: HTTP %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return KeyInfo{}, requestError(err)
	}
	return ParseKeyInfo(body)
}

// maxRedirects は従うリダイレクトの回数の上限（net/http の既定と同じ）。
const maxRedirects = 10

// ErrCrossOrigin は別のオリジンに転送されたことを表す。base_url を直すまで取得できない。
var ErrCrossOrigin = errors.New("別のオリジン（スキーム・ホスト・ポート）へのリダイレクトには API キーを送らないため中断しました。base_url を転送先に合わせてください")

var errTooManyRedirects = errors.New("リダイレクトが多すぎます")

// checkRedirect は最初のリクエストと同じオリジンへのリダイレクトだけに従う。
// net/http の既定は、ポートやスキームが違っても同じホスト名（とそのサブドメイン）なら Authorization を送る。
func checkRedirect(req *http.Request, via []*http.Request) error {
	if origin(req.URL) != origin(via[0].URL) {
		return ErrCrossOrigin
	}
	if len(via) >= maxRedirects {
		return errTooManyRedirects
	}
	return nil
}

// origin は u のオリジン（スキーム・ホスト・ポート）。省略されたポートは既定値で補う。
func origin(u *url.URL) string {
	scheme, port := strings.ToLower(u.Scheme), u.Port()
	if port == "" {
		port = map[string]string{"http": "80", "https": "443"}[scheme]
	}
	return scheme + "://" + net.JoinHostPort(strings.ToLower(u.Hostname()), port)
}

// requestError は通信エラーを、接続先が決めた文字列を含まない形にする。net/http のエラーには
// Location ヘッダーや壊れた応答の断片、証明書の名前が入ることがあり、そのままではエージェントに渡る。
func requestError(err error) error {
	const prefix = "GET /key/info: "
	for _, known := range []error{ErrCrossOrigin, errTooManyRedirects, http.ErrSchemeMismatch} {
		if errors.Is(err, known) {
			return fmt.Errorf(prefix+"%w", known)
		}
	}
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return errors.New(prefix + "タイムアウトしました")
	}
	var cert *tls.CertificateVerificationError
	if errors.As(err, &cert) {
		return errors.New(prefix + "TLS 証明書を検証できません")
	}
	// 名前解決・接続・送受信の失敗。含まれる接続先は base_url のもの（別のオリジンには従わないため）。
	var op *net.OpError
	if errors.As(err, &op) {
		return fmt.Errorf(prefix+"%w", op)
	}
	return errors.New(prefix + "通信に失敗しました（応答の形式が不正、または切断）")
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
