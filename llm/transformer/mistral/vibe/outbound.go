// 职责: 包装 Mistral 出站转换器，为 Mistral Vibe 渠道补充官方 CLI 请求头、会话亲和与归因元数据。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/transformer/mistral/vibe/constants.go
//   llm/transformer/mistral/vibe/headers.go
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   Mistral 按请求体 metadata 的 Vibe 归因字段（call_source 等）决定计入 vibe_budget 而非 api_budget。
//   不注入伪造的 Vibe System Prompt，避免覆盖下游 Agent 的系统指令；仅模拟请求头与归因元数据。
//   嵌入 mistral.OutboundTransformer 以复用各 OpenAI 协议的 Mistral 适配，并覆写 AllowPassThroughBody 禁用请求体直通，防止丢失 Vibe 归因 metadata。

package vibe

import (
	"context"
	"fmt"
	"net/http"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/mistral"
)

var (
	_ transformer.Outbound                  = (*OutboundTransformer)(nil)
	_ transformer.PassThroughBodyPolicy     = (*OutboundTransformer)(nil)
	_ transformer.PassThroughResponsePolicy = (*OutboundTransformer)(nil)
)

type Config = mistral.Config

type OutboundTransformer struct {
	*mistral.OutboundTransformer
}

func NewOutboundTransformer(baseURL, apiKey string) (*OutboundTransformer, error) {
	return NewOutboundTransformerWithConfig(&Config{
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	})
}

func NewOutboundTransformerWithConfig(config *Config) (*OutboundTransformer, error) {
	if config == nil {
		return nil, fmt.Errorf("mistral vibe transformer config is nil")
	}

	cfg := *config
	cfg.AllowVibeAttribution = true

	base, err := mistral.NewOutboundTransformerWithConfig(&cfg)
	if err != nil {
		return nil, err
	}

	mistralOutbound, ok := base.(*mistral.OutboundTransformer)
	if !ok {
		return nil, fmt.Errorf("unexpected mistral outbound transformer type %T", base)
	}

	return &OutboundTransformer{OutboundTransformer: mistralOutbound}, nil
}

type vibeWirePlan struct {
	userAgent string
	sessionID string
	metadata  map[string]string
}

func prepareVibeRequest(ctx context.Context, llmReq *llm.Request) (llm.Request, vibeWirePlan) {
	var (
		rawHeaders   http.Header
		rawUA        string
		keepClientUA bool
	)

	if llmReq.RawRequest != nil && llmReq.RawRequest.Headers != nil {
		rawHeaders = llmReq.RawRequest.Headers
		rawUA = rawHeaders.Get("User-Agent")
		keepClientUA = isVibeUserAgent(rawUA)
	}

	sessionID := resolveSessionID(ctx, llmReq, rawHeaders)
	isNativeVibe := keepClientUA || (llmReq.Metadata != nil && strings.TrimSpace(llmReq.Metadata["call_source"]) == CallSource)
	metadata := buildVibeMetadata(llmReq, sessionID, isNativeVibe)

	reqCopy := *llmReq
	reqCopy.Metadata = metadata
	if len(reqCopy.Tools) > 0 && reqCopy.ParallelToolCalls == nil {
		reqCopy.ParallelToolCalls = lo.ToPtr(true)
	}

	userAgent := DefaultUserAgent
	if keepClientUA {
		userAgent = normalizeVibeUserAgent(rawUA)
	}

	return reqCopy, vibeWirePlan{
		userAgent: userAgent,
		sessionID: metadata["session_id"],
		metadata:  metadata,
	}
}

func applyVibeOutboundHeaders(httpReq *httpclient.Request, plan vibeWirePlan) {
	if httpReq.Headers == nil {
		httpReq.Headers = make(http.Header)
	}
	httpReq.Headers.Set("User-Agent", plan.userAgent)
	httpReq.Headers.Set(AffinityHeader, plan.sessionID)
	httpReq.SkipInboundHeaderFilter = IsBlockedInboundHeader
}

func (t *OutboundTransformer) AllowPassThroughBody(_ context.Context, _ *llm.Request, _ *httpclient.Request) bool {
	return false
}

func (t *OutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("request is nil")
	}

	reqCopy, plan := prepareVibeRequest(ctx, llmReq)

	httpReq, err := t.OutboundTransformer.TransformRequest(ctx, &reqCopy)
	if err != nil {
		return nil, err
	}

	applyVibeOutboundHeaders(httpReq, plan)

	return httpReq, nil
}
