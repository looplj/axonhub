// 职责: 把 OpenAI Chat Completions 出站报文改写成 Mistral 接受的形状，并把 Mistral 响应、流式块与聚合结果改回现有 OpenAI 解析器能读的形状。
// 关联文件:
// llm/transformer/openai/outbound.go
// llm/transformer/mistral/request.go
// llm/transformer/mistral/response.go
// llm/transformer/mistral/error.go
// internal/server/biz/channel_llm.go
// 遵循的 Rules:
// .agents/rules/go-general.md
// 注意事项:
// 嵌入的 OpenAI 转换器使用 ReasoningFieldNone，避免报文带上 reasoning_content。
// Chat Completions 禁用原始请求/响应直通（PassThrough），确保字段裁剪与思考块/工具索引改写始终执行。
// AggregateStreamChunks 必须先经 rewriteResponseBody 归一化，否则数组型 delta.content 在落库聚合时会丢失正文与推理文本。

package mistral

import (
	"bytes"
	"context"
	"fmt"
	"net/http"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

var (
	_ transformer.PassThroughBodyPolicy     = (*OutboundTransformer)(nil)
	_ transformer.PassThroughResponsePolicy = (*OutboundTransformer)(nil)
)

type Config struct {
	BaseURL        string
	EndpointPath   string
	APIKeyProvider auth.APIKeyProvider
}

type OutboundTransformer struct {
	transformer.Outbound
}

func NewOutboundTransformer(baseURL, apiKey string) (transformer.Outbound, error) {
	return NewOutboundTransformerWithConfig(&Config{
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	})
}

func NewOutboundTransformerWithConfig(config *Config) (transformer.Outbound, error) {
	if config == nil {
		return nil, fmt.Errorf("mistral transformer config is nil")
	}
	inner, err := openai.NewOutboundTransformerWithConfig(&openai.Config{
		PlatformType:   openai.PlatformOpenAI,
		BaseURL:        config.BaseURL,
		EndpointPath:   config.EndpointPath,
		APIKeyProvider: config.APIKeyProvider,
		ReasoningField: openai.ReasoningFieldNone,
	})
	if err != nil {
		return nil, fmt.Errorf("invalid Mistral transformer configuration: %w", err)
	}
	return &OutboundTransformer{Outbound: inner}, nil
}

func (t *OutboundTransformer) AllowPassThroughBody(_ context.Context, _ *llm.Request, providerReq *httpclient.Request) bool {
	return providerReq != nil && providerReq.APIFormat != string(llm.APIFormatOpenAIChatCompletion)
}

func (t *OutboundTransformer) AllowPassThroughResponse(_ context.Context, _ *llm.Request, providerReq *httpclient.Request) bool {
	return providerReq != nil && providerReq.APIFormat != string(llm.APIFormatOpenAIChatCompletion)
}

func (t *OutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	httpReq, err := t.Outbound.TransformRequest(ctx, llmReq)
	if err != nil {
		return nil, err
	}
	if httpReq.APIFormat != string(llm.APIFormatOpenAIChatCompletion) {
		return httpReq, nil
	}
	if httpReq.Headers == nil {
		httpReq.Headers = make(http.Header)
	}
	if llmReq != nil && llmReq.Stream != nil && *llmReq.Stream {
		httpReq.Headers.Set("Accept", "text/event-stream")
	} else {
		httpReq.Headers.Set("Accept", "application/json")
	}
	httpReq.Body, err = rewriteRequestBody(httpReq.Body, llmReq.Messages, rawChatRequestBody(llmReq))
	if err != nil {
		return nil, err
	}
	return httpReq, nil
}

func rawChatRequestBody(llmReq *llm.Request) []byte {
	if llmReq == nil || llmReq.RawRequest == nil {
		return nil
	}
	if llmReq.APIFormat != "" && llmReq.APIFormat != llm.APIFormatOpenAIChatCompletion {
		return nil
	}
	if llmReq.RawRequest.APIFormat != "" && llmReq.RawRequest.APIFormat != string(llm.APIFormatOpenAIChatCompletion) {
		return nil
	}
	return llmReq.RawRequest.Body
}

func (t *OutboundTransformer) TransformResponse(ctx context.Context, httpResp *httpclient.Response) (*llm.Response, error) {
	if httpResp == nil || httpResp.StatusCode >= 400 {
		return t.Outbound.TransformResponse(ctx, httpResp)
	}
	if httpResp.Request != nil && httpResp.Request.APIFormat != "" &&
		httpResp.Request.APIFormat != string(llm.APIFormatOpenAIChatCompletion) {
		return t.Outbound.TransformResponse(ctx, httpResp)
	}
	rewritten, err := rewriteResponseBody(httpResp.Body)
	if err != nil {
		return nil, err
	}
	cloned := *httpResp
	cloned.Body = rewritten
	resp, err := t.Outbound.TransformResponse(ctx, &cloned)
	if err != nil {
		return nil, err
	}
	markNonStreamToolCalls(resp)
	return resp, nil
}

func (t *OutboundTransformer) TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	if req != nil && req.APIFormat != "" && req.APIFormat != string(llm.APIFormatOpenAIChatCompletion) {
		return t.Outbound.TransformStream(ctx, req, stream)
	}
	filtered := streams.Filter(stream, func(event *httpclient.StreamEvent) bool {
		return event != nil
	})
	rewritten := streams.Map(filtered, func(event *httpclient.StreamEvent) *httpclient.StreamEvent {
		if event == nil || bytes.HasPrefix(event.Data, []byte("[DONE]")) {
			return event
		}
		body, err := rewriteResponseBody(event.Data)
		if err != nil {
			return event
		}
		cloned := *event
		cloned.Data = body
		return &cloned
	})
	return t.Outbound.TransformStream(ctx, req, rewritten)
}

func (t *OutboundTransformer) AggregateStreamChunks(
	ctx context.Context,
	req *httpclient.Request,
	chunks []*httpclient.StreamEvent,
) ([]byte, llm.ResponseMeta, error) {
	if req != nil && req.APIFormat != "" && req.APIFormat != string(llm.APIFormatOpenAIChatCompletion) {
		return t.Outbound.AggregateStreamChunks(ctx, req, chunks)
	}
	return openai.AggregateStreamChunks(ctx, chunks, mistralChunkTransform)
}

func mistralChunkTransform(ctx context.Context, chunk *httpclient.StreamEvent) (*openai.Response, error) {
	if chunk == nil || bytes.HasPrefix(chunk.Data, []byte("[DONE]")) {
		return openai.DefaultTransformChunk(ctx, chunk)
	}
	rewritten, err := rewriteResponseBody(chunk.Data)
	if err != nil {
		return openai.DefaultTransformChunk(ctx, chunk)
	}
	cloned := *chunk
	cloned.Data = rewritten
	return openai.DefaultTransformChunk(ctx, &cloned)
}
