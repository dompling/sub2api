package service

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Wei-Shaw/sub2api/internal/pkg/apicompat"
	"github.com/Wei-Shaw/sub2api/internal/pkg/codebuddy"
	"github.com/Wei-Shaw/sub2api/internal/pkg/logger"
	"github.com/Wei-Shaw/sub2api/internal/util/responseheaders"
	"github.com/gin-gonic/gin"
	"github.com/google/uuid"
	"go.uber.org/zap"
)

// 本文件收敛三个 CC（Chat Completions）forwarder 之间重复的 HTTP 管线与 SSE
// 循环骨架（PR #3802 遗留项）：
//
//   - forwardAsRawChatCompletions          （原生 CC 直转）
//   - forwardResponsesViaRawChatCompletions（/v1/responses → CC 回退）
//   - forwardAnthropicViaRawChatCompletions（/v1/messages → CC 回退）
//
// 以及 messages / chat_completions 两条 Responses 主路径中逐字相同的错误处理块。
// 所有 helper 都是对既有内联代码的等价提取，不改变任何行为；各路径的差异
// （GLM effort 归一化、fast policy、Grok 分支、ClientDisconnect 语义等）仍留在
// 调用方，属于有意保留的行为差异，不在此强行统一。

// flushBeforeUpstreamRead 在扫描器向上游读取新数据之前调用 flush。
//
// bufio.Scanner 只在缓冲里没有完整行时才调用 Read，所以 flush 恰好发生在
// "要等上游下一批数据"之前：已经到达的行不会被延后写给客户端，而同一次读取里
// 到达的多行（data 行与事件间空行、一次到达的多个事件）合并成一次 flush，
// 不再每行一次写系统调用。
type flushBeforeUpstreamRead struct {
	r     io.Reader
	flush func()
}

func (f *flushBeforeUpstreamRead) Read(p []byte) (int, error) {
	f.flush()
	return f.r.Read(p)
}

// newUpstreamSSEScanner 构造读取上游 SSE 流的行扫描器，按配置放大单行上限。
func (s *OpenAIGatewayService) newUpstreamSSEScanner(r io.Reader) *bufio.Scanner {
	scanner := bufio.NewScanner(r)
	maxLineSize := defaultMaxLineSize
	if s.cfg != nil && s.cfg.Gateway.MaxLineSize > 0 {
		maxLineSize = s.cfg.Gateway.MaxLineSize
	}
	scanner.Buffer(make([]byte, 0, 64*1024), maxLineSize)
	scanner.Split(newBoundedSSESplit(s.cfg, maxLineSize, nil))
	return scanner
}

// newStreamHeaderWriter 返回幂等的 SSE 响应头写入闭包：首次调用时透传过滤后的
// 上游响应头并写入标准 SSE 头 + 200 状态码，后续调用为 no-op。延迟到首个事件
// 写出前才提交响应头，使上游早期失败仍可改走 failover 或非流式错误响应。
func (s *OpenAIGatewayService) newStreamHeaderWriter(c *gin.Context, upstream http.Header) func() {
	headersWritten := false
	return func() {
		if headersWritten {
			return
		}
		headersWritten = true
		if s.responseHeaderFilter != nil {
			responseheaders.WriteFilteredHeaders(c.Writer.Header(), upstream, s.responseHeaderFilter)
		}
		c.Writer.Header().Set("Content-Type", "text/event-stream")
		c.Writer.Header().Set("Cache-Control", "no-cache")
		c.Writer.Header().Set("Connection", "keep-alive")
		c.Writer.Header().Set("X-Accel-Buffering", "no")
		c.Writer.WriteHeader(http.StatusOK)
	}
}

// readOpenAIUpstreamError 读取上游错误体并把 resp.Body 回卷为可重读的副本
// （下游 handleXxxErrorResponse 需要再次读取），返回原始错误体与脱敏后的
// 上游错误消息。
func (s *OpenAIGatewayService) readOpenAIUpstreamError(resp *http.Response) ([]byte, string) {
	respBody, upstreamMsg, _ := s.readOpenAIUpstreamErrorWithCompleteness(resp)
	return respBody, upstreamMsg
}

