//go:build unit

package service

import (
	"context"
	"encoding/base64"
	"errors"
	"net/http"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
	"github.com/stretchr/testify/require"
)

func TestWorkBuddyCheckinOutcome(t *testing.T) {
	for _, tc := range []struct {
		name       string
		httpStatus int
		code       *int
		err        error
		want       string
	}{
		{"success", 200, new(int), nil, CheckinSuccess},
		{"already_1001", 400, checkinTestCode(1001), nil, CheckinAlready},
		{"already_10001", 400, checkinTestCode(10001), nil, CheckinAlready},
		{"already_message", 400, nil, nil, CheckinFailed},
		{"not_eligible", 400, checkinTestCode(1002), nil, CheckinNotEligible},
		{"ended", 400, checkinTestCode(1003), nil, CheckinEnded},
		{"unauthorized", 401, nil, nil, CheckinAuthRequired},
		{"forbidden", 403, nil, nil, CheckinNotEligible},
		{"rate_limited", 429, nil, nil, CheckinFailed},
		{"missing_code", http.StatusOK, nil, nil, CheckinFailed},
		{"invalid_body", 200, new(int), errors.New("invalid body"), CheckinFailed},
		{"network", 0, nil, errors.New("network"), CheckinRetry},
		{"server", 503, nil, nil, CheckinRetry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := codebuddy.WorkBuddyCheckinResponse{Code: tc.code}
			body.Data.Credit = 100
			result := classifyWorkBuddyCheckin(tc.httpStatus, body, tc.err)
			require.Equal(t, tc.want, result.Status)
			if tc.want == CheckinSuccess {
				require.Equal(t, float64(100), result.Credit)
			} else {
				require.Zero(t, result.Credit)
			}
		})
	}
}
func checkinTestCode(v int) *int { return &v }

func TestWorkBuddyCheckinSupportsOnlyEligibleAccounts(t *testing.T) {
	p := NewWorkBuddyCheckinProvider(nil)
	valid := Account{Platform: PlatformCodeBuddy, Type: AccountTypeOAuth, Status: StatusActive}
	require.True(t, p.Supports(&valid))
	require.False(t, p.Supports(nil))
	other := valid
	other.Platform = PlatformOpenAI
	require.False(t, p.Supports(&other))
	other = valid
	other.Type = AccountTypeAPIKey
	require.False(t, p.Supports(&other))
	other = valid
	other.Status = "disabled"
	require.True(t, p.Supports(&other))
	other = valid
	parent := int64(1)
	other.ParentAccountID = &parent
	require.False(t, p.Supports(&other))
}

func TestWorkBuddyCheckinAlreadyRecognizesProviderMessage(t *testing.T) {
	body := codebuddy.WorkBuddyCheckinResponse{Message: "今日已签到"}
	require.Equal(t, CheckinAlready, classifyWorkBuddyCheckin(400, body, nil).Status)
	body.Message = "今日已领取"
	require.Equal(t, CheckinAlready, classifyWorkBuddyCheckin(400, body, nil).Status)
}

func TestWorkBuddyJWTSubjectFallback(t *testing.T) {
	payload := base64.RawURLEncoding.EncodeToString([]byte(`{"sub":"workbuddy-user"}`))
	require.Equal(t, "workbuddy-user", workBuddyJWTSubject("header."+payload+".signature"))
	require.Empty(t, workBuddyJWTSubject("not-a-jwt"))
}

func TestWorkBuddyCheckin_401ForcesRefreshAndRetriesOnce(t *testing.T) {
	t.Run("refresh_succeeds_and_retry_checks_in", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "stale-checkin-token"
		account.Credentials["uid"] = "cb-user-1"
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)

		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cache := &grokTokenCacheForProviderTest{lockResult: true, token: "stale-checkin-token"}
		rotated := shallowCopyMap(account.Credentials)
		rotated["access_token"] = "fresh-checkin-token"
		rotated["expires_at"] = time.Now().Add(24 * time.Hour).UTC().Format(time.RFC3339)
		executor := &refreshAPIExecutorStub{needsRefresh: false, credentials: rotated}

		tokenProvider := NewCodeBuddyTokenProvider(repo, cache)
		tokenProvider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		var seenTokens []string
		provider := NewWorkBuddyCheckinProvider(tokenProvider)
		provider.dailyCheckin = func(_ context.Context, token, uid, _, _, _, _ string) (int, codebuddy.WorkBuddyCheckinResponse, error) {
			seenTokens = append(seenTokens, token)
			require.Equal(t, "cb-user-1", uid)
			if len(seenTokens) == 1 {
				return http.StatusUnauthorized, codebuddy.WorkBuddyCheckinResponse{}, nil
			}
			var resp codebuddy.WorkBuddyCheckinResponse
			resp.Code = checkinTestCode(0)
			resp.Data.Credit = 42
			return http.StatusOK, resp, nil
		}

		outcome := provider.Checkin(context.Background(), account)
		require.Equal(t, CheckinSuccess, outcome.Status)
		require.Equal(t, float64(42), outcome.Credit)
		require.Equal(t, []string{"stale-checkin-token", "fresh-checkin-token"}, seenTokens)
		require.Equal(t, 1, executor.refreshCalls)
	})

	t.Run("refresh_failure_returns_auth_required", func(t *testing.T) {
		account := codeBuddyTokenAccountForTest()
		account.Credentials["access_token"] = "stale-checkin-token"
		account.Credentials["uid"] = "cb-user-1"
		account.Credentials["expires_at"] = time.Now().Add(12 * time.Hour).UTC().Format(time.RFC3339)

		repo := &codeBuddyFailureRepo{}
		repo.accountsByID = map[int64]*Account{account.ID: account}
		cache := &grokTokenCacheForProviderTest{lockResult: true}
		executor := &refreshAPIExecutorStub{needsRefresh: false, err: errors.New("refresh denied")}

		tokenProvider := NewCodeBuddyTokenProvider(repo, cache)
		tokenProvider.SetRefreshAPI(NewOAuthRefreshAPI(repo, cache), executor)

		calls := 0
		provider := NewWorkBuddyCheckinProvider(tokenProvider)
		provider.dailyCheckin = func(_ context.Context, _, _, _, _, _, _ string) (int, codebuddy.WorkBuddyCheckinResponse, error) {
			calls++
			return http.StatusUnauthorized, codebuddy.WorkBuddyCheckinResponse{}, nil
		}

		outcome := provider.Checkin(context.Background(), account)
		require.Equal(t, CheckinAuthRequired, outcome.Status)
		require.Equal(t, 1, calls)
		require.Equal(t, 1, executor.refreshCalls)
	})
}
