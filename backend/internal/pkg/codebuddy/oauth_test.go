package codebuddy

import (
	"strings"
	"testing"
	"time"
)

func TestBuildURLs(t *testing.T) {
	if got := BuildAuthStateURL(DefaultBaseURL); got != "https://copilot.tencent.com/v2/plugin/auth/state" {
		t.Fatalf("BuildAuthStateURL = %q", got)
	}
	if got := BuildAuthTokenURL(DefaultBaseURL, "abc"); got != "https://copilot.tencent.com/v2/plugin/auth/token?state=abc" {
		t.Fatalf("BuildAuthTokenURL = %q", got)
	}
	if got := BuildAuthTokenRefreshURL(DefaultBaseURL); got != "https://copilot.tencent.com/v2/plugin/auth/token/refresh" {
		t.Fatalf("BuildAuthTokenRefreshURL = %q", got)
	}
	if got := BuildLoginAccountURL(DefaultBaseURL, "abc"); got != "https://copilot.tencent.com/v2/plugin/login/account?state=abc" {
		t.Fatalf("BuildLoginAccountURL = %q", got)
	}
	if got := BuildConfigURL(DefaultBaseURL); got != "https://copilot.tencent.com/v3/config" {
		t.Fatalf("BuildConfigURL = %q", got)
	}
	chat, err := BuildChatCompletionsURL(DefaultBaseURL)
	if err != nil || chat != "https://copilot.tencent.com/v2/chat/completions" {
		t.Fatalf("BuildChatCompletionsURL = %q, err=%v", chat, err)
	}
	// 自定义 base_url 应被规范化（去掉尾部斜杠）。
	chat2, err := BuildChatCompletionsURL("https://example.com/")
	if err != nil || !strings.HasSuffix(chat2, "/v2/chat/completions") {
		t.Fatalf("BuildChatCompletionsURL custom = %q, err=%v", chat2, err)
	}
}

func TestParseEnabledModels(t *testing.T) {
	body := []byte(`{
		"code":0,
		"data":{
			"agents":[
				{"name":"cli","models":["auto","hy3","glm-5.2","hy3","deepseek-v4-flash"]},
				{"name":"craft","models":["glm-5.1","auto","kimi-k2.7"]}
			]
		}
	}`)
	models, err := ParseEnabledModels(body)
	if err != nil {
		t.Fatalf("ParseEnabledModels err = %v", err)
	}
	want := []string{"deepseek-v4-flash", "glm-5.1", "glm-5.2", "hy3", "kimi-k2.7"}
	if len(models) != len(want) {
		t.Fatalf("got %v, want %v", models, want)
	}
	for i := range want {
		if models[i] != want[i] {
			t.Fatalf("models[%d] = %q, want %q (full=%v)", i, models[i], want[i], models)
		}
	}
}

func TestParseEnabledModelsInvalidJSON(t *testing.T) {
	if _, err := ParseEnabledModels([]byte("not json")); err == nil {
		t.Fatal("expected error for invalid json")
	}
}

func TestRuntimeSanity(t *testing.T) {
	r := RuntimeSanity()
	if !strings.Contains(r.ChatCompletions, "/v2/chat/completions") {
		t.Fatalf("RuntimeSanity chat url = %q", r.ChatCompletions)
	}
	if !strings.Contains(r.AuthState, "platform=workbuddy") {
		t.Fatalf("RuntimeSanity auth state = %q", r.AuthState)
	}
}

func TestSessionStore(t *testing.T) {
	store := NewSessionStore()
	defer store.Stop()
	sid := "sess1"
	store.Set(sid, &OAuthSession{State: "st", CreatedAt: time.Now()})
	if s, ok := store.Get(sid); !ok || s.State != "st" {
		t.Fatalf("Get returned ok=%v", ok)
	}
	store.Delete(sid)
	if _, ok := store.Get(sid); ok {
		t.Fatal("expected session deleted")
	}
}

