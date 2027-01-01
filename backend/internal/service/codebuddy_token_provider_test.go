//go:build unit

package service

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/config"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/stretchr/testify/require"
)

func codeBuddyTokenAccountForTest() *Account {
	account := codeBuddyRawChatCompletionsTestAccount()
	account.Status = StatusActive
	account.Schedulable = true
	account.Credentials["refresh_token"] = "refresh-token-test"
	account.Credentials["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	account.Credentials["codebuddy_models_meta"] = `[{"id":"hy3","max_output_tokens":64000}]`
	return account
}

func TestCodeBuddyTokenProviderLockHeldRequiresUnexpiredToken(t *testing.T) {
	for _, state := range []string{"expired", "expired_cached", "unknown_expiry", "unknown_expiry_cached", "still_valid"} {
		t.Run(state, func(t *testing.T) {
			account := codeBuddyTokenAccountForTest()
			if state == "unknown_expiry" || state == "unknown_expiry_cached" {
				delete(account.Credentials, "expires_at")
			} else if state == "still_valid" {
				account.Credentials["expires_at"] = time.Now().Add(2 * time.Minute).UTC().Format(time.RFC3339)
			}
			repo := &tokenRefreshAccountRepo{}
			repo.accountsByID = map[int64]*Account{account.ID: account}
			cache := &grokTokenCacheForProviderTest{lockResult: false}
			if state == "expired_cached" || state == "unknown_expiry_cached" {
				cache.token = account.GetCodeBuddyAccessToken()
			}
			executor := &refreshAPIExecutorStub{needsRefresh: true}
			provider := NewCodeBuddyTokenProvider(repo, cache)
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

			token, err := provider.GetAccessToken(context.Background(), account)
			if state == "still_valid" {
				require.NoError(t, err)
				require.Equal(t, account.GetCodeBuddyAccessToken(), token)
				require.Equal(t, token, cache.setToken)
				require.Greater(t, cache.setTTL, time.Duration(0))
				require.LessOrEqual(t, cache.setTTL, 2*time.Minute)
			} else {
				require.Error(t, err)
				require.Empty(t, token)
				require.Empty(t, cache.setToken)
			}
			require.Zero(t, executor.refreshCalls)
			require.Zero(t, repo.setTempUnschedCalls)
			require.Zero(t, repo.setErrorCalls)
		})
	}
}

func TestCodeBuddyTokenProviderCallerCancellationDoesNotUnschedule(t *testing.T) {
	for _, deadline := range []bool{false, true} {
		name := "canceled"
		if deadline {
			name = "deadline"
		}
		t.Run(name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			if deadline {
				cancel()
				ctx, cancel = context.WithTimeout(context.Background(), 5*time.Millisecond)
			}
			defer cancel()
			account := codeBuddyTokenAccountForTest()
			repo := &tokenRefreshAccountRepo{}
			repo.accountsByID = map[int64]*Account{account.ID: account}
			cache := &grokTokenCacheForProviderTest{lockResult: true}
			executor := &refreshAPIExecutorStub{needsRefresh: true, onRefresh: func() {
				if !deadline {
					cancel()
				}
				<-ctx.Done()
			}}
			provider := NewCodeBuddyTokenProvider(repo, cache)
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)
			provider.SetRefreshPolicy(ProviderRefreshPolicy{OnRefreshError: ProviderRefreshErrorUseExistingToken})

			token, err := provider.GetAccessToken(ctx, account)
			require.ErrorIs(t, err, ctx.Err())
			require.Empty(t, token)
			require.Zero(t, repo.setTempUnschedCalls)
			require.Zero(t, repo.setErrorCalls)
			require.Zero(t, repo.updateCredentialsCalls)
			require.Empty(t, cache.setToken)
		})
	}
}

