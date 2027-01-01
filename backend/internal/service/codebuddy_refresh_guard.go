package service

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
)

// codeBuddyRefreshCooldown aligns with official WorkBuddy REFRESH_ATTEMPT_COOLDOWN_MS (30s).
const codeBuddyRefreshCooldown = 30 * time.Second

var errCodeBuddyRefreshCooldown = errors.New("codebuddy oauth refresh cooldown active")

type codeBuddyRefreshCooldownError struct {
	kind      string
	remaining time.Duration
}

func (e *codeBuddyRefreshCooldownError) Error() string {
	if e == nil {
		return errCodeBuddyRefreshCooldown.Error()
	}
	return fmt.Sprintf("%s (%s, remaining=%dms)", errCodeBuddyRefreshCooldown.Error(), e.kind, e.remaining.Milliseconds())
}

func (e *codeBuddyRefreshCooldownError) Unwrap() error {
	return errCodeBuddyRefreshCooldown
}

// codeBuddyRefreshAttemptCache is an optional multi-instance extension of GeminiTokenCache
// sharing the 30s CodeBuddy refresh attempt cooldown across workers.
type codeBuddyRefreshAttemptCache interface {
	AcquireCodeBuddyRefreshAttempt(ctx context.Context, cacheKey string, ttl time.Duration) (acquired bool, lastAttemptUnixMs int64, err error)
	RecordCodeBuddyRefreshAttempt(ctx context.Context, cacheKey string, ttl time.Duration) error
}

type oauthRefreshTriggerKey struct{}

func withOAuthRefreshTrigger(ctx context.Context, trigger string) context.Context {
	trigger = strings.TrimSpace(trigger)
	if trigger == "" {
		return ctx
	}
	return context.WithValue(ctx, oauthRefreshTriggerKey{}, trigger)
}

func oauthRefreshTrigger(ctx context.Context, manual bool) string {
	if ctx != nil {
		if trigger, ok := ctx.Value(oauthRefreshTriggerKey{}).(string); ok && trigger != "" {
			return trigger
		}
	}
	if manual {
		return "admin_manual"
	}
	if isOAuthRefreshRequestPath(ctx) {
		return "request_path"
	}
	return "background_scheduler"
}

func codeBuddySinceTokenVersion(account *Account, now time.Time) (int64, time.Duration, bool) {
	if account == nil {
		return 0, 0, false
	}
	version := account.GetCredentialAsInt64("_token_version")
	if version <= 0 {
		return 0, 0, false
	}
	return version, now.Sub(time.UnixMilli(version)), true
}

func (api *OAuthRefreshAPI) checkCodeBuddyShortCooldown(
	ctx context.Context,
	account *Account,
	_ string,
	trigger string,
	manual bool,
) error {
	if account == nil || !account.IsCodeBuddyOAuth() {
		return nil
	}
	// Reason: always scope CodeBuddy cooldown strictly by account ID regardless of
	// custom executor CacheKey implementations.
	attemptKey := CodeBuddyTokenCacheKey(account)
	now := time.Now()
	tokenVersion, sinceRefresh, hasVersion := codeBuddySinceTokenVersion(account, now)
	sinceRefreshMs := int64(-1)
	if hasVersion {
		sinceRefreshMs = sinceRefresh.Milliseconds()
	}

	if manual {
		api.recordCodeBuddyRefreshAttempt(ctx, attemptKey, now)
		return nil
	}

	if hasVersion && sinceRefresh < codeBuddyRefreshCooldown {
		remaining := codeBuddyRefreshCooldown - sinceRefresh
		if remaining < 0 {
			remaining = 0
		}
		logCodeBuddyRefreshDiagnostic(
			slog.LevelInfo,
			account.ID,
			trigger,
			"skipped_success_cooldown",
			sinceRefreshMs,
			-1,
			remaining.Milliseconds(),
			false,
			false,
			tokenVersion,
			tokenVersion,
			0,
			"",
		)
		return &codeBuddyRefreshCooldownError{kind: "success-cooldown", remaining: remaining}
	}

	if raw, ok := api.codeBuddyRefreshAttempts.Load(attemptKey); ok {
		if lastAttempt, ok := raw.(time.Time); ok {
			if sinceAttempt := now.Sub(lastAttempt); sinceAttempt < codeBuddyRefreshCooldown {
				remaining := codeBuddyRefreshCooldown - sinceAttempt
				if remaining < 0 {
					remaining = 0
				}
				logCodeBuddyRefreshDiagnostic(
					slog.LevelInfo,
					account.ID,
					trigger,
					"skipped_attempt_cooldown",
					sinceRefreshMs,
					sinceAttempt.Milliseconds(),
					remaining.Milliseconds(),
					false,
					false,
					tokenVersion,
					tokenVersion,
					0,
					"",
				)
				return &codeBuddyRefreshCooldownError{kind: "attempt-cooldown", remaining: remaining}
			}
		}
	}

	if attemptCache, ok := api.tokenCache.(codeBuddyRefreshAttemptCache); ok && attemptCache != nil {
		acquired, lastAttemptMs, cacheErr := attemptCache.AcquireCodeBuddyRefreshAttempt(ctx, attemptKey, codeBuddyRefreshCooldown)
		if cacheErr != nil {
			slog.Warn("codebuddy_refresh_attempt_cache_degraded",
				"account_id", account.ID,
				"trigger", trigger,
				"error", cacheErr,
			)
		} else if !acquired {
			sinceAttemptMs := int64(-1)
			remaining := codeBuddyRefreshCooldown
			if lastAttemptMs > 0 {
				lastAttempt := time.UnixMilli(lastAttemptMs)
				api.codeBuddyRefreshAttempts.Store(attemptKey, lastAttempt)
				sinceAttempt := now.Sub(lastAttempt)
				sinceAttemptMs = sinceAttempt.Milliseconds()
				if sinceAttempt < codeBuddyRefreshCooldown {
					remaining = codeBuddyRefreshCooldown - sinceAttempt
				} else {
					remaining = 0
				}
			}
			if remaining < 0 {
				remaining = 0
			}
			logCodeBuddyRefreshDiagnostic(
				slog.LevelInfo,
				account.ID,
				trigger,
				"skipped_attempt_cooldown",
				sinceRefreshMs,
				sinceAttemptMs,
				remaining.Milliseconds(),
				false,
				false,
				tokenVersion,
				tokenVersion,
				0,
				"",
			)
			return &codeBuddyRefreshCooldownError{kind: "attempt-cooldown", remaining: remaining}
		}
	}

	api.codeBuddyRefreshAttempts.Store(attemptKey, now)
	return nil
}