func (s *OpenAIGatewayService) readOpenAIUpstreamErrorWithCompleteness(resp *http.Response) ([]byte, string, bool) {
	limit := openAIUpstreamErrorBodyReadLimitForConfig(nil)
	if s != nil {
		limit = openAIUpstreamErrorBodyReadLimitForConfig(s.cfg)
	}
	respBody, readErr := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	complete := readErr == nil && int64(len(respBody)) <= limit
	if int64(len(respBody)) > limit {
		respBody = respBody[:limit]
	}
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(respBody))

	upstreamMsg := strings.TrimSpace(extractUpstreamErrorMessage(respBody))
	upstreamMsg = sanitizeUpstreamErrorMessage(upstreamMsg)
	return respBody, upstreamMsg, complete
}

// failoverOpenAIUpstreamHTTPError 对 >=400 的上游响应做 failover 判定：命中时
// 记录 ops 事件、执行账号级错误处置并返回 *UpstreamFailoverError；未命中返回
// nil，调用方继续走各自端点格式的非 failover 错误处理链。
func (s *OpenAIGatewayService) failoverOpenAIUpstreamHTTPError(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	resp *http.Response,
	respBody []byte,
	upstreamMsg string,
	upstreamModel string,
) *UpstreamFailoverError {
	if hit, _, _ := detectOpenAICyberPolicy(respBody); hit {
		return nil
	}
	if isClaudeSafeguardForAccount(account, resp.StatusCode, respBody, upstreamModel) {
		return nil
	}
	shouldFailover := s.shouldFailoverOpenAIUpstreamResponse(account, resp.StatusCode, upstreamMsg, respBody)
	tempUnscheduled := false
	if c != nil && account != nil && account.Platform != PlatformGrok && !shouldFailover && !IsResponseCommitted(c) && s.rateLimitService != nil {
		tempUnscheduled = s.rateLimitService.CheckErrorPolicy(ctx, account, resp.StatusCode, respBody, upstreamModel) == ErrorPolicyTempUnscheduled
		shouldFailover = tempUnscheduled
	}
	if account != nil && account.Platform == PlatformGrok {
		shouldFailover = s.shouldFailoverGrokUpstreamError(resp.StatusCode, respBody)
	}
	if account != nil && account.Platform == PlatformGrok {
		s.handleGrokAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody)
	}
	if !shouldFailover {
		return nil
	}
	upstreamDetail := ""
	if s.cfg != nil && s.cfg.Gateway.LogUpstreamErrorBody {
		maxBytes := s.cfg.Gateway.LogUpstreamErrorBodyMaxBytes
		if maxBytes <= 0 {
			maxBytes = 2048
		}
		upstreamDetail = truncateString(string(respBody), maxBytes)
	}
	appendOpsUpstreamError(c, OpsUpstreamErrorEvent{
		ProxyID:            opsUpstreamProxyID(account),
		ProxyName:          opsUpstreamProxyName(account),
		Platform:           account.Platform,
		AccountID:          account.ID,
		AccountName:        account.Name,
		UpstreamStatusCode: resp.StatusCode,
		UpstreamRequestID:  resp.Header.Get("x-request-id"),
		Kind:               "failover",
		Message:            upstreamMsg,
		Detail:             upstreamDetail,
	})
	shouldDisable := tempUnscheduled
	if account.Platform != PlatformGrok && !tempUnscheduled {
		shouldDisable = s.handleOpenAIAccountUpstreamError(ctx, account, resp.StatusCode, resp.Header, respBody, upstreamModel)
	}
	return s.newOpenAIAccountFailoverError(
		account,
		resp.StatusCode,
		resp.Header,
		respBody,
		upstreamMsg,
		shouldDisable,
		!shouldDisable && account.IsPoolMode() && (account.IsPoolModeRetryableStatus(resp.StatusCode) || isOpenAITransientProcessingError(resp.StatusCode, upstreamMsg, respBody)),
	)
}