func TestCodeBuddyTokenProviderRefreshFailureStillUnschedules(t *testing.T) {
	for _, refreshErr := range []error{errors.New("provider echoed refresh-token-test"), context.DeadlineExceeded} {
		t.Run(refreshErr.Error(), func(t *testing.T) {
			account := codeBuddyTokenAccountForTest()
			repo := &codeBuddyFailureRepo{}
			repo.accountsByID = map[int64]*Account{account.ID: account}
			cache := &grokTokenCacheForProviderTest{lockResult: true}
			provider := NewCodeBuddyTokenProvider(repo, cache)
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), &refreshAPIExecutorStub{needsRefresh: true, err: refreshErr})

			token, err := provider.GetAccessToken(context.Background(), account)
			require.ErrorIs(t, err, refreshErr)
			require.NotContains(t, err.Error(), account.GetCodeBuddyRefreshToken())
			require.NotContains(t, repo.lastTempUnschedReason, account.GetCodeBuddyRefreshToken())
			require.Empty(t, token)
			require.Equal(t, 1, repo.setTempUnschedCalls)
			require.Zero(t, repo.setErrorCalls)
			require.Empty(t, cache.setToken)
		})
	}
}

func TestCodeBuddyTokenProviderRejectsInactiveAccountReread(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	inactive := snapshotOAuthRefreshAccount(account)
	inactive.Status = StatusError
	inactive.Credentials["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: inactive}
	cache := &grokTokenCacheForProviderTest{lockResult: true}
	executor := &refreshAPIExecutorStub{needsRefresh: true}
	provider := NewCodeBuddyTokenProvider(repo, cache)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

	token, err := provider.GetAccessToken(context.Background(), account)
	require.ErrorIs(t, err, errOAuthRefreshAccountStateChanged)
	require.Empty(t, token)
	require.Zero(t, executor.refreshCalls)
	require.Zero(t, repo.setTempUnschedCalls)
	require.Zero(t, repo.setErrorCalls)
	require.Empty(t, cache.setToken)
}

func TestCodeBuddyTokenProviderRefreshesAndCachesRotatedToken(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	cache := &grokTokenCacheForProviderTest{lockResult: true}
	credentials := shallowCopyMap(account.Credentials)
	credentials["access_token"] = "rotated-token-test"
	credentials["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: credentials}
	provider := NewCodeBuddyTokenProvider(repo, cache)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

	token, err := provider.GetAccessToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "rotated-token-test", token)
	require.Equal(t, 1, executor.refreshCalls)
	require.Equal(t, 1, repo.updateCredentialsCalls)
	require.Equal(t, token, cache.setToken)
	require.Equal(t, CodeBuddyTokenCacheKey(account), cache.setKey)
	require.Greater(t, cache.setTTL, 50*time.Minute)
	require.LessOrEqual(t, cache.setTTL, 55*time.Minute)
}

func TestCodeBuddyTokenProviderRejectsExpiredTokenWithoutRefreshAPI(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	cache := &grokTokenCacheForProviderTest{}
	provider := NewCodeBuddyTokenProvider(nil, cache)
	token, err := provider.GetAccessToken(context.Background(), account)
	require.Error(t, err)
	require.Empty(t, token)
	require.Empty(t, cache.setToken)
}

func TestCodeBuddyTokenProviderRejectsExpiredVersionedCredential(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	account.Credentials["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
	latest := snapshotOAuthRefreshAccount(account)
	latest.Credentials["_token_version"] = time.Now().UnixMilli()
	latest.Credentials["access_token"] = "expired-latest-token"
	latest.Credentials["expires_at"] = time.Now().Add(-time.Minute).UTC().Format(time.RFC3339)
	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: latest}
	cache := &grokTokenCacheForProviderTest{}
	provider := NewCodeBuddyTokenProvider(repo, cache)
	token, err := provider.GetAccessToken(context.Background(), account)
	require.Error(t, err)
	require.Empty(t, token)
	require.Empty(t, cache.setToken)
}

func TestCodeBuddyBusinessTokenRejectsRefreshCredential(t *testing.T) {
	for _, stored := range []string{"", " refresh-token-test ", "valid-access"} {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = stored
		account.Credentials["expires_at"] = time.Now().Add(time.Hour).UTC().Format(time.RFC3339)
		cache := &grokTokenCacheForProviderTest{token: "refresh-token-test"}
		token, err := NewCodeBuddyTokenProvider(nil, cache).GetAccessToken(context.Background(), account)
		if stored == "valid-access" {
			require.NoError(t, err)
			require.Equal(t, stored, token)
			require.Equal(t, stored, cache.setToken)
		} else {
			require.Error(t, err)
			require.Empty(t, token)
			require.Empty(t, cache.setToken)
			require.NotContains(t, err.Error(), "refresh-token-test")
			require.False(t, NewCodeBuddyQuotaFetcher().CanFetch(account))
			_, err = NewCodeBuddyQuotaFetcher().FetchQuota(context.Background(), account, "")
			require.ErrorContains(t, err, "missing access token")
		}
	}
}

type codeBuddyFailureRepo struct {
	tokenRefreshAccountRepo
}

func (r *codeBuddyFailureRepo) matches(id int64, creds map[string]any, proxy *int64) bool {
	a := r.accountsByID[id]
	return a != nil && a.IsCodeBuddyOAuth() && a.IsActive() && reflect.DeepEqual(creds, a.Credentials) && reflect.DeepEqual(proxy, a.ProxyID)
}

func (r *codeBuddyFailureRepo) SetCodeBuddyOAuthRefreshErrorIfCredentialsUnchanged(ctx context.Context, id int64, credentials map[string]any, proxy *int64, reason string) (bool, error) {
	if !r.matches(id, credentials, proxy) {
		return false, nil
	}
	return true, r.SetError(ctx, id, reason)
}
func (r *codeBuddyFailureRepo) SetCodeBuddyOAuthRefreshTempUnschedulableIfCredentialsUnchanged(ctx context.Context, id int64, credentials map[string]any, proxy *int64, until time.Time, reason string) (bool, error) {
	if !r.matches(id, credentials, proxy) {
		return false, nil
	}
	return true, r.SetTempUnschedulable(ctx, id, until, reason)
}

func (r *codeBuddyFailureRepo) SetCodeBuddyCooldownIfUnchanged(ctx context.Context, id int64, credentials map[string]any, proxy *int64, until time.Time, reason string, extra map[string]any) (bool, error) {
	if !r.matches(id, credentials, proxy) {
		return false, nil
	}
	if err := r.SetTempUnschedulable(ctx, id, until, reason); err != nil {
		return false, err
	}
	r.accountsByID[id].TempUnschedulableUntil = &until
	return true, r.UpdateExtra(ctx, id, extra)
}

func TestCodeBuddyTokenProviderLateFailureSkipsReauthorizedAccount(t *testing.T) {
	attempted := codeBuddyTokenAccountForTest()
	current := snapshotOAuthRefreshAccount(attempted)
	current.Credentials["refresh_token"] = "replacement-refresh"
	repo := &codeBuddyFailureRepo{}
	repo.accountsByID = map[int64]*Account{current.ID: current}
	provider := NewCodeBuddyTokenProvider(repo, nil)
	for _, message := range []string{"provider unavailable", "invalid_grant"} {
		provider.markTempUnschedulable(attempted, errors.New(message))
	}
	require.Zero(t, repo.setErrorCalls)
	require.Zero(t, repo.setTempUnschedCalls)
}

func TestCodeBuddyTokenRefresherNeedsRefreshHonorsForceFlag(t *testing.T) {
	refresher := NewCodeBuddyTokenRefresher(nil)
	account := codeBuddyTokenAccountForTest()
	account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
	require.False(t, refresher.NeedsRefresh(account, time.Hour))

	account.Extra = codeBuddyForceTokenRefreshExtra("401_invalid")
	require.True(t, refresher.NeedsRefresh(account, time.Hour))

	delete(account.Credentials, "refresh_token")
	require.False(t, refresher.NeedsRefresh(account, time.Hour))
}

func TestCodeBuddyTokenProviderForceFlagBypassesCacheAndClearsAfterRefresh(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	account.Credentials["access_token"] = "stale-unexpired-token"
	account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
	account.Extra = codeBuddyForceTokenRefreshExtra("401_invalid")

	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	cache := &grokTokenCacheForProviderTest{lockResult: true, token: "stale-unexpired-token"}
	rotated := shallowCopyMap(account.Credentials)
	rotated["access_token"] = "fresh-rotated-token"
	rotated["expires_at"] = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
	executor := &refreshAPIExecutorStub{needsRefresh: true, credentials: rotated}

	provider := NewCodeBuddyTokenProvider(repo, cache)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

	token, err := provider.GetAccessToken(context.Background(), account)
	require.NoError(t, err)
	require.Equal(t, "fresh-rotated-token", token)
	require.Equal(t, 1, executor.refreshCalls)
	require.Equal(t, 1, repo.updateExtraCalls)
	require.Equal(t, false, repo.lastExtraUpdates[codeBuddyForceTokenRefreshExtraKey])
	require.Equal(t, "", repo.lastExtraUpdates[codeBuddyForceTokenRefreshReasonExtraKey])
	require.Equal(t, "fresh-rotated-token", cache.setToken)
}

func TestCodeBuddyTokenProviderForceFlagLockHeldRejectsStaleUnexpiredToken(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	account.Credentials["access_token"] = "stale-unexpired-token"
	account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
	account.Extra = codeBuddyForceTokenRefreshExtra("401_invalid")

	repo := &tokenRefreshAccountRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	cache := &grokTokenCacheForProviderTest{lockResult: false, token: "stale-unexpired-token"}
	executor := &refreshAPIExecutorStub{needsRefresh: true}

	provider := NewCodeBuddyTokenProvider(repo, cache)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

	token, err := provider.GetAccessToken(context.Background(), account)
	require.Error(t, err)
	require.Empty(t, token)
	require.Empty(t, cache.setToken)
}

func TestCodeBuddyTokenProviderForceRefreshAccessToken(t *testing.T) {
	t.Run("rotates_unexpired_token_and_evicts_cache", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "rejected-token"
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cache := &grokTokenCacheForProviderTest{lockResult: true, token: "rejected-token"}
		rotated := shallowCopyMap(account.Credentials)
		rotated["access_token"] = "fresh-token"
		rotated["expires_at"] = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
		executor := &refreshAPIExecutorStub{needsRefresh: false, credentials: rotated}

		provider := NewCodeBuddyTokenProvider(repo, cache)
		provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		token, err := provider.ForceRefreshAccessToken(context.Background(), account, "rejected-token", "checkin_401")
		require.NoError(t, err)
		require.Equal(t, "fresh-token", token)
		require.Equal(t, 1, executor.refreshCalls)
		require.Equal(t, "fresh-token", cache.setToken)
	})

	t.Run("reuses_concurrently_rotated_token_without_extra_refresh", func(t *testing.T) {
		staleSnapshot := codeBuddyTokenAccountForTest()
		staleSnapshot.Credentials["access_token"] = "rejected-token"
		staleSnapshot.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
		latest := snapshotOAuthRefreshAccount(staleSnapshot)
		latest.Credentials["access_token"] = "already-rotated-token"
		latest.Credentials["expires_at"] = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)

		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{latest.ID: latest}
		cache := &grokTokenCacheForProviderTest{lockResult: true, token: "rejected-token"}
		executor := &refreshAPIExecutorStub{needsRefresh: false}

		provider := NewCodeBuddyTokenProvider(repo, cache)
		provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		token, err := provider.ForceRefreshAccessToken(context.Background(), staleSnapshot, "rejected-token", "quota_401")
		require.NoError(t, err)
		require.Equal(t, "already-rotated-token", token)
		require.Zero(t, executor.refreshCalls)
	})

	t.Run("transient_failure_marks_force_flag_and_cooldown", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "rejected-token"
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cache := &grokTokenCacheForProviderTest{lockResult: true}
		executor := &refreshAPIExecutorStub{needsRefresh: false, err: errors.New("upstream timeout")}

		provider := NewCodeBuddyTokenProvider(repo, cache)
		provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		token, err := provider.ForceRefreshAccessToken(context.Background(), account, "rejected-token", "quota_401")
		require.Error(t, err)
		require.Empty(t, token)
		require.Equal(t, 1, repo.setTempUnschedCalls)
		require.Zero(t, repo.setErrorCalls)
		require.Equal(t, true, repo.lastExtraUpdates[codeBuddyForceTokenRefreshExtraKey])
		require.Equal(t, "quota_401", repo.lastExtraUpdates[codeBuddyForceTokenRefreshReasonExtraKey])
	})

	t.Run("non_retryable_failure_requires_reauth_without_disabling", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "rejected-token"
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
		account.Extra = codeBuddyForceTokenRefreshExtra("401_invalid")
		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cache := &grokTokenCacheForProviderTest{lockResult: true}
		deniedErr := infraerrors.New(http.StatusBadGateway, "CODEBUDDY_REFRESH_DENIED", "renewal failed: upstream status 401")
		executor := &refreshAPIExecutorStub{needsRefresh: false, err: deniedErr}

		provider := NewCodeBuddyTokenProvider(repo, cache)
		provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		token, err := provider.ForceRefreshAccessToken(context.Background(), account, "rejected-token", "checkin_401")
		require.Error(t, err)
		require.Empty(t, token)
		require.Zero(t, repo.setErrorCalls)
		require.Equal(t, 1, repo.setTempUnschedCalls)
		require.True(t, account.getExtraBool(codeBuddyReauthRequiredExtraKey))
		require.Equal(t, []string{CodeBuddyTokenCacheKey(account)}, cache.deletedKeys)
		require.WithinDuration(t, time.Now().Add(codeBuddyReauthCooldown), repo.lastTempUnschedUntil, 5*time.Second)
		require.Equal(t, false, repo.lastExtraUpdates[codeBuddyForceTokenRefreshExtraKey])
	})
}

