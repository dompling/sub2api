package service

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
)

const (
	CheckinSuccess      = "success"
	CheckinAlready      = "already"
	CheckinRetry        = "retry"
	CheckinFailed       = "failed"
	CheckinNotEligible  = "not_eligible"
	CheckinEnded        = "event_ended"
	CheckinAuthRequired = "auth_required"
)

// AccountCheckinProvider is the only provider-specific extension point.
// The scheduler and UI discover supported providers from this registry.
type AccountCheckinProvider interface {
	ID() string
	Label() string
	Platform() string
	Location() *time.Location
	Supports(*Account) bool
	Checkin(context.Context, *Account) CheckinOutcome
}

type CheckinOutcome struct {
	Status string  `json:"status"`
	Credit float64 `json:"credit"`
	Detail string  `json:"detail"`
}

type workBuddyDailyCheckinFunc func(ctx context.Context, token, uid, domain, enterpriseID, deviceToken, proxyURL string) (int, codebuddy.WorkBuddyCheckinResponse, error)

type WorkBuddyCheckinProvider struct {
	tokens       *CodeBuddyTokenProvider
	dailyCheckin workBuddyDailyCheckinFunc
}

func NewWorkBuddyCheckinProvider(tokens *CodeBuddyTokenProvider) *WorkBuddyCheckinProvider {
	return &WorkBuddyCheckinProvider{tokens: tokens}
}
func (*WorkBuddyCheckinProvider) ID() string       { return "workbuddy" }
func (*WorkBuddyCheckinProvider) Label() string    { return "CodeBuddy / WorkBuddy" }
func (*WorkBuddyCheckinProvider) Platform() string { return PlatformCodeBuddy }
func (*WorkBuddyCheckinProvider) Location() *time.Location {
	// China uses UTC+8 year-round. The reset boundary is based on the provided
	// script's activity dates; verify it against the live provider.
	return time.FixedZone("Asia/Shanghai", 8*60*60)
}

// Only a claimed administrator request may use credentials of an inactive
// primary CodeBuddy account. Bind the exception to the claimed account ID.
type manualWorkBuddyCheckinKey struct{}

func oauthRefreshAccountAllowed(ctx context.Context, a *Account) bool {
	id, ok := ctx.Value(manualWorkBuddyCheckinKey{}).(int64)
	if !ok {
		return a != nil && a.IsActive()
	}
	return a != nil && a.ID == id && a.IsCodeBuddyOAuth() && a.ParentAccountID == nil
}

func (*WorkBuddyCheckinProvider) Supports(a *Account) bool {
	return a != nil && a.Platform == PlatformCodeBuddy && a.Type == AccountTypeOAuth &&
		a.ParentAccountID == nil
}
func (p *WorkBuddyCheckinProvider) Checkin(ctx context.Context, a *Account) CheckinOutcome {
	if !p.Supports(a) {
		return CheckinOutcome{Status: CheckinNotEligible, Detail: "Account not eligible"}
	}
	if p.tokens == nil {
		return CheckinOutcome{Status: CheckinFailed, Detail: "Token provider unavailable"}
	}
	if a.ProxyID != nil && a.Proxy == nil {
		return CheckinOutcome{Status: CheckinFailed, Detail: "Configured proxy unavailable"}
	}
	token, err := p.tokens.GetAccessToken(ctx, a)
	if err != nil {
		return CheckinOutcome{Status: CheckinAuthRequired, Detail: "Unable to obtain OAuth token; check authorization"}
	}
	uid := workBuddyAccountValue(a, "uid")
	if uid == "" {
		uid = workBuddyJWTSubject(token)
	}
	if uid == "" {
		return CheckinOutcome{Status: CheckinAuthRequired, Detail: "Missing account uid; reauthorize"}
	}
	proxy := ""
	if a.Proxy != nil {
		proxy = a.Proxy.URL()
	}
	enterpriseID := workBuddyAccountValue(a, "enterpriseId", "enterprise_id")
	deviceToken := workBuddyAccountValue(a, "deviceToken", "device_token")
	if deviceToken == "" {
		deviceToken = strings.TrimSpace(os.Getenv("WORKBUDDY_DEVICE_TOKEN"))
	}
	checkinFn := p.dailyCheckin
	if checkinFn == nil {
		checkinFn = codebuddy.DailyCheckin
	}
	status, body, err := checkinFn(ctx, token, uid, a.GetCredential("domain"), enterpriseID, deviceToken, proxy)
	if status == http.StatusUnauthorized {
		if refreshedToken, refreshErr := p.tokens.ForceRefreshAccessToken(ctx, a, token, "checkin_401"); refreshErr == nil && strings.TrimSpace(refreshedToken) != "" {
			retryUID := workBuddyAccountValue(a, "uid")
			if retryUID == "" {
				retryUID = workBuddyJWTSubject(refreshedToken)
			}
			if retryUID == "" {
				retryUID = uid
			}
			status, body, err = checkinFn(ctx, refreshedToken, retryUID, a.GetCredential("domain"), enterpriseID, deviceToken, proxy)
		}
	}
	return classifyWorkBuddyCheckin(status, body, err)
}

