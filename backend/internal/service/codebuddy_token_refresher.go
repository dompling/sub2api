package service

import (
	"context"
	"errors"
	"log/slog"
	"strconv"
	"strings"
	"time"
)

const (
	codeBuddyTokenRefreshSkew = time.Hour

	codeBuddyForceTokenRefreshExtraKey       = "codebuddy_force_token_refresh"
	codeBuddyForceTokenRefreshReasonExtraKey = "codebuddy_force_token_refresh_reason"
	codeBuddyForceTokenRefreshAtExtraKey     = "codebuddy_force_token_refresh_at"
)

// CodeBuddyTokenRefresher 实现 TokenRefresher / OAuthRefreshExecutor 接口。
type CodeBuddyTokenRefresher struct {
	codeBuddyOAuthService CodeBuddyOAuthTokenService
}

func NewCodeBuddyTokenRefresher(codeBuddyOAuthService CodeBuddyOAuthTokenService) *CodeBuddyTokenRefresher {
	return &CodeBuddyTokenRefresher{codeBuddyOAuthService: codeBuddyOAuthService}
}

func (r *CodeBuddyTokenRefresher) CacheKey(account *Account) string {
	return CodeBuddyTokenCacheKey(account)
}

func (r *CodeBuddyTokenRefresher) CanRefresh(account *Account) bool {
	return account != nil && account.Platform == PlatformCodeBuddy && account.Type == AccountTypeOAuth
}

func (r *CodeBuddyTokenRefresher) NeedsRefresh(account *Account, refreshWindow time.Duration) bool {
	if account == nil || strings.TrimSpace(account.GetCodeBuddyRefreshToken()) == "" {
		return false
	}
	if accountNeedsCodeBuddyForceTokenRefresh(account) {
		return true
	}
	expiresAt := account.GetCredentialAsTime("expires_at")
	if expiresAt == nil {
		return true
	}
	if refreshWindow < codeBuddyTokenRefreshSkew {
		refreshWindow = codeBuddyTokenRefreshSkew
	}
	return time.Until(*expiresAt) < refreshWindow
}

func accountNeedsCodeBuddyForceTokenRefresh(account *Account) bool {
	return account != nil &&
		account.Platform == PlatformCodeBuddy &&
		account.Type == AccountTypeOAuth &&
		account.getExtraBool(codeBuddyForceTokenRefreshExtraKey)
}

func codeBuddyForceTokenRefreshExtra(reason string) map[string]any {
	return map[string]any{
		codeBuddyForceTokenRefreshExtraKey:       true,
		codeBuddyForceTokenRefreshReasonExtraKey: reason,
		codeBuddyForceTokenRefreshAtExtraKey:     time.Now().UTC().Format(time.RFC3339),
	}
}

func clearCodeBuddyForceTokenRefreshExtra() map[string]any {
	return map[string]any{
		codeBuddyForceTokenRefreshExtraKey:       false,
		codeBuddyForceTokenRefreshReasonExtraKey: "",
		codeBuddyForceTokenRefreshAtExtraKey:     "",
	}
}

func clearCodeBuddyForceTokenRefresh(ctx context.Context, accountRepo AccountRepository, account *Account, outcome string) {
	if accountRepo == nil || account == nil || !accountNeedsCodeBuddyForceTokenRefresh(account) {
		return
	}
	updates := clearCodeBuddyForceTokenRefreshExtra()
	if err := accountRepo.UpdateExtra(ctx, account.ID, updates); err != nil {
		slog.Warn("token_refresh.clear_codebuddy_force_refresh_failed",
			"account_id", account.ID,
			"outcome", outcome,
			"error", err,
		)
		return
	}
	if account.Extra != nil {
		for k, v := range updates {
			account.Extra[k] = v
		}
	}
	slog.Info("token_refresh.cleared_codebuddy_force_refresh",
		"account_id", account.ID,
		"outcome", outcome,
	)
}

func (r *CodeBuddyTokenRefresher) Refresh(ctx context.Context, account *Account) (map[string]any, error) {
	if r == nil || r.codeBuddyOAuthService == nil {
		return nil, errors.New("codebuddy oauth service is not configured")
	}
	tokenInfo, err := r.codeBuddyOAuthService.RefreshAccountToken(ctx, account)
	if err != nil {
		return nil, err
	}
	if tokenInfo == nil || strings.TrimSpace(tokenInfo.AccessToken) == "" {
		return nil, errors.New("codebuddy refresh response missing access token")
	}
	newCredentials := r.codeBuddyOAuthService.BuildAccountCredentials(tokenInfo)
	newCredentials = MergeCredentials(account.Credentials, newCredentials)
	// An expiry belonging to the consumed token does not describe its replacement.
	if tokenInfo.RefreshToken != "" && tokenInfo.RefreshToken != account.GetCodeBuddyRefreshToken() && tokenInfo.RefreshExpiresAt == 0 {
		delete(newCredentials, "refresh_expires_at")
	}
	if baseURL := strings.TrimSpace(account.GetCredential("base_url")); baseURL != "" {
		newCredentials["base_url"] = baseURL
	}
	return newCredentials, nil
}

// CodeBuddyTokenCacheKey 返回 CodeBuddy 账号的 token 缓存键。
func CodeBuddyTokenCacheKey(account *Account) string {
	if account == nil {
		return "codebuddy:account:0"
	}
	return "codebuddy:account:" + strconv.FormatInt(account.ID, 10)
}
