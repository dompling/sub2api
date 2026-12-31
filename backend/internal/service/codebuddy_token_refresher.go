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
	// codeBuddyReauthRequiredExtraKey marks a CodeBuddy OAuth account whose
	// refresh_token was explicitly rejected by the upstream. The account stays
	// active (so the admin UI surfaces it) but is cooled down for an extended
	// window instead of being toggled error/active on every refresh cycle.
	codeBuddyReauthRequiredExtraKey       = "codebuddy_reauth_required"
	codeBuddyReauthRequiredReasonExtraKey = "codebuddy_reauth_required_reason"
	codeBuddyReauthRequiredAtExtraKey     = "codebuddy_reauth_required_at"

	codeBuddyReauthCooldown = 60 * time.Minute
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
	if account == nil || codeBuddyReauthCooling(account) || strings.TrimSpace(account.GetCodeBuddyRefreshToken()) == "" {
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

func codeBuddyReauthCooling(account *Account) bool {
	return account != nil && account.IsCodeBuddyOAuth() && account.TempUnschedulableUntil != nil &&
		time.Now().Before(*account.TempUnschedulableUntil) &&
		(account.getExtraBool(codeBuddyReauthRequiredExtraKey) || strings.HasPrefix(account.TempUnschedulableReason, "CodeBuddy OAuth reauthorization required:"))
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

func codeBuddyReauthRequiredExtra(reason string) map[string]any {
	return map[string]any{
		codeBuddyForceTokenRefreshExtraKey:       false,
		codeBuddyForceTokenRefreshReasonExtraKey: "",
		codeBuddyForceTokenRefreshAtExtraKey:     "",
		codeBuddyReauthRequiredExtraKey:          true,
		codeBuddyReauthRequiredReasonExtraKey:    reason,
		codeBuddyReauthRequiredAtExtraKey:        time.Now().UTC().Format(time.RFC3339),
	}
}

type codeBuddyCooldownRepository interface {
	SetCodeBuddyCooldownIfUnchanged(context.Context, int64, map[string]any, *int64, time.Time, string, map[string]any) (bool, error)
}

func setCodeBuddyCooldown(ctx context.Context, repo AccountRepository, account *Account, until time.Time, reason string, extra map[string]any) (bool, error) {
	writer, ok := repo.(codeBuddyCooldownRepository)
	if !ok {
		return false, errors.New("CodeBuddy conditional cooldown repository unavailable")
	}
	return writer.SetCodeBuddyCooldownIfUnchanged(ctx, account.ID, account.Credentials, account.ProxyID, until, reason, extra)
}

func markCodeBuddyReauthRequired(ctx context.Context, repo AccountRepository, cache TempUnschedCache, account *Account, reason string) (bool, error) {
	now := time.Now()
	until := now.Add(codeBuddyReauthCooldown)
	message := "CodeBuddy OAuth reauthorization required: " + reason
	applied, err := setCodeBuddyCooldown(ctx, repo, account, until, message, codeBuddyReauthRequiredExtra(reason))
	if err != nil || !applied {
		return false, err
	}
	if cache != nil {
		state := &TempUnschedState{UntilUnix: until.Unix(), TriggeredAtUnix: now.Unix(), ErrorMessage: message}
		if err := cache.SetTempUnsched(ctx, account.ID, state); err != nil {
			slog.Warn("codebuddy_reauth_required.cache_failed", "account_id", account.ID, "error", err)
		}
	}
	slog.Warn("codebuddy_reauth_required.marked", "account_id", account.ID, "reason", reason, "until", until)
	return true, nil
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
