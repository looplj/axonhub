// 职责: 把 OpenAI Chat Completions、Embeddings、Moderations、Audio Speech/Transcriptions 出站报文适配为 Mistral 接受的形状，并把 Mistral 响应、流式块与聚合结果还原为统一 OpenAI 模型。
// 关联文件:
//   llm/transformer/openai/outbound.go
//   llm/transformer/mistral/request.go
//   llm/transformer/mistral/response.go
//   llm/transformer/mistral/audio.go
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   嵌入的 OpenAI 转换器使用 ReasoningFieldNone，避免聊天报文带上 reasoning_content。
//   Chat Completions、Embeddings、Moderations 与 Audio Speech 禁用原始请求/响应直通（PassThrough），确保字段改写、base64 解码与 flagged 推导始终执行。
//   AggregateStreamChunks 必须先归一化聊天思考块与 TTS audio_data，否则落库聚合会丢失正文、推理文本或音频字节数。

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
	BaseURL              string
	EndpointPath         string
	APIKeyProvider       auth.APIKeyProvider
	AllowVibeAttribution bool
}

type OutboundTransformer struct {
	transformer.Outbound

	allowVibeAttribution bool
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
	return &OutboundTransformer{
		Outbound:             inner,
		allowVibeAttribution: config.AllowVibeAttribution,
	}, nil
}

func requiresMistralRewrite(apiFormat string) bool {
	switch apiFormat {
	case string(llm.APIFormatOpenAIChatCompletion),
		string(llm.APIFormatOpenAIEmbedding),
		string(llm.APIFormatOpenAIModeration),
		string(llm.APIFormatOpenAISpeech):
		return true
	default:
		return false
	}
}

func (t *OutboundTransformer) AllowPassThroughBody(_ context.Context, _ *llm.Request, providerReq *httpclient.Request) bool {
	return providerReq != nil && !requiresMistralRewrite(providerReq.APIFormat)
}

func (t *OutboundTransformer) AllowPassThroughResponse(_ context.Context, _ *llm.Request, providerReq *httpclient.Request) bool {
	return providerReq != nil && !requiresMistralRewrite(providerReq.APIFormat)
}

func (t *OutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	httpReq, err := t.Outbound.TransformRequest(ctx, llmReq)
	if err != nil {
		return nil, err
	}

	switch httpReq.APIFormat {
	case string(llm.APIFormatOpenAIChatCompletion):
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
	case string(llm.APIFormatOpenAIEmbedding):
		httpReq, err = rewriteEmbeddingRequest(httpReq, llmReq)
		if err != nil {
			return nil, err
		}
	case string(llm.APIFormatOpenAIModeration):
		httpReq, err = rewriteModerationRequest(httpReq, llmReq)
		if err != nil {
			return nil, err
		}
	case string(llm.APIFormatOpenAISpeech):
		httpReq, err = rewriteSpeechRequest(httpReq, llmReq)
		if err != nil {
			return nil, err
		}
	}

	if !t.allowVibeAttribution && httpReq != nil && len(httpReq.Body) > 0 {
		httpReq.Body, err = stripVibeBillingAttribution(httpReq.Body)
		if err != nil {
			return nil, err
		}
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
	if httpResp == nil {
		return t.Outbound.TransformResponse(ctx, httpResp)
	}
	if httpResp.StatusCode >= 400 {
		return nil, t.TransformError(ctx, &httpclient.Error{
			StatusCode: httpResp.StatusCode,
			Body:       httpResp.Body,
		})
	}

	apiFormat := ""
	if httpResp.Request != nil {
		apiFormat = httpResp.Request.APIFormat
	}

	switch apiFormat {
	case "", string(llm.APIFormatOpenAIChatCompletion):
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
	case string(llm.APIFormatOpenAIEmbedding):
		return t.transformEmbeddingResponse(ctx, httpResp)
	case string(llm.APIFormatOpenAIModeration):
		return t.transformModerationResponse(ctx, httpResp)
	case string(llm.APIFormatOpenAISpeech):
		return t.transformSpeechResponse(ctx, httpResp)
	default:
		return t.Outbound.TransformResponse(ctx, httpResp)
	}
}

func (t *OutboundTransformer) TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	if req != nil && req.APIFormat != "" {
		switch req.APIFormat {
		case string(llm.APIFormatOpenAIChatCompletion):
			// handled below
		case string(llm.APIFormatOpenAISpeech):
			return t.transformSpeechStream(ctx, req, stream)
		default:
			return t.Outbound.TransformStream(ctx, req, stream)
		}
	}
	filtered := streams.Filter(stream, func(event *httpclient.StreamEvent) bool {
		return event != nil
	})
	rewritten := streams.Map(filtered, func(event *httpclient.StreamEvent) *httpclient.StreamEvent {
		if event == nil || bytes.HasPrefix(event.Data, []byte("[DONE]")) {
			return event
		}
		if normalized, ok := normalizeMistralStreamErrorEvent(event); ok {
			return normalized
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
	if req != nil && req.APIFormat != "" {
		switch req.APIFormat {
		case string(llm.APIFormatOpenAIChatCompletion):
			// handled below
		case string(llm.APIFormatOpenAISpeech):
			return t.aggregateSpeechStreamChunks(ctx, req, chunks)
		default:
			return t.Outbound.AggregateStreamChunks(ctx, req, chunks)
		}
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
