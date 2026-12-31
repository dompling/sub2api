//go:build unit

package service

import (
	"context"
	"errors"
	"net/http"
	"reflect"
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
