package anthropic

import (
	"encoding/json"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/internal/pkg/xurl"
)

func convertImageSourceToLLMImageURLPart(source *ImageSource, cacheControl *CacheControl) (llm.MessageContentPart, bool) {
	if source == nil {
		return llm.MessageContentPart{}, false
	}

	part := llm.MessageContentPart{
		Type:         "image_url",
		CacheControl: convertToLLMCacheControl(cacheControl),
	}

	if source.Type == "base64" {
		if source.Data == "" {
			return llm.MessageContentPart{}, false
		}

		mediaType := source.MediaType
		if mediaType == "" {
			mediaType = "application/octet-stream"
		}

		// Convert Anthropic image format to OpenAI format.
		// Use xurl.BuildDataURL (single exact-size concat) instead of fmt.Sprintf
		// to avoid the printer's doubling-growth buffer churn on large base64 data.
		imageURL := xurl.BuildDataURL(mediaType, source.Data, true)
		part.ImageURL = &llm.ImageURL{URL: imageURL}

		return part, true
	}

	if source.URL == "" {
		return llm.MessageContentPart{}, false
	}

	part.ImageURL = &llm.ImageURL{URL: source.URL}

	return part, true
}

// convertToLLMRequest converts Anthropic MessageRequest to ChatCompletionRequest.
//
//nolint:maintidx // TODO: fix.
func convertToLLMRequest(anthropicReq *MessageRequest) (*llm.Request, error) {
	chatReq := &llm.Request{
		Model:               anthropicReq.Model,
		MaxTokens:           &anthropicReq.MaxTokens,
		Temperature:         anthropicReq.Temperature,
		TopP:                anthropicReq.TopP,
		Stream:              anthropicReq.Stream,
		Metadata:            map[string]string{},
		RequestType:         llm.RequestTypeChat,
		APIFormat:           llm.APIFormatAnthropicMessage,
		TransformerMetadata: map[string]any{},
		TransformOptions:    llm.TransformOptions{},
	}
	if anthropicReq.Metadata != nil {
		chatReq.Metadata["user_id"] = anthropicReq.Metadata.UserID
	}

	// Propagate the top-level cache_control (Anthropic automatic caching)
	// through the pipeline so the Anthropic outbound transformer can restore
	// it on the upstream request and bypass its own breakpoint optimization.
	if anthropicReq.CacheControl != nil {
		chatReq.TransformerMetadata[TransformerMetadataKeyCacheControl] = anthropicReq.CacheControl
	}

	// Preserve provider-native request fields that have no unified equivalent
	// so Anthropic -> unified -> Anthropic round-trips restore them verbatim.
	if anthropicReq.Speed != "" {
		chatReq.TransformerMetadata[TransformerMetadataKeyAnthropicSpeed] = anthropicReq.Speed
	}

	if anthropicReq.InferenceGeo != "" {
		chatReq.TransformerMetadata[TransformerMetadataKeyAnthropicInferenceGeo] = anthropicReq.InferenceGeo
	}

	if len(anthropicReq.Diagnostics) > 0 && string(anthropicReq.Diagnostics) != "null" {
		chatReq.TransformerMetadata[TransformerMetadataKeyAnthropicDiagnostics] = string(anthropicReq.Diagnostics)
	}

	if anthropicReq.ServiceTier != "" {
		chatReq.TransformerMetadata[TransformerMetadataKeyAnthropicServiceTier] = anthropicReq.ServiceTier
	}

	// Convert messages
	messages := make([]llm.Message, 0, len(anthropicReq.Messages))

	// Add system message if present
	if anthropicReq.System != nil {
		if anthropicReq.System.Prompt != nil {
			systemContent := anthropicReq.System.Prompt
			messages = append(messages, llm.Message{
				Role: "system",
				Content: llm.MessageContent{
					Content: systemContent,
				},
			})
		} else if len(anthropicReq.System.MultiplePrompts) > 0 {
			// Mark that system was originally in array format
			chatReq.TransformOptions.ArrayInstructions = lo.ToPtr(true)

			for _, prompt := range anthropicReq.System.MultiplePrompts {
				msg := llm.Message{
					Role: "system",
					Content: llm.MessageContent{
						Content: &prompt.Text,
					},
					CacheControl: convertToLLMCacheControl(prompt.CacheControl),
				}
				messages = append(messages, msg)
			}
		}
	}

	// Convert Anthropic messages to ChatCompletionMessage
	for msgIndex, msg := range anthropicReq.Messages {
		chatMsg := llm.Message{
			Role: msg.Role,
		}

		var (
			hasContent    bool
			hasToolResult bool
		)

		// Convert content

		if msg.Content.Content != nil {
			chatMsg.Content = llm.MessageContent{
				Content: msg.Content.Content,
			}
			hasContent = true
		} else if len(msg.Content.MultipleContent) > 0 {
			contentParts := make([]llm.MessageContentPart, 0, len(msg.Content.MultipleContent))

			var redactedReasoningContent string

			var reasoningItems []llm.ReasoningItem

			for blockIdx, block := range msg.Content.MultipleContent {
				switch block.Type {
				case "thinking":
					item := llm.ReasoningItem{
						Content:   lo.FromPtr(block.Thinking),
						Signature: lo.FromPtr(block.Signature),
					}
					if item.Content != "" || item.Signature != "" {
						reasoningItems = append(reasoningItems, item)
					}
				case "redacted_thinking":
					// Handle redacted thinking content - store the encrypted data
					if block.Data != "" {
						redactedReasoningContent = block.Data
					}
				case "text":
					part := llm.MessageContentPart{
						Type:         "text",
						Text:         block.Text,
						CacheControl: convertToLLMCacheControl(block.CacheControl),
					}
					setAnthropicBlockIndex(&part.TransformerMetadata, blockIdx)
					contentParts = append(contentParts, part)
					hasContent = true
				case "image":
					if part, ok := convertImageSourceToLLMImageURLPart(block.Source, block.CacheControl); ok {
						contentParts = append(contentParts, part)
						hasContent = true
					}
				case "tool_result":
					hasToolResult = true

					// The content of a tool_result is optional, so keep the tool message even
					// when it is omitted. Dropping it would leave the tool call unanswered.
					toolMsg := llm.Message{
						Role:            "tool",
						MessageIndex:    lo.ToPtr(msgIndex),
						ToolCallID:      block.ToolUseID,
						CacheControl:    convertToLLMCacheControl(block.CacheControl),
						ToolCallIsError: block.IsError,
					}

					// TODO: support other result types
					if block.Content != nil {
						if block.Content.Content != nil {
							toolMsg.Content = llm.MessageContent{
								Content: block.Content.Content,
							}
						} else if len(block.Content.MultipleContent) > 0 {
							// Handle multiple content blocks in tool_result
							// Keep as MultipleContent to preserve the original format
							toolContentParts := make([]llm.MessageContentPart, 0, len(block.Content.MultipleContent))
							for _, contentBlock := range block.Content.MultipleContent {
								switch contentBlock.Type {
								case "text":
									toolContentParts = append(toolContentParts, llm.MessageContentPart{
										Type:         "text",
										Text:         contentBlock.Text,
										CacheControl: convertToLLMCacheControl(contentBlock.CacheControl),
									})
								case "image":
									if part, ok := convertImageSourceToLLMImageURLPart(contentBlock.Source, contentBlock.CacheControl); ok {
										toolContentParts = append(toolContentParts, part)
									}
								}
							}

							if len(toolContentParts) > 0 {
								toolMsg.Content = llm.MessageContent{
									MultipleContent: toolContentParts,
								}
							}
						}
					}

					// Ensure tool message content is not null for downstream conversions.
					if toolMsg.Content.Content == nil && len(toolMsg.Content.MultipleContent) == 0 {
						toolMsg.Content = llm.MessageContent{
							Content: lo.ToPtr(""),
						}
					}

					messages = append(messages, toolMsg)
				case "tool_use":
					tc := llm.ToolCall{
						ID:   block.ID,
						Type: "function",
						Function: llm.FunctionCall{
							Name:      lo.FromPtr(block.Name),
							Arguments: string(block.Input),
						},
						CacheControl: convertToLLMCacheControl(block.CacheControl),
					}
					setAnthropicBlockIndex(&tc.TransformerMetadata, blockIdx)
					chatMsg.ToolCalls = append(chatMsg.ToolCalls, tc)
					hasContent = true
				default:
					switch {
					case isAnthropicSpecialToolUseBlock(block.Type):
						tc := llm.ToolCall{
							ID:   block.ID,
							Type: "function",
							Function: llm.FunctionCall{
								Name:      lo.FromPtr(block.Name),
								Arguments: string(block.Input),
							},
							CacheControl: convertToLLMCacheControl(block.CacheControl),
						}
						setAnthropicSpecialMeta(&tc.TransformerMetadata, block.Type, block.Caller)
						setAnthropicBlockIndex(&tc.TransformerMetadata, blockIdx)
						chatMsg.ToolCalls = append(chatMsg.ToolCalls, tc)
						hasContent = true
					case isAnthropicSpecialToolResultBlock(block.Type):
						ir := inlineToolResultFromBlock(&block)
						setAnthropicBlockIndex(&ir.TransformerMetadata, blockIdx)
						chatMsg.InlineToolResults = append(chatMsg.InlineToolResults, ir)
						hasContent = true
					}
				}
			}

			// Check if it's a simple text-only message (single text block)
			if len(contentParts) == 1 && contentParts[0].Type == "text" {
				// Convert single text block to simple content format for compatibility
				chatMsg.Content = llm.MessageContent{
					Content: contentParts[0].Text,
				}
				// Preserve cache control at message level when simplifying
				if contentParts[0].CacheControl != nil {
					chatMsg.CacheControl = contentParts[0].CacheControl
				}

				hasContent = true
			} else if len(contentParts) > 0 {
				chatMsg.Content = llm.MessageContent{
					MultipleContent: contentParts,
				}
				hasContent = true
			}

			if len(reasoningItems) > 0 {
				chatMsg.ReasoningItems = reasoningItems

				// Keep a scalar fallback for non-Responses upstream converters, which
				// do not consume ReasoningItems. The signature remains the last block's
				// opaque value, matching the legacy representation.
				var aggregateReasoning string
				for _, item := range reasoningItems {
					aggregateReasoning += item.Content
				}
				if aggregateReasoning != "" {
					chatMsg.ReasoningContent = lo.ToPtr(aggregateReasoning)
				}
				if signature := reasoningItems[len(reasoningItems)-1].Signature; signature != "" {
					chatMsg.ReasoningSignature = lo.ToPtr(signature)
				}
				hasContent = true
			}

			if redactedReasoningContent != "" {
				chatMsg.RedactedReasoningContent = &redactedReasoningContent
				hasContent = true
			}
		}

		if !hasContent {
			continue
		}

		// If this message had tool_result blocks, set MessageIndex so we can match it later
		if hasToolResult {
			chatMsg.MessageIndex = lo.ToPtr(msgIndex)
		}

		messages = append(messages, chatMsg)
	}

	chatReq.Messages = messages

	// Convert tools
	if len(anthropicReq.Tools) > 0 {
		tools := make([]llm.Tool, 0, len(anthropicReq.Tools))
		for _, tool := range anthropicReq.Tools {
			llmTool, ok := convertToolToLLM(tool)
			if ok {
				tools = append(tools, llmTool)
			}
		}

		chatReq.Tools = tools
	}

	// Convert stop sequences
	if len(anthropicReq.StopSequences) > 0 {
		if len(anthropicReq.StopSequences) == 1 {
			chatReq.Stop = &llm.Stop{
				Stop: &anthropicReq.StopSequences[0],
			}
		} else {
			chatReq.Stop = &llm.Stop{
				MultipleStop: anthropicReq.StopSequences,
			}
		}
	}

	// Convert tool_choice
	if anthropicReq.ToolChoice != nil {
		chatReq.ToolChoice = convertAnthropicToolChoiceToLLM(anthropicReq.ToolChoice)

		if disable := anthropicReq.ToolChoice.DisableParallelToolUse; disable != nil {
			chatReq.ParallelToolCalls = lo.ToPtr(!*disable)
		}
	}

	// Convert thinking configuration to reasoning effort and preserve budget
	if anthropicReq.Thinking != nil {
		switch anthropicReq.Thinking.Type {
		case "enabled":
			// budget_tokens is the client's native expression here: mark it so the
			// outbound transformer round-trips the budget verbatim instead of
			// re-deriving a thinking config from the derived effort level.
			chatReq.TransformerMetadata[TransformerMetadataKeyThinkingType] = "enabled"
			if budget := anthropicReq.Thinking.BudgetTokens; budget > 0 {
				chatReq.ReasoningEffort = thinkingBudgetToReasoningEffort(budget)
				chatReq.ReasoningBudget = lo.ToPtr(budget)
			} else {
				// No budget given: fall back to the medium level so the outbound side uses
				// the channel's budget mapping instead of sending budget_tokens=0.
				chatReq.ReasoningEffort = llm.ReasoningEffortMedium
			}

			if anthropicReq.Thinking.Display != "" {
				chatReq.TransformerMetadata[TransformerMetadataKeyThinkingDisplay] = anthropicReq.Thinking.Display
			}
		case "disabled":
			// Preserve disabled thinking type so outbound transformers can disable reasoning.
			chatReq.TransformerMetadata[TransformerMetadataKeyThinkingType] = "disabled"
			chatReq.ReasoningEffort = "none"
		case "between_tools":
			// The only way to turn thinking off on models that reject "disabled": keep the
			// type for Anthropic outbounds and expose "none" to the other protocols.
			chatReq.TransformerMetadata[TransformerMetadataKeyThinkingType] = "between_tools"
			chatReq.ReasoningEffort = "none"
		case "adaptive":
			// Adaptive thinking doesn't require a budget; preserve the type marker via TransformerMetadata.
			chatReq.TransformerMetadata[TransformerMetadataKeyThinkingType] = "adaptive"
			// Set a default reasoning effort so other outbound transformers (e.g., OpenAI) can use it.
			// Anthropic's official default for adaptive thinking is "high".
			chatReq.ReasoningEffort = "high"

			if anthropicReq.Thinking.Display != "" {
				chatReq.TransformerMetadata[TransformerMetadataKeyThinkingDisplay] = anthropicReq.Thinking.Display
			}
		}
	}

	// Convert output_config
	if anthropicReq.OutputConfig != nil && anthropicReq.OutputConfig.Effort != "" {
		chatReq.TransformerMetadata[TransformerMetadataKeyOutputConfigEffort] = anthropicReq.OutputConfig.Effort
		// The client sent an explicit effort level: pass it through verbatim (including
		// "max") so converted protocols see the exact requested level. The original
		// value is preserved in TransformerMetadata for native round-trips.
		// With between_tools the effort only tunes the Anthropic request: other
		// protocols keep seeing "none".
		if anthropicReq.Thinking == nil || anthropicReq.Thinking.Type != "between_tools" {
			chatReq.ReasoningEffort = anthropicReq.OutputConfig.Effort
		}
	}

	return chatReq, nil
}