// openAIChatCompletionsTargetURL 解析账号的（非 Grok）Chat Completions 上游端点。
func (s *OpenAIGatewayService) openAIChatCompletionsTargetURL(account *Account) (string, error) {
	baseURL := account.GetOpenAIBaseURL()
	if baseURL == "" {
		if account.IsMultiProtocolAPIKey() {
			// 多协议网关缺 base 时必须显式失败：回落官方域名会把第三方 key
			// 明文发到 api.openai.com。
			return "", fmt.Errorf("account %d has no openai base url", account.ID)
		}
		baseURL = "https://api.openai.com"
	}
	validatedURL, err := s.validateUpstreamBaseURL(baseURL)
	if err != nil {
		return "", fmt.Errorf("invalid base_url: %w", err)
	}
	return buildOpenAIChatCompletionsURL(validatedURL), nil
}

// resolveCCFallbackTarget 解析两条 CC 回退路径共用的账号凭证与上游端点。
// CodeBuddy 走 OpenAI 兼容协议：access_token 作 Bearer，基址为 copilot.tencent.com；
// 其余平台走 openai api_key / OpenAI 协议 API Key。
func (s *OpenAIGatewayService) resolveCCFallbackTarget(ctx context.Context, account *Account) (apiKey string, targetURL string, err error) {
	switch account.Platform {
	case PlatformCodeBuddy:
		apiKey, _, err = s.GetAccessToken(ctx, account)
		if err != nil {
			return "", "", err
		}
		targetURL, err = codebuddy.BuildChatCompletionsURL(account.GetCodeBuddyBaseURL())
		if err != nil {
			return "", "", fmt.Errorf("invalid codebuddy base_url: %w", err)
		}
		return apiKey, targetURL, nil
	default:
		apiKey = strings.TrimSpace(account.GetOpenAIProtocolAPIKey())
		if apiKey == "" {
			return "", "", fmt.Errorf("account %d missing api_key", account.ID)
		}
		targetURL, err = s.openAIChatCompletionsTargetURL(account)
		if err != nil {
			return "", "", err
		}
		return apiKey, targetURL, nil
	}
}

