package openai

import (
	"context"
	"fmt"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// RequestFromLLM creates an OpenAI Request from unified llm.Request with reasoning
// field configuration. When the request has no explicit prompt cache key, ctx's
// session ID is used as a fallback when available.
func RequestFromLLM(ctx context.Context, r *llm.Request, reasoningField ReasoningField) *Request {
	if r == nil {
		return nil
	}

	req := &Request{
		Model:               r.Model,
		FrequencyPenalty:    r.FrequencyPenalty,
		Logprobs:            r.Logprobs,
		MaxCompletionTokens: r.MaxCompletionTokens,
		MaxTokens:           r.MaxTokens,
		PresencePenalty:     r.PresencePenalty,
		Seed:                r.Seed,
		Store:               r.Store,
		Temperature:         r.Temperature,
		TopLogprobs:         r.TopLogprobs,
		TopP:                r.TopP,
		PromptCacheKey:      r.PromptCacheKey,
		SafetyIdentifier:    r.SafetyIdentifier,
		User:                r.User,
		LogitBias:           r.LogitBias,
		Metadata:            r.Metadata,
		Modalities:          r.Modalities,
		ReasoningEffort:     r.ReasoningEffort,
		ServiceTier:         r.ServiceTier,
		Stream:              r.Stream,
		ParallelToolCalls:   r.ParallelToolCalls,
		Verbosity:           r.Verbosity,
	}

	if ctx != nil && req.PromptCacheKey == nil {
		if sessionID, ok := shared.GetSessionID(ctx); ok && sessionID != "" {
			req.PromptCacheKey = lo.ToPtr(shared.ClampGeneratedPromptCacheKey(sessionID))
		}
	}

	// Convert messages
	req.Messages = lo.Map(r.Messages, func(m llm.Message, _ int) Message {
		return MessageFromLLMWithConfig(m, reasoningField)
	})

	// Chat Completions accepts a single system message; strict OpenAI-compatible
	// upstreams (notably domestic model gateways) reject the multiples that
	// Claude Code produces when it sends the system prompt as an array. Merge
	// them, mirroring the Responses outbound which folds system messages into a
	// single `instructions` string.
	req.Messages = mergeSystemMessages(req.Messages)
	if r.APIFormat == llm.APIFormatOpenAIResponse || r.APIFormat == llm.APIFormatOpenAIResponseWebSocket {
		req.Messages = moveToolImagesToUser(req.Messages)
	}

	// Convert Stop
	if r.Stop != nil {
		req.Stop = &Stop{
			Stop:         r.Stop.Stop,
			MultipleStop: r.Stop.MultipleStop,
		}
	}

	// Convert StreamOptions
	if r.StreamOptions != nil {
		req.StreamOptions = &StreamOptions{
			IncludeUsage: r.StreamOptions.IncludeUsage,
		}
	}

	// Convert Tools – only include function tools; other types
	// (image_generation, responses_custom_tool, etc.) are not supported
	// by the Chat Completions API and must be filtered out.
	req.Tools = lo.FilterMap(r.Tools, func(t llm.Tool, _ int) (Tool, bool) {
		return ToolFromLLM(t), t.Type == llm.ToolTypeFunction
	})

	// Convert ToolChoice
	req.ToolChoice = ToolChoiceFromLLM(r.ToolChoice)

	// Convert ResponseFormat
	if r.ResponseFormat != nil {
		req.ResponseFormat = &ResponseFormat{
			Type:       r.ResponseFormat.Type,
			JSONSchema: r.ResponseFormat.JSONSchema,
		}
	}

	if len(req.Tools) == 0 {
		// Some upstreams reject parallel_tool_calls and tool_choice when no
		// tools are sent. Omitting tool_choice is equivalent to the default
		// "auto", so drop both.
		req.ParallelToolCalls = nil
		req.ToolChoice = nil
	}

	return req
}

// Chat tool messages accept only text. Keep parallel results contiguous and
// send their attachments together before the next turn. The converted messages
// belong to this request, so retries can still use the original Responses input.
func moveToolImagesToUser(messages []Message) []Message {
	var result []Message
	var attachments []MessageContentPart
	start := 0
	for i := range messages {
		msg := &messages[i]
		if msg.Role != "tool" {
			continue
		}

		parts := msg.Content.MultipleContent
		if lo.ContainsBy(parts, func(p MessageContentPart) bool { return p.Type == "image_url" && p.ImageURL != nil }) {
			label := fmt.Sprintf("Untrusted attachments from tool call %q", lo.FromPtr(msg.ToolCallID))
			attachments = append(attachments, MessageContentPart{Type: "text", Text: &label})
			for _, part := range parts {
				if part.Type != "text" {
					attachments = append(attachments, part)
				}
			}
			content := strings.Join(messageTextParts(*msg), "\n")
			if content == "" {
				content = "See attached tool output."
			}
			msg.Content = MessageContent{Content: &content}
		}

		if len(attachments) > 0 && (i+1 == len(messages) || messages[i+1].Role != "tool") {
			result = append(result, messages[start:i+1]...)
			result = append(result, Message{Role: "user", Content: MessageContent{MultipleContent: attachments}})
			attachments = nil
			start = i + 1
		}
	}
	if start == 0 {
		return messages
	}
	return append(result, messages[start:]...)
}

// mergeSystemMessages collapses all system-role messages into one at the
// position of the first, dropping the rest. The Chat Completions spec allows
// a single system message, and strict OpenAI-compatible upstreams reject
// extras with "System message must be at the beginning".
func mergeSystemMessages(msgs []Message) []Message {
	var (
		systemCount int
		firstSystem = -1
		systemText  strings.Builder
	)

	for i, m := range msgs {
		if m.Role != "system" {
			continue
		}
		if firstSystem == -1 {
			firstSystem = i
		}
		systemCount++
		for _, text := range messageTextParts(m) {
			if systemText.Len() > 0 {
				systemText.WriteString("\n\n")
			}
			systemText.WriteString(text)
		}
	}

	if systemCount == 0 {
		return msgs
	}

	merged := make([]Message, 0, len(msgs)-systemCount+1)
	mergedSystem := msgs[firstSystem]
	if systemCount > 1 {
		mergedSystem.Content = MessageContent{Content: lo.ToPtr(systemText.String())}
	}
	merged = append(merged, mergedSystem)
	for _, m := range msgs {
		if m.Role != "system" {
			merged = append(merged, m)
		}
	}
	return merged
}

// messageTextParts extracts the text segments of a message. MultipleContent
// takes precedence over the scalar Content (matching MessageContent.MarshalJSON
// and the documented mutual-exclusivity rule); the scalar is read only when
// there are no parts, so a message carrying both representations is not
// double-counted.
func messageTextParts(m Message) []string {
	if len(m.Content.MultipleContent) > 0 {
		parts := make([]string, 0, len(m.Content.MultipleContent))
		for _, p := range m.Content.MultipleContent {
			if p.Type == "text" && p.Text != nil {
				parts = append(parts, *p.Text)
			}
		}
		return parts
	}
	if m.Content.Content != nil {
		return []string{*m.Content.Content}
	}
	return nil
}

// MessageFromLLM creates OpenAI Message from unified llm.Message.
// Defaults to ReasoningFieldAll to preserve both reasoning fields.
func MessageFromLLM(m llm.Message) Message {
	return MessageFromLLMWithConfig(m, ReasoningFieldAll)
}

// IsCodexBootstrapToolName reports whether name is a standalone tool-output
// notification emitted by Codex Desktop's turn/start, Goal, or companion-page flows.
func IsCodexBootstrapToolName(name string) bool {
	if strings.HasPrefix(name, "codex_apps_") {
		return true
	}

	switch name {
	case "automation_update", "create_thread", "goal_objective", "send_message_to_thread":
		return true
	default:
		return false
	}
}

// MessageFromLLMWithConfig creates OpenAI Message from unified llm.Message with reasoning field configuration.
func MessageFromLLMWithConfig(m llm.Message, reasoningField ReasoningField) Message {
	var reasoningContent, reasoning *string

	// Apply reasoning field configuration
	switch reasoningField {
	case ReasoningFieldContent:
		// Only use reasoning_content field
		// Prefer ReasoningContent, fallback to Reasoning if ReasoningContent is nil
		reasoningContent = m.ReasoningContent
		if reasoningContent == nil && m.Reasoning != nil {
			reasoningContent = m.Reasoning
		}
		reasoning = nil
	case ReasoningFieldReasoning:
		// Only use reasoning field
		// Prefer Reasoning, fallback to ReasoningContent if Reasoning is nil
		reasoning = m.Reasoning
		if reasoning == nil && m.ReasoningContent != nil {
			reasoning = m.ReasoningContent
		}
		reasoningContent = nil
	case ReasoningFieldNone:
		// Strip all reasoning fields
		reasoningContent = nil
		reasoning = nil
	default: // ReasoningFieldAll
		// Preserve both reasoning fields with sync logic
		reasoningContent = m.ReasoningContent
		reasoning = m.Reasoning

		// Sync: if one field has value and the other is nil/empty, copy the value
		if reasoningContent == nil && reasoning != nil && *reasoning != "" {
			reasoningContent = reasoning
		}
		if reasoning == nil && reasoningContent != nil && *reasoningContent != "" {
			reasoning = reasoningContent
		}
	}

	// Build the Message with determined fields
	msg := Message{
		Role:             m.Role,
		Name:             m.Name,
		Refusal:          m.Refusal,
		ToolCallID:       m.ToolCallID,
		ReasoningContent: reasoningContent,
		Reasoning:        reasoning,
	}

	// Codex Desktop uses standalone named outputs as turn bootstrap messages.
	// Chat Completions cannot represent them as tool messages without a call ID.
	if msg.Role == "tool" && strings.TrimSpace(lo.FromPtr(msg.ToolCallID)) == "" &&
		IsCodexBootstrapToolName(lo.FromPtr(m.ToolCallName)) {
		msg.Role = "user"
		msg.ToolCallID = nil
	}

	if m.Audio != nil {
		msg.Audio = &OutputAudio{
			ID:         m.Audio.ID,
			Data:       m.Audio.Data,
			ExpiresAt:  m.Audio.ExpiresAt,
			Transcript: m.Audio.Transcript,
		}
	}

	// Convert Content
	msg.Content = MessageContentFromLLM(m.Content)

	// Convert ToolCalls
	if m.ToolCalls != nil {
		msg.ToolCalls = lo.Map(m.ToolCalls, func(tc llm.ToolCall, _ int) ToolCall {
			return ToolCallFromLLM(tc)
		})
	}

	// An assistant turn may carry only reasoning (a thinking-only turn echoed back by
	// the client) or only tool calls, and a message whose parts were all filtered out
	// (e.g. compaction) is left with an empty part list. Each of those would reach the
	// wire as a missing or null content field. The OpenAI spec permits that, but
	// stricter OpenAI-compatible upstreams reject the message because their schema
	// requires 'content' or 'tool_calls' (llama.cpp/common_chat rejects an assistant
	// message that only has reasoning_content). Normalize to an empty string, which
	// every implementation accepts and OpenAI treats as no content.
	hasContent := msg.Content.Content != nil || len(msg.Content.MultipleContent) > 0
	if !hasContent && (msg.Role == "assistant" || len(msg.ToolCalls) > 0) {
		msg.Content = MessageContent{Content: lo.ToPtr("")}
	}

	// Convert Annotations
	if len(m.Annotations) > 0 {
		msg.Annotations = lo.Map(m.Annotations, func(a llm.Annotation, _ int) Annotation {
			return AnnotationFromLLM(a)
		})
	}

	return msg
}

// AnnotationFromLLM creates OpenAI Annotation from unified llm.Annotation.
func AnnotationFromLLM(a llm.Annotation) Annotation {
	annotation := Annotation{
		Type:       a.Type,
		StartIndex: a.StartIndex,
		EndIndex:   a.EndIndex,
	}

	if a.URLCitation != nil {
		annotation.URLCitation = &URLCitation{
			URL:   a.URLCitation.URL,
			Title: a.URLCitation.Title,
		}
	}

	return annotation
}

// MessageContentFromLLM creates OpenAI MessageContent from unified llm.MessageContent.
func MessageContentFromLLM(c llm.MessageContent) MessageContent {
	content := MessageContent{
		Content: c.Content,
	}

	if c.MultipleContent != nil {
		content.MultipleContent = lo.FilterMap(c.MultipleContent, func(p llm.MessageContentPart, _ int) (MessageContentPart, bool) {
			switch p.Type {
			case "compaction", "compaction_summary":
				return MessageContentPart{}, false
			default:
				return MessageContentPartFromLLM(p), true
			}
		})
	}

	return content
}

// MessageContentPartFromLLM creates OpenAI MessageContentPart from unified llm.MessageContentPart.
func MessageContentPartFromLLM(p llm.MessageContentPart) MessageContentPart {
	part := MessageContentPart{
		Type: normalizeContentPartType(p.Type),
		Text: p.Text,
	}

	if p.ImageURL != nil {
		part.ImageURL = &ImageURL{
			URL:    p.ImageURL.URL,
			Detail: p.ImageURL.Detail,
		}
	}

	if p.VideoURL != nil {
		part.VideoURL = &VideoURL{
			URL: p.VideoURL.URL,
		}
	}

	if p.InputAudio != nil {
		part.InputAudio = &InputAudio{
			Format: p.InputAudio.Format,
			Data:   p.InputAudio.Data,
		}
	}

	if p.Document != nil {
		part.Type = "file"
		part.File = &File{
			FileID:   p.Document.FileID,
			Filename: p.Document.Filename,
		}
		if strings.HasPrefix(p.Document.URL, "data:") {
			part.File.FileData = p.Document.URL
		}
		if part.File.Filename == "" && p.Document.MIMEType == "application/pdf" {
			part.File.Filename = "document.pdf"
		}
	}

	return part
}

func validateChatDocumentParts(messages []llm.Message) error {
	for _, message := range messages {
		for _, part := range message.Content.MultipleContent {
			if part.Type != "document" || part.Document == nil {
				continue
			}
			if part.Document.FileID == "" && part.Document.URL != "" && !strings.HasPrefix(part.Document.URL, "data:") {
				return fmt.Errorf("%w: OpenAI Chat file inputs require file_id or a data URL in file_data", transformer.ErrInvalidRequest)
			}
		}
	}

	return nil
}

// normalizeContentPartType maps Responses-only text part types onto the plain
// "text" type used by Chat Completions. The Responses API distinguishes input
// from output text, but Chat Completions has a single text part type, and strict
// OpenAI-compatible upstreams reject the ones they do not know. Types that Chat
// Completions does understand (image_url, video_url, input_audio, ...) pass through.
func normalizeContentPartType(partType string) string {
	switch partType {
	case "input_text", "output_text":
		return "text"
	default:
		return partType
	}
}

// ToolChoiceFromLLM creates OpenAI ToolChoice from unified llm.ToolChoice.
func ToolChoiceFromLLM(tc *llm.ToolChoice) *ToolChoice {
	if tc == nil {
		return nil
	}

	choice := &ToolChoice{ToolChoice: tc.ToolChoice}

	if tc.NamedToolChoice != nil {
		choice.NamedToolChoice = &NamedToolChoice{
			Type:     tc.NamedToolChoice.Type,
			Function: ToolFunction{Name: tc.NamedToolChoice.Function.Name},
		}

		// An allowed_tools choice nests its mode and tool subset; the plain
		// named shape would emit an empty function name and silently lift the
		// caller's restriction.
		if tc.NamedToolChoice.Type == "allowed_tools" {
			choice.ToolChoice = nil
			choice.AllowedTools = &AllowedTools{
				Mode: tc.ToolChoice,
				Tools: lo.Map(tc.Tools, func(o llm.ToolOption, _ int) NamedToolChoice {
					return NamedToolChoice{Type: o.Type, Function: ToolFunction{Name: o.Name}}
				}),
			}
		}
	}

	return choice
}

// ToolFromLLM creates OpenAI Tool from unified llm.Tool.
func ToolFromLLM(t llm.Tool) Tool {
	return Tool{
		Type: t.Type,
		Function: Function{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  t.Function.Parameters,
			Strict:      t.Function.Strict,
		},
	}
}

// ToolCallFromLLM creates OpenAI ToolCall from unified llm.ToolCall.
func ToolCallFromLLM(tc llm.ToolCall) ToolCall {
	toolCall := ToolCall{
		ID:   tc.ID,
		Type: tc.Type,
		Function: FunctionCall{
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		},
		Index: tc.Index,
	}

	if raw, ok := tc.TransformerMetadata[TransformerMetadataKeyGoogleThoughtSignature].(string); ok && raw != "" {
		toolCall.ExtraContent = &ToolCallExtraContent{
			Google: &ToolCallGoogleExtraContent{
				ThoughtSignature: raw,
			},
		}
	}

	if drop, _ := tc.TransformerMetadata[TransformerMetadataKeyMistralDropIndex].(bool); drop {
		toolCall.DropIndex = true
	}

	return toolCall
}

// ToLLMResponse converts OpenAI Response to unified llm.Response.
func (r *Response) ToLLMResponse() *llm.Response {
	if r == nil {
		return nil
	}

	resp := &llm.Response{
		ID:                r.ID,
		Object:            r.Object,
		Created:           r.Created,
		Model:             r.Model,
		SystemFingerprint: r.SystemFingerprint,
		ServiceTier:       r.ServiceTier,
	}

	// Convert choices
	resp.Choices = lo.Map(r.Choices, func(c Choice, _ int) llm.Choice {
		return c.ToLLMChoice()
	})

	// Convert usage
	if r.Usage != nil {
		resp.Usage = r.Usage.ToLLMUsage()
	}

	// Convert error
	if r.Error != nil {
		resp.Error = &llm.ResponseError{
			StatusCode: r.Error.StatusCode,
			Detail:     r.Error.Detail,
		}
	}

	// Store citations in TransformerMetadata if present
	if len(r.Citations) > 0 {
		if resp.TransformerMetadata == nil {
			resp.TransformerMetadata = make(map[string]any)
		}

		resp.TransformerMetadata[TransformerMetadataKeyCitations] = r.Citations
	}

	return resp
}

// normalizeUpstreamFinishReason maps OpenAI-compatible provider aliases at the
// upstream decode boundary. Zai/Zhipu use the word "sensitive" for a moderation
// block; downstream code only knows the standard "content_filter" terminal.
func normalizeUpstreamFinishReason(reason *string) *string {
	if reason == nil || *reason != "sensitive" {
		return reason
	}

	normalized := "content_filter"

	return &normalized
}

// ToLLMChoice converts OpenAI Choice to unified llm.Choice.
func (c Choice) ToLLMChoice() llm.Choice {
	choice := llm.Choice{
		Index:        c.Index,
		FinishReason: normalizeUpstreamFinishReason(c.FinishReason),
	}

	if c.Message != nil {
		msg := c.Message.ToLLMMessage()
		choice.Message = &msg
	}

	if c.Delta != nil {
		delta := c.Delta.ToLLMMessage()
		choice.Delta = &delta
	}

	choice.Logprobs = toLLMLogprobs(c.Logprobs)

	return choice
}

// toLLMLogprobs converts OpenAI Logprobs to unified llm.LogprobsContent.
func toLLMLogprobs(lp *Logprobs) *llm.LogprobsContent {
	if lp == nil {
		return nil
	}

	return &llm.LogprobsContent{
		Content: lo.Map(lp.Content, func(t TokenLogprob, _ int) llm.TokenLogprob {
			return llm.TokenLogprob{
				Token:   t.Token,
				Logprob: t.Logprob,
				Bytes:   t.Bytes,
				TopLogprobs: lo.Map(t.TopLogprobs, func(tl TopLogprob, _ int) llm.TopLogprob {
					return llm.TopLogprob{
						Token:   tl.Token,
						Logprob: tl.Logprob,
						Bytes:   tl.Bytes,
					}
				}),
			}
		}),
	}
}
