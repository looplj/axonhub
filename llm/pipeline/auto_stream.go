// 职责: 将降级为非流式调用的上游响应转换为客户端协议对应的 SSE 事件流。
// 关联文件:
//
//	llm/pipeline/pipeline.go
//	llm/pipeline/non_streaming.go
//	llm/transformer/interfaces.go
//	llm/transformer/gemini/inbound_stream.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
//
// 注意事项:
//
//	上游非流请求必须使用 nonStreamTimeout 而非 streamFirstEventTimeout。
//	非流响应里的内容位于 Choice.Message，合成通用流时必须转为 Choice.Delta 并保证多工具调用的 Index 唯一。
package pipeline

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
)

// autoStreamFromNonStream executes a downgraded non-streaming upstream call and wraps
// the completed response into an inbound SSE stream for streaming clients.
func (p *pipeline) autoStreamFromNonStream(
	ctx context.Context,
	executor Executor,
	request *httpclient.Request,
	nonStreamTimeout time.Duration,
) (streams.Stream[*httpclient.StreamEvent], error) {
	timeoutCtx, cancel := withNonStreamTimeout(ctx, nonStreamTimeout)
	defer cancel()

	httpResp, err := executor.Do(timeoutCtx, request)
	if err != nil {
		if isNonStreamTimeout(timeoutCtx, nonStreamTimeout) {
			p.applyRawErrorResponseMiddlewares(ctx, ErrNonStreamResponseTimeout)
			return nil, ErrNonStreamResponseTimeout
		}

		p.applyRawErrorResponseMiddlewares(ctx, err)

		if httpErr, ok := errors.AsType[*httpclient.Error](err); ok {
			return nil, WrapUpstreamError(p.Outbound.TransformError(ctx, httpErr))
		}

		return nil, WrapUpstreamError(fmt.Errorf("failed to do request: %w", err))
	}

	if httpResp.Request == nil {
		httpResp.Request = request
	}

	httpResp, err = p.applyRawResponseMiddlewares(ctx, httpResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)
		return nil, fmt.Errorf("failed to apply raw response middlewares: %w", err)
	}

	responseHeaders := httpclient.MergeForwardResponseHeaders(nil, httpResp.Headers)
	if value := httpResp.Headers.Get("X-Codex-Turn-State"); value != "" {
		if responseHeaders == nil {
			responseHeaders = make(http.Header)
		}
		responseHeaders.Set("X-Codex-Turn-State", value)
	}

	llmResp, err := p.Outbound.TransformResponse(ctx, httpResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)
		return nil, WrapUpstreamError(fmt.Errorf("failed to transform response: %w", err))
	}

	llmResp, err = p.applyLlmResponseMiddlewares(ctx, llmResp)
	if err != nil {
		p.applyRawErrorResponseMiddlewares(ctx, err)
		return nil, fmt.Errorf("failed to apply llm response middlewares: %w", err)
	}

	if p.emptyResponseDetection && !hasResponseContent(llmResp) {
		p.applyRawErrorResponseMiddlewares(ctx, ErrEmptyResponse)
		return nil, ErrEmptyResponse
	}

	slog.DebugContext(ctx, "LLM non-stream response for auto-stream", slog.Any("response", llmResp))

	llmResp = withTransformerMetadata(request.TransformerMetadata, llmResp)

	var inboundStream streams.Stream[*httpclient.StreamEvent]
	if rawAdapter, ok := p.Inbound.(transformer.RawNonStreamToStreamTransformer); ok {
		inboundStream, err = rawAdapter.TransformRawNonStreamToStream(ctx, httpResp)
		if err != nil {
			p.applyRawErrorResponseMiddlewares(ctx, err)
			return nil, fmt.Errorf("failed to transform non-stream response into raw stream: %w", err)
		}
	}

	if inboundStream == nil {
		llmStream := streams.SliceStream(responseToStreamChunks(llmResp))
		inboundStream, err = p.Inbound.TransformStream(ctx, llmStream)
		if err != nil {
			p.applyRawErrorResponseMiddlewares(ctx, err)
			return nil, fmt.Errorf("failed to transform non-stream response into stream: %w", err)
		}
	}

	rawInboundStream := inboundStream
	inboundStream, err = p.applyInboundRawStreamMiddlewares(ctx, inboundStream)
	if err != nil {
		_ = rawInboundStream.Close()
		p.applyRawErrorResponseMiddlewares(ctx, err)
		return nil, fmt.Errorf("failed to apply inbound raw stream middlewares: %w", err)
	}

	return httpclient.WithResponseHeaders(inboundStream, responseHeaders), nil
}