func TestTokenRefreshServiceCodeBuddyForceRefreshLifecycle(t *testing.T) {
	t.Run("success_clears_force_flag_and_temp_unsched", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		until := time.Now().Add(10 * time.Minute)
		account.TempUnschedulableUntil = &until
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
		account.Extra = codeBuddyForceTokenRefreshExtra("401_invalid")

		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cfg := &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 1}}
		svc := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil)

		rotated := shallowCopyMap(account.Credentials)
		rotated["access_token"] = "bg-rotated-token"
		rotated["expires_at"] = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
		refresher := &tokenRefresherStub{credentials: rotated}

		err := svc.refreshWithRetry(context.Background(), account, refresher, refresher, time.Hour)
		require.NoError(t, err)
		require.Equal(t, 1, repo.updateCredentialsCalls)
		require.Equal(t, 1, repo.updateExtraCalls)
		require.Equal(t, false, repo.lastExtraUpdates[codeBuddyForceTokenRefreshExtraKey])
		require.Equal(t, 1, repo.clearTempCalls)
	})

	t.Run("non_retryable_marks_reauth_and_long_cooldown_without_setting_error", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)
		account.Extra = codeBuddyForceTokenRefreshExtra("401_invalid")

		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cfg := &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 3}}
		svc := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil)

		deniedErr := infraerrors.New(http.StatusBadGateway, "CODEBUDDY_REFRESH_DENIED", "renewal failed: upstream status 401")
		refresher := &tokenRefresherStub{err: deniedErr}

		err := svc.refreshWithRetry(context.Background(), account, refresher, refresher, time.Hour)
		require.Error(t, err)
		require.Zero(t, repo.setErrorCalls)
		require.Equal(t, 1, repo.setTempUnschedCalls)
		require.Equal(t, 1, repo.updateExtraCalls)
		require.Equal(t, true, repo.lastExtraUpdates[codeBuddyReauthRequiredExtraKey])
		require.Equal(t, "CODEBUDDY_REFRESH_DENIED", repo.lastExtraUpdates[codeBuddyReauthRequiredReasonExtraKey])
		require.WithinDuration(t, time.Now().Add(codeBuddyReauthCooldown), repo.lastTempUnschedUntil, 5*time.Second)
	})
}

