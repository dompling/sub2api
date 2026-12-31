package repository

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/Wei-Shaw/sub2api/internal/util/logredact"
	"github.com/imroc/req/v3"
)

type codebuddyOAuthClient struct{ refreshBaseURL string }

// NewCodeBuddyOAuthClient 创建 CodeBuddy OAuth HTTP 客户端。
func NewCodeBuddyOAuthClient() service.CodeBuddyOAuthClient {
	return &codebuddyOAuthClient{}
}

// codebuddyEnvelope 是 CodeBuddy 接口的统一响应信封。
type codebuddyEnvelope struct {
	Code int             `json:"code"`
	Msg  string          `json:"msg"`
	Data json.RawMessage `json:"data"`
}

func (c *codebuddyOAuthClient) userAgent() string {
	return codebuddy.DefaultUserAgent()
}

func (c *codebuddyOAuthClient) decodeEnvelope(resp *req.Response, action string) (json.RawMessage, error) {
	if !resp.IsSuccessState() {
		return nil, codebuddyStatusError("CODEBUDDY_REQUEST_FAILED", action+" failed", resp)
	}
	body := resp.Bytes()
	var env codebuddyEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_BAD_RESPONSE",
			"%s: invalid json: %v", action, err)
	}
	if env.Code != 0 {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_API_ERROR",
			"%s: code=%d msg=%s", action, env.Code, logredact.RedactText(env.Msg))
	}
	return env.Data, nil
}

func (c *codebuddyOAuthClient) FetchState(ctx context.Context, proxyURL string) (*codebuddy.StateResult, error) {
	client, err := createCodeBuddyReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_CLIENT_INIT_FAILED", "create HTTP client: %v", err)
	}
	reqHeaders := http.Header{}
	reqHeaders.Set("Content-Type", "application/json")
	reqHeaders.Set("X-Domain", codebuddy.AuthDomain())
	reqHeaders.Set("X-No-Authorization", "true")
	reqHeaders.Set("X-No-User-Id", "true")
	reqHeaders.Set("X-No-Enterprise-Id", "true")
	reqHeaders.Set("X-No-Department-Info", "true")
	reqHeaders.Set("X-No-Tenant-Id", "true")
	reqHeaders.Set("X-Product", "SaaS")
	reqHeaders.Set("User-Agent", c.userAgent())
	// 官方 5.13.x 起 auth/state 另带 X-Custom-Channel-Id: unknown 与设备标识头
	// （X-Device-Id / X-Channel-Device-Id / X-Device-Name / X-Client-Platform-Version）。
	reqHeaders.Set("X-Custom-Channel-Id", "unknown")
	codebuddy.ApplyDeviceHeaders(reqHeaders, codebuddy.ProcessDeviceID())
	codebuddy.ApplyDeviceToken(reqHeaders, codebuddy.DeviceTokenFrom(""))
	req := client.R().SetContext(ctx).SetBody("{}")
	for k, values := range reqHeaders {
		for _, value := range values {
			req.SetHeader(k, value)
		}
	}
	resp, err := req.Post(codebuddy.BuildAuthStateURL(codebuddy.DefaultBaseURL) + "?platform=" + codebuddy.PlatformWorkBuddy)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_STATE_FAILED", "request failed: %v", err)
	}
	data, err := c.decodeEnvelope(resp, "fetch state")
	if err != nil {
		return nil, err
	}
	var result codebuddy.StateResult
	if err := json.Unmarshal(data, &result); err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_BAD_STATE", "decode state: %v", err)
	}
	return &result, nil
}

func (c *codebuddyOAuthClient) FetchToken(ctx context.Context, state, proxyURL string) (*codebuddy.TokenResponse, error) {
	client, err := createCodeBuddyReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_CLIENT_INIT_FAILED", "create HTTP client: %v", err)
	}
	tokenHeaders := http.Header{}
	tokenHeaders.Set("X-No-Authorization", "true")
	tokenHeaders.Set("X-No-User-Id", "true")
	tokenHeaders.Set("X-No-Enterprise-Id", "true")
	tokenHeaders.Set("X-No-Department-Info", "true")
	tokenHeaders.Set("X-No-Tenant-Id", "true")
	tokenHeaders.Set("X-Product", "SaaS")
	tokenHeaders.Set("User-Agent", c.userAgent())
	codebuddy.ApplyDeviceToken(tokenHeaders, codebuddy.DeviceTokenFrom(""))
	tokenReq := client.R().SetContext(ctx)
	for k, values := range tokenHeaders {
		for _, value := range values {
			tokenReq.SetHeader(k, value)
		}
	}
	resp, err := tokenReq.Get(codebuddy.BuildAuthTokenURL(codebuddy.DefaultBaseURL, state))
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_TOKEN_FAILED", "request failed: %v", err)
	}
	data, err := c.decodeEnvelope(resp, "fetch token")
	if err != nil {
		return nil, err
	}
	var token codebuddy.TokenResponse
	if err := json.Unmarshal(data, &token); err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_BAD_TOKEN", "decode token: %v", err)
	}
	return &token, nil
}

