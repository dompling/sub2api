package service

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
)

type codeBuddyBillingResourceFetcher func(ctx context.Context, accessToken, userID, proxyURL string) (*codebuddy.BillingUserResourceResponse, *codebuddy.BillingUsage, error)

// CodeBuddyQuotaFetcher 从 workbuddy.cn 计费接口获取 CodeBuddy 账号额度。
type CodeBuddyQuotaFetcher struct {
	tokenProvider     *CodeBuddyTokenProvider
	fetchUserResource codeBuddyBillingResourceFetcher
}

// NewCodeBuddyQuotaFetcher 创建 CodeBuddyQuotaFetcher。
func NewCodeBuddyQuotaFetcher() *CodeBuddyQuotaFetcher {
	return &CodeBuddyQuotaFetcher{}
}

// SetTokenProvider 注入 CodeBuddyTokenProvider，使额度查询支持按需刷新与 401 强制换票重试。
func (f *CodeBuddyQuotaFetcher) SetTokenProvider(provider *CodeBuddyTokenProvider) {
	if f == nil {
		return
	}
	f.tokenProvider = provider
}

// CanFetch 检查是否可以获取此账户的额度。
func (f *CodeBuddyQuotaFetcher) CanFetch(account *Account) bool {
	if account == nil || account.Platform != PlatformCodeBuddy {
		return false
	}
	// 使用 OAuth access_token（Bearer）即可拉取 workbuddy.cn 计费额度；
	// 已注入 tokenProvider 且存在 refresh_token 时允许按需换票后再查。
	if account.GetCodeBuddyAccessToken() != "" {
		return true
	}
	return f != nil && f.tokenProvider != nil && account.IsCodeBuddyOAuth() && strings.TrimSpace(account.GetCodeBuddyRefreshToken()) != ""
}

// GetProxyURL keeps billing requests on the account's configured proxy.
func (f *CodeBuddyQuotaFetcher) GetProxyURL(_ context.Context, account *Account) string {
	if account != nil && account.Proxy != nil {
		return account.Proxy.URL()
	}
	return ""
}

// FetchQuota 获取 CodeBuddy 账户额度信息。
func (f *CodeBuddyQuotaFetcher) FetchQuota(ctx context.Context, account *Account, proxyURL string) (*QuotaResult, error) {
	if account.ProxyID != nil && account.Proxy == nil && proxyURL == "" {
		return nil, fmt.Errorf("codebuddy billing: configured account proxy is unavailable")
	}
	accessToken := account.GetCodeBuddyAccessToken()
	if f.tokenProvider != nil && account.IsCodeBuddyOAuth() {
		token, err := f.tokenProvider.GetAccessToken(ctx, account)
		if err != nil {
			return nil, fmt.Errorf("codebuddy billing: failed to obtain access token: %w", err)
		}
		accessToken = token
	}
	userID := account.GetCredential("uid")
	if accessToken == "" {
		return nil, fmt.Errorf("codebuddy billing: missing access token (account %d needs to re-authorize)", account.ID)
	}
	if userID == "" {
		return nil, fmt.Errorf("codebuddy billing: empty user id (account %d is missing the 'uid' credential; please re-authorize the account)", account.ID)
	}

	fetchFn := f.fetchUserResource
	if fetchFn == nil {
		fetchFn = codebuddy.GetUserResource
	}
	raw, usage, err := fetchFn(ctx, accessToken, userID, proxyURL)
	if err != nil && f.tokenProvider != nil && account.IsCodeBuddyOAuth() && isCodeBuddyBillingUnauthorized(err) {
		if refreshedToken, refreshErr := f.tokenProvider.ForceRefreshAccessToken(ctx, account, accessToken, "quota_401"); refreshErr == nil && strings.TrimSpace(refreshedToken) != "" {
			raw, usage, err = fetchFn(ctx, refreshedToken, userID, proxyURL)
		}
	}
	if err != nil {
		return nil, err
	}

	now := time.Now()
	info := &UsageInfo{
		Source:    "active",
		UpdatedAt: &now,
		AICredits: []AICredit{
			{
				CreditType: "CodeBuddy Credits",
				Amount:     usage.Remaining,
			},
		},
		CodeBuddyUsage: &CodeBuddyUsageInfo{
			TotalCapacity: usage.TotalCapacity,
			Remaining:     usage.Remaining,
			Used:          usage.Used,
			AccountCount:  usage.AccountCount,
			TotalDosage:   rawUsage(raw),
		},
	}

	var rawMap map[string]any
	if raw != nil {
		// 保留原始响应以便排查。
		b, _ := json.Marshal(raw)
		_ = json.Unmarshal(b, &rawMap)
	}

	return &QuotaResult{
		UsageInfo: info,
		Raw:       rawMap,
	}, nil
}

func rawUsage(raw *codebuddy.BillingUserResourceResponse) float64 {
	if raw == nil {
		return 0
	}
	return raw.Data.Response.Data.TotalDosage
}

func isCodeBuddyBillingUnauthorized(err error) bool {
	var statusErr *codebuddy.BillingHTTPStatusError
	return errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusUnauthorized
}