func TestCodeBuddyShortCooldown(t *testing.T) {
	for _, scenario := range []string{"recent_success", "failed_attempt", "elapsed", "other_account"} {
		t.Run(scenario, func(t *testing.T) {
			account := codeBuddyTokenAccountForTest()
			account.Credentials["expires_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
			account.Credentials["access_token"] = "rejected"
			repo := &codeBuddyFailureRepo{}
			repo.accountsByID = map[int64]*Account{account.ID: account}
			provider := NewCodeBuddyTokenProvider(repo, nil)
			executor := &refreshAPIExecutorStub{err: errors.New("temporary failure")}
			provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil), executor)
			force := func() {
				token, err := provider.ForceRefreshAccessToken(context.Background(), account, "rejected", "checkin_401")
				require.Error(t, err)
				require.Empty(t, token)
			}
			switch scenario {
			case "recent_success":
				account.Credentials["_token_version"] = time.Now().UnixMilli()
				force()
				require.Zero(t, executor.refreshCalls)
				require.Zero(t, repo.setTempUnschedCalls)
			case "failed_attempt":
				force()
				force()
				require.Equal(t, 1, executor.refreshCalls)
				require.Equal(t, 1, repo.setTempUnschedCalls)
			case "elapsed":
				account.Credentials["_token_version"] = time.Now().Add(-31 * time.Second).UnixMilli()
				force()
				require.Equal(t, 1, executor.refreshCalls)
			case "other_account":
				force()
				account = codeBuddyTokenAccountForTest()
				account.ID++
				account.Credentials["access_token"] = "rejected"
				repo.accountsByID[account.ID] = account
				force()
				require.Equal(t, 2, executor.refreshCalls)
			}
		})
	}
}

