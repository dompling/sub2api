package codebuddy

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
)

// WorkBuddyCheckinResponse contains only the fields needed for check-in.
// A missing business code must never be interpreted as success.
const WorkBuddyCheckinUserAgent = "CLI/2.63.2 CodeBuddy/2.63.2"

type WorkBuddyCheckinResponse struct {
	Code *int `json:"code"`
	Data struct {
		Credit float64 `json:"credit"`
	} `json:"data"`
	Credit  float64 `json:"credit"`
	Message string  `json:"msg"`
}

// DailyCheckin uses the account's own OAuth session. The upstream endpoint is
// private and may change; no device fingerprint or anti-abuse token is fabricated.
func DailyCheckin(ctx context.Context, token, uid, domain, enterpriseID, deviceToken, proxyURL string) (int, WorkBuddyCheckinResponse, error) {
	var result WorkBuddyCheckinResponse
	if strings.TrimSpace(token) == "" || strings.TrimSpace(uid) == "" {
		return 0, result, errors.New("workbuddy check-in credentials unavailable")
	}
	if domain == "" {
		domain = "copilot.tencent.com"
	}
	client, err := newCodeBuddyHTTPClient(proxyURL)
	if err != nil {
		return 0, result, errors.New("workbuddy proxy configuration invalid")
	}
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, "https://copilot.tencent.com/v2/billing/meter/daily-checkin", strings.NewReader("{}"))
	if err != nil {
		return 0, result, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	req.Header.Set("X-User-Id", uid)
	req.Header.Set("X-Domain", domain)
	req.Header.Set("User-Agent", WorkBuddyCheckinUserAgent)
	if deviceToken != "" {
		req.Header.Set("X-Device-Token", deviceToken)
	}
	if enterpriseID != "" {
		req.Header.Set("X-Enterprise-Id", enterpriseID)
		req.Header.Set("X-Tenant-Id", enterpriseID)
	}
	resp, err := client.Do(req)
	if err != nil {
		return 0, result, errors.New("workbuddy check-in network error")
	}
	defer func() { _ = resp.Body.Close() }()
	// Do not log or persist upstream response bodies or credentials.
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&result); err != nil {
		return resp.StatusCode, result, errors.New("workbuddy check-in invalid response")
	}
	return resp.StatusCode, result, nil
}
