package anthropic

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/internal/pkg/xurl"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

// convertToAnthropicRequest converts ChatCompletionRequest to Anthropic MessageRequest.
// Deprecated: Use convertToAnthropicRequestWithConfig instead.
func convertToAnthropicRequest(chatReq *llm.Request) *MessageRequest {
	return convertToAnthropicRequestWithConfig(chatReq, nil)
}

func convertToAnthropicRequestWithConfig(chatReq *llm.Request, config *Config) *MessageRequest {
	req := buildBaseRequest(chatReq, config)
	req.Tools = convertToolsAnthropic(chatReq.Tools, config)
	req.ToolChoice = convertToolChoiceToAnthropic(chatReq.ToolChoice)
	req.ToolChoice = applyParallelToolCalls(req.ToolChoice, chatReq.ParallelToolCalls, len(req.Tools) > 0)
	req.Messages = convertMessages(chatReq, config)
	req.StopSequences = convertStopSequences(chatReq.Stop)

	// DeepSeek requires assistant messages in history to include a thinking block
	// when thinking is enabled (matching their OpenAI API behavior).
	if config != nil && config.Type == PlatformDeepSeek && isThinkingEnabled(req) {
		ensureAssistantThinkingBlocks(req.Messages)
	}

	return req
}

func isThinkingEnabled(req *MessageRequest) bool {
	return req.Thinking == nil || req.Thinking.Type != "disabled"
}

func ensureAssistantThinkingBlocks(messages []MessageParam) {
	for i, msg := range messages {
		if msg.Role != "assistant" {
			continue
		}

		if hasThinkingBlock(msg) {
			continue
		}

		emptyThinking := ""
		thinkingBlock := MessageContentBlock{
			Type:     "thinking",
			Thinking: &emptyThinking,
		}

		if msg.Content.Content != nil {
			// Convert simple string content to multiple content with thinking + text
			textBlock := MessageContentBlock{
				Type: "text",
				Text: msg.Content.Content,
			}
			messages[i].Content = MessageContent{
				MultipleContent: []MessageContentBlock{thinkingBlock, textBlock},
			}
		} else {
			// Prepend thinking block to existing multiple content
			messages[i].Content.MultipleContent = append(
				[]MessageContentBlock{thinkingBlock},
				messages[i].Content.MultipleContent...,
			)
		}
	}
}

func hasThinkingBlock(msg MessageParam) bool {
	for _, block := range msg.Content.MultipleContent {
		if block.Type == "thinking" {
			return true
		}
	}

	return false
}

func shouldDecodeAnthropicSignature(config *Config) bool {
	if config == nil {
		return true
	}

	switch config.Type {
	case "", PlatformDirect, PlatformClaudeCode, PlatformVertex, PlatformBedrock, PlatformCommandCode, PlatformOpenCode:
		return true
	default:
		return false
	}
}

// requiresVerifiedAnthropicSignature reports whether the target outbound
// requires cryptographic Anthropic signatures and rejects unsigned thinking
// blocks. PlatformDirect is shared by official Anthropic API and third-party
// Anthropic-compatible channels (Bailian, Volcengine, Minimax, Zenmux,
// AIHubMix, custom gateways serving DeepSeek/Qwen/GLM/MiniMax/Kimi), so on
// PlatformDirect only Claude/Anthropic models (or empty model names) require
// verified signatures.
func requiresVerifiedAnthropicSignature(model string, config *Config) bool {
	if config != nil {
		switch config.Type {
		case PlatformClaudeCode, PlatformVertex, PlatformBedrock, PlatformCommandCode:
			return true
		case "", PlatformDirect:
			// Disambiguate using the target model name below.
		default:
			return false
		}
	}

	lower := strings.ToLower(strings.TrimSpace(model))
	return lower == "" ||
		strings.Contains(lower, "claude") ||
		strings.Contains(lower, "anthropic")
}

func prepareAnthropicReasoning(reasoningContent, reasoningSignature *string, model string, config *Config) (*string, *string) {
	if reasoningSignature == nil || *reasoningSignature == "" {
		return reasoningContent, reasoningSignature
	}

	if isGeneratedPlaceholderSignature(*reasoningSignature) {
		if requiresVerifiedAnthropicSignature(model, config) {
			return nil, nil
		}

		return reasoningContent, nil
	}

	if shouldDecodeAnthropicSignature(config) {
		if decoded := shared.DecodeAnthropicSignature(reasoningSignature); decoded != nil {
			return reasoningContent, decoded
		}

		if !requiresVerifiedAnthropicSignature(model, config) {
			return reasoningContent, nil
		}

		return nil, nil
	}

	return reasoningContent, reasoningSignature
}