// sendCCUpstreamRequest 构建并发送 CC 上游请求：分离的上游 context、OpenAI HTTP
// profile、标准头（含流式 Accept 切换）、客户端 header 白名单透传、自定义 UA 与
// 账号级 header 覆写，最后经代理发出。传输层失败（DNS/TCP/TLS，无 HTTP 响应）
// 统一由 handleOpenAIUpstreamTransportError 归一为 failover。
//
// userAgent 为空时保留默认 UA；Grok 的默认 UA 兜底由调用方解析后传入。
func (s *OpenAIGatewayService) sendCCUpstreamRequest(
	ctx context.Context,
	c *gin.Context,
	account *Account,
	targetURL string,
	body []byte,
	stream bool,
	bearerToken string,
	userAgent string,
	grokCacheIdentity string,
) (*http.Response, error) {
	// DeepSeek thinking mode 要求历史 assistant 回传 reasoning_content。
	// Responses→CC 回退在加密-only / 缺 reasoning item 且缓存未命中时会漏掉该
	// 字段，上游 400 "The `reasoning_content` in the thinking mode must be
	// passed back to the API"。在共用出站点补空格占位，真实明文不覆盖。
	body = ensureDeepSeekChatReasoningPlaceholders(account, body)
	// 百炼对 temperature ≥ 2 回 400 "'temperature' must be Float"（越界，文案
	// 误导）；DeepSeek 系上游出站前钳进 [0, 1.99]。
	body = clampDeepSeekChatTemperature(account, body)
	// AI Studio rejects replayed tool calls without a Gemini thought signature.
	body = ensureGeminiChatThoughtSignatures(account, body)
	// Ollama Cloud 请求期定价预检（raw CC 出站）：未定价模型在任何上游 I/O 之前
	// 显式 400，且 400 已由 helper 写出。非 failover 错误 ⇒ 不换号、不写账号处置。
	if err := s.enforceOllamaCloudRequestPricingPreflight(ctx, c, account, body); err != nil {
		return nil, err
	}
	upstreamCtx, releaseUpstreamCtx := detachUpstreamContext(ctx)
	upstreamReq, err := http.NewRequestWithContext(upstreamCtx, http.MethodPost, targetURL, bytes.NewReader(body))
	releaseUpstreamCtx()
	if err != nil {
		return nil, fmt.Errorf("build upstream request: %w", err)
	}
	// 记录本次实际选择的协议端点，供错误日志和用量日志在没有
	// OpenAIForwardResult（例如 503/传输失败）时使用。每次发送都覆盖，
	// 避免 Gin context 在账号 failover 尝试之间残留旧端点。
	if account.Platform == PlatformCodeBuddy {
		SetActualOpenAIUpstreamEndpoint(c, codebuddy.ChatCompletionsPath)
	} else {
		SetActualOpenAIUpstreamEndpoint(c, "/v1/chat/completions")
	}
	upstreamReq = upstreamReq.WithContext(WithHTTPUpstreamProfile(upstreamReq.Context(), HTTPUpstreamProfileOpenAI))
	upstreamReq.Header.Set("Content-Type", "application/json")
	upstreamReq.Header.Set("Authorization", "Bearer "+bearerToken)
	if stream {
		upstreamReq.Header.Set("Accept", "text/event-stream")
	} else {
		upstreamReq.Header.Set("Accept", "application/json")
	}

	// 透传白名单中的客户端 header。详见 openaiCCRawAllowedHeaders 的设计说明。
	for key, values := range c.Request.Header {
		lowerKey := strings.ToLower(key)
		if openaiCCRawAllowedHeaders[lowerKey] {
			for _, v := range values {
				upstreamReq.Header.Add(key, v)
			}
		}
	}
	if userAgent != "" {
		upstreamReq.Header.Set("user-agent", userAgent)
	}

	if account.Platform == PlatformGrok {
		if account.IsGrokOAuth() {
			applyGrokCLIHeaders(upstreamReq.Header)
		}
		applyGrokCacheHeaders(upstreamReq.Header, grokCacheIdentity)
	}
	// CodeBuddy 上游要求携带官方 WorkBuddy 客户端的会话/身份头，
	// 否则网关无法识别为合法会话，会走最严格的内容安全路径把无害输入也判为敏感。
	// 实测：本地 curl 带全套头时 1+1 正常返回，sub2api 缺头时被上游拦截。
	if account.Platform == PlatformCodeBuddy {
		cid := resolveCodeBuddyConversationID(c, body)
		messageID := codebuddy.GenerateRequestUUID()
		upstreamReq.Header.Set("X-Conversation-ID", cid)
		upstreamReq.Header.Set("X-Conversation-Request-ID", codebuddy.GenerateRequestUUID())
		upstreamReq.Header.Set("X-Conversation-Message-ID", messageID)
		upstreamReq.Header.Set("X-Request-ID", messageID)
		agentIntent := strings.TrimSpace(c.GetHeader("X-Agent-Intent"))
		if agentIntent == "" {
			agentIntent = "craft"
		}
		upstreamReq.Header.Set("X-Agent-Intent", agentIntent)
		if purpose := strings.TrimSpace(c.GetHeader("X-Agent-Purpose")); purpose != "" {
			upstreamReq.Header.Set("X-Agent-Purpose", purpose)
		}
		// 官方 5.13.x 桌面端对话请求带的 agent 头（cli 2.185.0+/2.191.1 同）。
		upstreamReq.Header.Set("X-Agent-Type", "main")
		upstreamReq.Header.Set("X-Agent-Core", "agent-cli")
		upstreamReq.Header.Set("X-Agent-Runtime", "local-agent")
		upstreamReq.Header.Set("X-Feature-Module", "local-task")
		upstreamReq.Header.Set("X-Auth-Method", "bearer")
		upstreamReq.Header.Set("X-IDE-Type", "WorkBuddy")
		upstreamReq.Header.Set("X-IDE-Name", "WorkBuddy")
		codebuddy.ApplyClientIdentityHeaders(upstreamReq.Header)
		upstreamReq.Header.Set("X-Private-Data", "false")
		upstreamReq.Header.Set("X-Domain", "www.codebuddy.cn")
		upstreamReq.Header.Set("X-Product", "SaaS")
		upstreamReq.Header.Set("X-Requested-With", "XMLHttpRequest")
		upstreamReq.Header.Set("User-Agent", codebuddy.DefaultUserAgent())
		// 官方桌面端对话请求带上账号/环境提供的 X-Device-Token（没有就省略，绝不伪造）。
		codebuddy.ApplyDeviceToken(upstreamReq.Header, codebuddy.DeviceTokenFrom(account.GetCredential("device_token")))
		if uid := account.GetCredential("uid"); uid != "" {
			upstreamReq.Header.Set("X-User-Id", uid)
			// X-Userinfo 是 {"uin","owner_uin","token_source"} 的 Base64（个人号省略 owner_uin）。
			upstreamReq.Header.Set("X-Userinfo", codebuddy.BuildUserinfoHeader(uid, account.GetCredential("enterprise_id")))
		}
		// 官方 WorkBuddy 客户端随请求携带的 stainless / trace 头。
		// 这些头在客户端侧随机/动态生成，上游据此识别 SDK 来源与链路追踪，
		// 缺省会被上游走最严格的内容安全路径（实测缺头时正常输入被拦截）。
		// 随机部分（trace id / span id）每次请求新生成，不要写死。
		upstreamReq.Header.Set("x-stainless-arch", "arm64")
		upstreamReq.Header.Set("x-stainless-lang", "js")
		upstreamReq.Header.Set("x-stainless-os", "MacOS")
		upstreamReq.Header.Set("x-stainless-package-version", "7.39.0")
		upstreamReq.Header.Set("x-stainless-retry-count", "0")
		// SDK 把请求级超时回落到客户端超时：桌面端默认 1200000ms，/1000 = 1200。
		upstreamReq.Header.Set("x-stainless-timeout", "1200")
		upstreamReq.Header.Set("x-stainless-runtime", "node")
		upstreamReq.Header.Set("x-stainless-runtime-version", "v22.21.1")
		traceID := codebuddy.GenerateHexID(16)
		spanID := codebuddy.GenerateHexID(8)
		upstreamReq.Header.Set("traceparent", "00-"+traceID+"-"+spanID+"-01")
		upstreamReq.Header.Set("b3", traceID+"-"+spanID+"-1")
		upstreamReq.Header.Set("X-B3-TraceId", traceID)
		upstreamReq.Header.Set("X-B3-SpanId", spanID)
		upstreamReq.Header.Set("X-B3-Sampled", "1")
		upstreamReq.Header.Set("X-Trace-ID", traceID)
	}
	// 官方 OpenCode / Command Code 上游收敛为规范客户端 UA：客户端透传的编程库
	// UA 会命中其前置 Cloudflare bot 拦截（CF 1010/403），并被计入账号 403 strike。
	applyOpenCodeUpstreamUserAgent(account, targetURL, upstreamReq.Header)
	applyOpenAIChatSessionIDHeader(c, account, upstreamReq.Header, body)

	// 账号级请求头覆写：放在所有内置默认头（含 Grok CLI 身份头）之后应用，
	// 使配置值获得除共享传输层强制头之外的最高优先级。
	account.ApplyHeaderOverrides(upstreamReq.Context(), upstreamReq.Header)
	applyOpenCodeSessionHeader(c, account, targetURL, upstreamReq.Header, body)

	proxyURL := ""
	if account.ProxyID != nil && account.Proxy != nil {
		proxyURL = account.Proxy.URL()
	}
	resp, err := s.doOpenAIUpstream(upstreamReq, proxyURL, account)
	if err != nil {
		return nil, s.handleOpenAIUpstreamTransportError(ctx, c, account, err, false)
	}
	return resp, nil
}