func (api *OAuthRefreshAPI) recordCodeBuddyRefreshAttempt(ctx context.Context, cacheKey string, now time.Time) {
	api.codeBuddyRefreshAttempts.Store(cacheKey, now)
	if attemptCache, ok := api.tokenCache.(codeBuddyRefreshAttemptCache); ok && attemptCache != nil {
		if err := attemptCache.RecordCodeBuddyRefreshAttempt(ctx, cacheKey, codeBuddyRefreshCooldown); err != nil {
			slog.Warn("codebuddy_refresh_attempt_record_failed",
				"cache_key", cacheKey,
				"error", err,
			)
		}
	}
}

func codeBuddyDiagnosticErrorReason(err error) string {
	if err == nil {
		return ""
	}
	if reason := strings.TrimSpace(infraerrors.Reason(err)); reason != "" {
		return reason
	}
	switch {
	case errors.Is(err, context.Canceled):
		return "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		return "context_deadline_exceeded"
	case errors.Is(err, errOAuthRefreshAccountStateChanged):
		return "account_state_changed"
	case errors.Is(err, errOAuthRefreshCredentialPersist):
		return "credential_persist_failed"
	case errors.Is(err, errCodeBuddyRefreshCooldown):
		return "cooldown_active"
	default:
		// Reason: never emit raw err.Error() into refresh diagnostics in case an
		// upstream or transport error echoes credential material.
		return "refresh_error"
	}
}

func logCodeBuddyRefreshDiagnostic(
	level slog.Level,
	accountID int64,
	trigger string,
	outcome string,
	sinceLastRefreshMs int64,
	sinceLastAttemptMs int64,
	cooldownRemainingMs int64,
	accessRotated bool,
	refreshRotated bool,
	tokenVersionBefore int64,
	tokenVersionAfter int64,
	durationMs int64,
	errorReason string,
) {
	attrs := []any{
		"account_id", accountID,
		"trigger", trigger,
		"outcome", outcome,
		"since_last_refresh_ms", sinceLastRefreshMs,
		"access_token_rotated", accessRotated,
		"refresh_token_rotated", refreshRotated,
		"token_version_before", tokenVersionBefore,
		"token_version_after", tokenVersionAfter,
	}
	if sinceLastAttemptMs >= 0 {
		attrs = append(attrs, "since_last_attempt_ms", sinceLastAttemptMs)
	}
	if cooldownRemainingMs > 0 {
		attrs = append(attrs, "cooldown_remaining_ms", cooldownRemainingMs)
	}
	if durationMs > 0 {
		attrs = append(attrs, "duration_ms", durationMs)
	}
	if errorReason != "" {
		attrs = append(attrs, "error_reason", errorReason)
	}
	slog.Log(context.Background(), level, "codebuddy_oauth_refresh", attrs...)
}
