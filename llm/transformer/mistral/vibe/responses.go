// 职责: 为 Mistral Vibe 渠道的 OpenAI Responses 端点包装 Mistral Responses 适配与 Vibe CLI 请求头、会话亲和与归因元数据。
// 关联文件:
//   llm/transformer/mistral/responses.go
//   llm/transformer/mistral/vibe/outbound.go
//   llm/transformer/mistral/vibe/headers.go
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   嵌入 mistral.ResponsesOutboundTransformer 以复用无状态字段清洗、Mistral 错误解析与禁 PassThroughBody / PassThroughResponse。
//   非原生 Vibe 客户端仍强制注入 Vibe 归因 metadata（call_source 等），避免误走 api_budget。

package vibe

import (
	"context"
	"encoding/json"
	"fmt"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/mistral"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

var (
	_ transformer.Outbound                  = (*ResponsesOutboundTransformer)(nil)
	_ transformer.PassThroughBodyPolicy     = (*ResponsesOutboundTransformer)(nil)
	_ transformer.PassThroughResponsePolicy = (*ResponsesOutboundTransformer)(nil)
	_ transformer.TransportRequestFinalizer = (*ResponsesOutboundTransformer)(nil)
)

type ResponsesOutboundTransformer struct {
	*mistral.ResponsesOutboundTransformer
}

func NewResponsesOutboundTransformerWithConfig(config *responses.Config) (*ResponsesOutboundTransformer, error) {
	if config == nil {
		return nil, fmt.Errorf("mistral vibe responses transformer config is nil")
	}

	inner, err := mistral.NewResponsesOutboundTransformerWithConfig(config)
	if err != nil {
		return nil, err
	}
	inner.SetAllowVibeAttribution(true)

	return &ResponsesOutboundTransformer{ResponsesOutboundTransformer: inner}, nil
}

func (t *ResponsesOutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("request is nil")
	}

	reqCopy, plan := prepareVibeRequest(ctx, llmReq)

	httpReq, err := t.ResponsesOutboundTransformer.TransformRequest(ctx, &reqCopy)
	if err != nil {
		return nil, err
	}

	if len(httpReq.Body) > 0 && len(plan.metadata) > 0 && !gjson.GetBytes(httpReq.Body, "metadata.call_source").Exists() {
		encodedMeta, marshalErr := json.Marshal(plan.metadata)
		if marshalErr != nil {
			return nil, marshalErr
		}
		httpReq.Body, err = sjson.SetRawBytes(httpReq.Body, "metadata", encodedMeta)
		if err != nil {
			return nil, err
		}
	}

	applyVibeOutboundHeaders(httpReq, plan)

	return httpReq, nil
}