// convertAnthropicToolChoiceToLLM converts Anthropic ToolChoice to llm.ToolChoice.
func convertAnthropicToolChoiceToLLM(src *ToolChoice) *llm.ToolChoice {
	if src == nil {
		return nil
	}

	switch src.Type {
	case "auto", "none":
		return &llm.ToolChoice{
			ToolChoice: lo.ToPtr(src.Type),
		}
	case "any":
		// Anthropic "any" is equivalent to OpenAI "required"
		return &llm.ToolChoice{
			ToolChoice: lo.ToPtr("required"),
		}
	case "tool":
		if src.Name != nil {
			return &llm.ToolChoice{
				NamedToolChoice: &llm.NamedToolChoice{
					Type: "function",
					Function: llm.ToolFunction{
						Name: *src.Name,
					},
				},
			}
		}
	}

	return nil
}

func citationFromLLMAnnotation(annotation llm.Annotation, metadata map[string]any) (TextCitation, bool) {
	if annotation.Type == "" && annotation.URLCitation == nil {
		return TextCitation{}, false
	}

	citationType := annotation.Type
	if citationType == "" || (citationType == "url_citation" && hasOpenAIResponsesWebSearchCallMetadata(metadata)) {
		citationType = "web_search_result_location"
	}

	citation := TextCitation{Type: citationType}
	if annotation.URLCitation != nil {
		citation.URL = annotation.URLCitation.URL
		citation.Title = annotation.URLCitation.Title
	}

	return citation, true
}

