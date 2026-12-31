//go:build unit

package service

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
	"github.com/stretchr/testify/require"
)

type codeBuddyUsageTransportFunc func(*http.Request) (*http.Response, error)

func (f codeBuddyUsageTransportFunc) RoundTrip(r *http.Request) (*http.Response, error) {
	return f(r)
}

func TestCodeBuddyUsageDoesNotBypassConfiguredProxy(t *testing.T) {
	var directCalls atomic.Int32
	previous := http.DefaultTransport
	http.DefaultTransport = codeBuddyUsageTransportFunc(func(r *http.Request) (*http.Response, error) {
		directCalls.Add(1)
		return &http.Response{StatusCode: http.StatusOK, Header: make(http.Header),
			Body: io.NopCloser(strings.NewReader(`{"code":0,"data":{"Response":{"Data":{"Accounts":[]}}}}`))}, nil
	})
	t.Cleanup(func() { http.DefaultTransport = previous })

	for _, missing := range []bool{false, true} {
		account := &Account{ID: 73, Platform: PlatformCodeBuddy, Type: AccountTypeOAuth,
			Credentials: map[string]any{"access_token": "synthetic-token", "uid": "synthetic-user"}}
		proxyID := int64(9)
		account.ProxyID = &proxyID
		if !missing {
			account.Proxy = &Proxy{ID: proxyID, Protocol: "file", Host: "localhost", Port: 1080, Username: "user", Password: "proxy-secret"}
		}
		svc := &AccountUsageService{codebuddyQuotaFetcher: NewCodeBuddyQuotaFetcher(), cache: NewUsageCache()}
		usage, err := svc.getCodeBuddyUsage(context.Background(), account, true)
		require.NoError(t, err)
		require.NotEmpty(t, usage.Error)
		require.NotContains(t, usage.Error, "proxy-secret")
		require.Zero(t, directCalls.Load(), "configured proxy failure must not send billing credentials directly")
	}
}

func TestCodeBuddyQuotaFetcherUsesAccountProxy(t *testing.T) {
	fetcher := NewCodeBuddyQuotaFetcher()
	account := &Account{Proxy: &Proxy{Protocol: "http", Host: "localhost", Port: 1080}}
	require.Equal(t, account.Proxy.URL(), fetcher.GetProxyURL(context.Background(), account))
	require.Empty(t, fetcher.GetProxyURL(context.Background(), &Account{}))
}

func TestCodeBuddyQuotaFetcher401ForcesRefreshAndRetriesOnce(t *testing.T) {
	t.Run("refresh_succeeds_and_retries", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "stale-quota-token"
		account.Credentials["uid"] = "cb-user-quota"
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)

		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cache := &grokTokenCacheForProviderTest{lockResult: true, token: "stale-quota-token"}
		rotated := shallowCopyMap(account.Credentials)
		rotated["access_token"] = "fresh-quota-token"
		rotated["expires_at"] = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
		executor := &refreshAPIExecutorStub{needsRefresh: false, credentials: rotated}

		tokenProvider := NewCodeBuddyTokenProvider(repo, cache)
		tokenProvider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		var seenTokens []string
		fetcher := NewCodeBuddyQuotaFetcher()
		fetcher.SetTokenProvider(tokenProvider)
		fetcher.fetchUserResource = func(_ context.Context, accessToken, userID, _ string) (*codebuddy.BillingUserResourceResponse, *codebuddy.BillingUsage, error) {
			seenTokens = append(seenTokens, accessToken)
			require.Equal(t, "cb-user-quota", userID)
			if len(seenTokens) == 1 {
				return nil, nil, &codebuddy.BillingHTTPStatusError{StatusCode: http.StatusUnauthorized, Body: "unauthorized"}
			}
			return &codebuddy.BillingUserResourceResponse{}, &codebuddy.BillingUsage{Remaining: 88, TotalCapacity: 100}, nil
		}

		res, err := fetcher.FetchQuota(context.Background(), account, "")
		require.NoError(t, err)
		require.NotNil(t, res)
		require.NotNil(t, res.UsageInfo.CodeBuddyUsage)
		require.Equal(t, float64(88), res.UsageInfo.CodeBuddyUsage.Remaining)
		require.Equal(t, []string{"stale-quota-token", "fresh-quota-token"}, seenTokens)
		require.Equal(t, 1, executor.refreshCalls)
	})

	t.Run("refresh_failure_propagates_401", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "stale-quota-token"
		account.Credentials["uid"] = "cb-user-quota"
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)

		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cache := &grokTokenCacheForProviderTest{lockResult: true}
		executor := &refreshAPIExecutorStub{needsRefresh: false, err: errors.New("refresh failed")}

		tokenProvider := NewCodeBuddyTokenProvider(repo, cache)
		tokenProvider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		calls := 0
		fetcher := NewCodeBuddyQuotaFetcher()
		fetcher.SetTokenProvider(tokenProvider)
		fetcher.fetchUserResource = func(_ context.Context, _, _, _ string) (*codebuddy.BillingUserResourceResponse, *codebuddy.BillingUsage, error) {
			calls++
			return nil, nil, &codebuddy.BillingHTTPStatusError{StatusCode: http.StatusUnauthorized, Body: "unauthorized"}
		}

		res, err := fetcher.FetchQuota(context.Background(), account, "")
		require.Error(t, err)
		require.Nil(t, res)
		require.True(t, isCodeBuddyBillingUnauthorized(err))
		require.Equal(t, 1, calls)
		require.Equal(t, 1, executor.refreshCalls)
	})

	t.Run("can_fetch_with_refresh_token_when_provider_wired", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		delete(account.Credentials, "access_token")
		fetcher := NewCodeBuddyQuotaFetcher()
		require.False(t, fetcher.CanFetch(account))
		fetcher.SetTokenProvider(NewCodeBuddyTokenProvider(nil, nil))
		require.True(t, fetcher.CanFetch(account))
	})
}
