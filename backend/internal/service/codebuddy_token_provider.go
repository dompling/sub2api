package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"
)

const (
	codeBuddyTokenCacheSkew             = 5 * time.Minute
	codeBuddyRequestRefreshTimeout      = 8 * time.Second
	codeBuddyTokenProviderLogComponent  = "codebuddy_token_provider"
	codeBuddyTempUnschedulableErrorCode = "token_refresh_failed"
)

// CodeBuddyTokenCache 复用 Gemini 的 token 缓存实现。
type CodeBuddyTokenCache = GeminiTokenCache

// CodeBuddyTokenProvider 为 CodeBuddy OAuth 账号提供 access_token 获取与按需刷新。
type CodeBuddyTokenProvider struct {
	accountRepo      AccountRepository
	tokenCache       CodeBuddyTokenCache
	refreshAPI       *OAuthRefreshAPI
	executor         OAuthRefreshExecutor
	refreshPolicy    ProviderRefreshPolicy
	tempUnschedCache TempUnschedCache
}

func NewCodeBuddyTokenProvider(
	accountRepo AccountRepository,
	tokenCache CodeBuddyTokenCache,
) *CodeBuddyTokenProvider {
	return &CodeBuddyTokenProvider{
		accountRepo:   accountRepo,
		tokenCache:    tokenCache,
		refreshPolicy: AntigravityProviderRefreshPolicy(),
	}
}

func (p *CodeBuddyTokenProvider) SetRefreshAPI(api *OAuthRefreshAPI, executor OAuthRefreshExecutor) {
	p.refreshAPI = api
	p.executor = executor
}

func (p *CodeBuddyTokenProvider) SetRefreshPolicy(policy ProviderRefreshPolicy) {
	p.refreshPolicy = policy
}

func (p *CodeBuddyTokenProvider) SetTempUnschedCache(cache TempUnschedCache) {
	p.tempUnschedCache = cache
}

// Keep upstream response text out of business errors while preserving error classification.
type codeBuddyRequestRefreshError struct{ cause error }

func (codeBuddyRequestRefreshError) Error() string   { return "codebuddy access token refresh failed" }
func (e codeBuddyRequestRefreshError) Unwrap() error { return e.cause }

func (p *CodeBuddyTokenProvider) GetAccessToken(ctx context.Context, account *Account) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if account == nil {
		return "", errors.New("account is nil")
	}
	if account.Platform != PlatformCodeBuddy || account.Type != AccountTypeOAuth {
		return "", errors.New("not a codebuddy oauth account")
	}

	originalRefresh := account.GetCodeBuddyRefreshToken()
	expiresAt := account.GetCredentialAsTime("expires_at")
	cacheKey := CodeBuddyTokenCacheKey(account)
	forceRefresh := accountNeedsCodeBuddyForceTokenRefresh(account)
	if !forceRefresh && p.tokenCache != nil {
		if token, err := p.tokenCache.GetAccessToken(ctx, cacheKey); err == nil {
			token = codeBuddyBusinessToken(token, originalRefresh)
			// A different token can be a newer rotation than this account snapshot.
			// The same expired credential must not become valid just by caching it.
			if token != "" && (token != account.GetCodeBuddyAccessToken() || (expiresAt != nil && time.Now().Before(*expiresAt))) {
				return token, nil
			}
		}
	}

	needsRefresh := forceRefresh || expiresAt == nil || time.Until(*expiresAt) <= codeBuddyTokenCacheSkew
	if needsRefresh && strings.TrimSpace(account.GetCodeBuddyRefreshToken()) == "" {
		if forceRefresh || expiresAt == nil || !time.Now().Before(*expiresAt) {
			return "", errors.New("codebuddy access_token expired and refresh_token is missing")
		}
		needsRefresh = false
	}
	if needsRefresh && p.refreshAPI != nil && p.executor != nil {
		refreshCtx, cancel := context.WithTimeout(ctx, codeBuddyRequestRefreshTimeout)
		defer cancel()
		result, err := p.refreshAPI.RefreshIfNeeded(withOAuthRefreshRequestPath(refreshCtx), account, p.executor, codeBuddyTokenCacheSkew)
		if err != nil {
			// A canceled request or an account changed by another actor is not
			// evidence that this credential is unhealthy. An independent refresh
			// timeout still follows the normal cooldown policy.
			if ctxErr := ctx.Err(); ctxErr != nil {
				return "", ctxErr
			}
			if errors.Is(err, errOAuthRefreshAccountStateChanged) {
				return "", errOAuthRefreshAccountStateChanged
			}
			if result != nil && result.Account != nil {
				p.markTempUnschedulable(result.Account, err)
			}
			if p.refreshPolicy.OnRefreshError == ProviderRefreshErrorReturn {
				return "", codeBuddyRequestRefreshError{cause: err}
			}
		} else if result != nil && result.LockHeld {
			if forceRefresh || expiresAt == nil || !time.Now().Before(*expiresAt) {
				return "", errors.New("codebuddy token refresh is in progress and existing access_token is not valid")
			}
		} else if result != nil && result.Account != nil {
			account = result.Account
			expiresAt = account.GetCredentialAsTime("expires_at")
			if result.Refreshed {
				clearCodeBuddyForceTokenRefresh(ctx, p.accountRepo, account, "request_path_success")
			}
		}
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}

	return p.finalizeAccessToken(ctx, account, originalRefresh, cacheKey, expiresAt)
}