// responseToStreamChunks converts a completed non-streaming llm.Response into a sequence
// of streaming llm.Response chunks consumable by any protocol's Inbound.TransformStream.
func responseToStreamChunks(resp *llm.Response) []*llm.Response {
	if resp == nil {
		return []*llm.Response{llm.DoneResponse}
	}

	if resp.RequestType == llm.RequestTypeCompletion || resp.Completion != nil {
		chunk := *resp
		if chunk.Object == "" {
			chunk.Object = "text_completion"
		}
		return []*llm.Response{&chunk, llm.DoneResponse}
	}

	cloneMetadata := func() map[string]any {
		if resp.TransformerMetadata == nil {
			return nil
		}
		return maps.Clone(resp.TransformerMetadata)
	}

	newChunk := func(choices []llm.Choice, usage *llm.Usage) *llm.Response {
		return &llm.Response{
			ID:                  resp.ID,
			Object:              "chat.completion.chunk",
			Created:             resp.Created,
			Model:               resp.Model,
			SystemFingerprint:   resp.SystemFingerprint,
			ServiceTier:         resp.ServiceTier,
			RequestType:         resp.RequestType,
			Choices:             choices,
			Usage:               usage,
			TransformerMetadata: cloneMetadata(),
		}
	}

	chunks := make([]*llm.Response, 0, len(resp.Choices)*3+2)
	terminalChoices := make([]llm.Choice, 0, len(resp.Choices))

	for _, choice := range resp.Choices {
		choiceChunks, terminalChoice := choiceToStreamChunks(choice, newChunk)
		chunks = append(chunks, choiceChunks...)
		terminalChoices = append(terminalChoices, terminalChoice)
	}

	if len(terminalChoices) > 0 || resp.Usage != nil {
		chunks = append(chunks, newChunk(terminalChoices, resp.Usage))
	}

	chunks = append(chunks, llm.DoneResponse)

	return chunks
}

func choiceToStreamChunks(
	choice llm.Choice,
	newChunk func(choices []llm.Choice, usage *llm.Usage) *llm.Response,
) ([]*llm.Response, llm.Choice) {
	srcMsg := choice.Message
	if srcMsg == nil {
		srcMsg = choice.Delta
	}

	choiceMeta := func() map[string]any {
		if choice.TransformerMetadata == nil {
			return nil
		}
		return maps.Clone(choice.TransformerMetadata)
	}

	role := ""
	if srcMsg != nil {
		role = srcMsg.Role
		if role == "" {
			role = "assistant"
		}
	}

	roleSent := false
	nextRole := func() string {
		if roleSent {
			return ""
		}
		roleSent = true
		return role
	}

	chunks := make([]*llm.Response, 0, 3)

	if srcMsg != nil {
		hasReasoning := (srcMsg.ReasoningContent != nil && *srcMsg.ReasoningContent != "") ||
			(srcMsg.Reasoning != nil && *srcMsg.Reasoning != "") ||
			(srcMsg.ReasoningSignature != nil && *srcMsg.ReasoningSignature != "")
		if hasReasoning {
			chunks = append(chunks, newChunk([]llm.Choice{{
				Index: choice.Index,
				Delta: &llm.Message{
					Role:               nextRole(),
					ReasoningContent:   srcMsg.ReasoningContent,
					Reasoning:          srcMsg.Reasoning,
					ReasoningSignature: srcMsg.ReasoningSignature,
				},
				TransformerMetadata: choiceMeta(),
			}}, nil))
		}

		hasContent := (srcMsg.Content.Content != nil && *srcMsg.Content.Content != "") ||
			len(srcMsg.Content.MultipleContent) > 0 ||
			srcMsg.Refusal != "" ||
			srcMsg.Audio != nil ||
			len(srcMsg.Annotations) > 0
		if hasContent {
			chunks = append(chunks, newChunk([]llm.Choice{{
				Index: choice.Index,
				Delta: &llm.Message{
					Role:        nextRole(),
					Content:     srcMsg.Content,
					Refusal:     srcMsg.Refusal,
					Audio:       srcMsg.Audio,
					Annotations: srcMsg.Annotations,
				},
				TransformerMetadata: choiceMeta(),
			}}, nil))
		}

		if len(srcMsg.ToolCalls) > 0 {
			normalizedTools := normalizeStreamToolCallIndexes(srcMsg.ToolCalls)
			for _, tc := range normalizedTools {
				chunks = append(chunks, newChunk([]llm.Choice{{
					Index: choice.Index,
					Delta: &llm.Message{
						Role:      nextRole(),
						ToolCalls: []llm.ToolCall{tc},
					},
					TransformerMetadata: choiceMeta(),
				}}, nil))
			}
		}
	}

	finishReason := choice.FinishReason
	if finishReason == nil {
		if srcMsg != nil && len(srcMsg.ToolCalls) > 0 {
			finishReason = lo.ToPtr("tool_calls")
		} else {
			finishReason = lo.ToPtr("stop")
		}
	}

	terminalDelta := &llm.Message{}
	if !roleSent && role != "" {
		terminalDelta.Role = role
	}

	terminalChoice := llm.Choice{
		Index:               choice.Index,
		Delta:               terminalDelta,
		FinishReason:        finishReason,
		Logprobs:            choice.Logprobs,
		TransformerMetadata: choiceMeta(),
	}

	return chunks, terminalChoice
}

// normalizeStreamToolCallIndexes guarantees distinct indexes when a non-streaming response
// carries multiple tool calls whose Index field was left at the zero value.
func normalizeStreamToolCallIndexes(toolCalls []llm.ToolCall) []llm.ToolCall {
	out := make([]llm.ToolCall, len(toolCalls))
	copy(out, toolCalls)

	if len(out) <= 1 {
		return out
	}

	seen := make(map[int]struct{}, len(out))
	needsReindex := false
	for _, tc := range out {
		if _, dup := seen[tc.Index]; dup {
			needsReindex = true
			break
		}
		seen[tc.Index] = struct{}{}
	}

	if needsReindex {
		for i := range out {
			out[i].Index = i
		}
	}

	return out
}
