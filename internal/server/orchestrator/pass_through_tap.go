// 职责: 在响应流透传时用 gjson 轻量提取替代逐块 LLM 转换，并把录制的原始事件直接写给客户端。
// 关联文件:
//   internal/server/orchestrator/pass_through.go
//   internal/server/orchestrator/outbound.go
//   internal/server/orchestrator/inbound.go
//   internal/server/orchestrator/state.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   tap 只提取 ID、模型、用量、结束原因和内容是否出现，不重建完整响应结构；出站 LLM 中间件看到的是近似值。
//   直接输出原始事件时不再经过入站转换器，Responses 身份保留必须在这里补上，否则客户端会看到上游模型名。
//   解析器必须按实际发给上游的请求格式选择，不能用出站转换器自报的 APIFormat()（Copilot 自报 chat 却发 Responses）。
//   直通跳过入站转换器后，chat 的 clean-EOF 完成证据要由 tap 自己补，否则有内容有 usage 但缺 finish_reason 的流会被记成失败。
//   该路径由 AXONHUB_DIRECT_PASS_THROUGH_STREAM_ENABLED 显式开启，默认仍走逐块转换。

package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"strings"

	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

// directPassThroughStreamEnabled reports whether the tap path may replace the
// per-chunk outbound transformation. It stays off by default: the tap produces an
// approximate llm.Response, so operators opt in after verifying their middlewares.
func directPassThroughStreamEnabled() bool {
	return strings.EqualFold(os.Getenv("AXONHUB_DIRECT_PASS_THROUGH_STREAM_ENABLED"), "true")
}

// passThroughTapStream wraps the raw provider StreamEvent stream and extracts the
// llm.Response metadata the pipeline needs (ID, model, usage, finish reason and
// whether content or reasoning arrived) with gjson instead of a full schema
// deserialization. Unknown event types and new provider fields are ignored rather
// than failing the stream, while outbound LLM middlewares and empty-response
// detection keep running.
//
//nolint:containedctx // Checked: only ctx.Err() is read once the source ends.
type passThroughTapStream struct {
	ctx       context.Context
	source    streams.Stream[*httpclient.StreamEvent]
	apiFormat llm.APIFormat
	state     *PersistenceState
	chat      *chatCleanEOFTracker
	current   *llm.Response
	err       error
}

var _ streams.Stream[*llm.Response] = (*passThroughTapStream)(nil)

func newPassThroughTapStream(
	ctx context.Context,
	source streams.Stream[*httpclient.StreamEvent],
	apiFormat llm.APIFormat,
	state *PersistenceState,
) streams.Stream[*llm.Response] {
	tap := &passThroughTapStream{ctx: ctx, source: source, apiFormat: apiFormat, state: state}
	if apiFormat == llm.APIFormatOpenAIChatCompletion {
		tap.chat = &chatCleanEOFTracker{choices: make(map[int]*chatCleanEOFChoice)}
	}

	return tap
}

func (s *passThroughTapStream) Next() bool {
	for s.source.Next() {
		event := s.source.Current()
		if event == nil {
			continue
		}

		resp, err := extractTapResponse(s.apiFormat, event)
		if err != nil {
			s.err = err
			return false
		}

		if resp == nil {
			continue
		}

		if s.chat != nil {
			s.chat.observe(resp)
		}

		s.current = resp

		return true
	}

	if err := s.source.Err(); err != nil {
		s.err = err
	}

	s.markCleanEOFCompletion()

	return false
}

// markCleanEOFCompletion restores the completion evidence the bypassed inbound
// transformer would have produced for a chat stream that ended without a finish
// reason and without [DONE].
func (s *passThroughTapStream) markCleanEOFCompletion() {
	if s.state == nil || s.chat == nil || s.err != nil || s.ctx.Err() != nil {
		return
	}

	if s.chat.completed() {
		s.state.CleanEOFCompletionEvidence = true
	}
}