func TestResolveRefreshTarget(t *testing.T) {
	tests := []struct {
		name       string
		baseURL    string
		domain     string
		wantBase   string
		wantDomain string
	}{
		{
			name:       "legacy_empty_defaults_to_copilot_and_codebuddy_domain",
			baseURL:    "",
			domain:     "",
			wantBase:   "https://copilot.tencent.com",
			wantDomain: "www.codebuddy.cn",
		},
		{
			name:       "legacy_default_base_with_codebuddy_domain_preserves_compat",
			baseURL:    DefaultBaseURL,
			domain:     "www.codebuddy.cn",
			wantBase:   "https://copilot.tencent.com",
			wantDomain: "www.codebuddy.cn",
		},
		{
			name:       "workbuddy_session_domain_selects_official_workbuddy_origin",
			baseURL:    DefaultBaseURL,
			domain:     "www.workbuddy.cn",
			wantBase:   "https://www.workbuddy.cn",
			wantDomain: "www.workbuddy.cn",
		},
		{
			name:       "workbuddy_international_domain_selects_official_origin",
			baseURL:    "",
			domain:     "https://www.codebuddy.ai/",
			wantBase:   "https://www.codebuddy.ai",
			wantDomain: "www.codebuddy.ai",
		},
		{
			name:       "identity_only_domain_keeps_default_base_and_preserves_domain_header",
			baseURL:    DefaultBaseURL,
			domain:     "tencent.sso.codebuddy.cn",
			wantBase:   "https://copilot.tencent.com",
			wantDomain: "tencent.sso.codebuddy.cn",
		},
		{
			name:       "explicit_custom_base_url_takes_precedence",
			baseURL:    "https://custom.internal.example/",
			domain:     "www.workbuddy.cn",
			wantBase:   "https://custom.internal.example",
			wantDomain: "www.workbuddy.cn",
		},
		{
			name:       "explicit_custom_base_url_without_domain_derives_host",
			baseURL:    "https://www.workbuddy.cn/",
			domain:     "",
			wantBase:   "https://www.workbuddy.cn",
			wantDomain: "www.workbuddy.cn",
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			gotBase, gotDomain := ResolveRefreshTarget(tc.baseURL, tc.domain)
			if gotBase != tc.wantBase || gotDomain != tc.wantDomain {
				t.Fatalf("ResolveRefreshTarget(%q, %q) = (%q, %q), want (%q, %q)",
					tc.baseURL, tc.domain, gotBase, gotDomain, tc.wantBase, tc.wantDomain)
			}
		})
	}
}

func TestDefaultUserAgent(t *testing.T) {
	t.Setenv("WORKBUDDY_USER_AGENT", "")
	t.Setenv("WORKBUDDY_CLIENT_VERSION", "")
	t.Setenv("WORKBUDDY_CLI_VERSION", "")
	if got := DefaultUserAgent(); got != "WorkBuddy/5.14.2 CLI/2.191.1" {
		t.Fatalf("DefaultUserAgent() = %q, want %q", got, "WorkBuddy/5.14.2 CLI/2.191.1")
	}

	t.Setenv("WORKBUDDY_CLIENT_VERSION", "5.15.0")
	t.Setenv("WORKBUDDY_CLI_VERSION", "2.200.0")
	if got := DefaultUserAgent(); got != "WorkBuddy/5.15.0 CLI/2.200.0" {
		t.Fatalf("DefaultUserAgent() with version env = %q", got)
	}

	t.Setenv("WORKBUDDY_USER_AGENT", "WorkBuddy/5.16.0 CLI/2.210.0")
	if got := DefaultUserAgent(); got != "WorkBuddy/5.16.0 CLI/2.210.0" {
		t.Fatalf("DefaultUserAgent() with full UA env = %q", got)
	}
}

func TestClientIdentityHeaders(t *testing.T) {
	t.Setenv("WORKBUDDY_CLIENT_VERSION", "")
	t.Setenv("WORKBUDDY_CLIENT_PLATFORM", "")
	t.Setenv("WORKBUDDY_CLIENT_PRODUCT", "")

	want := map[string]string{
		"X-Client-Version":  "5.14.2",
		"X-Client-Platform": "macos",
		"X-Client-Product":  "workbuddy-desktop",
		"X-IDE-Version":     "5.14.2",
		"X-Product-Version": "5.14.2",
	}
	got := ClientIdentityHeaders()
	for k, v := range want {
		if got[k] != v {
			t.Fatalf("ClientIdentityHeaders()[%q] = %q, want %q", k, got[k], v)
		}
	}

	t.Setenv("WORKBUDDY_CLIENT_VERSION", "5.15.0")
	t.Setenv("WORKBUDDY_CLIENT_PLATFORM", "windows")
	t.Setenv("WORKBUDDY_CLIENT_PRODUCT", "codebuddy-desktop")
	custom := ClientIdentityHeaders()
	if custom["X-Client-Version"] != "5.15.0" || custom["X-IDE-Version"] != "5.15.0" ||
		custom["X-Product-Version"] != "5.15.0" || custom["X-Client-Platform"] != "windows" ||
		custom["X-Client-Product"] != "codebuddy-desktop" {
		t.Fatalf("ClientIdentityHeaders() with env = %v", custom)
	}
}
