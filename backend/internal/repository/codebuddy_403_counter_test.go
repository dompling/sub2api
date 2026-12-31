package repository

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/redis/go-redis/v9"
	"github.com/stretchr/testify/require"
)

func TestCodeBuddy403CountsCooldownRounds(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	t.Cleanup(func() { _ = client.Close() })
	cache := &openAI403CounterCache{rdb: client}
	ctx := context.Background()
	results := make(chan int64, 12)
	for range cap(results) {
		go func() {
			count, _ := cache.IncrementCodeBuddy403Count(ctx, 42, 180, 10)
			results <- count
		}()
	}
	for range cap(results) {
		require.EqualValues(t, 1, <-results)
	}
	server.FastForward(10 * time.Minute)
	count, err := cache.IncrementCodeBuddy403Count(ctx, 42, 180, 10)
	require.NoError(t, err)
	require.EqualValues(t, 2, count)
	require.NoError(t, cache.ResetOpenAI403Count(ctx, 42))
	count, err = cache.IncrementCodeBuddy403Count(ctx, 42, 180, 10)
	require.NoError(t, err)
	require.EqualValues(t, 1, count)
}