func (s *passThroughTapStream) Current() *llm.Response { return s.current }

func (s *passThroughTapStream) Err() error {
	if s.err != nil {
		return s.err
	}

	return s.source.Err()
}

func (s *passThroughTapStream) Close() error { return s.source.Close() }

func extractTapResponse(apiFormat llm.APIFormat, event *httpclient.StreamEvent) (*llm.Response, error) {
	if bytes.HasPrefix(bytes.TrimSpace(event.Data), []byte("[DONE]")) {
		return llm.DoneResponse, nil
	}

	root := gjson.ParseBytes(event.Data)

	// Mirrors the chat transformer's error detection, including the wrapped
	// {"event":"error","data":{"error":{...}}} form that carries no SSE event type.
	if event.Type == "error" || root.Get("event").String() == "error" || isErrorPayload(event.Data) {
		errObj := root.Get("error")
		if !errObj.Exists() {
			errObj = root.Get("data.error")
		}

		message := errObj.Get("message").String()
		if message == "" {
			message = "stream error"
		}

		return nil, &llm.ResponseError{
			Detail: llm.ErrorDetail{
				Message: message,
				Type:    errObj.Get("type").String(),
				Code:    errObj.Get("code").String(),
				Param:   errObj.Get("param").String(),
			},
		}
	}

	if len(event.Data) == 0 {
		return &llm.Response{}, nil
	}

	if !root.IsObject() {
		return &llm.Response{}, nil
	}

	switch apiFormat {
	case llm.APIFormatAnthropicMessage:
		return extractAnthropicTapResponse(event.Type, root), nil
	case llm.APIFormatOpenAIResponse, llm.APIFormatOpenAIResponseWebSocket, llm.APIFormatOpenAIResponseCompact:
		return extractResponsesTapResponse(event.Type, root), nil
	case llm.APIFormatGeminiContents:
		return extractGeminiTapResponse(root), nil
	default:
		return extractOpenAIChatTapResponse(root), nil
	}
}

func isErrorPayload(data []byte) bool {
	if len(data) == 0 {
		return false
	}

	errValue := gjson.GetBytes(data, "error")

	return errValue.Exists() && errValue.Type != gjson.Null
}

func extractOpenAIChatTapResponse(root gjson.Result) *llm.Response {
	resp := &llm.Response{
		ID:    root.Get("id").String(),
		Model: root.Get("model").String(),
	}

	if usage := root.Get("usage"); usage.Exists() && usage.IsObject() {
		resp.Usage = &llm.Usage{
			PromptTokens:     usage.Get("prompt_tokens").Int(),
			CompletionTokens: usage.Get("completion_tokens").Int(),
			TotalTokens:      usage.Get("total_tokens").Int(),
		}
	}

	choices := root.Get("choices")
	if !choices.Exists() || !choices.IsArray() {
		return resp
	}

	arr := choices.Array()
	resp.Choices = make([]llm.Choice, 0, len(arr))

	for _, c := range arr {
		choice := llm.Choice{Index: int(c.Get("index").Int())}

		if finishReason := c.Get("finish_reason"); finishReason.Type == gjson.String && finishReason.String() != "" {
			reason := finishReason.String()
			choice.FinishReason = &reason
		}

		delta, hasDelta := openAIChatTapDelta(c.Get("delta"))
		if hasDelta {
			choice.Delta = delta
		}

		resp.Choices = append(resp.Choices, choice)
	}

	return resp
}