func (c *codebuddyOAuthClient) GetAccountInfo(ctx context.Context, accessToken, state, proxyURL string) (*codebuddy.AccountInfo, error) {
	return c.GetAccountInfoWithDomain(ctx, accessToken, state, proxyURL, "")
}

func (c *codebuddyOAuthClient) GetAccountInfoWithDomain(ctx context.Context, accessToken, state, proxyURL, domain string) (*codebuddy.AccountInfo, error) {
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "CODEBUDDY_NO_ACCESS_TOKEN", "access_token is required")
	}
	client, err := createCodeBuddyReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_CLIENT_INIT_FAILED", "create HTTP client: %v", err)
	}
	accountDomain := strings.TrimSpace(domain)
	if accountDomain == "" {
		accountDomain = codebuddy.AuthDomain()
	}
	accountHeaders := http.Header{}
	accountHeaders.Set("Authorization", "Bearer "+accessToken)
	accountHeaders.Set("X-Domain", accountDomain)
	accountHeaders.Set("X-No-User-Id", "true")
	accountHeaders.Set("X-No-Enterprise-Id", "true")
	accountHeaders.Set("X-No-Department-Info", "true")
	accountHeaders.Set("User-Agent", c.userAgent())
	codebuddy.ApplyDeviceToken(accountHeaders, codebuddy.DeviceTokenFrom(""))
	accountReq := client.R().SetContext(ctx)
	for k, values := range accountHeaders {
		for _, value := range values {
			accountReq.SetHeader(k, value)
		}
	}
	resp, err := accountReq.Get(codebuddy.BuildLoginAccountURL(codebuddy.DefaultBaseURL, state))
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_ACCOUNT_FAILED", "request failed: %v", err)
	}
	data, err := c.decodeEnvelope(resp, "get account")
	if err != nil {
		return nil, err
	}
	var info codebuddy.AccountInfo
	if err := json.Unmarshal(data, &info); err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_BAD_ACCOUNT", "decode account: %v", err)
	}
	return &info, nil
}

func (c *codebuddyOAuthClient) GetConfig(ctx context.Context, accessToken, uid, proxyURL string) ([]byte, error) {
	accessToken = strings.TrimSpace(accessToken)
	if accessToken == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "CODEBUDDY_NO_ACCESS_TOKEN", "access_token is required")
	}
	client, err := createCodeBuddyReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_CLIENT_INIT_FAILED", "create HTTP client: %v", err)
	}
	configHeaders := http.Header{}
	configHeaders.Set("Authorization", "Bearer "+accessToken)
	configHeaders.Set("X-Domain", codebuddy.DefaultDomain)
	configHeaders.Set("X-Product", "SaaS")
	configHeaders.Set("User-Agent", c.userAgent())
	if uid != "" {
		configHeaders.Set("X-User-Id", uid)
	}
	codebuddy.ApplyClientIdentityHeaders(configHeaders)
	codebuddy.ApplyDeviceToken(configHeaders, codebuddy.DeviceTokenFrom(""))
	reqBuilder := client.R().SetContext(ctx)
	for k, values := range configHeaders {
		for _, value := range values {
			reqBuilder.SetHeader(k, value)
		}
	}
	resp, err := reqBuilder.Get(codebuddy.BuildConfigURL(codebuddy.DefaultBaseURL))
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_CONFIG_FAILED", "request failed: %v", err)
	}
	data, err := c.decodeEnvelope(resp, "get config")
	if err != nil {
		return nil, err
	}
	return data, nil
}

func (c *codebuddyOAuthClient) RefreshToken(ctx context.Context, refreshToken, proxyURL string) (*codebuddy.TokenResponse, error) {
	return c.RefreshTokenWithOptions(ctx, refreshToken, proxyURL, service.CodeBuddyRefreshOptions{})
}