type codeBuddyAttemptCacheStub struct {
	*grokTokenCacheForProviderTest
	mu       sync.Mutex
	attempts map[string]int64
}

func (c *codeBuddyAttemptCacheStub) AcquireCodeBuddyRefreshAttempt(_ context.Context, cacheKey string, ttl time.Duration) (bool, int64, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempts == nil {
		c.attempts = make(map[string]int64)
	}
	nowMs := time.Now().UnixMilli()
	if prev, ok := c.attempts[cacheKey]; ok && time.Since(time.UnixMilli(prev)) < ttl {
		return false, prev, nil
	}
	c.attempts[cacheKey] = nowMs
	return true, 0, nil
}

func (c *codeBuddyAttemptCacheStub) RecordCodeBuddyRefreshAttempt(_ context.Context, cacheKey string, _ time.Duration) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.attempts == nil {
		c.attempts = make(map[string]int64)
	}
	c.attempts[cacheKey] = time.Now().UnixMilli()
	return nil
}

func TestCodeBuddyShortCooldownCrossInstanceManualAndBackground(t *testing.T) {
	t.Run("cross_instance_shared_attempt_cooldown", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["expires_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
		account.Credentials["access_token"] = "rejected"
		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		sharedCache := &codeBuddyAttemptCacheStub{
			grokTokenCacheForProviderTest: &grokTokenCacheForProviderTest{lockResult: true},
		}

		execA := &refreshAPIExecutorStub{err: errors.New("temporary failure")}
		providerA := NewCodeBuddyTokenProvider(repo, sharedCache)
		providerA.SetRefreshAPI(NewOAuthRefreshAPI(repo, sharedCache), execA)

		execB := &refreshAPIExecutorStub{err: errors.New("temporary failure")}
		providerB := NewCodeBuddyTokenProvider(repo, sharedCache)
		providerB.SetRefreshAPI(NewOAuthRefreshAPI(repo, sharedCache), execB)

		_, err := providerA.ForceRefreshAccessToken(context.Background(), account, "rejected", "checkin_401")
		require.Error(t, err)
		require.Equal(t, 1, execA.refreshCalls)
		require.Equal(t, 1, repo.setTempUnschedCalls)

		_, err = providerB.ForceRefreshAccessToken(context.Background(), account, "rejected", "quota_401")
		require.ErrorIs(t, err, errCodeBuddyRefreshCooldown)
		require.Zero(t, execB.refreshCalls)
		require.Equal(t, 1, repo.setTempUnschedCalls)
	})

	t.Run("manual_refresh_bypasses_cooldown_and_sets_cooldown_for_auto", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "old-token"
		account.Credentials["expires_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
		account.Credentials["_token_version"] = time.Now().UnixMilli()
		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		rotated := shallowCopyMap(account.Credentials)
		rotated["access_token"] = "manual-new-token"
		executor := &refreshAPIExecutorStub{credentials: rotated}
		api := NewOAuthRefreshAPI(repo, nil)
		provider := NewCodeBuddyTokenProvider(repo, nil)
		provider.SetRefreshAPI(api, executor)
		admin := &adminServiceImpl{accountRepo: repo, codeBuddyTokenProvider: provider}

		updated, err := admin.RefreshCodeBuddyAccount(context.Background(), account)
		require.NoError(t, err)
		require.Equal(t, "manual-new-token", updated.GetCodeBuddyAccessToken())
		require.Equal(t, 1, executor.refreshCalls)

		// Immediate automatic force refresh for the newly minted token must be suppressed by 30s cooldown.
		token, err := provider.ForceRefreshAccessToken(context.Background(), updated, "manual-new-token", "models_config_401")
		require.ErrorIs(t, err, errCodeBuddyRefreshCooldown)
		require.Empty(t, token)
		require.Equal(t, 1, executor.refreshCalls)
		require.Zero(t, repo.setTempUnschedCalls)
	})

	t.Run("background_refresh_skips_active_cooldown_and_stops_retry_within_30s", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["expires_at"] = time.Now().Add(10 * time.Minute).Format(time.RFC3339)
		account.Credentials["_token_version"] = time.Now().UnixMilli()
		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cfg := &config.Config{TokenRefresh: config.TokenRefreshConfig{MaxRetries: 3}}
		svc := NewTokenRefreshService(repo, nil, nil, nil, nil, nil, nil, nil, cfg, nil, nil)
		svc.SetRefreshAPI(NewOAuthRefreshAPI(repo, nil))

		refresher := &tokenRefresherStub{err: errors.New("temporary failure")}
		err := svc.refreshWithRetry(context.Background(), account, refresher, refresher, time.Hour)
		require.ErrorIs(t, err, errRefreshSkipped)
		require.Zero(t, refresher.calls)
		require.Zero(t, repo.setTempUnschedCalls)

		// Clear _token_version so attempt 1 executes, fails transiently, and attempt 2 stops cleanly on 30s attempt-cooldown.
		delete(account.Credentials, "_token_version")
		err = svc.refreshWithRetry(context.Background(), account, refresher, refresher, time.Hour)
		require.Error(t, err)
		require.Equal(t, 1, refresher.calls)
		require.Equal(t, 1, repo.setTempUnschedCalls)
	})
}