// resolveCodeBuddyConversationID keeps the upstream conversation identity stable
// across turns. Explicit client session signals always win. When a client omits
// them, hash only a conversation-anchored request prefix into a UUID so later
// turns carrying the same history reuse the ID without exposing prompt content in
// an HTTP header. Requests without a usable content anchor remain isolated with a
// random UUID instead of sharing a model-wide identity.
func resolveCodeBuddyConversationID(c *gin.Context, body []byte) string {
	if sessionID := sanitizeSessionID(explicitOpenAIRequestSessionID(c, body)); sessionID != "" {
		return sessionID
	}
	if seed := deriveOpenAIAnchoredContentSessionSeed(body); seed != "" {
		return uuid.NewSHA1(uuid.NameSpaceURL, []byte("codebuddy-conversation:"+seed)).String()
	}
	return codebuddy.GenerateRequestUUID()
}

// ccStreamScanState 是 scanCCStream 返回的读取状态快照。
type ccStreamScanState struct {
	// Usage 为 include_usage chunk 中最近一次出现的用量（上游可能重复发送，
	// 总是保留最新值）；终态事件中的用量由调用方在 finalize 阶段自行覆盖。
	Usage OpenAIUsage
	// FirstTokenMs 为首个实际输出 chunk（排除 usage-only chunk）的到达时延。
	FirstTokenMs *int
	// SawDone 表示上游发出了 [DONE] 哨兵。
	SawDone bool
	// Err 为 scanner 读错误或读间隔超时 errAnthropicNativeStreamIdle（客户端
	// context 取消不属于此类，会原样带出）。
	// 非 nil 时调用方必须跳过 finalize 并返回 usage-incomplete 错误，避免
	// 把上游截断伪装成正常收尾。
	Err error
}