// buildBaseRequest creates the base MessageRequest with common fields.
func buildBaseRequest(chatReq *llm.Request, config *Config) *MessageRequest {
	req := &MessageRequest{
		Model:       chatReq.Model,
		Temperature: chatReq.Temperature,
		TopP:        chatReq.TopP,
		Stream:      chatReq.Stream,
		System:      convertToAnthropicSystemPrompt(chatReq),
		MaxTokens:   resolveMaxTokens(chatReq),
	}

	if chatReq.Metadata != nil && chatReq.Metadata["user_id"] != "" {
		req.Metadata = &AnthropicMetadata{UserID: chatReq.Metadata["user_id"]}
	}

	// Native Anthropic thinking markers recorded by the inbound transformer. They
	// distinguish "the client natively expressed thinking in Messages format" (must
	// round-trip verbatim) from "converted request carrying a unified effort level"
	// (may be re-expressed via output_config.effort / budget tables).
	thinkingType := ""
	nativeEffort := ""
	if chatReq.TransformerMetadata != nil {
		if v, ok := chatReq.TransformerMetadata[TransformerMetadataKeyThinkingType].(string); ok {
			thinkingType = v
		}

		if v, ok := chatReq.TransformerMetadata[TransformerMetadataKeyOutputConfigEffort].(string); ok {
			nativeEffort = v
		}
	}

	// DeepSeek Anthropic format supports output_config.effort. When reasoning_effort
	// is present, prefer output_config over thinking so suffix-based effort routing
	// (for example deepseek-chat-max) preserves the explicit effort level.
	// Note: "none" is not a valid effort value, so skip it (it means disabled thinking);
	// "minimal" is an OpenAI-only level and is normalized to "low".
	if config != nil && config.Type == PlatformDeepSeek && chatReq.ReasoningEffort != "" && chatReq.ReasoningEffort != llm.ReasoningEffortNone {
		req.OutputConfig = &OutputConfig{Effort: normalizeAnthropicEffort(chatReq.ReasoningEffort)}
	}

	// Determine thinking config priority: disabled > adaptive > native budget (enabled)
	switch thinkingType {
	case "disabled":
		req.Thinking = &Thinking{Type: "disabled"}
	case "adaptive":
		req.Thinking = &Thinking{Type: "adaptive"}
	case "between_tools":
		req.Thinking = &Thinking{Type: "between_tools"}
	case "enabled":
		// Native budget client: round-trip budget_tokens verbatim. buildThinking
		// prefers ReasoningBudget, so no level-to-budget conversion happens here.
		// DeepSeek's effort representation is output_config.effort. When it has
		// already been selected above, do not add the native budget form as well;
		// sending both configurations is rejected by the upstream API.
		if req.OutputConfig == nil {
			req.Thinking = buildThinking(chatReq, config)
		}
	}

	// Handle ReasoningEffort="none" as disabled thinking (e.g., from OpenAI inbound)
	// This check is needed when TransformerMetadata is not set but ReasoningEffort is "none"
	if req.Thinking == nil && chatReq.ReasoningEffort == llm.ReasoningEffortNone {
		req.Thinking = &Thinking{Type: "disabled"}
	}

	// Converted request carrying an explicit effort level: express it directly via
	// output_config.effort (plus adaptive thinking) instead of converting the level
	// into a budget. The budget table is only used on platforms without
	// output_config support, where a budget is the only possible representation.
	if req.OutputConfig == nil && req.Thinking == nil && nativeEffort == "" &&
		chatReq.ReasoningEffort != "" && chatReq.ReasoningEffort != llm.ReasoningEffortNone {
		if supportsOutputConfig(config) {
			req.OutputConfig = &OutputConfig{Effort: normalizeAnthropicEffort(chatReq.ReasoningEffort)}

			if supportsAdaptiveThinking(config) {
				req.Thinking = &Thinking{Type: "adaptive"}
			}
		} else {
			req.Thinking = buildThinking(chatReq, config)
		}
	}

	// Converted request without an effort level but with an explicit budget:
	// pass the budget through verbatim.
	if req.OutputConfig == nil && req.Thinking == nil && chatReq.ReasoningBudget != nil {
		req.Thinking = buildThinking(chatReq, config)
	}

	// Restore thinking display from TransformerMetadata
	if req.Thinking != nil && chatReq.TransformerMetadata != nil {
		if display, ok := chatReq.TransformerMetadata[TransformerMetadataKeyThinkingDisplay].(string); ok && display != "" {
			req.Thinking.Display = display
		}
	}

	// Restore output_config from TransformerMetadata
	if chatReq.TransformerMetadata != nil {
		if effort, ok := chatReq.TransformerMetadata[TransformerMetadataKeyOutputConfigEffort].(string); ok && effort != "" && effort != llm.ReasoningEffortNone {
			if supportsOutputConfig(config) {
				req.OutputConfig = &OutputConfig{Effort: effort}
				if config != nil && config.OmitImplicitBudgetWithEffort && chatReq.ReasoningBudget == nil &&
					req.Thinking != nil && req.Thinking.Type == "enabled" {
					req.Thinking.BudgetTokens = 0
				}
			} else if req.Thinking == nil || req.Thinking.Type == "adaptive" {
				req.Thinking = &Thinking{
					Type:         "enabled",
					BudgetTokens: getThinkingBudgetTokensWithConfig(effort, config),
				}
			}
		}
	}

	// Restore Anthropic's top-level cache_control (automatic prompt caching).
	// When present we keep it as-is on the upstream request and skip our own
	// per-block breakpoint optimization (handled in TransformRequest).
	if chatReq.TransformerMetadata != nil {
		if cc, ok := chatReq.TransformerMetadata[TransformerMetadataKeyCacheControl].(*CacheControl); ok && cc != nil {
			req.CacheControl = cc
		}
	}

	return req
}

// defaultAnthropicMaxTokens is used when the client omitted an output limit and
// no model-card default is available. Anthropic requires max_tokens.
const defaultAnthropicMaxTokens int64 = 8192

// resolveMaxTokens determines the max_tokens value with fallback.
// Priority: client max_tokens, client max_completion_tokens, model-card
// default (TransformOptions.DefaultMaxTokens), then 8192.
func resolveMaxTokens(chatReq *llm.Request) int64 {
	switch {
	case chatReq.MaxTokens != nil:
		return *chatReq.MaxTokens
	case chatReq.MaxCompletionTokens != nil:
		return *chatReq.MaxCompletionTokens
	case chatReq.TransformOptions.DefaultMaxTokens != nil && *chatReq.TransformOptions.DefaultMaxTokens > 0:
		return *chatReq.TransformOptions.DefaultMaxTokens
	default:
		return defaultAnthropicMaxTokens
	}
}

// buildThinking creates the Thinking configuration.
func buildThinking(chatReq *llm.Request, config *Config) *Thinking {
	budgetTokens := lo.FromPtrOr(chatReq.ReasoningBudget, getThinkingBudgetTokensWithConfig(chatReq.ReasoningEffort, config))

	return &Thinking{
		Type:         "enabled",
		BudgetTokens: budgetTokens,
	}
}

