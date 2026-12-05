package spend

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/fuchigta/monban/internal/litellm"
	"github.com/fuchigta/monban/internal/state"
)

type fakeFetcher struct {
	calls int
	info  litellm.KeyInfo
	err   error
}

func (f *fakeFetcher) FetchKeyInfo(context.Context) (litellm.KeyInfo, error) {
	f.calls++
	return f.info, f.err
}

func TestCachedUsesCacheWithinTTL(t *testing.T) {
	now := time.Date(2026, 12, 7, 12, 0, 0, 0, time.UTC)
	f := &fakeFetcher{info: litellm.KeyInfo{Spend: 1}}
	c := &Cached{
		Fetcher:  f,
		Store:    state.Store{Path: filepath.Join(t.TempDir(), "state.json")},
		TTL:      time.Minute,
		CacheKey: "k1",
		Now:      func() time.Time { return now },
	}
	ctx := context.Background()

	got, err := c.Get(ctx, false)
	if err != nil || got.Spend != 1 || f.calls != 1 {
		t.Fatalf("first Get = %+v, %v, calls=%d", got, err, f.calls)
	}

	f.info.Spend = 2
	now = now.Add(59 * time.Second)
	got, _ = c.Get(ctx, false)
	if got.Spend != 1 || f.calls != 1 {
		t.Errorf("within TTL should use cache: %+v calls=%d", got, f.calls)
	}

	got, _ = c.Get(ctx, true)
	if got.Spend != 2 || f.calls != 2 {
		t.Errorf("fresh should bypass cache: %+v calls=%d", got, f.calls)
	}

	f.info.Spend = 3
	now = now.Add(time.Minute)
	got, _ = c.Get(ctx, false)
	if got.Spend != 3 || f.calls != 3 {
		t.Errorf("expired TTL should refetch: %+v calls=%d", got, f.calls)
	}

	c.CacheKey = "k2"
	f.info.Spend = 4
	got, _ = c.Get(ctx, false)
	if got.Spend != 4 || f.calls != 4 {
		t.Errorf("different cache key should refetch: %+v calls=%d", got, f.calls)
	}
}

func TestCachedErrorNotCached(t *testing.T) {
	f := &fakeFetcher{err: errors.New("down")}
	c := &Cached{
		Fetcher: f,
		Store:   state.Store{Path: filepath.Join(t.TempDir(), "state.json")},
		TTL:     time.Minute,
		Now:     time.Now,
	}
	if _, err := c.Get(context.Background(), false); err == nil {
		t.Fatal("expected error")
	}
	if c.Store.Load().Budget != nil {
		t.Error("error should not be cached")
	}
}

func TestCacheKeyFor(t *testing.T) {
	a := CacheKeyFor("https://a", "sk-1")
	if a == CacheKeyFor("https://a", "sk-2") || a == CacheKeyFor("https://b", "sk-1") {
		t.Error("cache keys should differ")
	}
	if len(a) != 16 {
		t.Errorf("len = %d", len(a))
	}
}