func openAIChatTapDelta(delta gjson.Result) (*llm.Message, bool) {
	if !delta.Exists() || !delta.IsObject() {
		return nil, false
	}

	message := &llm.Message{}
	hasDelta := false

	if content := delta.Get("content"); content.Type == gjson.String && content.String() != "" {
		text := content.String()
		message.Content.Content = &text
		hasDelta = true
	}

	for _, key := range []string{"reasoning_content", "reasoning", "reasoning_text"} {
		if reasoning := delta.Get(key); reasoning.Type == gjson.String && reasoning.String() != "" {
			text := reasoning.String()
			message.ReasoningContent = &text
			hasDelta = true

			break
		}
	}

	if refusal := delta.Get("refusal"); refusal.Type == gjson.String && refusal.String() != "" {
		message.Refusal = refusal.String()
		hasDelta = true
	}

	// An audio-only answer is real output; without this both empty-response
	// detection and the clean-EOF rule would treat the stream as empty.
	if audio := delta.Get("audio"); audio.IsObject() {
		message.Audio = &llm.OutputAudio{
			ID:         audio.Get("id").String(),
			Data:       audio.Get("data").String(),
			Transcript: audio.Get("transcript").String(),
			ExpiresAt:  audio.Get("expires_at").Int(),
		}
		hasDelta = true
	}

	if toolCalls := delta.Get("tool_calls"); toolCalls.Exists() && toolCalls.IsArray() && len(toolCalls.Array()) > 0 {
		message.ToolCalls = make([]llm.ToolCall, 0, len(toolCalls.Array()))

		for _, call := range toolCalls.Array() {
			message.ToolCalls = append(message.ToolCalls, llm.ToolCall{
				Index: int(call.Get("index").Int()),
				ID:    call.Get("id").String(),
				Type:  call.Get("type").String(),
				Function: llm.FunctionCall{
					Name:      call.Get("function.name").String(),
					Arguments: call.Get("function.arguments").String(),
				},
			})
		}

		hasDelta = true
	}

	return message, hasDelta
}

func extractAnthropicTapResponse(eventType string, root gjson.Result) *llm.Response {
	if eventType == "" {
		eventType = root.Get("type").String()
	}

	resp := &llm.Response{}

	switch eventType {
	case "message_start":
		message := root.Get("message")
		resp.ID = message.Get("id").String()
		resp.Model = message.Get("model").String()

		if usage := message.Get("usage"); usage.Exists() && usage.IsObject() {
			resp.Usage = &llm.Usage{
				PromptTokens:     usage.Get("input_tokens").Int(),
				CompletionTokens: usage.Get("output_tokens").Int(),
			}
		}
	case "content_block_start":
		block := root.Get("content_block")
		delta := &llm.Message{}

		switch block.Get("type").String() {
		case "thinking":
			if text := block.Get("thinking").String(); text != "" {
				delta.ReasoningContent = &text
			}
		case "tool_use", "server_tool_use":
			delta.ToolCalls = []llm.ToolCall{{ID: block.Get("id").String()}}
		default:
			if text := block.Get("text").String(); text != "" {
				delta.Content.Content = &text
			}
		}

		resp.Choices = []llm.Choice{{Delta: delta}}
	case "content_block_delta":
		delta := &llm.Message{}

		switch root.Get("delta.type").String() {
		case "thinking_delta":
			if text := root.Get("delta.thinking").String(); text != "" {
				delta.ReasoningContent = &text
			}
		case "input_json_delta":
			if partial := root.Get("delta.partial_json").String(); partial != "" {
				delta.ToolCalls = []llm.ToolCall{{Function: llm.FunctionCall{Arguments: partial}}}
			}
		default:
			if text := root.Get("delta.text").String(); text != "" {
				delta.Content.Content = &text
			}
		}

		resp.Choices = []llm.Choice{{Delta: delta}}
	case "message_delta":
		choice := llm.Choice{}
		if stopReason := root.Get("delta.stop_reason").String(); stopReason != "" {
			choice.FinishReason = &stopReason
		}

		resp.Choices = []llm.Choice{choice}

		if usage := root.Get("usage"); usage.Exists() && usage.IsObject() {
			resp.Usage = &llm.Usage{
				PromptTokens:     usage.Get("input_tokens").Int(),
				CompletionTokens: usage.Get("output_tokens").Int(),
			}
		}
	case "message_stop":
		return llm.DoneResponse
	}

	return resp
}