func hasOpenAIResponsesWebSearchCallMetadata(metadata map[string]any) bool {
	if len(metadata) == 0 {
		return false
	}

	raw, ok := metadata["openai_responses_web_search_calls"]
	if !ok || raw == nil {
		return false
	}

	switch calls := raw.(type) {
	case []any:
		return len(calls) > 0
	case []map[string]any:
		return len(calls) > 0
	default:
		return true
	}
}

func attachCitationsToFirstAnthropicTextBlock(contentBlocks []MessageContentBlock, annotations []llm.Annotation, metadata map[string]any) []MessageContentBlock {
	if len(annotations) == 0 {
		return contentBlocks
	}

	citations := lo.FilterMap(annotations, func(annotation llm.Annotation, _ int) (TextCitation, bool) {
		return citationFromLLMAnnotation(annotation, metadata)
	})
	if len(citations) == 0 {
		return contentBlocks
	}

	for i := range contentBlocks {
		if contentBlocks[i].Type != "text" {
			continue
		}

		existing := map[string]struct{}{}
		for _, citation := range contentBlocks[i].Citations {
			existing[citationKey(citation)] = struct{}{}
		}
		for _, citation := range citations {
			if _, ok := existing[citationKey(citation)]; ok {
				continue
			}
			contentBlocks[i].Citations = append(contentBlocks[i].Citations, citation)
		}

		return contentBlocks
	}

	emptyText := ""
	contentBlocks = append(contentBlocks, MessageContentBlock{
		Type:      "text",
		Text:      &emptyText,
		Citations: append([]TextCitation(nil), citations...),
	})

	return contentBlocks
}