func (s *OpenAIGatewayService) aggregateCCStream(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	logPrefix string,
	requestID string,
	startTime time.Time,
	fallbackModel string,
) (*apicompat.ChatCompletionsResponse, ccStreamScanState) {
	aggregated := &apicompat.ChatCompletionsResponse{
		Object: "chat.completion",
		Model:  fallbackModel,
	}
	var (
		textBuilder      strings.Builder
		reasoningBuilder strings.Builder
		toolCalls        []apicompat.ChatToolCall
		toolArgs         []strings.Builder
		finishReason     string
	)
	indexToSlot := make(map[int]int)

	scan := s.scanCCStream(c, resp, account, fallbackModel, logPrefix, requestID, startTime, func(chunk *apicompat.ChatCompletionsChunk) {
		if chunk.ID != "" {
			aggregated.ID = chunk.ID
		}
		if chunk.Model != "" {
			aggregated.Model = chunk.Model
		}
		if chunk.Created != 0 {
			aggregated.Created = chunk.Created
		}
		if chunk.Usage != nil {
			aggregated.Usage = chunk.Usage
		}
		for _, choice := range chunk.Choices {
			if choice.Delta.Content != nil {
				_, _ = textBuilder.WriteString(*choice.Delta.Content)
			}
			reasoning := choice.Delta.ReasoningContent
			if reasoning == nil || *reasoning == "" {
				reasoning = choice.Delta.Reasoning
			}
			if reasoning != nil {
				_, _ = reasoningBuilder.WriteString(*reasoning)
			}
			for _, tc := range choice.Delta.ToolCalls {
				idx := -1
				if tc.Index != nil {
					idx = *tc.Index
				}
				slot, ok := indexToSlot[idx]
				if !ok {
					slot = len(toolCalls)
					toolCalls = append(toolCalls, apicompat.ChatToolCall{Index: tc.Index, ID: tc.ID, Type: tc.Type})
					toolArgs = append(toolArgs, strings.Builder{})
					indexToSlot[idx] = slot
				}
				if tc.ID != "" {
					toolCalls[slot].ID = tc.ID
				}
				if tc.Type != "" {
					toolCalls[slot].Type = tc.Type
				}
				if tc.Function.Name != "" {
					toolCalls[slot].Function.Name = tc.Function.Name
				}
				if tc.Function.Arguments != "" {
					_, _ = toolArgs[slot].WriteString(tc.Function.Arguments)
				}
			}
			if choice.FinishReason != nil && *choice.FinishReason != "" {
				finishReason = *choice.FinishReason
			}
		}
	})

	message := apicompat.ChatMessage{Role: "assistant"}
	if reasoningBuilder.Len() > 0 {
		message.ReasoningContent = reasoningBuilder.String()
	}
	if textBuilder.Len() > 0 {
		contentJSON, _ := json.Marshal(textBuilder.String())
		message.Content = json.RawMessage(contentJSON)
	}
	if len(toolCalls) > 0 {
		for i := range toolCalls {
			toolCalls[i].Function.Arguments = toolArgs[i].String()
		}
		message.ToolCalls = toolCalls
	}
	aggregated.Choices = []apicompat.ChatChoice{{
		Index:        0,
		Message:      message,
		FinishReason: finishReason,
	}}
	return aggregated, scan
}

