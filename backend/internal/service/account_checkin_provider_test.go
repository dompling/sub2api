//go:build unit

package service

import (
	"encoding/base64"
	"errors"
	"net/http"
	"testing"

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
	require.False(t, p.Supports(&other))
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
