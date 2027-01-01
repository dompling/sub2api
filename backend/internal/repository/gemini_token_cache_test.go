//go:build unit

package repository

import (
	"context"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestGeminiTokenCache_DeleteAccessToken_RedisError(t *testing.T) {
	rdb := redis.NewClient(&redis.Options{
		Addr:         "127.0.0.1:1",
		DialTimeout:  50 * time.Millisecond,
		ReadTimeout:  50 * time.Millisecond,
		WriteTimeout: 50 * time.Millisecond,
	})
	t.Cleanup(func() {
		_ = rdb.Close()
	})

	cache := NewGeminiTokenCache(rdb)
	err := cache.DeleteAccessToken(context.Background(), "broken")
	require.Error(t, err)
}

func TestGeminiTokenCache_CodeBuddyRefreshAttemptCooldown(t *testing.T) {
	server := miniredis.RunT(t)
	rdb := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = rdb.Close() })

	cache := &geminiTokenCache{rdb: rdb}
	ctx := context.Background()
	const key = "codebuddy:account:42"

	var acquiredCount atomic.Int64
	var seenTimestampCount atomic.Int64
	var wg sync.WaitGroup
	for range 12 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			ok, lastMs, err := cache.AcquireCodeBuddyRefreshAttempt(ctx, key, 30*time.Second)
			require.NoError(t, err)
			if ok {
				acquiredCount.Add(1)
			} else if lastMs > 0 {
				seenTimestampCount.Add(1)
			}
		}()
	}
	wg.Wait()
	require.EqualValues(t, 1, acquiredCount.Load())
	require.EqualValues(t, 11, seenTimestampCount.Load())

	// Separate account key is independent.
	otherOK, _, err := cache.AcquireCodeBuddyRefreshAttempt(ctx, "codebuddy:account:43", 30*time.Second)
	require.NoError(t, err)
	require.True(t, otherOK)

	// After 30s TTL expires, a new attempt is allowed.
	server.FastForward(31 * time.Second)
	ok, _, err := cache.AcquireCodeBuddyRefreshAttempt(ctx, key, 30*time.Second)
	require.NoError(t, err)
	require.True(t, ok)

	// Explicit record refreshes cooldown window (used by manual refresh).
	server.FastForward(20 * time.Second)
	require.NoError(t, cache.RecordCodeBuddyRefreshAttempt(ctx, key, 30*time.Second))
	server.FastForward(20 * time.Second)
	ok, lastMs, err := cache.AcquireCodeBuddyRefreshAttempt(ctx, key, 30*time.Second)
	require.NoError(t, err)
	require.False(t, ok)
	require.Greater(t, lastMs, int64(0))
}