func TestCodeBuddyRefreshDiagnosticsSanitized(t *testing.T) {
	var buf bytes.Buffer
	prevLogger := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&buf, &slog.HandlerOptions{Level: slog.LevelInfo})))
	t.Cleanup(func() { slog.SetDefault(prevLogger) })

	const (
		oldAccess  = "old-secret-access-token-999"
		oldRefresh = "old-secret-refresh-token-999"
		newAccess  = "new-secret-access-token-888"
		newRefresh = "new-secret-refresh-token-888"
		errSecret  = "leaked-upstream-token-777"
	)

	account := codeBuddyTokenAccountForTest()
	account.ID = 7001
	account.Credentials["access_token"] = oldAccess
	account.Credentials["refresh_token"] = oldRefresh
	account.Credentials["expires_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
	account.Credentials["_token_version"] = time.Now().Add(-60 * time.Second).UnixMilli()

	repo := &codeBuddyFailureRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}

	rotated := shallowCopyMap(account.Credentials)
	rotated["access_token"] = newAccess
	rotated["refresh_token"] = newRefresh

	api := NewOAuthRefreshAPI(repo, nil)
	provider := NewCodeBuddyTokenProvider(repo, nil)
	provider.SetRefreshAPI(api, &refreshAPIExecutorStub{credentials: rotated})

	token, err := provider.ForceRefreshAccessToken(context.Background(), account, oldAccess, "quota_401")
	require.NoError(t, err)
	require.Equal(t, newAccess, token)

	// Trigger success-cooldown immediately.
	_, err = provider.ForceRefreshAccessToken(context.Background(), repo.accountsByID[account.ID], newAccess, "checkin_401")
	require.ErrorIs(t, err, errCodeBuddyRefreshCooldown)

	// Trigger a failure whose error text includes a secret, followed by attempt-cooldown.
	account2 := codeBuddyTokenAccountForTest()
	account2.ID = 7002
	account2.Credentials["access_token"] = oldAccess
	account2.Credentials["refresh_token"] = oldRefresh
	account2.Credentials["expires_at"] = time.Now().Add(time.Hour).Format(time.RFC3339)
	repo.accountsByID[account2.ID] = account2
	provider2 := NewCodeBuddyTokenProvider(repo, nil)
	provider2.SetRefreshAPI(api, &refreshAPIExecutorStub{err: errors.New("upstream failed: " + errSecret)})

	_, err = provider2.ForceRefreshAccessToken(context.Background(), account2, oldAccess, "models_config_401")
	require.Error(t, err)
	_, err = provider2.ForceRefreshAccessToken(context.Background(), account2, oldAccess, "models_config_401")
	require.ErrorIs(t, err, errCodeBuddyRefreshCooldown)

	rawLogs := buf.String()
	for _, secret := range []string{oldAccess, oldRefresh, newAccess, newRefresh, errSecret} {
		require.NotContains(t, rawLogs, secret, "refresh diagnostic logs must never leak credentials")
	}

	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(rawLogs), "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		var rec map[string]any
		require.NoError(t, json.Unmarshal([]byte(line), &rec))
		if rec["msg"] == "codebuddy_oauth_refresh" {
			records = append(records, rec)
		}
	}
	require.Len(t, records, 4)

	require.Equal(t, "quota_401", records[0]["trigger"])
	require.Equal(t, "refreshed", records[0]["outcome"])
	require.Equal(t, true, records[0]["access_token_rotated"])
	require.Equal(t, true, records[0]["refresh_token_rotated"])
	require.GreaterOrEqual(t, records[0]["since_last_refresh_ms"].(float64), float64(50000))

	require.Equal(t, "checkin_401", records[1]["trigger"])
	require.Equal(t, "skipped_success_cooldown", records[1]["outcome"])
	require.Greater(t, records[1]["cooldown_remaining_ms"].(float64), float64(0))

	require.Equal(t, "models_config_401", records[2]["trigger"])
	require.Equal(t, "failed", records[2]["outcome"])
	require.Equal(t, "refresh_error", records[2]["error_reason"])

	require.Equal(t, "models_config_401", records[3]["trigger"])
	require.Equal(t, "skipped_attempt_cooldown", records[3]["outcome"])
	require.Greater(t, records[3]["cooldown_remaining_ms"].(float64), float64(0))
}