func openAIUsageFromChatCompletions(usage *apicompat.ChatUsage) OpenAIUsage {
	var result OpenAIUsage
	if usage == nil {
		return result
	}
	result.InputTokens = usage.PromptTokens
	result.OutputTokens = usage.CompletionTokens
	if usage.PromptTokensDetails != nil {
		result.CacheReadInputTokens = usage.PromptTokensDetails.CachedTokens
		result.CacheCreationInputTokens = usage.PromptTokensDetails.CacheCreationTokens
	}
	return result
}

// scanCCStream 驱动两条 CC 回退路径共享的 SSE 读循环：提取 data 行、在 [DONE]
// 哨兵处停止、保留最新 usage、记录首 token 时延，并把每个解析成功的 chunk 交给
// emit 回调做各自的协议转换与写出。读错误按既有约定过滤 context 取消类噪声后
// 记入 Warn 日志。account 与 upstreamModel 用于在解析成 chunk 之前对原始 SSE 行
// 做 Ollama Cloud DeepSeek reasoning 归一化（未命中时字节级透传，语义等同不挂）。
func (s *OpenAIGatewayService) scanCCStream(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	upstreamModel string,
	logPrefix string,
	requestID string,
	startTime time.Time,
	emit func(*apicompat.ChatCompletionsChunk),
) ccStreamScanState {
	var st ccStreamScanState

	scanner := s.newUpstreamSSEScanner(resp.Body)
	// handleLine 处理一行上游 SSE；返回 true 表示读到 [DONE] 哨兵，停止读取。
	handleLine := func(line string) bool {
		// Ollama Cloud DeepSeek 出站：在解析成 chunk 之前把 reasoning/thinking 归一化
		// 成 reasoning_content，让协议转换器看到与官方 DeepSeek 完全一致的形态。
		line = applyRawChatCompletionsReasoningCompatSSELine(account, upstreamModel, line)
		payload, ok := extractOpenAISSEDataLine(line)
		if !ok {
			return false
		}
		payload = strings.TrimSpace(payload)
		if payload == "" {
			return false
		}
		if payload == "[DONE]" {
			st.SawDone = true
			return true
		}
		// 观察上游 CC chunk 回显的 model / service_tier（计费以回显为准）。
		// CC chunk 无 type 字段，按 untyped payload 观察（上游约束：只有终止
		// 事件与无类型 body 报告实际处理档位）。
		if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
			observer.ObserveOpenAI([]byte(payload), "")
		}
		MarkOpenAIUpstreamSafetyEvent(c, http.StatusOK, []byte(payload), requestID)

		if u := extractCCStreamUsage(payload); u != nil {
			st.Usage = *u
		}

		var chunk apicompat.ChatCompletionsChunk
		if err := json.Unmarshal([]byte(payload), &chunk); err != nil {
			logger.L().Warn(logPrefix+": failed to parse chat stream chunk",
				zap.Error(err),
				zap.String("request_id", requestID),
			)
			return false
		}
		if st.FirstTokenMs == nil && !isOpenAIChatUsageOnlyStreamChunk(payload) && chatChunkStartsResponsesOutput(&chunk) {
			ms := int(time.Since(startTime).Milliseconds())
			st.FirstTokenMs = &ms
		}
		emit(&chunk)
		return false
	}

	// 读间隔上限：上游返回 200 后挂住 SSE（不发数据也不断连）时结束读取，
	// 与原生 Responses / Chat 流路径共用 gateway.stream_data_interval_timeout。
	streamInterval := anthropicNativeStreamInterval(s.cfg)
	if streamInterval <= 0 {
		for scanner.Scan() {
			if handleLine(scanner.Text()) {
				break
			}
		}
		st.Err = scanner.Err()
	} else {
		pump := newAnthropicNativeLinePump(scanner, streamInterval, s.cfg)
		defer pump.stop()
		for {
			line, rerr := pump.next()
			if rerr != nil {
				if !errors.Is(rerr, io.EOF) {
					st.Err = rerr
				}
				break
			}
			if handleLine(line) {
				break
			}
		}
	}

	if errors.Is(st.Err, errAnthropicNativeStreamIdle) {
		// 关闭上游连接，解除泵 goroutine 阻塞的读并归还连接池位。
		_ = resp.Body.Close()
		logger.L().Warn(logPrefix+": data interval timeout",
			zap.String("request_id", requestID),
			zap.String("model", upstreamModel),
			zap.Duration("interval", streamInterval),
		)
		if s.rateLimitService != nil && c.Request != nil {
			s.rateLimitService.HandleStreamTimeout(c.Request.Context(), account, upstreamModel)
		}
	} else if err := st.Err; err != nil {
		if !errors.Is(err, context.Canceled) && !errors.Is(err, context.DeadlineExceeded) {
			logger.L().Warn(logPrefix+": stream read error",
				zap.Error(err),
				zap.String("request_id", requestID),
			)
		}
	}
	return st
}