// convertToolsAnthropic converts LLM tools to Anthropic tools.
// If the platform does not support Anthropic native tools, tools like web_search are filtered out.
// Only web_search tool is supported as native tool, other native tools (image_generation, google_*, etc.) are ignored.
func convertToolsAnthropic(tools []llm.Tool, config *Config) []Tool {
	if len(tools) == 0 {
		return nil
	}

	anthropicTools := make([]Tool, 0, len(tools))

	supportsNativeTools := supportsAnthropicNativeTools(config)

	for _, tool := range tools {
		switch tool.Type {
		case llm.ToolTypeFunction:
			inputSchema := tool.Function.Parameters
			trimmedSchema := bytes.TrimSpace(inputSchema)
			if len(trimmedSchema) == 0 || bytes.Equal(trimmedSchema, []byte("null")) {
				inputSchema = json.RawMessage(`{"type":"object","properties":{}}`)
			}

			anthropicTools = append(anthropicTools, Tool{
				Name:           tool.Function.Name,
				Description:    tool.Function.Description,
				InputSchema:    inputSchema,
				Strict:         tool.Function.Strict,
				AllowedCallers: tool.Function.AllowedCallers,
				CacheControl:   convertToAnthropicCacheControl(tool.CacheControl),
			})
		case llm.ToolTypeWebSearch:
			// Already transformed Anthropic native tool type
			// If platform doesn't support native tools, skip this tool
			if !supportsNativeTools {
				continue
			}

			anthropicTool := Tool{
				// Known versions are preserved so that a same-protocol request keeps
				// its dynamic filtering opt-in. Unknown versions fall back to the
				// original tool instead of being echoed.
				Type: nativeWebSearchToolType(tool.WebSearch),
				Name: WebSearchFunctionName,
			}
			// Copy web search parameters if available
			if tool.WebSearch != nil {
				anthropicTool.MaxUses = tool.WebSearch.MaxUses
				anthropicTool.Strict = tool.WebSearch.Strict
				anthropicTool.AllowedDomains = tool.WebSearch.AllowedDomains
				anthropicTool.BlockedDomains = tool.WebSearch.BlockedDomains
				anthropicTool.UserLocation = WebSearchToolUserLocation{
					City:     tool.WebSearch.UserLocation.City,
					Country:  tool.WebSearch.UserLocation.Country,
					Region:   tool.WebSearch.UserLocation.Region,
					Timezone: tool.WebSearch.UserLocation.Timezone,
					Type:     tool.WebSearch.UserLocation.Type,
				}
				anthropicTool.AllowedCallers = tool.WebSearch.AllowedCallers
			}

			anthropicTools = append(anthropicTools, anthropicTool)
		default:
			// Ignore other native tools (image_generation, google_*, etc.)
			continue
		}
	}

	return anthropicTools
}

// convertToolChoiceToAnthropic converts llm.ToolChoice to Anthropic ToolChoice.
func convertToolChoiceToAnthropic(src *llm.ToolChoice) *ToolChoice {
	if src == nil {
		return nil
	}

	// String-form tool_choice: "auto", "none", "any", "required"
	if src.ToolChoice != nil {
		choice := *src.ToolChoice

		// OpenAI "required" is equivalent to Anthropic "any"
		if choice == "required" {
			choice = "any"
		}

		return &ToolChoice{
			Type: choice,
		}
	}

	// Named tool_choice: {type: "function", function: {name: "xxx"}}
	if src.NamedToolChoice != nil && src.NamedToolChoice.Function.Name != "" {
		return &ToolChoice{
			Type: "tool",
			Name: lo.ToPtr(src.NamedToolChoice.Function.Name),
		}
	}

	return nil
}

// applyParallelToolCalls maps parallel_tool_calls onto tool_choice.disable_parallel_tool_use.
// Anthropic carries the flag on tool_choice, so an explicit value needs an "auto" choice to sit on.
func applyParallelToolCalls(choice *ToolChoice, parallelToolCalls *bool, hasTools bool) *ToolChoice {
	if parallelToolCalls == nil || !hasTools {
		return choice
	}

	if choice == nil {
		if *parallelToolCalls {
			return nil
		}

		choice = &ToolChoice{Type: "auto"}
	}

	// "none" has no disable_parallel_tool_use field; the model is not calling tools anyway.
	if choice.Type == "none" {
		return choice
	}

	choice.DisableParallelToolUse = lo.ToPtr(!*parallelToolCalls)

	return choice
}

// convertStopSequences converts stop sequences.
func convertStopSequences(stop *llm.Stop) []string {
	if stop == nil {
		return nil
	}

	if stop.Stop != nil {
		return []string{*stop.Stop}
	}

	if len(stop.MultipleStop) > 0 {
		return stop.MultipleStop
	}

	return nil
}

// validateUnsupportedContentParts rejects content part types that have no
// representation in the Anthropic Messages API. input_audio is skipped by
// convertMultiplePartContent, which would leave the message with
// "content": null and an upstream error that never names the audio part; fail
// closed here instead.
func validateUnsupportedContentParts(messages []llm.Message) error {
	for _, msg := range messages {
		for _, part := range msg.Content.MultipleContent {
			if part.Type == "input_audio" {
				return fmt.Errorf("%w: input_audio content parts are not supported by the Anthropic Messages API", transformer.ErrInvalidRequest)
			}
		}
	}

	return nil
}

// validateDroppedContentParts rejects user messages whose content parts are all
// dropped by the conversion to the Anthropic format. convertMultiplePartContent
// only understands text and image_url, so a message made up of other parts
// (document, video_url, ...) would be sent as "content": null, and Anthropic
// rejects that with an error that never names the offending part.
//
// Messages without content parts (e.g. tool_result turns) are left alone: they
// have no content to lose.
func validateDroppedContentParts(messages []llm.Message) error {
	for i, msg := range messages {
		if msg.Role != "user" || msg.Content.Content != nil || len(msg.Content.MultipleContent) == 0 || hasThinkingContent(msg) {
			continue
		}

		// Reuse the converter so this check cannot drift from what it accepts.
		content, ok := convertMultiplePartContent(msg)
		if ok && (content.Content != nil || len(content.MultipleContent) > 0 || len(content.Raw) > 0) {
			continue
		}

		dropped := make([]string, 0, len(msg.Content.MultipleContent))
		for _, part := range msg.Content.MultipleContent {
			if part.Type == "text" || part.Type == "image_url" {
				dropped = append(dropped, part.Type+" without payload")
				continue
			}

			dropped = append(dropped, part.Type)
		}

		return fmt.Errorf(
			"%w: message %d (role %q) cannot be represented in the Anthropic Messages API: only text and image_url content parts are supported, %s would be dropped",
			transformer.ErrInvalidRequest, i, msg.Role, strings.Join(lo.Uniq(dropped), ", "),
		)
	}

	return nil
}