type codeBuddyForceRefreshExecutor struct {
	OAuthRefreshExecutor
	invalidatedAccessToken string
}

func (e codeBuddyForceRefreshExecutor) NeedsRefresh(account *Account, _ time.Duration) bool {
	if account == nil || strings.TrimSpace(account.GetCodeBuddyRefreshToken()) == "" {
		return false
	}
	if accountNeedsCodeBuddyForceTokenRefresh(account) {
		return true
	}
	// If another worker already rotated away from the rejected access_token to a
	// still-valid token while we waited for the lock, reuse it without burning
	// an extra refresh call.
	if e.invalidatedAccessToken != "" {
		currentToken := account.GetCodeBuddyAccessToken()
		expiresAt := account.GetCredentialAsTime("expires_at")
		if currentToken != "" && currentToken != e.invalidatedAccessToken && expiresAt != nil && time.Now().Before(*expiresAt) {
			return false
		}
	}
	return true
}

// ForceRefreshAccessToken evicts any cached access_token and forces a locked
// CodeBuddy OAuth token refresh after an upstream 401 on non-gateway paths
// (such as check-in or quota fetch).
func (p *CodeBuddyTokenProvider) ForceRefreshAccessToken(ctx context.Context, account *Account, failedAccessToken, reason string) (string, error) {
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if account == nil {
		return "", errors.New("account is nil")
	}
	if account.Platform != PlatformCodeBuddy || account.Type != AccountTypeOAuth {
		return "", errors.New("not a codebuddy oauth account")
	}

	cacheKey := CodeBuddyTokenCacheKey(account)
	if p.tokenCache != nil {
		_ = p.tokenCache.DeleteAccessToken(ctx, cacheKey)
	}
	originalRefresh := account.GetCodeBuddyRefreshToken()
	if strings.TrimSpace(originalRefresh) == "" {
		return "", errors.New("codebuddy access_token rejected and refresh_token is missing")
	}
	if p.refreshAPI == nil || p.executor == nil {
		p.markForceTokenRefresh(ctx, account, reason)
		return "", errors.New("codebuddy refresh service unavailable")
	}

	refreshCtx, cancel := context.WithTimeout(ctx, codeBuddyRequestRefreshTimeout)
	defer cancel()
	executor := codeBuddyForceRefreshExecutor{
		OAuthRefreshExecutor:   p.executor,
		invalidatedAccessToken: strings.TrimSpace(failedAccessToken),
	}
	result, err := p.refreshAPI.RefreshIfNeeded(withOAuthRefreshRequestPath(refreshCtx), account, executor, codeBuddyTokenCacheSkew)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		if errors.Is(err, errOAuthRefreshAccountStateChanged) {
			return "", errOAuthRefreshAccountStateChanged
		}
		if result != nil && result.Account != nil {
			if !isNonRetryableRefreshError(err) {
				p.markForceTokenRefresh(context.Background(), result.Account, reason)
			}
			p.markTempUnschedulable(result.Account, err)
		}
		return "", codeBuddyRequestRefreshError{cause: err}
	}
	if result == nil || result.LockHeld {
		return "", errors.New("codebuddy token refresh is in progress and existing access_token is not valid")
	}
	if result.Account != nil {
		account = result.Account
	}
	if result.Refreshed {
		clearCodeBuddyForceTokenRefresh(ctx, p.accountRepo, account, "force_refresh_success")
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return p.finalizeAccessToken(ctx, account, originalRefresh, cacheKey, account.GetCredentialAsTime("expires_at"))
}