func extractResponsesTapResponse(eventType string, root gjson.Result) *llm.Response {
	if eventType == "" {
		eventType = root.Get("type").String()
	}

	resp := &llm.Response{}
	if response := root.Get("response"); response.Exists() && response.IsObject() {
		resp.ID = response.Get("id").String()
		resp.Model = response.Get("model").String()

		if usage := response.Get("usage"); usage.Exists() && usage.IsObject() {
			resp.Usage = &llm.Usage{
				PromptTokens:     usage.Get("input_tokens").Int(),
				CompletionTokens: usage.Get("output_tokens").Int(),
				TotalTokens:      usage.Get("total_tokens").Int(),
			}
		}
	}

	switch {
	case root.Get("partial_image_b64").String() != "":
		// Image generation streams carry their output only here; without a content
		// marker empty-response detection would retry an answer the provider billed.
		resp.Choices = []llm.Choice{{Delta: &llm.Message{Content: llm.MessageContent{
			MultipleContent: []llm.MessageContentPart{{
				Type:     "image_url",
				ImageURL: &llm.ImageURL{URL: "data:image/png;base64," + root.Get("partial_image_b64").String()},
			}},
		}}}}
	case eventType == "response.completed" || eventType == "response.incomplete":
		reason := "stop"
		resp.Choices = []llm.Choice{{FinishReason: &reason}}
	case strings.Contains(eventType, "reasoning") && strings.HasSuffix(eventType, ".delta"):
		if text := root.Get("delta").String(); text != "" {
			resp.Choices = []llm.Choice{{Delta: &llm.Message{ReasoningContent: &text}}}
		}
	case strings.HasSuffix(eventType, ".delta"):
		if text := root.Get("delta").String(); text != "" {
			resp.Choices = []llm.Choice{{Delta: &llm.Message{Content: llm.MessageContent{Content: &text}}}}
		}
	}

	return resp
}

func extractGeminiTapResponse(root gjson.Result) *llm.Response {
	resp := &llm.Response{
		ID:    root.Get("responseId").String(),
		Model: root.Get("modelVersion").String(),
	}

	if usage := root.Get("usageMetadata"); usage.Exists() && usage.IsObject() {
		resp.Usage = &llm.Usage{
			PromptTokens:     usage.Get("promptTokenCount").Int(),
			CompletionTokens: usage.Get("candidatesTokenCount").Int(),
			TotalTokens:      usage.Get("totalTokenCount").Int(),
		}
	}

	candidates := root.Get("candidates")
	if !candidates.Exists() || !candidates.IsArray() {
		return resp
	}

	arr := candidates.Array()
	resp.Choices = make([]llm.Choice, 0, len(arr))

	for _, candidate := range arr {
		choice := llm.Choice{Index: int(candidate.Get("index").Int())}
		if finishReason := candidate.Get("finishReason").String(); finishReason != "" {
			reason := finishReason
			choice.FinishReason = &reason
		}

		delta := &llm.Message{}
		hasDelta := false

		for _, part := range candidate.Get("content.parts").Array() {
			if text := part.Get("text").String(); text != "" {
				if part.Get("thought").Bool() {
					delta.ReasoningContent = &text
				} else {
					delta.Content.Content = &text
				}

				hasDelta = true
			} else if part.Get("functionCall").Exists() {
				delta.ToolCalls = append(delta.ToolCalls, llm.ToolCall{})
				hasDelta = true
			}
		}

		if hasDelta {
			choice.Delta = delta
		}

		resp.Choices = append(resp.Choices, choice)
	}

	return resp
}

// chatCleanEOFTracker mirrors the clean-EOF rule of the OpenAI chat inbound stream:
// a stream that produced output and usage but ended without a finish reason and
// without [DONE] still counts as completed. The direct path bypasses that inbound
// transformer, so the evidence has to be rebuilt from the tapped responses.
type chatCleanEOFTracker struct {
	done    bool
	usage   bool
	choices map[int]*chatCleanEOFChoice
}