// convertMessages converts all messages to Anthropic format.
func convertMessages(chatReq *llm.Request, config *Config) []MessageParam {
	messages := make([]MessageParam, 0, len(chatReq.Messages))
	// First, filter out system and developer messages as they are handled separately.
	nonSystemMsgs := lo.Filter(chatReq.Messages, func(msg llm.Message, _ int) bool {
		return msg.Role != "system" && msg.Role != "developer"
	})

	// Track which message indexes have been processed (for user messages with MessageIndex and tool messages)
	processedMessageIndexes := make(map[int]bool)
	processedToolCallIDs := make(map[string]bool)

	for i := 0; i < len(nonSystemMsgs); i++ {
		msg := nonSystemMsgs[i]

		if processedMessageIndexes[i] {
			continue
		}

		switch msg.Role {
		case "tool":
			// Handle standalone tool messages (not following an assistant with tool calls)
			// Group consecutive tool messages into a single user message with tool_results
			if toolMsg, newIndex, created := groupToolResultMessages(nonSystemMsgs, i, processedMessageIndexes, processedToolCallIDs); created {
				messages = append(messages, toolMsg)
				i = newIndex
			}
		case "user":
			// Skip user messages that have MessageIndex and have already been processed
			// (these are merged with tool_result messages)
			if msg.MessageIndex != nil && processedMessageIndexes[*msg.MessageIndex] {
				continue
			}

			if converted, ok := convertUserMessage(msg); ok {
				messages = append(messages, converted...)
			}
		case "assistant":
			// Convert the assistant message.
			if assistantMsg, ok := convertAssistantMessage(msg, chatReq.Model, config); ok {
				messages = append(messages, assistantMsg...)
			}

			// After an assistant message with tool calls, the next message might be tool results.
			if len(msg.ToolCalls) > 0 {
				// Try to find corresponding tool results, even if not immediately following.
				if toolMsg, ok := findToolResultsForAssistant(nonSystemMsgs, msg.ToolCalls, processedToolCallIDs, processedMessageIndexes); ok {
					messages = append(messages, toolMsg)
				} else if i+1 < len(nonSystemMsgs) {
					// Fallback to grouping consecutive tool messages if no explicit match found (legacy behavior)
					if toolMsg, newIndex, created := groupToolResultMessages(nonSystemMsgs, i+1, processedMessageIndexes, processedToolCallIDs); created {
						messages = append(messages, toolMsg)
						i = newIndex
					}
				}
			}
		}
	}

	return messages
}

// findToolResultsForAssistant looks for tool results matching the given tool calls.
func findToolResultsForAssistant(
	messages []llm.Message,
	toolCalls []llm.ToolCall,
	processedToolCallIDs map[string]bool,
	processedMessageIndexes map[int]bool,
) (MessageParam, bool) {
	var (
		toolResultBlocks []MessageContentBlock
		toolMsgIndexes   = make(map[int]struct{})
	)

	for _, tc := range toolCalls {
		if processedToolCallIDs[tc.ID] {
			continue
		}

		// Look for this tool call ID in all messages
		for i, msg := range messages {
			if msg.Role == "tool" && msg.ToolCallID != nil && *msg.ToolCallID == tc.ID {
				toolResultBlocks = append(toolResultBlocks, convertToToolResultBlock(msg))
				processedToolCallIDs[tc.ID] = true
				processedMessageIndexes[i] = true

				if msg.MessageIndex != nil {
					toolMsgIndexes[*msg.MessageIndex] = struct{}{}
				}

				break
			}
		}
	}

	// Look for related user message with the same MessageIndex
	if len(toolMsgIndexes) > 0 {
		for j := range messages {
			if processedMessageIndexes[j] {
				continue
			}

			userMsg := messages[j]
			if userMsg.Role == "user" && userMsg.MessageIndex != nil {
				if _, ok := toolMsgIndexes[*userMsg.MessageIndex]; ok {
					userBlocks := extractUserContentBlocks(userMsg)
					toolResultBlocks = append(toolResultBlocks, userBlocks...)
					processedMessageIndexes[j] = true
				}
			}
		}
	}

	if len(toolResultBlocks) > 0 {
		return MessageParam{
			Role: "user",
			Content: MessageContent{
				MultipleContent: toolResultBlocks,
			},
		}, true
	}

	return MessageParam{}, false
}

// groupToolResultMessages groups consecutive tool messages and finds related user message content.
// Returns the combined message param, updated index, and whether a message was created.
func groupToolResultMessages(messages []llm.Message, startIndex int, processedIndexes map[int]bool, processedIDs map[string]bool) (MessageParam, int, bool) {
	var (
		toolResultBlocks []MessageContentBlock
		toolMsgIndexes   = make(map[int]struct{})
		currentIndex     = startIndex
	)

	// Group consecutive tool messages
	for currentIndex < len(messages) && messages[currentIndex].Role == "tool" {
		toolMsg := messages[currentIndex]
		if toolMsg.ToolCallID != nil && processedIDs[*toolMsg.ToolCallID] {
			currentIndex++
			continue
		}

		toolResultBlocks = append(toolResultBlocks, convertToToolResultBlock(toolMsg))
		if toolMsg.ToolCallID != nil {
			processedIDs[*toolMsg.ToolCallID] = true
		}

		if toolMsg.MessageIndex != nil {
			toolMsgIndexes[*toolMsg.MessageIndex] = struct{}{}
		}

		processedIndexes[currentIndex] = true
		currentIndex++
	}

	// Look for related user message with the same MessageIndex
	if len(toolMsgIndexes) > 0 {
		for j := range messages {
			if processedIndexes[j] {
				continue
			}

			userMsg := messages[j]
			if userMsg.Role == "user" && userMsg.MessageIndex != nil {
				if _, ok := toolMsgIndexes[*userMsg.MessageIndex]; ok {
					userBlocks := extractUserContentBlocks(userMsg)
					toolResultBlocks = append(toolResultBlocks, userBlocks...)
					processedIndexes[j] = true
				}
			}
		}
	}

	if len(toolResultBlocks) > 0 {
		return MessageParam{
			Role: "user",
			Content: MessageContent{
				MultipleContent: toolResultBlocks,
			},
		}, currentIndex - 1, true
	}

	return MessageParam{}, startIndex, false
}

