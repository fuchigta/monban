package litellm

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestParseKeyInfoTopLevel(t *testing.T) {
	ki, err := ParseKeyInfo([]byte(`{"spend": 3.2, "max_budget": 10, "budget_reset_at": "2026-12-08T00:00:00Z"}`))
	if err != nil {
		t.Fatal(err)
	}
	if ki.Spend != 3.2 || ki.MaxBudget == nil || *ki.MaxBudget != 10 {
		t.Errorf("got %+v", ki)
	}
	if ki.BudgetResetAt == nil || !ki.BudgetResetAt.Equal(time.Date(2026, 12, 8, 0, 0, 0, 0, time.UTC)) {
		t.Errorf("reset = %v", ki.BudgetResetAt)
	}
}

func TestParseKeyInfoNestedInfo(t *testing.T) {
	ki, err := ParseKeyInfo([]byte(`{"key": "sk-xxx", "info": {"spend": 1.5, "max_budget": 20.0, "budget_reset_at": "2026-12-08T09:00:00.123456+09:00"}}`))
	if err != nil {
		t.Fatal(err)
	}
	if ki.Spend != 1.5 || *ki.MaxBudget != 20 {
		t.Errorf("got %+v", ki)
	}
	if !ki.BudgetResetAt.Equal(time.Date(2026, 12, 8, 0, 0, 0, 123456000, time.UTC)) {
		t.Errorf("reset = %v", ki.BudgetResetAt)
	}
}

func TestParseKeyInfoTotalSpend(t *testing.T) {
	top, err := ParseKeyInfo([]byte(`{"spend": 2, "total_spend": 120.5}`))
	if err != nil {
		t.Fatal(err)
	}
	if top.TotalSpend == nil || *top.TotalSpend != 120.5 {
		t.Errorf("top-level total_spend = %v", top.TotalSpend)
	}

	nested, err := ParseKeyInfo([]byte(`{"total_spend": 1, "info": {"spend": 2, "total_spend": 99.25}}`))
	if err != nil {
		t.Fatal(err)
	}
	if nested.TotalSpend == nil || *nested.TotalSpend != 99.25 {
		t.Errorf("info total_spend = %v", nested.TotalSpend)
	}

	missing, err := ParseKeyInfo([]byte(`{"info": {"spend": 2}}`))
	if err != nil {
		t.Fatal(err)
	}
	if missing.TotalSpend != nil {
		t.Errorf("missing total_spend should be nil: %v", *missing.TotalSpend)
	}
}

func TestParseKeyInfoNulls(t *testing.T) {
	ki, err := ParseKeyInfo([]byte(`{"info": {"spend": 0.0, "max_budget": null, "budget_reset_at": null}}`))
	if err != nil {
		t.Fatal(err)
	}
	if ki.MaxBudget != nil || ki.BudgetResetAt != nil {
		t.Errorf("got %+v", ki)
	}
}

func TestParseKeyInfoNaiveTimeIsUTC(t *testing.T) {
	ki, err := ParseKeyInfo([]byte(`{"spend": 1, "budget_reset_at": "2026-12-08 00:00:00.5"}`))
	if err != nil {
		t.Fatal(err)
	}
	want := time.Date(2026, 12, 8, 0, 0, 0, 500000000, time.UTC)
	if ki.BudgetResetAt == nil || !ki.BudgetResetAt.Equal(want) {
		t.Errorf("reset = %v, want %v", ki.BudgetResetAt, want)
	}
}

func TestParseKeyInfoErrors(t *testing.T) {
	for _, body := range []string{`not json`, `{"info": {"max_budget": 10}}`, `[]`} {
		if _, err := ParseKeyInfo([]byte(body)); err == nil {
			t.Errorf("ParseKeyInfo(%q) should fail", body)
		}
	}
}

// httptest のループバックサーバーのみを使い、外部ネットワークには出ない。
func TestFetchKeyInfo(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/key/info" {
			http.NotFound(w, r)
			return
		}
		if r.Header.Get("Authorization") != "Bearer sk-test" {
			http.Error(w, `{"error":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		w.Write([]byte(`{"info": {"spend": 2.5, "max_budget": 10}}`))
	}))
	defer srv.Close()

	c := &Client{BaseURL: srv.URL + "/", APIKey: "sk-test", HTTP: srv.Client()}
	ki, err := c.FetchKeyInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ki.Spend != 2.5 {
		t.Errorf("spend = %v", ki.Spend)
	}

	c.APIKey = "wrong"
	_, err = c.FetchKeyInfo(context.Background())
	if err == nil || !strings.Contains(err.Error(), "HTTP 401") {
		t.Errorf("err = %v", err)
	}

	c.APIKey = ""
	if _, err := c.FetchKeyInfo(context.Background()); err == nil {
		t.Error("empty key should fail without request")
	}
}

// roundTripFunc はネットワークに出ずに応答を返す http.RoundTripper。スキームを問わない。
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func cannedClient(status int, body string) *http.Client {
	return &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		return &http.Response{
			StatusCode: status,
			Body:       io.NopCloser(strings.NewReader(body)),
			Header:     http.Header{},
			Request:    r,
		}, nil
	})}
}

// 指定した HTTP クライアントを使う。URL は既定の Transport が扱えない独自スキームにし、
// 既定のクライアントに差し替わると即座に失敗する（ネットワークには出ない）。
func TestFetchKeyInfoUsesGivenClient(t *testing.T) {
	c := &Client{BaseURL: "monban-test://litellm", APIKey: "sk-test", HTTP: cannedClient(http.StatusOK, `{"spend": 1.5}`)}
	ki, err := c.FetchKeyInfo(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if ki.Spend != 1.5 {
		t.Errorf("spend = %v", ki.Spend)
	}
}

// エラー応答の本文は 200 文字までそのまま、超えたら 200 文字で切って "..." を付ける。
func TestFetchKeyInfoErrorSnippet(t *testing.T) {
	for _, tt := range []struct {
		body, want string
	}{
		{strings.Repeat("a", 200), "HTTP 500: " + strings.Repeat("a", 200)},
		{strings.Repeat("b", 201), "HTTP 500: " + strings.Repeat("b", 200) + "..."},
	} {
		c := &Client{BaseURL: "monban-test://litellm", APIKey: "sk-test", HTTP: cannedClient(http.StatusInternalServerError, tt.body)}
		_, err := c.FetchKeyInfo(context.Background())
		if err == nil || !strings.HasSuffix(err.Error(), tt.want) {
			t.Errorf("body len %d: err = %v, want suffix %q", len(tt.body), err, tt.want)
		}
	}
}

// max_budget = 0 は「上限なし」扱い（0 を上限にするとすべて超過になる）。
func TestParseKeyInfoZeroMaxBudget(t *testing.T) {
	ki, err := ParseKeyInfo([]byte(`{"spend": 1, "max_budget": 0}`))
	if err != nil {
		t.Fatal(err)
	}
	if ki.MaxBudget != nil {
		t.Errorf("MaxBudget = %v, want nil", *ki.MaxBudget)
	}
}