// logCCStreamMissingDoneSentinel 记录"上游未发 [DONE] 哨兵即结束"的 debug 日志。
func logCCStreamMissingDoneSentinel(logPrefix, requestID string) {
	logger.L().Debug(logPrefix+": upstream stream ended without done sentinel",
		zap.String("request_id", requestID),
	)
}

// readCCUpstreamJSONResponse 读取并解析 CC 非流式 JSON 响应，失败时以调用方
// 端点格式回写错误；成功时顺带提取 usage。account 与 upstreamModel 用于在解析
// 成结构体之前对原始响应体做 Ollama Cloud DeepSeek reasoning 归一化（未命中时
// 字节级透传，语义等同不挂）。
func (s *OpenAIGatewayService) readCCUpstreamJSONResponse(
	c *gin.Context,
	resp *http.Response,
	account *Account,
	upstreamModel string,
	writeError compatErrorWriter,
) (*apicompat.ChatCompletionsResponse, OpenAIUsage, error) {
	respBody, err := ReadUpstreamResponseBody(resp.Body, s.cfg, c, openAITooLargeError)
	if err != nil {
		if !errors.Is(err, ErrUpstreamResponseBodyTooLarge) {
			writeError(c, http.StatusBadGateway, "api_error", "Failed to read upstream response")
		}
		return nil, OpenAIUsage{}, fmt.Errorf("read upstream body: %w", err)
	}

	// Ollama Cloud DeepSeek 出站：在解析成结构体之前把 message/delta 里的
	// reasoning/thinking 归一化成 reasoning_content，让协议转换器看到与官方
	// DeepSeek 完全一致的形态。
	respBody = applyRawChatCompletionsReasoningCompatResponse(account, upstreamModel, respBody)

	var ccResp apicompat.ChatCompletionsResponse
	if err := json.Unmarshal(respBody, &ccResp); err != nil {
		writeError(c, http.StatusBadGateway, "api_error", "Failed to parse upstream response")
		return nil, OpenAIUsage{}, fmt.Errorf("parse chat completions response: %w", err)
	}
	// 观察上游 CC JSON 回显的 model / service_tier（计费以回显为准）。
	// CC JSON 无 type 字段，按 untyped payload 观察（上游约束）。
	if observer := upstreamResponseModelObserverFromContext(c); observer != nil {
		observer.ObserveOpenAI(respBody, "")
	}
	MarkOpenAIUpstreamSafetyEvent(c, resp.StatusCode, respBody, resp.Header.Get("x-request-id"))

	usage := OpenAIUsage{}
	if parsed, ok := extractOpenAIUsageFromJSONBytes(respBody); ok {
		usage = parsed
	}
	return &ccResp, usage, nil
}

// writeOpenAIResponsesFallbackError 以 /v1/responses 回退路径的既有错误格式回写
// （裸 error 对象；不调用 MarkResponseCommitted，与原内联写法保持一致）。
func writeOpenAIResponsesFallbackError(c *gin.Context, statusCode int, errType, message string) {
	MarkResponseCommitted(c)
	c.JSON(statusCode, gin.H{
		"error": gin.H{
			"type":    errType,
			"message": message,
		},
	})
}