func classifyWorkBuddyCheckin(status int, body codebuddy.WorkBuddyCheckinResponse, err error) CheckinOutcome {
	if status == http.StatusUnauthorized {
		return CheckinOutcome{Status: CheckinAuthRequired, Detail: "OAuth authorization expired"}
	}
	if status == http.StatusForbidden {
		return CheckinOutcome{Status: CheckinNotEligible, Detail: "Provider refused the request"}
	}
	if err == nil && (strings.Contains(body.Message, "已签") || strings.Contains(body.Message, "已领")) {
		return CheckinOutcome{Status: CheckinAlready, Detail: "Already checked in today"}
	}
	if body.Code != nil && err == nil {
		switch *body.Code {
		case 1001, 10001:
			return CheckinOutcome{Status: CheckinAlready, Detail: "Already checked in today"}
		case 1002:
			return CheckinOutcome{Status: CheckinNotEligible, Detail: "Not eligible for this activity"}
		case 1003:
			return CheckinOutcome{Status: CheckinEnded, Detail: "Activity ended"}
		case 0:
			if status == http.StatusOK {
				credit := body.Data.Credit
				if credit == 0 {
					credit = body.Credit
				}
				return CheckinOutcome{Status: CheckinSuccess, Credit: credit, Detail: "Checked in"}
			}
		}
	}
	if status == http.StatusTooManyRequests {
		return CheckinOutcome{Status: CheckinFailed, Detail: "Provider rate limit; no automatic retry today"}
	}
	if status == 0 || status >= 500 {
		return CheckinOutcome{Status: CheckinRetry, Detail: "Temporary network or provider failure"}
	}
	return CheckinOutcome{Status: CheckinFailed, Detail: fmt.Sprintf("Unexpected check-in response (HTTP %d)", status)}
}

// workBuddyAccountValue reads optional account metadata from either the
// provider credential map or the account's auxiliary metadata.
func workBuddyAccountValue(a *Account, keys ...string) string {
	if a == nil {
		return ""
	}
	for _, key := range keys {
		if value := strings.TrimSpace(a.GetCredential(key)); value != "" {
			return value
		}
		if a.Extra != nil {
			if value, ok := a.Extra[key].(string); ok && strings.TrimSpace(value) != "" {
				return strings.TrimSpace(value)
			}
		}
	}
	return ""
}

// workBuddyJWTSubject mirrors the script's uid fallback. The token is still
// sent unchanged for server-side signature validation; this only reads sub.
func workBuddyJWTSubject(token string) string {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return ""
	}
	payload, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Subject string `json:"sub"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return ""
	}
	return strings.TrimSpace(claims.Subject)
}
