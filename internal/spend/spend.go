// Package spend は LiteLLM の予算情報を state.json のキャッシュ越しに取得する。
package spend

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/state"
)

// Source は予算情報の取得元。fresh=true ならキャッシュを使わない。
type Source interface {
	Get(ctx context.Context, fresh bool) (litellm.KeyInfo, error)
}

// Fetcher は実際の取得処理（litellm.Client が満たす）。
type Fetcher interface {
	FetchKeyInfo(ctx context.Context) (litellm.KeyInfo, error)
}

// Cached は TTL 付きキャッシュを挟んだ Source。
type Cached struct {
	Fetcher Fetcher
	Store   state.Store
	TTL     time.Duration
	// CacheKey は接続先とキーを識別する値（CacheKeyFor で作る）。
	CacheKey string
	Now      func() time.Time
	Timeout  time.Duration
}

// CacheKeyFor は base_url と API キーからキャッシュ識別子を作る（キー自体は保存しない）。
func CacheKeyFor(baseURL, apiKey string) string {
	sum := sha256.Sum256([]byte(baseURL + "\x00" + apiKey))
	return hex.EncodeToString(sum[:8])
}

// Get はキャッシュが有効ならそれを返し、そうでなければ取得してキャッシュする。
func (c *Cached) Get(ctx context.Context, fresh bool) (litellm.KeyInfo, error) {
	info, _, err := c.get(ctx, fresh, time.Time{})
	return info, err
}

// get は Get の本体。notBefore より前に取得したキャッシュは使わない。
// 返す時刻は値を取得した時刻（キャッシュならキャッシュの取得時刻）。
func (c *Cached) get(ctx context.Context, fresh bool, notBefore time.Time) (litellm.KeyInfo, time.Time, error) {
	now := c.Now()
	if !fresh && c.TTL > 0 {
		if b := c.Store.Load().Budget; b != nil && b.Key == c.CacheKey && !b.FetchedAt.Before(notBefore) {
			age := now.Sub(b.FetchedAt)
			if age >= 0 && age < c.TTL {
				return b.KeyInfo, b.FetchedAt, nil
			}
		}
	}
	if c.Timeout > 0 {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, c.Timeout)
		defer cancel()
	}
	info, err := c.Fetcher.FetchKeyInfo(ctx)
	if err != nil {
		return litellm.KeyInfo{}, time.Time{}, err
	}
	// キャッシュ書き込み失敗は判定に影響させない。
	_ = c.Store.Update(func(s *state.State) {
		s.Budget = &state.BudgetCache{Key: c.CacheKey, FetchedAt: now, KeyInfo: info}
	})
	return info, now, nil
}