// extractUserContentBlocks extracts content blocks from a user message.
func extractUserContentBlocks(msg llm.Message) []MessageContentBlock {
	var blocks []MessageContentBlock

	if msg.Content.Content != nil && *msg.Content.Content != "" {
		blocks = append(blocks, MessageContentBlock{
			Type:         "text",
			Text:         msg.Content.Content,
			CacheControl: convertToAnthropicCacheControl(msg.CacheControl),
		})
	} else if len(msg.Content.MultipleContent) > 0 {
		for _, part := range msg.Content.MultipleContent {
			if part.Type == "text" && part.Text != nil && *part.Text != "" {
				blocks = append(blocks, MessageContentBlock{
					Type:         "text",
					Text:         part.Text,
					CacheControl: convertToAnthropicCacheControl(part.CacheControl),
				})
			}
		}
	}

	return blocks
}

// convertUserMessage handles user message conversion.
func convertUserMessage(msg llm.Message) ([]MessageParam, bool) {
	content, ok := buildMessageContent(msg, "", nil)
	if !ok {
		return nil, false
	}

	return []MessageParam{{Role: "user", Content: content}}, true
}

// convertAssistantMessage handles assistant message conversion.
func convertAssistantMessage(msg llm.Message, model string, config *Config) ([]MessageParam, bool) {
	return convertAssistantWithToolCalls(msg, model, config)
}

// convertAssistantWithToolCalls handles assistant messages that have tool calls.
func convertAssistantWithToolCalls(msg llm.Message, model string, config *Config) ([]MessageParam, bool) {
	preBlocks := buildPreBlocks(msg, model, config)
	toolContent, hasToolContent := convertMultiplePartContent(msg)

	switch {
	case hasToolContent && len(preBlocks) > 0:
		toolContent.MultipleContent = append(preBlocks, toolContent.MultipleContent...)
	case hasToolContent:
		// Use toolContent directly
	case len(preBlocks) > 0:
		toolContent = buildContentFromBlocks(preBlocks)
	default:
		return nil, false
	}

	return []MessageParam{{Role: "assistant", Content: toolContent}}, true
}

// buildPreBlocks creates thinking and text blocks that precede tool use.
func buildPreBlocks(msg llm.Message, model string, config *Config) []MessageContentBlock {
	var blocks []MessageContentBlock

	blocks = append(blocks, buildThinkingBlocks(msg, model, config)...)

	if block := buildRedactedThinkingBlock(msg.RedactedReasoningContent); block != nil {
		blocks = append(blocks, *block)
	}

	if msg.Content.Content != nil && *msg.Content.Content != "" {
		blocks = append(blocks, MessageContentBlock{
			Type:         "text",
			Text:         msg.Content.Content,
			CacheControl: convertToAnthropicCacheControl(msg.CacheControl),
		})
	}

	return blocks
}

// buildContentFromBlocks converts blocks to MessageContent.
func buildContentFromBlocks(blocks []MessageContentBlock) MessageContent {
	if len(blocks) == 1 && blocks[0].Type == "text" {
		return MessageContent{Content: blocks[0].Text}
	}

	return MessageContent{MultipleContent: blocks}
}

// buildMessageContent creates message content with optional thinking block.
func buildMessageContent(msg llm.Message, model string, config *Config) (MessageContent, bool) {
	// Handle simple string content
	if msg.Content.Content != nil {
		if msg.CacheControl != nil || hasThinkingContent(msg) {
			return buildMultipleContentWithThinking(msg, model, config), true
		}

		return MessageContent{Content: msg.Content.Content}, true
	}

	var blocks []MessageContentBlock

	if hasThinkingContent(msg) {
		blocks = append(blocks, buildThinkingBlocks(msg, model, config)...)

		if block := buildRedactedThinkingBlock(msg.RedactedReasoningContent); block != nil {
			blocks = append(blocks, *block)
		}
	}

	content, ok := convertMultiplePartContent(msg)

	switch {
	case ok && len(blocks) > 0:
		return MessageContent{}, false
	case len(blocks) > 0:
		content.MultipleContent = append(blocks, content.MultipleContent...)
		return content, true
	}

	return content, true
}

// hasThinkingContent checks if message has reasoning content.
func hasThinkingContent(msg llm.Message) bool {
	return len(msg.ReasoningItems) > 0 ||
		(msg.ReasoningContent != nil && *msg.ReasoningContent != "") ||
		(msg.ReasoningSignature != nil && *msg.ReasoningSignature != "") ||
		(msg.RedactedReasoningContent != nil && *msg.RedactedReasoningContent != "")
}

// buildMultipleContentWithThinking creates content blocks including thinking.
func buildMultipleContentWithThinking(msg llm.Message, model string, config *Config) MessageContent {
	blocks := make([]MessageContentBlock, 0, 3)

	blocks = append(blocks, buildThinkingBlocks(msg, model, config)...)

	if block := buildRedactedThinkingBlock(msg.RedactedReasoningContent); block != nil {
		blocks = append(blocks, *block)
	}

	blocks = append(blocks, MessageContentBlock{
		Type:         "text",
		Text:         msg.Content.Content,
		CacheControl: convertToAnthropicCacheControl(msg.CacheControl),
	})

	return MessageContent{MultipleContent: blocks}
}

// buildThinkingBlocks keeps every reasoning item in its own Anthropic thinking
// block. The scalar reasoning fields are only a compatibility fallback for
// messages created before ReasoningItems was introduced.
func buildThinkingBlocks(msg llm.Message, model string, config *Config) []MessageContentBlock {
	reasoningItems := msg.ReasoningItems
	if len(reasoningItems) == 0 {
		reasoningItems = []llm.ReasoningItem{{
			Content:   lo.FromPtr(msg.ReasoningContent),
			Signature: lo.FromPtr(msg.ReasoningSignature),
		}}
	}

	blocks := make([]MessageContentBlock, 0, len(reasoningItems))
	for _, reasoningItem := range reasoningItems {
		reasoningContent := lo.ToPtr(reasoningItem.Content)
		var reasoningSignature *string
		if reasoningItem.Signature != "" {
			reasoningSignature = lo.ToPtr(reasoningItem.Signature)
		}

		reasoningContent, reasoningSignature = prepareAnthropicReasoning(reasoningContent, reasoningSignature, model, config)
		if block := buildThinkingBlock(reasoningContent, reasoningSignature); block != nil {
			blocks = append(blocks, *block)
		}
	}

	return blocks
}

