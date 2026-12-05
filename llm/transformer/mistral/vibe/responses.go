// 职责: 为 Mistral Vibe 渠道的 OpenAI Responses 端点包装 Vibe CLI 请求头、会话亲和与归因元数据。
// 关联文件:
//
//	llm/transformer/mistral/vibe/outbound.go
//	llm/transformer/mistral/vibe/headers.go
//	llm/transformer/openai/responses/outbound.go
//	internal/server/biz/channel_llm.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	禁用请求体直通（PassThroughBody），防止原始入站载荷覆盖注入的 Vibe 归因 metadata 导致误走 api_budget。

package vibe

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

var (
	_ transformer.Outbound              = (*ResponsesOutboundTransformer)(nil)
	_ transformer.PassThroughBodyPolicy = (*ResponsesOutboundTransformer)(nil)
)

type ResponsesOutboundTransformer struct {
	transformer.Outbound
}

func NewResponsesOutboundTransformerWithConfig(config *responses.Config) (*ResponsesOutboundTransformer, error) {
	if config == nil {
		return nil, fmt.Errorf("mistral vibe responses transformer config is nil")
	}

	inner, err := responses.NewOutboundTransformerWithConfig(config)
	if err != nil {
		return nil, err
	}

	return &ResponsesOutboundTransformer{Outbound: inner}, nil
}

func (t *ResponsesOutboundTransformer) AllowPassThroughBody(_ context.Context, _ *llm.Request, _ *httpclient.Request) bool {
	return false
}

func (t *ResponsesOutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("request is nil")
	}

	reqCopy, plan := prepareVibeRequest(ctx, llmReq)

	httpReq, err := t.Outbound.TransformRequest(ctx, &reqCopy)
	if err != nil {
		return nil, err
	}

	if len(httpReq.Body) > 0 && len(plan.metadata) > 0 {
		encodedMeta, marshalErr := json.Marshal(plan.metadata)
		if marshalErr != nil {
			return nil, marshalErr
		}
		httpReq.Body, err = sjson.SetRawBytes(httpReq.Body, "metadata", encodedMeta)
		if err != nil {
			return nil, err
		}
	}

	if httpReq.Headers == nil {
		httpReq.Headers = make(http.Header)
	}
	if llmReq.Stream != nil && *llmReq.Stream {
		httpReq.Headers.Set("Accept", "text/event-stream")
	} else {
		httpReq.Headers.Set("Accept", "application/json")
	}

	applyVibeOutboundHeaders(httpReq, plan)

	return httpReq, nil
}
