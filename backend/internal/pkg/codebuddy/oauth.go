package codebuddy

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"os"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultBaseURL 是 CodeBuddy（腾讯 copilot）API 的默认上游基地址。
	DefaultBaseURL = "https://copilot.tencent.com"
	// DefaultDomain 是登录态相关接口使用的 X-Domain 头值。
	DefaultDomain = "www.codebuddy.cn"
	// PlatformDomain 是插件/推理接口使用的 X-Domain 头值。
	PlatformDomain = "copilot.tencent.com"

	// PluginAuthStatePath 生成登录态（state）接口路径。
	PluginAuthStatePath = "/v2/plugin/auth/state"
	// PluginAuthTokenPath 用 state 换取 token 的接口路径。
	PluginAuthTokenPath = "/v2/plugin/auth/token"
	// PluginAuthTokenRefreshPath 刷新 token 的接口路径。
	PluginAuthTokenRefreshPath = "/v2/plugin/auth/token/refresh"
	// LoginAccountPath 获取登录账号信息的接口路径。
	LoginAccountPath = "/v2/plugin/login/account"
	// ConfigPath 获取用户配置（可用模型）的接口路径。
	ConfigPath = "/v3/config"

	// ChatCompletionsPath OpenAI 兼容的对话补全接口路径。
	ChatCompletionsPath = "/v2/chat/completions"
	// ResponsesPath OpenAI Responses 兼容接口路径（CodeBuddy 暂无公开端点，保留扩展）。
	ResponsesPath = "/v1/responses"
	// ImagesGenerationsPath 图片生成接口路径（扩展用，待端点确认）。
	ImagesGenerationsPath = "/v1/images/generations"
	// VideosGenerationsPath 视频生成接口路径（扩展用，待端点确认）。
	VideosGenerationsPath = "/v1/videos/generations"

	// AuthSourcePlugin 刷新接口要求的 X-Auth-Refresh-Source 头值。
	AuthSourcePlugin = "plugin"
	// PlatformWorkBuddy 生成 state 时使用的 platform 查询参数。
	PlatformWorkBuddy = "workbuddy"

	// DefaultClientVersion 与本机 WorkBuddy 5.14.2 对齐的默认客户端版本。
	DefaultClientVersion = "5.14.2"
	// DefaultCLIVersion 与 WorkBuddy 5.14.2 内置 @genie/agent-cli 对齐的默认 CLI 版本。
	DefaultCLIVersion = "2.191.1"
)

// officialRefreshEndpointHosts 对齐 WorkBuddy 5.14.2 product.json officialEndpoints 白名单。
// 当账号凭据中的 domain 命中该白名单且未配置自定义非默认 base_url 时，刷新请求按会话域选站。
var officialRefreshEndpointHosts = map[string]struct{}{
	"www.workbuddy.cn":              {},
	"staging.workbuddy.cn":          {},
	"wb.tencentbuddy.com":           {},
	"copilot.tencent.com":           {},
	"staging-copilot.tencent.com":   {},
	"www.codebuddy.ai":              {},
	"staging-codebuddy.tencent.com": {},
}

// ClientVersion 返回当前生效的 WorkBuddy 客户端版本号（支持 WORKBUDDY_CLIENT_VERSION 覆盖）。
func ClientVersion() string {
	if v := sanitizeHeaderToken(os.Getenv("WORKBUDDY_CLIENT_VERSION")); v != "" {
		return v
	}
	return DefaultClientVersion
}

// CLIVersion 返回当前生效的 CLI 版本号（支持 WORKBUDDY_CLI_VERSION 覆盖）。
func CLIVersion() string {
	if v := sanitizeHeaderToken(os.Getenv("WORKBUDDY_CLI_VERSION")); v != "" {
		return v
	}
	return DefaultCLIVersion
}

// DefaultUserAgent 返回与 WorkBuddy 5.14.2 buildAuthRequestUserAgent 同口径的 User-Agent。
// 支持 WORKBUDDY_USER_AGENT 整体覆盖或 WORKBUDDY_CLIENT_VERSION / WORKBUDDY_CLI_VERSION 分别覆盖。
func DefaultUserAgent() string {
	if ua := sanitizeHeaderValue(os.Getenv("WORKBUDDY_USER_AGENT")); ua != "" {
		return ua
	}
	return "WorkBuddy/" + ClientVersion() + " CLI/" + CLIVersion()
}