func getAnthropicResponseContentFromMetadata(metadata map[string]any) []MessageContentBlock {
	if len(metadata) == 0 {
		return nil
	}

	raw, ok := metadata[TransformerMetadataKeyAnthropicResponseContent]
	if !ok || raw == nil {
		return nil
	}

	if blocks, ok := raw.([]MessageContentBlock); ok {
		return cloneAnthropicResponseContentBlocks(blocks)
	}

	data, err := json.Marshal(raw)
	if err != nil {
		return nil
	}

	var blocks []MessageContentBlock
	if err := json.Unmarshal(data, &blocks); err != nil {
		return nil
	}

	return blocks
}

func mergeAnthropicResponseContentBlocks(contentBlocks []MessageContentBlock, metadata map[string]any, annotations []llm.Annotation) []MessageContentBlock {
	providerBlocks := getAnthropicResponseContentFromMetadata(metadata)
	if len(providerBlocks) == 0 {
		return attachCitationsToFirstAnthropicTextBlock(contentBlocks, annotations, metadata)
	}

	providerBlocks = attachCitationsToFirstAnthropicTextBlock(providerBlocks, annotations, metadata)
	return providerBlocks
}

func convertToAnthropicResponse(chatResp *llm.Response) *Message {
	resp := &Message{
		ID:    chatResp.ID,
		Type:  "message",
		Role:  "assistant",
		Model: chatResp.Model,
	}

	var searchCitations []responsesSearchSource
	// Convert choices to content blocks
	if len(chatResp.Choices) > 0 {
		choice := chatResp.Choices[0]

		var message *llm.Message

		if choice.Message != nil {
			message = choice.Message
		} else if choice.Delta != nil {
			message = choice.Delta
		}

		if message != nil {
			searchCitations = appendResponsesSearchCitations(nil, message.Annotations)
			var contentBlocks []MessageContentBlock

			// Handle reasoning content (thinking) first if present
			if (message.ReasoningContent != nil && *message.ReasoningContent != "") || (message.ReasoningSignature != nil && *message.ReasoningSignature != "") {
				thinkingContent := message.ReasoningContent
				if thinkingContent == nil {
					thinkingContent = lo.ToPtr("")
				}

				thinkingBlock := MessageContentBlock{
					Type:     "thinking",
					Thinking: thinkingContent,
				}
				if message.ReasoningSignature != nil {
					thinkingBlock.Signature = message.ReasoningSignature
				} else {
					thinkingBlock.Signature = lo.ToPtr(generateSignature())
				}

				contentBlocks = append(contentBlocks, thinkingBlock)
			}

			// Handle redacted reasoning content if present
			if message.RedactedReasoningContent != nil && *message.RedactedReasoningContent != "" {
				contentBlocks = append(contentBlocks, MessageContentBlock{
					Type: "redacted_thinking",
					Data: *message.RedactedReasoningContent,
				})
			}

			// Collect text / image / tool_use / *_tool_result into a single
			// ordered list so blocks tagged with anthropic_block_index (e.g.
			// server_tool_use that appeared between text blocks in the
			// original Anthropic turn) can be interleaved faithfully.
			var (
				ordered      []orderedContentBlock
				leadingBlock *MessageContentBlock
			)

			appendOrdered := func(meta map[string]any, b MessageContentBlock) {
				ordered = append(ordered, orderedContentBlock{
					idx:   getAnthropicBlockIndex(meta),
					order: len(ordered),
					block: b,
				})
			}

			if message.Content.Content != nil && *message.Content.Content != "" {
				// A collapsed single-string text always represents the text
				// that originally came *before* any tool calls or tool
				// results (outbound_convert only collapses when that holds).
				leadingBlock = &MessageContentBlock{
					Type: "text",
					Text: message.Content.Content,
				}
			} else if len(message.Content.MultipleContent) > 0 {
				for _, part := range message.Content.MultipleContent {
					switch part.Type {
					case "text":
						if part.Text != nil {
							appendOrdered(part.TransformerMetadata, MessageContentBlock{
								Type: "text",
								Text: part.Text,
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
								})
							} else {
								appendOrdered(part.TransformerMetadata, MessageContentBlock{
									Type: "image",
									Source: &ImageSource{
										Type: "url",
										URL:  part.ImageURL.URL,
									},
								})
							}
						}
					}
				}
			}

			for _, toolCall := range message.ToolCalls {
				var input json.RawMessage
				if toolCall.Function.Arguments != "" {
					input = xjson.SafeJSONRawMessage(toolCall.Function.Arguments)
				} else {
					input = json.RawMessage("{}")
				}
				input = sanitizeReadToolInput(toolCall.Function.Name, input)

				blockType := "tool_use"
				if at := getAnthropicType(toolCall.TransformerMetadata); at != "" {
					blockType = at
				}

				appendOrdered(toolCall.TransformerMetadata, MessageContentBlock{
					Type:   blockType,
					ID:     toolCall.ID,
					Name:   &toolCall.Function.Name,
					Input:  input,
					Caller: getAnthropicCaller(toolCall.TransformerMetadata),
				})
			}

			for _, ir := range message.InlineToolResults {
				if block, ok := toolResultBlockFromInline(ir); ok {
					appendOrdered(ir.TransformerMetadata, block)
				}
			}

			if leadingBlock != nil {
				contentBlocks = append(contentBlocks, *leadingBlock)
			}

			for _, ob := range sortOrderedContentBlocks(ordered) {
				contentBlocks = append(contentBlocks, ob.block)
			}

			resp.Content = mergeAnthropicResponseContentBlocks(contentBlocks, chatResp.TransformerMetadata, message.Annotations)
		}

		// Convert finish reason
		if choice.FinishReason != nil {
			switch *choice.FinishReason {
			case "stop":
				stopReason := "end_turn"
				resp.StopReason = &stopReason
			case "length":
				stopReason := "max_tokens"
				resp.StopReason = &stopReason
			case "tool_calls":
				stopReason := "tool_use"
				resp.StopReason = &stopReason
			case "content_filter":
				stopReason := "refusal"
				resp.StopReason = &stopReason
			case "stop_sequence", "pause_turn", "refusal":
				// Already a valid Anthropic stop reason; pass through.
				resp.StopReason = choice.FinishReason
			default:
				// Unknown reasons (e.g. "error", "cancelled") are not valid Anthropic
				// stop reasons; fall back to end_turn like the streaming path.
				stopReason := "end_turn"
				resp.StopReason = &stopReason
			}
		} else {
			stopReason := "end_turn"
			if lo.ContainsBy(resp.Content, func(block MessageContentBlock) bool {
				return block.Type == "tool_use"
			}) {
				stopReason = "tool_use"
			}
			resp.StopReason = &stopReason
		}
	}

	searchBlocks := responsesSearchBlocks(chatResp.TransformerMetadata, make(map[string]responsesSearchState), true, searchCitations)
	resp.Content = append(searchBlocks, resp.Content...)

	// Normalize the final blocks: restoring provider content from metadata can
	// replace the tool blocks reconstructed from the unified response.
	for i := range resp.Content {
		resp.Content[i].ID = anthropicToolBlockID(resp.Content[i].Type, resp.Content[i].ID)
	}

	// Convert usage
	if chatResp.Usage != nil {
		resp.Usage = convertToAnthropicUsage(chatResp.Usage)
	}

	return resp
}

