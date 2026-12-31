package repository

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
	infraerrors "github.com/Wei-Shaw/sub2api/internal/pkg/errors"
	"github.com/Wei-Shaw/sub2api/internal/service"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestCodeBuddyOAuthClientDoesNotRedirectCredentials(t *testing.T) {
	var calls atomic.Int32
	destination := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer destination.Close()
	source := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, destination.URL, http.StatusTemporaryRedirect)
	}))
	defer source.Close()

	client, err := createCodeBuddyReqClient("")
	require.NoError(t, err)
	resp, err := client.R().SetHeader("X-Refresh-Token", "synthetic-refresh-token").SetBody("{}").Post(source.URL)
	require.NoError(t, err)
	require.Equal(t, http.StatusTemporaryRedirect, resp.StatusCode)
	require.Zero(t, calls.Load())

	// CodeBuddy's policy must not change other platforms' pooled clients.
	shared, err := getSharedReqClient(reqClientOptions{Timeout: 60 * time.Second})
	require.NoError(t, err)
	resp, err = shared.R().Get(source.URL)
	require.NoError(t, err)
	require.Equal(t, http.StatusOK, resp.StatusCode)
	require.EqualValues(t, 1, calls.Load())
}

func TestCodeBuddyRenewalWire(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, "POST", r.Method)
		assert.Equal(t, "/v2/plugin/auth/token/refresh", r.URL.RequestURI())
		assert.Equal(t, "application/json", r.Header.Get("Content-Type"))
		assert.Equal(t, "www.codebuddy.cn", r.Header.Get("X-Domain"))
		assert.Equal(t, "plugin", r.Header.Get("X-Auth-Refresh-Source"))
		assert.Equal(t, "synthetic-old", r.Header.Get("X-Refresh-Token"))
		assert.Equal(t, codebuddy.DefaultUserAgent(), r.Header.Get("User-Agent"))
		assert.Empty(t, r.Header.Values("Authorization"))
		body, err := io.ReadAll(r.Body)
		assert.NoError(t, err)
		assert.JSONEq(t, "{}", string(body))
		_, _ = io.WriteString(w, `{"code":0,"data":{"accessToken":"synthetic-access","refreshToken":"synthetic-new","expiresAt":1900000000123,"refreshExpiresAt":1910000000456,"expiresIn":0,"refreshExpiresIn":31}}`)
	}))
	defer server.Close()
	c := codebuddyOAuthClient{refreshBaseURL: server.URL}
	token, err := c.RefreshToken(context.Background(), "synthetic-old", "")
	require.NoError(t, err)
	require.Equal(t, "synthetic-new", token.RefreshToken)
	require.Equal(t, "synthetic-access", token.AccessToken)
	require.EqualValues(t, 1900000000123, token.ExpiresAt)
	require.EqualValues(t, 1910000000456, token.RefreshExpiresAt)
	require.EqualValues(t, 31, token.RefreshExpiresIn)
}

func TestCodeBuddyRenewalErrors(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		body, reason string
	}{
		{"denied", 401, "synthetic-secret", "CODEBUDDY_REFRESH_DENIED"},
		{"revoked", 200, `{"code":12153,"msg":"synthetic-secret"}`, "CODEBUDDY_REFRESH_REVOKED"},
		{"revoked unauthorized", 401, `{"code":12153}`, "CODEBUDDY_REFRESH_REVOKED"},
		{"unknown auth code", 200, `{"code":12151}`, "CODEBUDDY_API_ERROR"},
		{"edge forbidden", 403, "synthetic-secret", "CODEBUDDY_REFRESH_FORBIDDEN"},
		{"limited", 429, "invalid_grant synthetic-secret", "CODEBUDDY_REFRESH_RATE_LIMITED"},
		{"upstream", 503, "invalid_grant synthetic-secret", "CODEBUDDY_REQUEST_FAILED"},
		{"api", 200, `{"code":7,"msg":"invalid_grant synthetic-secret"}`, "CODEBUDDY_API_ERROR"},
		{"missing code", 200, `{"data":{"accessToken":"synthetic-secret"}}`, "CODEBUDDY_BAD_RESPONSE"},
		{"missing access", 200, `{"code":0,"data":null}`, "CODEBUDDY_BAD_REFRESH"},
		{"expired", 200, `{"code":0,"data":{"accessToken":"synthetic-secret","expiresIn":0}}`, "CODEBUDDY_BAD_REFRESH"},
		{"overflow", 200, `{"code":0,"data":{"accessToken":"synthetic-secret","expiresIn":9223372036854775807}}`, "CODEBUDDY_BAD_REFRESH"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = io.WriteString(w, tc.body)
			}))
			defer server.Close()
			c := codebuddyOAuthClient{refreshBaseURL: server.URL}
			token, err := c.RefreshToken(context.Background(), "synthetic-secret", "")
			require.Nil(t, token)
			require.Error(t, err)
			require.Equal(t, tc.reason, infraerrors.Reason(err))
			require.NotContains(t, err.Error(), "invalid_grant")
			require.NotContains(t, err.Error(), "synthetic-secret")
		})
	}
}

func TestCodeBuddyOAuthClientRedactsInvalidProxy(t *testing.T) {
	_, err := createCodeBuddyReqClient("http://proxy-user:proxy-secret@bad%host")
	require.Error(t, err)
	require.NotContains(t, err.Error(), "proxy-secret")
}

func TestCodeBuddyRenewalWithOptionsUsesDynamicEndpointDomainAndUA(t *testing.T) {
	var seenDomain, seenUA, seenPath string
	var seenIdentity map[string]string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenDomain = r.Header.Get("X-Domain")
		seenUA = r.Header.Get("User-Agent")
		seenPath = r.URL.RequestURI()
		seenIdentity = map[string]string{}
		for _, k := range []string{"X-Client-Version", "X-Client-Platform", "X-Client-Product", "X-IDE-Version", "X-Product-Version"} {
			seenIdentity[k] = r.Header.Get(k)
		}
		assert.Empty(t, r.Header.Values("Authorization"))
		assert.Equal(t, "synthetic-rt", r.Header.Get("X-Refresh-Token"))
		_, _ = io.WriteString(w, `{"code":0,"data":{"accessToken":"synthetic-at","refreshToken":"synthetic-rt2","expiresIn":3600}}`)
	}))
	defer server.Close()

	c := codebuddyOAuthClient{}
	token, err := c.RefreshTokenWithOptions(context.Background(), "synthetic-rt", "", service.CodeBuddyRefreshOptions{
		BaseURL: server.URL,
		Domain:  "www.workbuddy.cn",
	})
	require.NoError(t, err)
	require.Equal(t, "synthetic-at", token.AccessToken)
	require.Equal(t, "www.workbuddy.cn", seenDomain)
	require.Equal(t, codebuddy.DefaultUserAgent(), seenUA)
	require.Equal(t, "/v2/plugin/auth/token/refresh", seenPath)
	require.Equal(t, codebuddy.ClientIdentityHeaders(), seenIdentity)
}