func (p *CodeBuddyTokenProvider) markForceTokenRefresh(ctx context.Context, account *Account, reason string) {
	if p == nil || p.accountRepo == nil || account == nil {
		return
	}
	if strings.TrimSpace(reason) == "" {
		reason = "401_invalid"
	}
	extraUpdates := codeBuddyForceTokenRefreshExtra(reason)
	if err := p.accountRepo.UpdateExtra(ctx, account.ID, extraUpdates); err != nil {
		slog.Warn(codeBuddyTokenProviderLogComponent+".force_refresh_mark_failed", "account_id", account.ID, "reason", reason, "error", err)
		return
	}
	if account.Extra == nil {
		account.Extra = make(map[string]any, len(extraUpdates))
	}
	for k, v := range extraUpdates {
		account.Extra[k] = v
	}
}

func (p *CodeBuddyTokenProvider) finalizeAccessToken(ctx context.Context, account *Account, originalRefresh, cacheKey string, expiresAt *time.Time) (string, error) {
	accessToken := codeBuddyBusinessToken(account.GetCodeBuddyAccessToken(), originalRefresh)
	if strings.TrimSpace(accessToken) == "" {
		return "", errors.New("access_token not found in credentials")
	}
	if expiresAt == nil || !time.Now().Before(*expiresAt) {
		return "", errors.New("codebuddy access_token is expired or expiry is unknown")
	}

	if p.tokenCache != nil {
		latestAccount, isStale := CheckTokenVersion(ctx, account, p.accountRepo)
		if err := ctx.Err(); err != nil {
			return "", err
		}
		if isStale && latestAccount != nil {
			if !latestAccount.IsCodeBuddyOAuth() || !oauthRefreshAccountAllowed(ctx, latestAccount) {
				return "", errOAuthRefreshAccountStateChanged
			}
			accessToken = codeBuddyBusinessToken(latestAccount.GetCodeBuddyAccessToken(), originalRefresh)
			if strings.TrimSpace(accessToken) == "" {
				return "", errors.New("access_token not found after version check")
			}
			latestExpiry := latestAccount.GetCredentialAsTime("expires_at")
			if latestExpiry == nil || !time.Now().Before(*latestExpiry) {
				return "", errors.New("codebuddy access_token is expired or expiry is unknown after version check")
			}
		} else {
			ttl := time.Until(*expiresAt)
			if ttl <= 0 {
				return "", errors.New("codebuddy access_token is expired")
			}
			if ttl > codeBuddyTokenCacheSkew {
				ttl -= codeBuddyTokenCacheSkew
			}
			_ = p.tokenCache.SetAccessToken(ctx, cacheKey, accessToken, ttl)
		}
	}

	return accessToken, nil
}

func (p *CodeBuddyTokenProvider) markTempUnschedulable(account *Account, refreshErr error) {
	if p == nil || p.accountRepo == nil || account == nil {
		return
	}
	writes, ok := conditionalRefreshFailureWrites(p.accountRepo, account)
	if !ok {
		return
	}
	now := time.Now()
	until := now.Add(tokenRefreshTempUnschedDuration)
	if isNonRetryableRefreshError(refreshErr) {
		bgCtx := context.Background()
		applied, err := writes.setError(bgCtx, account.ID, account.Credentials, account.ProxyID, "codebuddy token refresh failed (non-retryable)")
		if err != nil {
			slog.Warn(codeBuddyTokenProviderLogComponent+".set_error_status_failed", "account_id", account.ID, "error", err)
		} else if applied {
			clearCodeBuddyForceTokenRefresh(bgCtx, p.accountRepo, account, "non_retryable")
		}
		return
	}
	reason := "codebuddy token refresh failed on request path"
	bgCtx := context.Background()
	applied, err := writes.setCooldown(bgCtx, account.ID, account.Credentials, account.ProxyID, until, reason)
	if err != nil {
		slog.Warn(codeBuddyTokenProviderLogComponent+".set_temp_unschedulable_failed", "account_id", account.ID, "error", err)
	}
	if applied && p.tempUnschedCache != nil {
		state := &TempUnschedState{
			UntilUnix:       until.Unix(),
			TriggeredAtUnix: now.Unix(),
			ErrorMessage:    codeBuddyTempUnschedulableErrorCode + ": " + reason,
		}
		if err := p.tempUnschedCache.SetTempUnsched(bgCtx, account.ID, state); err != nil {
			slog.Warn(codeBuddyTokenProviderLogComponent+".temp_unsched_cache_set_failed", "account_id", account.ID, "error", err)
		}
	}
}