func (c *codebuddyOAuthClient) RefreshTokenWithOptions(ctx context.Context, refreshToken, proxyURL string, opts service.CodeBuddyRefreshOptions) (*codebuddy.TokenResponse, error) {
	refreshToken = strings.TrimSpace(refreshToken)
	if refreshToken == "" {
		return nil, infraerrors.New(http.StatusBadRequest, "CODEBUDDY_NO_REFRESH_TOKEN", "refresh_token is required")
	}
	client, err := createCodeBuddyReqClient(proxyURL)
	if err != nil {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_CLIENT_INIT_FAILED", "create HTTP client: %v", err)
	}
	targetBaseURL, targetDomain := codebuddy.ResolveRefreshTarget(opts.BaseURL, opts.Domain)
	if strings.TrimSpace(c.refreshBaseURL) != "" {
		targetBaseURL = c.refreshBaseURL
	}
	reqHeaders := http.Header{}
	codebuddy.ApplyClientIdentityHeaders(reqHeaders)
	reqHeaders.Set("Content-Type", "application/json")
	reqHeaders.Set("X-Domain", targetDomain)
	reqHeaders.Set("X-Refresh-Token", refreshToken)
	reqHeaders.Set("X-Auth-Refresh-Source", codebuddy.AuthSourcePlugin)
	reqHeaders.Set("User-Agent", c.userAgent())
	codebuddy.ApplyDeviceToken(reqHeaders, codebuddy.DeviceTokenFrom(""))

	req := client.R().SetContext(ctx).SetBody("{}")
	for k, values := range reqHeaders {
		for _, value := range values {
			req.SetHeader(k, value)
		}
	}
	resp, err := req.Post(codebuddy.BuildAuthTokenRefreshURL(targetBaseURL))
	if err != nil {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		return nil, infraerrors.New(http.StatusBadGateway, "CODEBUDDY_REFRESH_FAILED", "renewal request failed")
	}
	// Never interpolate upstream text: it can echo credentials or contain
	// markers that the shared refresh service interprets as permanent failures.
	var env struct {
		Code *int            `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	decodeErr := json.Unmarshal(resp.Bytes(), &env)
	if (resp.IsSuccessState() || resp.StatusCode == http.StatusUnauthorized) && decodeErr == nil && env.Code != nil && *env.Code == 12153 {
		return nil, infraerrors.New(http.StatusBadGateway, "CODEBUDDY_REFRESH_REVOKED", "renewal failed: upstream code 12153")
	}
	if !resp.IsSuccessState() {
		reason := "CODEBUDDY_REQUEST_FAILED"
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			reason = "CODEBUDDY_REFRESH_DENIED"
		case http.StatusForbidden:
			reason = "CODEBUDDY_REFRESH_FORBIDDEN"
		case http.StatusTooManyRequests:
			reason = "CODEBUDDY_REFRESH_RATE_LIMITED"
		}
		return nil, infraerrors.Newf(http.StatusBadGateway, reason, "renewal failed: upstream status %d", resp.StatusCode)
	}
	if decodeErr != nil || env.Code == nil {
		return nil, infraerrors.New(http.StatusBadGateway, "CODEBUDDY_BAD_RESPONSE", "invalid renewal response")
	}
	if *env.Code != 0 {
		return nil, infraerrors.Newf(http.StatusBadGateway, "CODEBUDDY_API_ERROR", "renewal failed: upstream code %d", *env.Code)
	}
	token, err := codebuddy.DecodeRenewedToken(env.Data)
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "CODEBUDDY_BAD_REFRESH", err.Error())
	}
	return token, nil
}

func createCodeBuddyReqClient(proxyURL string) (*req.Client, error) {
	client, err := getSharedReqClient(reqClientOptions{
		ProxyURL:    proxyURL,
		Timeout:     60 * time.Second,
		NoRedirects: true,
	})
	if err != nil {
		return nil, infraerrors.New(http.StatusBadGateway, "CODEBUDDY_CLIENT_INIT_FAILED", "invalid codebuddy proxy configuration")
	}
	return client, nil
}

func codebuddyStatusError(code, message string, resp *req.Response) error {
	statusCode := http.StatusBadGateway
	upstreamStatus := 0
	if resp != nil {
		upstreamStatus = resp.StatusCode
	}
	body := ""
	if resp != nil {
		body = logredact.RedactText(resp.String())
	}
	return infraerrors.Newf(statusCode, code, "%s: status %d, body: %s", message, upstreamStatus, body)
}