// buildThinkingBlock creates a thinking block from reasoning content.
func buildThinkingBlock(reasoningContent, reasoningSignature *string) *MessageContentBlock {
	if (reasoningContent == nil || *reasoningContent == "") && (reasoningSignature == nil || *reasoningSignature == "") {
		return nil
	}
	if reasoningContent == nil {
		reasoningContent = lo.ToPtr("")
	}

	block := &MessageContentBlock{
		Type:      "thinking",
		Thinking:  reasoningContent,
		Signature: reasoningSignature,
	}

	return block
}

// buildRedactedThinkingBlock creates a redacted_thinking block from encrypted content.
func buildRedactedThinkingBlock(redactedContent *string) *MessageContentBlock {
	if redactedContent == nil || *redactedContent == "" {
		return nil
	}

	return &MessageContentBlock{
		Type: "redacted_thinking",
		Data: *redactedContent,
	}
}

func convertToToolResultBlock(msg llm.Message) MessageContentBlock {
	return MessageContentBlock{
		Type:         "tool_result",
		ToolUseID:    msg.ToolCallID,
		Content:      convertToAnthropicTrivialContent(msg.Content),
		CacheControl: convertToAnthropicCacheControl(msg.CacheControl),
		IsError:      msg.ToolCallIsError,
	}
}

// convertImageURLToAnthropicBlock converts image_url content part to Anthropic MessageContentBlock.
func convertImageURLToAnthropicBlock(part llm.MessageContentPart) (MessageContentBlock, bool) {
	if part.ImageURL == nil || part.ImageURL.URL == "" {
		return MessageContentBlock{}, false
	}

	// Convert OpenAI image format to Anthropic format
	url := part.ImageURL.URL
	if parsed := xurl.ParseDataURL(url); parsed != nil {
		return MessageContentBlock{
			Type: "image",
			Source: &ImageSource{
				Type:      "base64",
				MediaType: parsed.MediaType,
				Data:      parsed.Data,
			},
			CacheControl: convertToAnthropicCacheControl(part.CacheControl),
		}, true
	}

	return MessageContentBlock{
		Type: "image",
		Source: &ImageSource{
			Type: "url",
			URL:  part.ImageURL.URL,
		},
		CacheControl: convertToAnthropicCacheControl(part.CacheControl),
	}, true
}

// convertToAnthropicTrivialContent converts llm.MessageContent to Anthropic MessageContent format.
func convertToAnthropicTrivialContent(content llm.MessageContent) *MessageContent {
	if content.Content != nil {
		return &MessageContent{
			Content: content.Content,
		}
	} else if len(content.MultipleContent) > 0 {
		blocks := make([]MessageContentBlock, 0, len(content.MultipleContent))

		for _, part := range content.MultipleContent {
			switch part.Type {
			case "text":
				if part.Text != nil && *part.Text != "" {
					blocks = append(blocks, MessageContentBlock{
						Type:         "text",
						Text:         part.Text,
						CacheControl: convertToAnthropicCacheControl(part.CacheControl),
					})
				}
			case "image_url":
				if block, ok := convertImageURLToAnthropicBlock(part); ok {
					blocks = append(blocks, block)
				}
			}
		}

		return &MessageContent{
			MultipleContent: blocks,
		}
	}

	return nil
}

func systemMessageToParts(msg llm.Message) []SystemPromptPart {
	if msg.Content.Content != nil {
		return []SystemPromptPart{{
			Type:         "text",
			Text:         *msg.Content.Content,
			CacheControl: convertToAnthropicCacheControl(msg.CacheControl),
		}}
	}

	parts := make([]SystemPromptPart, 0, len(msg.Content.MultipleContent))
	for _, part := range msg.Content.MultipleContent {
		if part.Type == "text" && part.Text != nil {
			parts = append(parts, SystemPromptPart{
				Type:         "text",
				Text:         *part.Text,
				CacheControl: convertToAnthropicCacheControl(part.CacheControl),
			})
		}
	}

	return parts
}

func convertToAnthropicSystemPrompt(chatReq *llm.Request) *SystemPrompt {
	// Partition messages into system and developer roles in a single loop for better performance
	var systemOnlyMessages, developerMessages []llm.Message

	for _, msg := range chatReq.Messages {
		switch msg.Role {
		case "system":
			systemOnlyMessages = append(systemOnlyMessages, msg)
		case "developer":
			developerMessages = append(developerMessages, msg)
		}
	}

	systemMessages := append(systemOnlyMessages, developerMessages...)

	// Check if system was originally in array format
	wasArrayFormat := chatReq.TransformOptions.ArrayInstructions != nil && *chatReq.TransformOptions.ArrayInstructions

	switch len(systemMessages) {
	case 0:
		// Leave System as nil when there are no system messages
		return nil
	case 1:
		msg := systemMessages[0]
		parts := systemMessageToParts(msg)

		// If it was originally in array format, preserve that format
		if wasArrayFormat {
			return &SystemPrompt{
				MultiplePrompts: parts,
			}
		}

		// Single string format
		if len(parts) == 1 {
			return &SystemPrompt{
				Prompt: &parts[0].Text,
			}
		}

		return &SystemPrompt{
			MultiplePrompts: parts,
		}
	default:
		// Combine system and developer messages in order
		var parts []SystemPromptPart
		for _, msg := range systemMessages {
			parts = append(parts, systemMessageToParts(msg)...)
		}

		return &SystemPrompt{
			MultiplePrompts: parts,
		}
	}
}