// ClientIdentityHeaders returns the official WorkBuddy client identity headers
// produced by main/client-identity.js (buildClientIdentityHeaders +
// buildDaemonClientVersionHeaders). Both the inference and token-refresh paths
// must send the same identity set; sending only X-IDE-Version makes the
// request look like a partially-updated client to the upstream.
func ClientIdentityHeaders() map[string]string {
	version := ClientVersion()
	platform := sanitizeHeaderToken(os.Getenv("WORKBUDDY_CLIENT_PLATFORM"))
	if platform == "" {
		platform = "macos"
	}
	product := sanitizeHeaderToken(os.Getenv("WORKBUDDY_CLIENT_PRODUCT"))
	if product == "" {
		// 国内版 X-Client-Product 取的是 applicationName（product.json 里为 WorkBuddy），
		// 不是缺配置时的回退值 workbuddy-desktop。
		product = "WorkBuddy"
	}
	return map[string]string{
		"X-Client-Version":  version,
		"X-Client-Platform": platform,
		"X-Client-Product":  product,
		"X-IDE-Version":     version,
		"X-Product-Version": version,
	}
}

// ApplyClientIdentityHeaders sets the WorkBuddy client identity headers on h.
func ApplyClientIdentityHeaders(h http.Header) {
	for k, v := range ClientIdentityHeaders() {
		h.Set(k, v)
	}
}

func sanitizeHeaderValue(raw string) string {
	v := strings.TrimSpace(raw)
	if v == "" || strings.ContainsAny(v, "\r\n") {
		return ""
	}
	return v
}

func sanitizeHeaderToken(raw string) string {
	v := sanitizeHeaderValue(raw)
	if v == "" || strings.ContainsAny(v, " \t") {
		return ""
	}
	return v
}

// DefaultAuthDomain 是 WorkBuddy 5.14.2 product.json 的 endpoint authority，
// 也是 auth/state 与 login/account 请求 X-Domain 头取值的来源
// （common4.js enterpriseHeaders: endpoint 或 auth.domain）。
const DefaultAuthDomain = "www.workbuddy.cn"

// authTrustedPageHosts 对齐 product.json 的 internalDomain + externalDomain，
// 用于 authUrl 的 origin 对齐（common3.js alignLoginPageUrl: 只有可信域才重写）。
var authTrustedPageHosts = map[string]struct{}{
	"copilot.tencent.com":           {},
	"staging-copilot.tencent.com":   {},
	"www.codebuddy.cn":              {},
	"staging.codebuddy.cn":          {},
	"www.workbuddy.cn":              {},
	"staging.workbuddy.cn":          {},
	"www.codebuddy.ai":              {},
	"staging-codebuddy.tencent.com": {},
}

// AuthDomain 返回登录态相关接口的 X-Domain（endpoint authority）。
// 支持 WORKBUDDY_AUTH_DOMAIN 覆盖；默认 www.workbuddy.cn。
func AuthDomain() string {
	if v := sanitizeHeaderToken(os.Getenv("WORKBUDDY_AUTH_DOMAIN")); v != "" {
		return v
	}
	return DefaultAuthDomain
}

