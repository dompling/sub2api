package service

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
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

	if codeBuddyReauthCooling(account) {
		return "", errOAuthRefreshAccountStateChanged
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
		trigger := "request_expiry"
		if forceRefresh {
			trigger = "request_force_mark"
		}
		result, err := p.refreshAPI.RefreshIfNeeded(withOAuthRefreshTrigger(withOAuthRefreshRequestPath(refreshCtx), trigger), account, p.executor, codeBuddyTokenCacheSkew)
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
			if errors.Is(err, errCodeBuddyRefreshCooldown) {
				if !forceRefresh && expiresAt != nil && time.Now().Before(*expiresAt) {
					if result != nil && result.Account != nil {
						account = result.Account
						expiresAt = account.GetCredentialAsTime("expires_at")
					}
				} else {
					return "", err
				}
			} else {
				if result != nil && result.Account != nil {
					p.markTempUnschedulable(result.Account, err)
				}
				if p.refreshPolicy.OnRefreshError == ProviderRefreshErrorReturn {
					return "", codeBuddyRequestRefreshError{cause: err}
				}
			}
		} else if result != nil && result.LockHeld {
			if forceRefresh || expiresAt == nil || !time.Now().Before(*expiresAt) {
				return "", errors.New("codebuddy token refresh is in progress and existing access_token is not valid")
			}
		} else if result != nil && result.Account != nil {
			account = result.Account
			expiresAt = account.GetCredentialAsTime("expires_at")
			if result.Refreshed {
				p.clearRefreshCooldown(ctx, account)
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

	if codeBuddyReauthCooling(account) {
		return "", errOAuthRefreshAccountStateChanged
	}
	cacheKey := CodeBuddyTokenCacheKey(account)
	originalRefresh := account.GetCodeBuddyRefreshToken()
	if strings.TrimSpace(originalRefresh) == "" {
		return "", errors.New("codebuddy access_token rejected and refresh_token is missing")
	}
	if p.refreshAPI == nil || p.executor == nil {
		err := errors.New("codebuddy refresh service unavailable")
		p.markRefreshFailure(account, err, reason)
		return "", err
	}

	refreshCtx, cancel := context.WithTimeout(ctx, codeBuddyRequestRefreshTimeout)
	defer cancel()
	executor := codeBuddyForceRefreshExecutor{
		OAuthRefreshExecutor:   p.executor,
		invalidatedAccessToken: strings.TrimSpace(failedAccessToken),
	}
	trigger := strings.TrimSpace(reason)
	if trigger == "" {
		trigger = "force_refresh"
	}
	result, err := p.refreshAPI.RefreshIfNeeded(withOAuthRefreshTrigger(withOAuthRefreshRequestPath(refreshCtx), trigger), account, executor, codeBuddyTokenCacheSkew)
	if err != nil {
		if ctxErr := ctx.Err(); ctxErr != nil {
			return "", ctxErr
		}
		if errors.Is(err, errOAuthRefreshAccountStateChanged) {
			return "", errOAuthRefreshAccountStateChanged
		}
		if errors.Is(err, errCodeBuddyRefreshCooldown) {
			return "", err
		}
		if result != nil && result.Account != nil {
			p.markRefreshFailure(result.Account, err, reason)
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
		p.clearRefreshCooldown(ctx, account)
	}
	if err := ctx.Err(); err != nil {
		return "", err
	}
	return p.finalizeAccessToken(ctx, account, originalRefresh, cacheKey, account.GetCredentialAsTime("expires_at"))
}

func (p *CodeBuddyTokenProvider) clearRefreshCooldown(ctx context.Context, account *Account) {
	if account != nil && account.TempUnschedulableUntil == nil && p.tempUnschedCache != nil {
		if err := p.tempUnschedCache.DeleteTempUnsched(ctx, account.ID); err != nil {
			slog.Warn(codeBuddyTokenProviderLogComponent+".cooldown_clear_failed", "account_id", account.ID, "error", err)
		}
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
	p.markRefreshFailure(account, refreshErr, "")
}

func (p *CodeBuddyTokenProvider) markRefreshFailure(account *Account, refreshErr error, forceReason string) {
	if p == nil || p.accountRepo == nil || account == nil {
		return
	}
	bgCtx, cancel := context.WithTimeout(context.Background(), defaultRefreshPostPersistCleanupTimeout)
	defer cancel()
	if isNonRetryableRefreshError(refreshErr) {
		applied, err := markCodeBuddyReauthRequired(bgCtx, p.accountRepo, p.tempUnschedCache, account, infraerrors.Reason(refreshErr))
		if err != nil {
			slog.Warn(codeBuddyTokenProviderLogComponent+".reauth_failed", "account_id", account.ID, "error", err)
		} else if applied && p.tokenCache != nil {
			if err := p.tokenCache.DeleteAccessToken(bgCtx, CodeBuddyTokenCacheKey(account)); err != nil {
				slog.Warn(codeBuddyTokenProviderLogComponent+".invalidation_failed", "account_id", account.ID, "error", err)
			}
		}
		return
	}
	now := time.Now()
	until := now.Add(tokenRefreshTempUnschedDuration)
	reason := "codebuddy token refresh failed on request path"
	var updates map[string]any
	if forceReason != "" {
		updates = codeBuddyForceTokenRefreshExtra(forceReason)
	}
	applied, err := setCodeBuddyCooldown(bgCtx, p.accountRepo, account, until, reason, updates)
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
