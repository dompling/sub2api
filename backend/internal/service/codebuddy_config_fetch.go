package service

import (
	"context"
	"errors"
	"net/http"
	"reflect"
	"strings"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
)

type codeBuddyForceRefreshTokenProvider interface {
	ForceRefreshAccessToken(ctx context.Context, account *Account, failedAccessToken, reason string) (string, error)
}

func isCodeBuddyConfigUnauthorized(err error) bool {
	var statusErr *codebuddy.ConfigHTTPStatusError
	return errors.As(err, &statusErr) && statusErr.StatusCode == http.StatusUnauthorized
}

func isNilCodeBuddyProvider(v any) bool {
	if v == nil {
		return true
	}
	rv := reflect.ValueOf(v)
	return rv.Kind() == reflect.Pointer && rv.IsNil()
}

// fetchCodeBuddyEnabledModelsWithRefresh fetches /v3/config for a CodeBuddy account.
// When /v3/config returns HTTP 401 for an OAuth account and a force-refresh capable provider
// is supplied, it triggers the unified token refresh path and retries /v3/config at most once.
// It returns the fetched models, the effective access token (updated if rotated), and any error.
func fetchCodeBuddyEnabledModelsWithRefresh(
	ctx context.Context,
	provider CodeBuddyCandidateTokenProvider,
	account *Account,
	initialToken string,
	proxyURL string,
	reason string,
) ([]codebuddy.ModelInfo, string, error) {
	if account == nil {
		return nil, "", errors.New("account is nil")
	}
	accessToken := strings.TrimSpace(initialToken)
	if accessToken == "" {
		if account.IsCodeBuddyOAuth() && !isNilCodeBuddyProvider(provider) {
			token, err := provider.GetAccessToken(ctx, account)
			if err != nil {
				return nil, "", err
			}
			accessToken = strings.TrimSpace(token)
		} else {
			accessToken = strings.TrimSpace(account.GetCodeBuddyAccessToken())
		}
	}
	if accessToken == "" {
		return nil, "", errors.New("codebuddy config: empty access token")
	}

	baseURL := account.GetCodeBuddyBaseURL()
	userID := strings.TrimSpace(account.GetCredential("uid"))
	models, err := codebuddy.FetchEnabledModelsFromBaseURL(ctx, baseURL, accessToken, userID, proxyURL)
	if err == nil || !account.IsCodeBuddyOAuth() || !isCodeBuddyConfigUnauthorized(err) || isNilCodeBuddyProvider(provider) {
		return models, accessToken, err
	}

	refresher, ok := provider.(codeBuddyForceRefreshTokenProvider)
	if !ok {
		return nil, accessToken, err
	}
	refreshedToken, refreshErr := refresher.ForceRefreshAccessToken(ctx, account, accessToken, reason)
	refreshedToken = strings.TrimSpace(refreshedToken)
	if refreshErr != nil || refreshedToken == "" {
		return nil, accessToken, err
	}

	retryModels, retryErr := codebuddy.FetchEnabledModelsFromBaseURL(ctx, baseURL, refreshedToken, userID, proxyURL)
	return retryModels, refreshedToken, retryErr
}