// AlignAuthURLToAPIOrigin 对齐 WorkBuddy 的 alignAuthUrlToApiOrigin：
// 当 authUrl 的主机在官方可信域内且与 API origin 不同时，把 scheme+host 重写成
// API origin，使「拿 state / 浏览器跳转 / 换 token」三步落在同一站点。
func AlignAuthURLToAPIOrigin(authURL, apiBaseURL string) string {
	trimmed := strings.TrimSpace(authURL)
	if trimmed == "" {
		return authURL
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Host == "" {
		return authURL
	}
	apiHost := normalizeDomainHost(apiBaseURL)
	if apiHost == "" {
		return authURL
	}
	if _, trusted := authTrustedPageHosts[strings.ToLower(parsed.Hostname())]; !trusted {
		return authURL
	}
	if strings.EqualFold(parsed.Host, apiHost) {
		return authURL
	}
	apiURL, err := url.Parse(EffectiveBaseURL(apiBaseURL))
	if err != nil || apiURL.Scheme == "" || apiURL.Host == "" {
		return authURL
	}
	parsed.Scheme = apiURL.Scheme
	parsed.Host = apiURL.Host
	return parsed.String()
}

// normalizeDomainHost 从裸域名或带协议 URL 中提取合法主机名（小写）。
func normalizeDomainHost(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.ContainsAny(trimmed, " \t\r\n") {
		return ""
	}
	candidate := trimmed
	if !strings.Contains(candidate, "://") {
		candidate = "https://" + candidate
	}
	parsed, err := url.Parse(candidate)
	if err != nil || parsed.User != nil {
		return ""
	}
	host := strings.ToLower(strings.TrimSpace(parsed.Host))
	if host == "" {
		return ""
	}
	return host
}

// ResolveRefreshTarget 根据账号的 base_url 与会话 domain 解析刷新请求的目标基地址与 X-Domain。
//   - 若账号显式配置了非默认 base_url，保持该基地址不变（兼容自建/代理测试端）；
//   - 若 base_url 为空或为默认 copilot.tencent.com，且 domain 命中 WorkBuddy 5.14.2 官方站点白名单，
//     则动态选站到 https://<domain>；
//   - 老账号仅含默认 base_url 或 domain=www.codebuddy.cn / 空时，向后兼容回落到
//     https://copilot.tencent.com 与 X-Domain=www.codebuddy.cn。
func ResolveRefreshTarget(baseURL, domain string) (resolvedBaseURL, resolvedDomain string) {
	effectiveBase := EffectiveBaseURL(baseURL)
	normalizedDomain := normalizeDomainHost(domain)

	if normalizedDomain != "" {
		resolvedDomain = normalizedDomain
	} else if !strings.EqualFold(effectiveBase, DefaultBaseURL) {
		if baseHost := normalizeDomainHost(effectiveBase); baseHost != "" {
			resolvedDomain = baseHost
		}
	}
	if resolvedDomain == "" {
		resolvedDomain = DefaultDomain
	}

	if !strings.EqualFold(effectiveBase, DefaultBaseURL) {
		return effectiveBase, resolvedDomain
	}
	if _, official := officialRefreshEndpointHosts[normalizedDomain]; official {
		return "https://" + normalizedDomain, resolvedDomain
	}
	return DefaultBaseURL, resolvedDomain
}

// TokenResponse 表示 CodeBuddy 的 token 响应（/v2/plugin/auth/token 与 /refresh 共用结构）。
// 注意：CodeBuddy 接口返回的字段均为驼峰命名（如 accessToken / expiresIn / refreshToken），
// 必须使用对应的 json tag 才能正确解析。
type TokenResponse struct {
	// Absolute server deadlines (Unix milliseconds) take precedence over relative seconds.
	ExpiresAt        int64  `json:"expiresAt,omitempty"`
	RefreshExpiresAt int64  `json:"refreshExpiresAt,omitempty"`
	AccessToken      string `json:"accessToken,omitempty"`
	ExpiresIn        int64  `json:"expiresIn,omitempty"`
	RefreshExpiresIn int64  `json:"refreshExpiresIn,omitempty"`
	RefreshToken     string `json:"refreshToken,omitempty"`
	TokenType        string `json:"tokenType,omitempty"`
	SessionState     string `json:"sessionState,omitempty"`
	// Domain 是 /v2/plugin/auth/token 返回的用户域标识。
	Domain string `json:"domain,omitempty"`
	// Scope 是 /v2/plugin/auth/token 返回的授权范围。
	Scope string `json:"scope,omitempty"`
}

// DecodeRenewedToken preserves server lifetimes in seconds. A missing access
// lifetime uses the caller's legacy fallback; an explicit invalid lifetime must
// not turn an expired credential into a fresh one.
func DecodeRenewedToken(data []byte) (*TokenResponse, error) {
	var wire struct {
		TokenResponse
		Expires json.RawMessage `json:"expiresIn"`
	}
	if err := json.Unmarshal(data, &wire); err != nil || strings.TrimSpace(wire.AccessToken) == "" {
		return nil, errors.New("invalid renewal token data")
	}
	if wire.ExpiresAt < 0 || wire.RefreshExpiresAt < 0 {
		return nil, errors.New("invalid renewal deadline")
	}
	if wire.Expires != nil && wire.ExpiresAt == 0 {
		if err := json.Unmarshal(wire.Expires, &wire.ExpiresIn); err != nil || wire.ExpiresIn <= 0 || wire.ExpiresIn > math.MaxInt64/int64(time.Second) {
			return nil, errors.New("invalid renewal access lifetime")
		}
	}
	if wire.RefreshExpiresAt == 0 && (wire.RefreshExpiresIn < 0 || wire.RefreshExpiresIn > math.MaxInt64/int64(time.Second)) {
		return nil, errors.New("invalid renewal refresh lifetime")
	}
	return &wire.TokenResponse, nil
}

// StateResult 表示 /v2/plugin/auth/state 的返回数据。
type StateResult struct {
	State   string `json:"state"`
	AuthURL string `json:"authUrl"`
	Domain  string `json:"domain,omitempty"`
}

// AccountInfo 表示 /v2/plugin/login/account 返回的账号信息（仅取网关需要的字段）。
type AccountInfo struct {
	UID         string `json:"uid"`
	Nickname    string `json:"nickname"`
	Type        string `json:"type"`
	UIN         string `json:"uin"`
	PhoneNumber string `json:"phoneNumber"`
}

// ConfigResponse 表示 /v3/config 返回的用户配置（仅取网关需要的字段）。
type ConfigResponse struct {
	Agents []ConfigAgent `json:"agents"`
	Models []ConfigModel `json:"models"`
}

// ConfigAgent 表示 /v3/config 中某个 agent 的配置。
type ConfigAgent struct {
	Name   string   `json:"name"`
	AsTool bool     `json:"asTool"`
	Models []string `json:"models"`
}

// ConfigModel 表示 /v3/config 顶层 models 列表中的单个模型条目
// （比 agent.models 更全面，是 CodeBuddy 后端真实可用的完整模型目录）。
type ConfigModel struct {
	ID                 string           `json:"id"`
	Name               string           `json:"name"`
	Credits            string           `json:"credits"`
	DescriptionZh      string           `json:"descriptionZh"`
	DisabledMultimodal bool             `json:"disabledMultimodal"`
	MaxAllowedSize     int              `json:"maxAllowedSize"`
	MaxInputTokens     int              `json:"maxInputTokens"`
	MaxOutputTokens    int              `json:"maxOutputTokens"`
	SupportsImages     bool             `json:"supportsImages"`
	SupportsReasoning  bool             `json:"supportsReasoning"`
	SupportsToolCall   bool             `json:"supportsToolCall"`
	Reasoning          *ReasoningConfig `json:"reasoning,omitempty"`
	OnlyReasoning      bool             `json:"onlyReasoning,omitempty"`
}

// ReasoningConfig retains the product gateway's own effort vocabulary. It can
// differ from the model provider's public API (for example GLM max vs xhigh).
type ReasoningConfig struct {
	Effort             string   `json:"effort,omitempty"`
	DefaultEffort      string   `json:"defaultEffort,omitempty"`
	SupportedEfforts   []string `json:"supportedEfforts,omitempty"`
	CanDisableThinking bool     `json:"canDisableThinking,omitempty"`
	Summary            string   `json:"summary,omitempty"`
}

// EffectiveBaseURL 返回规范化后的基地址，空值回退到默认地址。
func EffectiveBaseURL(override string) string {
	trimmed := strings.TrimSpace(override)
	if trimmed == "" {
		return DefaultBaseURL
	}
	return strings.TrimRight(trimmed, "/")
}

// buildURL 将基地址与相对路径拼接为完整 URL。
func buildURL(baseURL, path string) string {
	return EffectiveBaseURL(baseURL) + path
}

// BuildAuthStateURL 生成登录态（state）获取接口地址。
func BuildAuthStateURL(baseURL string) string {
	return buildURL(baseURL, PluginAuthStatePath)
}

// BuildAuthTokenURL 生成用 state 换取 token 的接口地址。
func BuildAuthTokenURL(baseURL, state string) string {
	return buildURL(baseURL, PluginAuthTokenPath) + "?state=" + state
}

// BuildAuthTokenRefreshURL 生成刷新 token 的接口地址。
func BuildAuthTokenRefreshURL(baseURL string) string {
	return buildURL(baseURL, PluginAuthTokenRefreshPath)
}

// BuildLoginAccountURL 生成账号信息接口地址。
func BuildLoginAccountURL(baseURL, state string) string {
	return buildURL(baseURL, LoginAccountPath) + "?state=" + state
}

// BuildConfigURL 生成用户配置接口地址。
func BuildConfigURL(baseURL string) string {
	return buildURL(baseURL, ConfigPath)
}

// BuildChatCompletionsURL 生成对话补全接口地址（OpenAI 兼容）。
func BuildChatCompletionsURL(baseURL string) (string, error) {
	return buildURL(baseURL, ChatCompletionsPath), nil
}

// BuildResponsesURL 生成 Responses 接口地址（扩展用）。
func BuildResponsesURL(baseURL string) (string, error) {
	return buildURL(baseURL, ResponsesPath), nil
}

// BuildImagesGenerationsURL 生成图片生成接口地址（扩展用）。
func BuildImagesGenerationsURL(baseURL string) (string, error) {
	return buildURL(baseURL, ImagesGenerationsPath), nil
}

// BuildVideosGenerationsURL 生成视频生成接口地址（扩展用）。
func BuildVideosGenerationsURL(baseURL string) (string, error) {
	return buildURL(baseURL, VideosGenerationsPath), nil
}

// generateRandomHex 生成 16 字节的随机十六进制字符串。
func generateRandomHex() (string, error) {
	b := make([]byte, 16)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

// GenerateState 生成随机 state 字符串。
func GenerateState() (string, error) {
	return generateRandomHex()
}

// GenerateSessionID 生成随机 session ID，用于在服务端关联 state 与代理配置。
func GenerateSessionID() (string, error) {
	return generateRandomHex()
}

// OAuthSession 保存单次 CodeBuddy OAuth 流程的会话（state -> proxyURL）。
type OAuthSession struct {
	State     string    `json:"state"`
	ProxyURL  string    `json:"proxy_url,omitempty"`
	Domain    string    `json:"domain,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

// SessionStore 在内存中管理 CodeBuddy OAuth 会话。
type SessionStore struct {
	mu       sync.RWMutex
	sessions map[string]*OAuthSession
	stopOnce sync.Once
	stopCh   chan struct{}
}

// NewSessionStore 创建会话存储并启动清理协程。
func NewSessionStore() *SessionStore {
	store := &SessionStore{
		sessions: make(map[string]*OAuthSession),
		stopCh:   make(chan struct{}),
	}
	go store.cleanup()
	return store
}

// Set 保存会话。
func (s *SessionStore) Set(sessionID string, session *OAuthSession) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions[sessionID] = session
}

// Get 获取会话，超时返回 false。
func (s *SessionStore) Get(sessionID string) (*OAuthSession, bool) {
	s.mu.RLock()
	defer s.mu.RUnlock()
	session, ok := s.sessions[sessionID]
	if !ok {
		return nil, false
	}
	if time.Since(session.CreatedAt) > SessionTTL {
		return nil, false
	}
	return session, true
}

// Delete 删除会话。
func (s *SessionStore) Delete(sessionID string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.sessions, sessionID)
}

// Stop 停止清理协程。
func (s *SessionStore) Stop() {
	s.stopOnce.Do(func() { close(s.stopCh) })
}

func (s *SessionStore) cleanup() {
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for {
		select {
		case <-s.stopCh:
			return
		case <-ticker.C:
			s.mu.Lock()
			for id, session := range s.sessions {
				if time.Since(session.CreatedAt) > SessionTTL {
					delete(s.sessions, id)
				}
			}
			s.mu.Unlock()
		}
	}
}

// SessionTTL 是 CodeBuddy OAuth 会话的存活时间。
const SessionTTL = 30 * time.Minute

// RuntimeSanityReport 是 CodeBuddy 运行期端点校验报告。
type RuntimeSanityReport struct {
	BaseURL         string `json:"base_url"`
	AuthState       string `json:"auth_state_url"`
	ChatCompletions string `json:"chat_completions_url"`
	Config          string `json:"config_url"`
}

// RuntimeSanity 返回 CodeBuddy 当前生效的端点配置（用于后台自检）。
func RuntimeSanity() RuntimeSanityReport {
	base := DefaultBaseURL
	chat, _ := BuildChatCompletionsURL(base)
	return RuntimeSanityReport{
		BaseURL:         base,
		AuthState:       BuildAuthStateURL(base) + "?platform=" + PlatformWorkBuddy,
		ChatCompletions: chat,
		Config:          BuildConfigURL(base),
	}
}
