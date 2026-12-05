// 职责: 为 Mistral 的 OpenAI Responses 端点提供出站适配，规范化无状态/严格校验字段并统一解析 Mistral 错误响应。
// 关联文件:
//   llm/transformer/openai/responses/outbound.go
//   llm/transformer/mistral/request.go
//   llm/transformer/mistral/error.go
//   llm/transformer/mistral/vibe/responses.go
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   Mistral Responses 为无状态接口，store: true、truncation != "disabled"、top_logprobs > 0 与空 metadata 值会被上游 400 拒绝，本层自动规范化。
//   previous_response_id、非 function 工具与 reasoning.effort 涉及调用语义，保留透传让上游明确报错，避免静默失真。
//   禁用请求/响应直通（PassThroughBody / PassThroughResponse），确保字段规范化生效，并避免向客户端透传 Mistral 浮点 created_at 或 Vibe 合成归因 metadata。

package mistral

import (
	"context"
	"fmt"
	"net/http"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

var (
	_ transformer.Outbound                  = (*ResponsesOutboundTransformer)(nil)
	_ transformer.PassThroughBodyPolicy     = (*ResponsesOutboundTransformer)(nil)
	_ transformer.PassThroughResponsePolicy = (*ResponsesOutboundTransformer)(nil)
	_ transformer.TransportRequestFinalizer = (*ResponsesOutboundTransformer)(nil)
)

// ResponsesOutboundTransformer wraps OpenAI Responses outbound for Mistral's
// stateless /v1/responses endpoint.
type ResponsesOutboundTransformer struct {
	*responses.OutboundTransformer

	allowVibeAttribution bool
}

// SetAllowVibeAttribution controls whether metadata.call_source="vibe_code"
// is preserved (enabled only by mistral/vibe).
func (t *ResponsesOutboundTransformer) SetAllowVibeAttribution(allow bool) {
	t.allowVibeAttribution = allow
}

func NewResponsesOutboundTransformerWithConfig(config *responses.Config) (*ResponsesOutboundTransformer, error) {
	if config == nil {
		return nil, fmt.Errorf("mistral responses transformer config is nil")
	}

	inner, err := responses.NewOutboundTransformerWithConfig(config)
	if err != nil {
		return nil, err
	}

	return &ResponsesOutboundTransformer{OutboundTransformer: inner}, nil
}

func (t *ResponsesOutboundTransformer) AllowPassThroughBody(_ context.Context, _ *llm.Request, _ *httpclient.Request) bool {
	return false
}

func (t *ResponsesOutboundTransformer) AllowPassThroughResponse(_ context.Context, _ *llm.Request, _ *httpclient.Request) bool {
	return false
}

func (t *ResponsesOutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	if llmReq == nil {
		return nil, fmt.Errorf("request is nil")
	}

	httpReq, err := t.OutboundTransformer.TransformRequest(ctx, llmReq)
	if err != nil {
		return nil, err
	}

	if len(httpReq.Body) > 0 {
		httpReq.Body, err = rewriteResponsesRequestBody(httpReq.Body)
		if err != nil {
			return nil, err
		}
		if !t.allowVibeAttribution {
			httpReq.Body, err = stripVibeBillingAttribution(httpReq.Body)
			if err != nil {
				return nil, err
			}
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

	return httpReq, nil
}

func (t *ResponsesOutboundTransformer) TransformResponse(ctx context.Context, httpResp *httpclient.Response) (*llm.Response, error) {
	if httpResp != nil && httpResp.StatusCode >= 400 {
		return nil, t.TransformError(ctx, &httpclient.Error{
			StatusCode: httpResp.StatusCode,
			Body:       httpResp.Body,
		})
	}

	return t.OutboundTransformer.TransformResponse(ctx, httpResp)
}

func (t *ResponsesOutboundTransformer) TransformError(_ context.Context, rawErr *httpclient.Error) *llm.ResponseError {
	if rawErr == nil {
		return &llm.ResponseError{
			StatusCode: http.StatusInternalServerError,
			Detail: llm.ErrorDetail{
				Message: http.StatusText(http.StatusInternalServerError),
			},
		}
	}

	return &llm.ResponseError{
		StatusCode: rawErr.StatusCode,
		Detail:     parseMistralErrorDetail(rawErr.Body),
	}
}

func rewriteResponsesRequestBody(body []byte) ([]byte, error) {
	var err error

	if store := gjson.GetBytes(body, "store"); store.Type == gjson.True {
		body, err = sjson.SetBytes(body, "store", false)
		if err != nil {
			return nil, err
		}
	}

	if truncation := gjson.GetBytes(body, "truncation"); truncation.Exists() && truncation.String() != "disabled" {
		body, err = sjson.DeleteBytes(body, "truncation")
		if err != nil {
			return nil, err
		}
	}

	if topLogprobs := gjson.GetBytes(body, "top_logprobs"); topLogprobs.Exists() && topLogprobs.Int() > 0 {
		body, err = sjson.DeleteBytes(body, "top_logprobs")
		if err != nil {
			return nil, err
		}
	}

	body, err = normalizeGreedyTopP(body)
	if err != nil {
		return nil, err
	}

	return sanitizeMetadata(body)
}