func convertMultiplePartContent(msg llm.Message) (MessageContent, bool) {
	var ordered []orderedContentBlock

	appendOrdered := func(meta map[string]any, b MessageContentBlock) {
		ordered = append(ordered, orderedContentBlock{
			idx:   getAnthropicBlockIndex(meta),
			order: len(ordered),
			block: b,
		})
	}

	// Process content parts in order to preserve original sequence
	for _, part := range msg.Content.MultipleContent {
		switch part.Type {
		case "text":
			if part.Text != nil && *part.Text != "" {
				appendOrdered(part.TransformerMetadata, MessageContentBlock{
					Type:         "text",
					Text:         part.Text,
					CacheControl: convertToAnthropicCacheControl(part.CacheControl),
				})
			}
		case "image_url":
			if part.ImageURL != nil && part.ImageURL.URL != "" {
				url := part.ImageURL.URL
				if parsed := xurl.ParseDataURL(url); parsed != nil {
					appendOrdered(part.TransformerMetadata, MessageContentBlock{
						Type: "image",
						Source: &ImageSource{
							Type:      "base64",
							MediaType: parsed.MediaType,
							Data:      parsed.Data,
						},
						CacheControl: convertToAnthropicCacheControl(part.CacheControl),
					})
				} else {
					appendOrdered(part.TransformerMetadata, MessageContentBlock{
						Type: "image",
						Source: &ImageSource{
							Type: "url",
							URL:  part.ImageURL.URL,
						},
						CacheControl: convertToAnthropicCacheControl(part.CacheControl),
					})
				}
			}
		}
	}

	for _, toolCall := range msg.ToolCalls {
		appendOrdered(toolCall.TransformerMetadata, toolUseBlockFromLLM(toolCall))
	}

	for _, ir := range msg.InlineToolResults {
		if block, ok := toolResultBlockFromInline(ir); ok {
			appendOrdered(ir.TransformerMetadata, block)
		}
	}

	sorted := sortOrderedContentBlocks(ordered)

	blocks := make([]MessageContentBlock, 0, len(sorted))
	for _, ob := range sorted {
		blocks = append(blocks, ob.block)
	}

	if len(blocks) == 0 {
		return MessageContent{}, false
	}

	return MessageContent{
		MultipleContent: blocks,
	}, true
}

func llmAnnotationFromCitation(citation TextCitation) (llm.Annotation, bool) {
	if citation.Type == "" {
		return llm.Annotation{}, false
	}

	annotation := llm.Annotation{Type: citation.Type}
	if citation.URL != "" || citation.Title != "" {
		annotation.URLCitation = &llm.URLCitation{
			URL:   citation.URL,
			Title: citation.Title,
		}
	}

	return annotation, true
}

func cloneAnthropicResponseContentBlocks(blocks []MessageContentBlock) []MessageContentBlock {
	if len(blocks) == 0 {
		return nil
	}

	return xjson.MustTo[[]MessageContentBlock](xjson.MustMarshal(blocks))
}

// convertToLlmResponse converts Anthropic Message to unified Response format.
func convertToLlmResponse(anthropicResp *Message, platformType PlatformType) *llm.Response {
	if anthropicResp == nil {
		return &llm.Response{
			ID:      "",
			Object:  "chat.completion",
			Model:   "",
			Created: 0,
		}
	}

	var transformerMetadata map[string]any
	resp := &llm.Response{
		ID:          anthropicResp.ID,
		Object:      "chat.completion",
		Model:       anthropicResp.Model,
		Created:     0, // Anthropic doesn't provide created timestamp
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatAnthropicMessage,
	}

	// Convert content to message
	var (
		content              llm.MessageContent
		reasoningItems       []llm.ReasoningItem
		singleThinkingText   *string
		singleThinkingSig    *string
		redactedThinkingData *string
		toolCalls            []llm.ToolCall
		annotations          []llm.Annotation
		textParts            []string
		inlineToolResults    []llm.InlineToolResult
	)

	for i := range anthropicResp.Content {
		block := anthropicResp.Content[i]

		switch block.Type {
		case "text":
			if block.Text != nil && *block.Text != "" {
				textParts = append(textParts, *block.Text)
				part := llm.MessageContentPart{
					Type:     "text",
					Text:     block.Text,
					ImageURL: &llm.ImageURL{},
				}
				setAnthropicBlockIndex(&part.TransformerMetadata, i)
				content.MultipleContent = append(content.MultipleContent, part)
			}
			if len(block.Citations) > 0 {
				annotations = append(annotations, lo.FilterMap(block.Citations, func(citation TextCitation, _ int) (llm.Annotation, bool) {
					return llmAnnotationFromCitation(citation)
				})...)
			}
		case "image":
			if block.Source != nil {
				content.MultipleContent = append(content.MultipleContent, llm.MessageContentPart{
					Type: "image",
					ImageURL: &llm.ImageURL{
						URL: block.Source.Data,
					},
				})
			}
		case "tool_use":
			if block.ID != "" && block.Name != nil {
				tc := toolCallFromAnthropicBlock(block)
				setAnthropicBlockIndex(&tc.TransformerMetadata, i)
				toolCalls = append(toolCalls, tc)
			}
		case "thinking":
			singleThinkingText = block.Thinking
			singleThinkingSig = block.Signature
			item := llm.ReasoningItem{
				Content:   lo.FromPtr(block.Thinking),
				Signature: lo.FromPtr(shared.EncodeAnthropicSignature(block.Signature)),
			}
			if item.Content != "" || item.Signature != "" {
				reasoningItems = append(reasoningItems, item)
			}
		case "redacted_thinking":
			if block.Data != "" {
				redactedThinkingData = &block.Data
			}
		default:
			switch {
			case isAnthropicSpecialToolUseBlock(block.Type):
				if block.ID != "" && block.Name != nil {
					tc := toolCallFromAnthropicBlock(block)
					setAnthropicBlockIndex(&tc.TransformerMetadata, i)
					toolCalls = append(toolCalls, tc)
				}

				if transformerMetadata == nil {
					transformerMetadata = map[string]any{}
				}
				transformerMetadata[TransformerMetadataKeyAnthropicResponseContent] = cloneAnthropicResponseContentBlocks(anthropicResp.Content)
			case isAnthropicSpecialToolResultBlock(block.Type):
				ir := inlineToolResultFromBlock(&block)
				setAnthropicBlockIndex(&ir.TransformerMetadata, i)
				inlineToolResults = append(inlineToolResults, ir)

				if transformerMetadata == nil {
					transformerMetadata = map[string]any{}
				}
				transformerMetadata[TransformerMetadataKeyAnthropicResponseContent] = cloneAnthropicResponseContentBlocks(anthropicResp.Content)
			}
		}
	}

	// Collapse text-only MultipleContent into Content.Content whenever doing
	// so does not lose ordering information needed for Anthropic round-trip:
	// it is safe iff every tool call and every inline tool result has a block
	// index strictly greater than every text part's block index. When a
	// server-side tool appears *between* text blocks, keep MultipleContent so
	// per-part anthropic_block_index metadata survives.
	if len(textParts) > 0 && len(content.MultipleContent) == len(textParts) {
		maxTextIdx := -1

		for _, part := range content.MultipleContent {
			if i := getAnthropicBlockIndex(part.TransformerMetadata); i > maxTextIdx {
				maxTextIdx = i
			}
		}

		safeToCollapse := true

		for _, tc := range toolCalls {
			idx := getAnthropicBlockIndex(tc.TransformerMetadata)
			if idx >= 0 && idx < maxTextIdx {
				safeToCollapse = false
				break
			}
		}

		if safeToCollapse {
			for _, ir := range inlineToolResults {
				idx := getAnthropicBlockIndex(ir.TransformerMetadata)
				if idx >= 0 && idx < maxTextIdx {
					safeToCollapse = false
					break
				}
			}
		}

		if safeToCollapse {
			var allText string
			for _, text := range textParts {
				allText += text
			}

			content.Content = &allText
			content.MultipleContent = nil
		}
	}

	message := &llm.Message{
		Role:                     anthropicResp.Role,
		Content:                  content,
		ToolCalls:                toolCalls,
		RedactedReasoningContent: redactedThinkingData,
		Annotations:              annotations,
		InlineToolResults:        inlineToolResults,
	}
	if len(reasoningItems) == 1 {
		// Preserve the legacy single-item representation exactly; downstream
		// converters still accept it as the compatibility fallback.
		message.ReasoningContent = singleThinkingText
		message.ReasoningSignature = shared.EncodeAnthropicSignature(singleThinkingSig)
	} else if len(reasoningItems) > 1 {
		message.ReasoningItems = reasoningItems

		// OpenAI Chat and other non-Responses clients consume scalar reasoning
		// fields only. Preserve a readable aggregate while retaining each item's
		// individual signature in ReasoningItems for Responses round-trips.
		var aggregateReasoning string
		for _, item := range reasoningItems {
			aggregateReasoning += item.Content
		}
		if aggregateReasoning != "" {
			message.ReasoningContent = lo.ToPtr(aggregateReasoning)
		}
		if signature := reasoningItems[len(reasoningItems)-1].Signature; signature != "" {
			message.ReasoningSignature = lo.ToPtr(signature)
		}
	}

	choice := llm.Choice{
		Index:        0,
		Message:      message,
		FinishReason: convertToLlmFinishReason(anthropicResp.StopReason),
	}

	resp.Choices = []llm.Choice{choice}

	resp.Usage = convertToLlmUsage(anthropicResp.Usage, platformType)
	if transformerMetadata != nil {
		resp.TransformerMetadata = transformerMetadata
	}

	return resp
}