type chatCleanEOFChoice struct {
	output   bool
	finished bool
	tools    map[int]*llm.ToolCall
}

func (t *chatCleanEOFTracker) observe(resp *llm.Response) {
	if resp == nil {
		return
	}

	if resp == llm.DoneResponse || resp.Object == "[DONE]" {
		t.done = true

		return
	}

	if resp.Usage != nil {
		t.usage = true
	}

	for _, choice := range resp.Choices {
		state := t.choices[choice.Index]
		if state == nil {
			state = &chatCleanEOFChoice{tools: make(map[int]*llm.ToolCall)}
			t.choices[choice.Index] = state
		}

		if choice.FinishReason != nil && *choice.FinishReason != "" {
			state.finished = true
		}

		for _, message := range []*llm.Message{choice.Delta, choice.Message} {
			if message == nil {
				continue
			}

			if tapMessageHasOutput(message) {
				state.output = true
			}

			for _, tool := range message.ToolCalls {
				state.output = true

				acc := state.tools[tool.Index]
				if acc == nil {
					acc = &llm.ToolCall{}
					state.tools[tool.Index] = acc
				}

				if tool.Function.Name != "" {
					acc.Function.Name = tool.Function.Name
				}

				acc.Function.Arguments += tool.Function.Arguments
			}
		}
	}
}

func (t *chatCleanEOFTracker) completed() bool {
	if t.done || !t.usage || len(t.choices) == 0 {
		return false
	}

	unfinished := 0

	for _, choice := range t.choices {
		if !choice.output {
			return false
		}

		for _, tool := range choice.tools {
			if strings.TrimSpace(tool.Function.Name) == "" || !json.Valid([]byte(tool.Function.Arguments)) {
				return false
			}
		}

		if !choice.finished {
			unfinished++
		}
	}

	return unfinished > 0
}

func tapMessageHasOutput(message *llm.Message) bool {
	return message.Content.Content != nil && *message.Content.Content != "" ||
		len(message.Content.MultipleContent) > 0 ||
		message.ReasoningContent != nil && *message.ReasoningContent != "" ||
		message.Reasoning != nil && *message.Reasoning != "" ||
		message.Refusal != "" ||
		message.Audio != nil
}

// directRawPassThroughStream drives the tap stream so outbound middlewares,
// performance tracking and empty-response checks still run, while emitting the raw
// provider events the recorder retained.
type directRawPassThroughStream struct {
	llmStream streams.Stream[*llm.Response]
	recorder  *rawEventRecorder
	pending   []*httpclient.StreamEvent
	current   *httpclient.StreamEvent
	done      bool
}

var _ streams.Stream[*httpclient.StreamEvent] = (*directRawPassThroughStream)(nil)

func newDirectRawPassThroughStream(
	llmStream streams.Stream[*llm.Response],
	recorder *rawEventRecorder,
) streams.Stream[*httpclient.StreamEvent] {
	return &directRawPassThroughStream{llmStream: llmStream, recorder: recorder}
}

func (s *directRawPassThroughStream) Next() bool {
	for len(s.pending) == 0 {
		if s.done {
			return false
		}

		if s.llmStream.Next() {
			// Current drives persistence and terminal tracking of the tapped event.
			_ = s.llmStream.Current()
		} else {
			s.done = true
		}

		s.pending = s.recorder.take()
	}

	s.current = s.pending[0]
	s.pending[0] = nil
	s.pending = s.pending[1:]

	return true
}

func (s *directRawPassThroughStream) Current() *httpclient.StreamEvent { return s.current }

func (s *directRawPassThroughStream) Err() error {
	if err := s.recorder.Err(); err != nil {
		return err
	}

	return s.llmStream.Err()
}

// Close closes only the tap chain: the outbound persistent stream releases the raw
// source after collecting its tail.
func (s *directRawPassThroughStream) Close() error { return s.llmStream.Close() }