func TestCodeBuddyReauthBlocksAutomaticRenewal(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	account.Extra = codeBuddyForceTokenRefreshExtra("401")
	account.Extra[codeBuddyReauthRequiredExtraKey] = true
	until := time.Now().Add(time.Hour)
	account.TempUnschedulableUntil = &until
	refresher := NewCodeBuddyTokenRefresher(nil)
	require.False(t, refresher.NeedsRefresh(account, time.Hour))
	repo := &codeBuddyFailureRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	cache := &grokTokenCacheForProviderTest{lockResult: true, token: "cached"}
	executor := &refreshAPIExecutorStub{needsRefresh: true}
	provider := NewCodeBuddyTokenProvider(repo, cache)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)
	_, err := provider.GetAccessToken(context.Background(), account)
	require.Error(t, err)
	stale := snapshotOAuthRefreshAccount(account)
	stale.Extra = nil
	_, err = provider.ForceRefreshAccessToken(context.Background(), stale, "rejected", "401")
	require.Error(t, err)
	require.Zero(t, executor.refreshCalls)
	until = time.Now().Add(-time.Minute)
	require.True(t, refresher.NeedsRefresh(account, time.Hour))
}

func TestCodeBuddyReauthOnlyClearsOnRotation(t *testing.T) {
	account := codeBuddyTokenAccountForTest()
	account.Extra = codeBuddyReauthRequiredExtra("CODEBUDDY_REFRESH_DENIED")
	repo := &codeBuddyFailureRepo{}
	repo.accountsByID = map[int64]*Account{account.ID: account}
	rotated := shallowCopyMap(account.Credentials)
	rotated["access_token"] = "new-access"
	cache := &grokTokenCacheForProviderTest{lockResult: true}
	provider := NewCodeBuddyTokenProvider(repo, cache)
	provider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), &refreshAPIExecutorStub{credentials: rotated})
	admin := &adminServiceImpl{accountRepo: repo, codeBuddyTokenProvider: provider}
	current, err := admin.RefreshCodeBuddyAccount(context.Background(), account)
	require.NoError(t, err)
	require.False(t, current.getExtraBool(codeBuddyReauthRequiredExtraKey))
	require.True(t, isNonRetryableRefreshError(infraerrors.New(502, "CODEBUDDY_REFRESH_REVOKED", "revoked")))
}

func TestDuplicateAccountExtraDropsCodeBuddyForceRefreshKeys(t *testing.T) {
	cloned, err := duplicateAccountExtra(map[string]any{
		codeBuddyReauthRequiredExtraKey:          true,
		codeBuddyReauthRequiredReasonExtraKey:    "denied",
		codeBuddyReauthRequiredAtExtraKey:        "now",
		codeBuddyForceTokenRefreshExtraKey:       true,
		codeBuddyForceTokenRefreshReasonExtraKey: "401_invalid",
		codeBuddyForceTokenRefreshAtExtraKey:     "2026-12-31T00:00:00Z",
		"custom_keep":                            "yes",
	})
	require.NoError(t, err)
	require.Equal(t, map[string]any{"custom_keep": "yes"}, cloned)
}
