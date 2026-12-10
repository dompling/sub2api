//go:build unit

package service

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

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