// convertToolToLLM converts an Anthropic Tool to llm.Tool.
// Known native web_search versions convert to llm.ToolTypeWebSearch while keeping
// their version. For regular function tools, it converts to llm.ToolTypeFunction type.
func convertToolToLLM(tool Tool) (llm.Tool, bool) {
	if isNativeWebSearchToolType(tool.Type) {
		return convertNativeWebSearchToolToLLM(tool, tool.Type), true
	}

	switch tool.Type {
	case WebSearchFunctionName:
		// Legacy function-style declaration without a version keeps the version
		// empty; the outbound transformer decides the concrete wire version.
		return convertNativeWebSearchToolToLLM(tool, ""), true
	case "", "custom":
		return llm.Tool{
			Type: llm.ToolTypeFunction,
			Function: llm.Function{
				Name:           tool.Name,
				Description:    tool.Description,
				Parameters:     tool.InputSchema,
				Strict:         tool.Strict,
				AllowedCallers: tool.AllowedCallers,
			},
			CacheControl: convertToLLMCacheControl(tool.CacheControl),
		}, true
	default:
		// Ignore other native tools (image_generation, google_*, web_search versions
		// this package does not know, etc.). An unknown version must not be guessed
		// from its prefix, nor degraded into a function tool.
		return llm.Tool{}, false
	}
}

// convertNativeWebSearchToolToLLM maps a native web search tool and its
// provider-level options onto the unified representation.
func convertNativeWebSearchToolToLLM(tool Tool, version string) llm.Tool {
	return llm.Tool{
		Type:         llm.ToolTypeWebSearch,
		CacheControl: convertToLLMCacheControl(tool.CacheControl),
		WebSearch: &llm.WebSearch{
			Version:        version,
			MaxUses:        tool.MaxUses,
			Strict:         tool.Strict,
			AllowedDomains: tool.AllowedDomains,
			BlockedDomains: tool.BlockedDomains,
			UserLocation: llm.WebSearchToolUserLocation{
				City:     tool.UserLocation.City,
				Country:  tool.UserLocation.Country,
				Region:   tool.UserLocation.Region,
				Timezone: tool.UserLocation.Timezone,
				Type:     tool.UserLocation.Type,
			},
			AllowedCallers: tool.AllowedCallers,
		},
	}
}