// toolCallFromAnthropicBlock builds an llm.ToolCall from an Anthropic
// tool_use-like block (tool_use or any special *_tool_use). For special
// blocks, TransformerMetadata is populated with anthropic_type (+ optional
// anthropic_caller) so the block can be round-tripped.
func toolCallFromAnthropicBlock(block MessageContentBlock) llm.ToolCall {
	repaired := xjson.SafeJSONRawMessage(string(block.Input))

	tc := llm.ToolCall{
		ID:   block.ID,
		Type: "function",
		Function: llm.FunctionCall{
			Name:      *block.Name,
			Arguments: string(repaired),
		},
		CacheControl: convertToLLMCacheControl(block.CacheControl),
	}
	setAnthropicSpecialMeta(&tc.TransformerMetadata, block.Type, block.Caller)

	return tc
}

// toolUseBlockFromLLM converts an llm.ToolCall back to an Anthropic
// MessageContentBlock. For tool calls tagged with anthropic_type, the original
// block type (e.g. "server_tool_use") and caller are restored; otherwise the
// block is emitted as a plain "tool_use".
func toolUseBlockFromLLM(toolCall llm.ToolCall) MessageContentBlock {
	blockType := "tool_use"
	if at := getAnthropicType(toolCall.TransformerMetadata); at != "" {
		blockType = at
	}

	return MessageContentBlock{
		Type:         blockType,
		ID:           toolCall.ID,
		Name:         &toolCall.Function.Name,
		Input:        xjson.SafeJSONRawMessage(toolCall.Function.Arguments),
		CacheControl: convertToAnthropicCacheControl(toolCall.CacheControl),
		Caller:       getAnthropicCaller(toolCall.TransformerMetadata),
	}
}

// toolResultBlockFromInline converts an assistant-inlined tool result back to
// an Anthropic *_tool_result MessageContentBlock. Returns false when the
// inline result lacks an anthropic_type metadata tag (i.e. it did not
// originate from an Anthropic special tool result).
func toolResultBlockFromInline(ir llm.InlineToolResult) (MessageContentBlock, bool) {
	blockType := getAnthropicType(ir.TransformerMetadata)
	if blockType == "" {
		return MessageContentBlock{}, false
	}

	block := MessageContentBlock{
		Type:   blockType,
		Caller: getAnthropicCaller(ir.TransformerMetadata),
	}
	if ir.ToolCallID != "" {
		block.ToolUseID = lo.ToPtr(ir.ToolCallID)
	}

	if ir.IsError {
		block.IsError = lo.ToPtr(true)
	}

	rawContent := getAnthropicToolResultContent(ir.TransformerMetadata)
	if len(rawContent) > 0 {
		content := &MessageContent{}
		content.SetRaw(rawContent)

		block.Content = content
	} else if ir.Output != "" {
		block.Content = &MessageContent{Content: lo.ToPtr(ir.Output)}
	}

	return block, true
}

func convertToLlmFinishReason(stopReason *string) *string {
	if stopReason == nil {
		return nil
	}

	switch *stopReason {
	case "end_turn":
		return lo.ToPtr("stop")
	case "max_tokens", "model_context_window_exceeded":
		return lo.ToPtr("length")
	case "stop_sequence", "pause_turn":
		return lo.ToPtr("stop")
	case "tool_use":
		return lo.ToPtr("tool_calls")
	case "refusal":
		return lo.ToPtr("content_filter")
	default:
		return stopReason
	}
}
