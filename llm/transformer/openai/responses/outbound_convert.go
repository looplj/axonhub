package responses

import (
	"encoding/json"
	"iter"
	"strings"
	"unicode/utf8"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/internal/pkg/xmap"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func convertToTextOptions(chatReq *llm.Request) *TextOptions {
	if chatReq == nil {
		return nil
	}

	// Return nil if neither ResponseFormat nor TextVerbosity is set
	if chatReq.ResponseFormat == nil && chatReq.Verbosity == nil {
		return nil
	}

	result := &TextOptions{
		Verbosity: chatReq.Verbosity,
	}

	if chatReq.ResponseFormat != nil {
		result.Format = &TextFormat{
			Type: chatReq.ResponseFormat.Type,
		}

		// Extract name, schema, strict, and description from json_schema
		if chatReq.ResponseFormat.Type == "json_schema" && len(chatReq.ResponseFormat.JSONSchema) > 0 {
			var jsonSchema rawJSONSchema
			if err := json.Unmarshal(chatReq.ResponseFormat.JSONSchema, &jsonSchema); err == nil {
				result.Format.Name = jsonSchema.Name
				result.Format.Description = jsonSchema.Description
				result.Format.Schema = jsonSchema.Schema
				result.Format.Strict = jsonSchema.Strict
			}
		}
	}

	return result
}

// extractPromptFromMessages tries to extract a concise prompt string from the
// request messages, preferring the last user message. If multiple text parts
// exist, they are concatenated with newlines.
func convertInstructionsFromMessages(msgs []llm.Message) string {
	if len(msgs) == 0 {
		return ""
	}

	var instructions []string

	// find the last user message
	for _, msg := range msgs {
		if msg.Role != "system" {
			continue
		}
		// Collect text from either the simple string content or parts
		if msg.Content.Content != nil {
			instructions = append(instructions, *msg.Content.Content)
		}

		if len(msg.Content.MultipleContent) > 0 {
			var b strings.Builder

			for _, p := range msg.Content.MultipleContent {
				if p.Type == "text" && p.Text != nil {
					if b.Len() > 0 {
						b.WriteString("\n")
					}

					b.WriteString(*p.Text)
				}
			}

			if b.Len() > 0 {
				instructions = append(instructions, b.String())
			}
		}
	}

	return strings.Join(instructions, "\n")
}

// responsesInputOrder undoes only Chat's tool-result moves. Iterate the
// current messages so middleware edits survive and Chat retries stay intact.
func responsesInputOrder(messages []llm.Message) iter.Seq[*llm.Message] {
	return func(yield func(*llm.Message) bool) {
		for i := 0; i < len(messages); {
			order := intactResponseGroup(messages[i:])
			if len(order) == 0 {
				if !yield(&messages[i]) {
					return
				}
				i++
				continue
			}
			for _, index := range order {
				if !yield(&messages[i+index]) {
					return
				}
			}
			i += len(order)
		}
	}
}

// A middleware may have removed, inserted or reordered group members.
func intactResponseGroup(messages []llm.Message) []int {
	pos := messages[0].ResponsesOrder
	if pos == nil || pos.GroupedIndex != 0 {
		return nil
	}
	order := pos.Group.InputOrder
	if len(messages) < len(order) {
		return nil
	}
	for i := range order {
		member := messages[i].ResponsesOrder
		if member == nil || member.Group != pos.Group || member.GroupedIndex != i {
			return nil
		}
	}
	return order
}

// convertInputFromMessages converts LLM messages to Responses API Input format.
// User messages become items with content array containing input_text items.
// Assistant messages become items with type "message" and content array containing output_text items.
// Tool calls become function_call items, tool results become function_call_output items.
func convertInputFromMessages(msgs []llm.Message, transformOptions llm.TransformOptions) Input {
	if len(msgs) == 0 {
		return Input{}
	}

	wasArrayFormat := transformOptions.ArrayInputs != nil && *transformOptions.ArrayInputs

	if len(msgs) == 1 && msgs[0].Content.Content != nil && !wasArrayFormat {
		return Input{Text: msgs[0].Content.Content}
	}

	var items []Item

	// Track tool call types so tool result messages can be encoded correctly.
	// callID -> item type (function_call_output or custom_tool_call_output)
	toolResultItemTypeByCallID := map[string]string{}

	for msg := range responsesInputOrder(msgs) {
		switch msg.Role {
		case "user", "developer":
			items = append(items, convertUserMessage(*msg))
		case "assistant":
			assistantItems := convertAssistantMessage(*msg)
			items = append(items, assistantItems...)

			// Record tool call types for later tool result encoding.
			for _, it := range assistantItems {
				switch it.Type {
				case "function_call":
					if it.CallID != "" {
						toolResultItemTypeByCallID[it.CallID] = "function_call_output"
					}
				case "custom_tool_call":
					if it.CallID != "" {
						toolResultItemTypeByCallID[it.CallID] = "custom_tool_call_output"
					}
				}
			}
		case "tool":
			itemType := "function_call_output"

			if msg.ToolCallID != nil {
				if mapped, ok := toolResultItemTypeByCallID[*msg.ToolCallID]; ok {
					itemType = mapped
				}
			}

			items = append(items, convertToolMessageWithType(*msg, itemType))
		}
	}

	return Input{
		Items: items,
	}
}

// jsonObjectKeywordPrompt is the minimal reminder prepended to input. It must
// keep the word "json" in lower case so a case-sensitive upstream check passes.
const jsonObjectKeywordPrompt = "Respond with a json object."

// ensureJSONObjectKeyword satisfies the Responses API precondition for
// text.format.type json_object: an input item has to mention "json", while
// instructions are not inspected. Chat Completions clients often satisfy their
// own precondition through a system message, which this conversion moves into
// instructions, so the keyword can disappear from input even though the request
// is valid as sent. Prepend the keyword instead of duplicating the system prompt.
func ensureJSONObjectKeyword(input Input, responseFormat *llm.ResponseFormat) Input {
	if responseFormat == nil || responseFormat.Type != "json_object" || inputMentionsJSON(input) {
		return input
	}

	if input.Text != nil {
		text := jsonObjectKeywordPrompt
		if *input.Text != "" {
			text += "\n\n" + *input.Text
		}

		return Input{Text: &text}
	}

	// The reminder must be the first input item on every turn: WebSocket
	// connection reuse matches the previous turn's input as a prefix of the
	// new one, and a trailing reminder breaks that prefix after the first
	// turn. It is carried in Input.Reminder and prepended by
	// marshalRequestPayload AFTER the raw-only items are merged back in,
	// because a raw item's OriginalIndex addresses the input as it was
	// received, before this reminder existed.
	return Input{
		Items: input.Items,
		Reminder: &Item{
			Type: "message",
			Role: "developer",
			Content: &Input{Items: []Item{{
				Type: "input_text",
				Text: lo.ToPtr(jsonObjectKeywordPrompt),
			}}},
		},
	}
}

func inputMentionsJSON(input Input) bool {
	if input.Text != nil && containsJSONKeyword(*input.Text) {
		return true
	}

	for _, item := range input.Items {
		// Only message text counts. The upstream check reads input messages, so
		// treating tool arguments or outputs as sufficient could leave the
		// request failing; adding a reminder they would have suppressed is
		// harmless by comparison.
		if item.Type != "message" && item.Role == "" {
			continue
		}

		// Assistant items are the previous turn's response, not client input.
		// They can mention "json" (for example explanatory prose alongside
		// JSON output), and letting them suppress the reminder would flip the
		// decision between turns, breaking the input prefix stability the
		// pooled WebSocket executor relies on for connection reuse.
		if item.Role == "assistant" {
			continue
		}

		if item.Content != nil && messageContentMentionsJSON(*item.Content) {
			return true
		}
	}

	return false
}

func messageContentMentionsJSON(content Input) bool {
	if content.Text != nil && containsJSONKeyword(*content.Text) {
		return true
	}

	for _, part := range content.Items {
		if part.Text != nil && containsJSONKeyword(*part.Text) {
			return true
		}
	}

	return false
}

// containsJSONKeyword reports whether s mentions "json" in any letter case.
// It scans instead of lowercasing so large prompts are not copied.
func containsJSONKeyword(s string) bool {
	const keyword = "json"

	for i := 0; i+len(keyword) <= len(s); i++ {
		if strings.EqualFold(s[i:i+len(keyword)], keyword) {
			return true
		}
	}

	return false
}

// convertUserMessage converts a user message to Responses API Item format.
func convertUserMessage(msg llm.Message) Item {
	var contentItems []Item

	if msg.Content.Content != nil {
		contentItems = append(contentItems, Item{
			Type: "input_text",
			Text: msg.Content.Content,
		})
	} else {
		for _, p := range msg.Content.MultipleContent {
			switch p.Type {
			case "text":
				if p.Text != nil {
					contentItems = append(contentItems, Item{
						Type: "input_text",
						Text: p.Text,
					})
				}
			case "image_url":
				if p.ImageURL != nil {
					contentItems = append(contentItems, Item{
						Type:     "input_image",
						ImageURL: &p.ImageURL.URL,
						Detail:   p.ImageURL.Detail,
					})
				}
			case "document":
				if p.Document != nil {
					contentItems = append(contentItems, responseInputFile(p.Document))
				}
			case "compaction", "compaction_summary":
				if p.Compact != nil {
					contentItems = append(contentItems, compactionItemFromPart(p, p.Type))
				}
			}
		}
	}

	return Item{
		Type:    "message",
		Role:    msg.Role,
		Content: &Input{Items: contentItems},
	}
}

func responseInputFile(document *llm.DocumentURL) Item {
	item := Item{
		Type: "input_file",
	}
	if document.FileID != "" {
		item.FileID = &document.FileID
	}
	if document.Filename != "" {
		item.Filename = &document.Filename
	} else if document.MIMEType == "application/pdf" {
		item.Filename = lo.ToPtr("document.pdf")
	}
	if document.URL != "" {
		if strings.HasPrefix(document.URL, "data:") {
			item.FileData = &document.URL
		} else {
			item.FileURL = &document.URL
		}
	}

	return item
}

// A phased message with an explicit empty array still needs a message item.
// A nil slice tells both Responses encoders there is nothing to flush.
func initialMessageContent(msg *llm.Message) []Item {
	if msg.ResponsesPhase != nil && msg.Content.MultipleContent != nil && len(msg.Content.MultipleContent) == 0 {
		return []Item{}
	}
	return nil
}

// convertAssistantMessage converts an assistant message to Responses API Item(s) format.
// Returns multiple items if the message contains tool calls.
func convertAssistantMessage(msg llm.Message) []Item {
	var (
		items         []Item
		toolCallItems []Item
	)

	// Handle reasoning content first.
	// For Requests, reasoning is represented as an `input` item with type="reasoning".
	// The Responses API uses the `summary` field to hold the reasoning summary text.
	reasoningItems := msg.ReasoningItems
	if len(reasoningItems) == 0 && msg.ReasoningSignature != nil {
		reasoningItems = []llm.ReasoningItem{{
			Content:   lo.FromPtr(msg.ReasoningContent),
			Signature: *msg.ReasoningSignature,
		}}
	}

	for _, reasoningItem := range reasoningItems {
		encryptedContent := shared.DecodeOpenAIEncryptedContent(&reasoningItem.Signature)
		if encryptedContent == nil {
			continue
		}

		summary := []ReasoningSummary{}
		if reasoningItem.Content != "" {
			summary = append(summary, ReasoningSummary{
				Type: "summary_text",
				Text: reasoningItem.Content,
			})
		}

		items = append(items, Item{
			ID:               reasoningItem.ID,
			Type:             "reasoning",
			EncryptedContent: encryptedContent,
			Summary:          summary,
		})
	}

	// Native Anthropic searches are already executed. Preserve their history
	// as assistant text instead of replaying them as pending client functions.
	var searchHistory strings.Builder
	searchResults := make(map[string]bool)
	for _, tc := range msg.ToolCalls {
		if tc.Function.Name != "web_search" || tc.TransformerMetadata["anthropic_type"] != "server_tool_use" {
			continue
		}
		searchHistory.WriteString("Web search " + tc.ID + ": " + tc.Function.Arguments + "\n")
		for _, result := range msg.InlineToolResults {
			if result.ToolCallID == tc.ID && result.TransformerMetadata["anthropic_type"] == "web_search_tool_result" {
				searchHistory.WriteString("Web search result " + result.ToolCallID + ": " + result.Output + "\n")
				searchResults[result.ToolCallID] = true
			}
		}
	}
	for _, result := range msg.InlineToolResults {
		if result.TransformerMetadata["anthropic_type"] == "web_search_tool_result" && !searchResults[result.ToolCallID] {
			searchHistory.WriteString("Web search result " + result.ToolCallID + ": " + result.Output + "\n")
		}
	}
	if searchHistory.Len() > 0 {
		items = append(items, Item{
			Type: "message", Role: "assistant", Status: lo.ToPtr("completed"),
			Content: &Input{Items: []Item{{Type: "output_text", Text: lo.ToPtr(searchHistory.String())}}},
		})
	}

	// Handle client tool calls separately, including functions named web_search.
	for _, tc := range msg.ToolCalls {
		if tc.Function.Name == "web_search" && tc.TransformerMetadata["anthropic_type"] == "server_tool_use" {
			continue
		}
		var call Item
		if tc.ResponseCustomToolCall != nil {
			call = Item{
				Type:   "custom_tool_call",
				CallID: tc.ResponseCustomToolCall.CallID,
				Name:   tc.ResponseCustomToolCall.Name,
				Input:  lo.ToPtr(tc.ResponseCustomToolCall.Input),
			}
		} else {
			call = Item{
				Type:      "function_call",
				CallID:    tc.ID,
				Name:      localFunctionName(tc.Function.Namespace, tc.Function.Name),
				Namespace: tc.Function.Namespace,
				Arguments: tc.Function.Arguments,
			}
		}
		call.ID = tc.ResponsesItemID
		call.Status = tc.ResponsesItemStatus

		// Only a leading run may precede the content. Keep the current call
		// order if a middleware moved a marked call after an unmarked call.
		if tc.ResponsesBeforeContent && len(toolCallItems) == 0 {
			items = append(items, call)
		} else {
			toolCallItems = append(toolCallItems, call)
		}
	}

	contentItems := initialMessageContent(&msg)

	flushMessage := func() {
		if contentItems == nil {
			return
		}

		items = append(items, Item{
			Type:    "message",
			Role:    msg.Role,
			Phase:   msg.ResponsesPhase,
			Status:  lo.ToPtr("completed"),
			Content: &Input{Items: contentItems},
		})
		contentItems = nil
	}

	if msg.Content.Content != nil {
		contentItems = append(contentItems, Item{
			Type: "output_text",
			Text: msg.Content.Content,
		})
	} else {
		for _, p := range msg.Content.MultipleContent {
			switch p.Type {
			case "text":
				if p.Text != nil {
					contentItems = append(contentItems, Item{
						Type: "output_text",
						Text: p.Text,
					})
				}
			case "compaction", "compaction_summary":
				if p.Compact != nil {
					flushMessage()

					items = append(items, compactionItemFromPart(p, p.Type))
				}
			}
		}
	}

	flushMessage()

	items = append(items, toolCallItems...)

	return items
}

func convertToolMessageWithType(msg llm.Message, itemType string) Item {
	var output Input

	// Handle simple content first
	if msg.Content.Content != nil {
		output.Text = msg.Content.Content
	} else if len(msg.Content.MultipleContent) > 0 {
		for _, p := range msg.Content.MultipleContent {
			switch p.Type {
			case "text":
				if p.Text != nil {
					output.Items = append(output.Items, Item{
						Type: "input_text",
						Text: p.Text,
					})
				}
			case "image_url":
				// Tool results can carry images (Codex's view_image, MCP screenshot
				// tools, ...); the Responses schema allows text/image/file content in
				// function_call_output and custom_tool_call_output. Skipping them left
				// output empty, which the fallback below turned into "" — a blank but
				// successful tool result the model cannot distinguish from a real one.
				if p.ImageURL != nil {
					// `detail` is required by InputImageContent, which is what a
					// custom_tool_call_output's content array resolves to; the
					// function_call_output param schema makes it optional. Both
					// document "auto" as the default, so always send one.
					output.Items = append(output.Items, Item{
						Type:     "input_image",
						ImageURL: &p.ImageURL.URL,
						Detail:   lo.ToPtr(lo.FromPtrOr(p.ImageURL.Detail, "auto")),
					})
				}
			case "document":
				if p.Document != nil {
					output.Items = append(output.Items, responseInputFile(p.Document))
				}
			}
		}
	}

	// Some times the tool result is empty, so we need to add an empty string.
	if output.Text == nil && len(output.Items) == 0 {
		output.Text = lo.ToPtr("")
	}

	return Item{
		ID:     msg.ID,
		Type:   itemType,
		CallID: lo.FromPtr(msg.ToolCallID),
		Name:   lo.FromPtr(msg.ToolCallName),
		Output: &output,
	}
}

func convertImageGenerationToTool(src llm.Tool) Tool {
	tool := Tool{
		Type: "image_generation",
	}
	if src.ImageGeneration != nil {
		tool.Model = src.ImageGeneration.Model
		tool.Background = src.ImageGeneration.Background
		tool.InputFidelity = src.ImageGeneration.InputFidelity
		tool.InputImageMask = src.ImageGeneration.InputImageMask
		tool.Moderation = src.ImageGeneration.Moderation
		tool.OutputCompression = src.ImageGeneration.OutputCompression
		tool.OutputFormat = src.ImageGeneration.OutputFormat
		tool.PartialImages = src.ImageGeneration.PartialImages
		tool.Quality = src.ImageGeneration.Quality
		tool.Size = src.ImageGeneration.Size
	}

	return tool
}

func convertWebSearchToTool(src llm.Tool) Tool {
	tool := Tool{
		Type: "web_search",
	}

	if src.WebSearch == nil {
		return tool
	}

	if len(src.WebSearch.AllowedDomains) > 0 {
		tool.Filters = &WebSearchFilters{
			AllowedDomains: append([]string(nil), src.WebSearch.AllowedDomains...),
		}
	}

	location := src.WebSearch.UserLocation
	if location.Type != "" || location.City != "" || location.Country != "" || location.Region != "" || location.Timezone != "" {
		locationType := location.Type
		if locationType == "" {
			locationType = "approximate"
		}
		tool.UserLocation = &WebSearchUserLocation{
			Type:     locationType,
			City:     location.City,
			Country:  location.Country,
			Region:   location.Region,
			Timezone: location.Timezone,
		}
	}

	return tool
}

// convertCustomToTool converts an llm.Tool custom tool to Responses API Tool format.
func convertCustomToTool(src llm.Tool) Tool {
	tool := Tool{
		Type: "custom",
	}
	if src.ResponseCustomTool != nil {
		tool.Name = src.ResponseCustomTool.Name

		tool.Description = src.ResponseCustomTool.Description
		if src.ResponseCustomTool.Format != nil {
			tool.Format = &CustomToolFormat{
				Type:       src.ResponseCustomTool.Format.Type,
				Syntax:     src.ResponseCustomTool.Format.Syntax,
				Definition: src.ResponseCustomTool.Format.Definition,
			}
		}
	}

	return tool
}

// convertFunctionToTool converts an llm.Tool function to Responses API Tool format.
func convertFunctionToTool(src llm.Tool) Tool {
	tool := Tool{
		Type:        "function",
		Name:        localFunctionName(src.Function.Namespace, src.Function.Name),
		Description: src.Function.Description,
		Strict:      src.Function.Strict,
	}

	// Convert parameters from json.RawMessage to map[string]any
	if len(src.Function.Parameters) > 0 {
		var params map[string]any
		if err := json.Unmarshal(src.Function.Parameters, &params); err == nil {
			// Handle nil map panic - initialize if nil
			if params == nil {
				params = map[string]any{}
			}

			// OpenAI rejects object schemas that omit properties entirely.
			// Anthropic clients may send {"type":"object"} for no-arg tools, so normalize that here.
			if typeName, ok := params["type"].(string); ok && typeName == "object" {
				if _, ok := params["properties"].(map[string]any); !ok {
					params["properties"] = map[string]any{}
				}
			}

			// For strict mode, additionalProperties must be false and all properties must be required
			// See: https://platform.openai.com/docs/guides/function-calling#strict-mode
			if src.Function.Strict != nil && *src.Function.Strict {
				// Always set additionalProperties: false for strict validation
				// Overwrite any existing value (including true) to ensure false
				params["additionalProperties"] = false

				// When strict mode is enabled, ALL properties must be listed in "required"
				if props, ok := params["properties"].(map[string]any); ok && len(props) > 0 {
					required := make([]string, 0, len(props))
					// First, check if there's an existing required array and preserve it
					if existingRequired, ok := params["required"].([]any); ok {
						for _, r := range existingRequired {
							if s, ok := r.(string); ok {
								required = append(required, s)
							}
						}
					}
					// Add any missing property keys to required
					requiredSet := make(map[string]bool)
					for _, r := range required {
						requiredSet[r] = true
					}

					for key := range props {
						if !requiredSet[key] {
							required = append(required, key)
						}
					}

					params["required"] = required
				}
			}

			tool.Parameters = params
		}
	}

	return tool
}

// convertToolChoice converts llm.ToolChoice to Responses API ToolChoice.
func convertToolChoice(src *llm.ToolChoice, tools []llm.Tool) *ToolChoice {
	if src == nil {
		return nil
	}

	result := &ToolChoice{}

	if src.ToolChoice != nil {
		// String mode like "none", "auto", "required"
		result.Mode = src.ToolChoice
	}
	if src.NamedToolChoice != nil {
		// Anthropic names both native tools and functions in tool_choice.
		// Resolve the declaration before emitting a Responses function choice.
		if src.NamedToolChoice.Type == "function" && src.NamedToolChoice.Function.Name == "web_search" {
			for _, tool := range tools {
				if tool.Type == llm.ToolTypeFunction && tool.Function.Name == "web_search" {
					return &ToolChoice{Type: lo.ToPtr("function"), Name: lo.ToPtr("web_search")}
				}
			}
			for _, tool := range tools {
				if tool.Type == llm.ToolTypeWebSearch {
					return &ToolChoice{Type: lo.ToPtr(llm.ToolTypeWebSearch)}
				}
			}
		}
		// Specific tool choice
		result.Type = &src.NamedToolChoice.Type
		if src.NamedToolChoice.Function.Name != "" {
			name := src.NamedToolChoice.Function.Name
			result.Name = &name
		}
	}

	for _, opt := range src.Tools {
		result.Tools = append(result.Tools, ToolOption{Type: opt.Type, Name: opt.Name})
	}

	return result
}

// convertStreamOptions converts llm.StreamOptions to Responses API StreamOptions.
// IncludeObfuscation is read from TransformerMetadata since it's a Responses API specific field.
func convertStreamOptions(src *llm.StreamOptions, metadata map[string]any) *StreamOptions {
	if src == nil {
		return nil
	}

	includeObfuscation := xmap.GetBoolPtr(metadata, "include_obfuscation")
	if includeObfuscation == nil {
		return nil
	}

	return &StreamOptions{
		IncludeObfuscation: includeObfuscation,
	}
}

// convertReasoning converts llm.Request reasoning fields to Responses API Reasoning.
// Only one of "reasoning.effort" and "reasoning.max_tokens" can be specified.
// Priority is given to effort when both are present.
func convertReasoning(req *llm.Request) *Reasoning {
	reasoningContext := ""
	if requestExt := openAIResponsesRequestExtensions(req); requestExt != nil {
		reasoningContext = requestExt.ReasoningContext
	}

	// Check if any reasoning-related fields are present
	hasReasoningFields := reasoningContext != "" ||
		req.ReasoningEffort != "" ||
		req.ReasoningBudget != nil ||
		req.ReasoningSummary != nil
	if !hasReasoningFields {
		return nil
	}

	reasoning := &Reasoning{
		Context:   reasoningContext,
		Effort:    req.ReasoningEffort,
		MaxTokens: req.ReasoningBudget,
	}

	// Handle summary field (generate_summary is already merged at inbound)
	if req.ReasoningSummary != nil {
		reasoning.Summary = *req.ReasoningSummary
	}

	// If both effort and budget are specified, prioritize effort as per requirement
	if req.ReasoningEffort != "" && req.ReasoningBudget != nil {
		reasoning.MaxTokens = nil // Ignore max_tokens when effort is specified
	}

	return reasoning
}

func annotationToLLM(a Annotation, textRuneOffset int64) llm.Annotation {
	annotation := llm.Annotation{
		Type: a.Type,
	}

	if a.StartIndex != nil {
		annotation.StartIndex = lo.ToPtr(*a.StartIndex + textRuneOffset)
	}

	if a.EndIndex != nil {
		annotation.EndIndex = lo.ToPtr(*a.EndIndex + textRuneOffset)
	}

	if a.URLCitation != nil {
		annotation.URLCitation = &llm.URLCitation{
			URL:   a.URLCitation.URL,
			Title: a.URLCitation.Title,
		}
	}

	return annotation
}

func appendOutputText(textContent *strings.Builder, visibleTextRuneCount *int64, annotations []llm.Annotation, outputItem Item) []llm.Annotation {
	if outputItem.Text == nil {
		return annotations
	}

	textRuneOffset := *visibleTextRuneCount
	textContent.WriteString(*outputItem.Text)
	*visibleTextRuneCount += int64(utf8.RuneCountInString(*outputItem.Text))

	if len(outputItem.Annotations) == 0 {
		return annotations
	}

	for _, annotation := range outputItem.Annotations {
		annotations = append(annotations, annotationToLLM(annotation, textRuneOffset))
	}

	return annotations
}

func appendResponseWebSearchCallMetadata(metadata map[string]any, item Item) {
	if metadata == nil || item.ID == "" {
		return
	}
	call := Item{ID: item.ID, Type: item.Type, Status: item.Status}
	// Keep metadata snapshots immutable and update by ID: added, done and the
	// terminal response can all describe the same server-side invocation.
	previous, _ := metadata[responsesWebSearchCallsTransformerMetadataKey].([]Item)
	calls := append([]Item(nil), previous...)
	for i, existing := range calls {
		if existing.ID != call.ID {
			continue
		}
		call.Action = mergeWebSearchAction(existing.Action, item.Action)
		if call.Status == nil || (existing.Status != nil && (*existing.Status == "completed" || *existing.Status == "failed")) {
			call.Status = existing.Status
		}
		calls[i] = call
		metadata[responsesWebSearchCallsTransformerMetadataKey] = calls
		return
	}
	call.Action = mergeWebSearchAction(nil, item.Action)
	metadata[responsesWebSearchCallsTransformerMetadataKey] = append(calls, call)
}

func mergeWebSearchAction(previous, incoming *ItemAction) *ItemAction {
	var actionCopy *ItemAction
	if incoming != nil && incoming.WebSearch != nil {
		action := *incoming.WebSearch
		action.Queries = append([]string(nil), action.Queries...)
		action.Sources = append([]WebSearchSource(nil), action.Sources...)
		actionCopy = NewWebSearchAction(&action)
	}
	if actionCopy == nil {
		actionCopy = previous
	} else if previous != nil && previous.WebSearch != nil {
		earlier := previous.WebSearch
		action := actionCopy.WebSearch
		if action.Type == "" {
			action.Type = earlier.Type
		}
		if action.Query == "" {
			action.Query = earlier.Query
		}
		if len(action.Queries) == 0 {
			action.Queries = append([]string(nil), earlier.Queries...)
		}
		sources := append([]WebSearchSource(nil), earlier.Sources...)
		for _, source := range action.Sources {
			index := -1
			for j, old := range sources {
				if old.URL == source.URL {
					index = j
					break
				}
			}
			if index < 0 {
				sources = append(sources, source)
			} else {
				if source.Title != "" {
					sources[index].Title = source.Title
				}
				if source.Type != "" {
					sources[index].Type = source.Type
				}
			}
		}
		action.Sources = sources
	}

	return actionCopy
}

// convertOutputToMessage converts Responses API output items into an llm.Message.
// It aggregates text, reasoning, tool calls, image generation,
// compaction and compaction_summary items from the response output.
func convertOutputToMessage(output []Item, transformerMetadata map[string]any) llm.Message {
	var (
		contentParts         []llm.MessageContentPart
		textContent          strings.Builder
		reasoningContent     strings.Builder
		reasoningSignature   *string
		reasoningItems       []llm.ReasoningItem
		messageID            string
		toolCalls            []llm.ToolCall
		annotations          []llm.Annotation
		visibleTextRuneCount int64
	)

	flushText := func() {
		if textContent.Len() == 0 {
			return
		}

		contentParts = append(contentParts, llm.MessageContentPart{
			Type: "text",
			Text: lo.ToPtr(textContent.String()),
		})
		textContent.Reset()
	}

	for _, outputItem := range output {
		switch outputItem.Type {
		case "message":
			if messageID == "" {
				messageID = outputItem.ID
			}

			if outputItem.Content == nil {
				continue
			}
			for _, contentItem := range outputItem.Content.Items {
				if contentItem.Type == "output_text" {
					annotations = appendOutputText(&textContent, &visibleTextRuneCount, annotations, contentItem)
				}
			}
		case "output_text":
			annotations = appendOutputText(&textContent, &visibleTextRuneCount, annotations, outputItem)
		case "function_call":
			toolCalls = append(toolCalls, llm.ToolCall{
				ID:   outputItem.CallID,
				Type: "function",
				Function: llm.FunctionCall{
					Name:      flatFunctionName(outputItem.Namespace, outputItem.Name),
					Namespace: outputItem.Namespace,
					Arguments: outputItem.Arguments,
				},
			})
		case "custom_tool_call":
			inputStr := ""
			if outputItem.Input != nil {
				inputStr = *outputItem.Input
			}

			toolCalls = append(toolCalls, llm.ToolCall{
				ID:   outputItem.CallID,
				Type: llm.ToolTypeResponsesCustomTool,
				ResponseCustomToolCall: &llm.ResponseCustomToolCall{
					CallID: outputItem.CallID,
					Name:   outputItem.Name,
					Input:  inputStr,
				},
			})
		case "reasoning":
			var itemReasoning strings.Builder
			for _, summary := range outputItem.Summary {
				reasoningContent.WriteString(summary.Text)
				itemReasoning.WriteString(summary.Text)
			}
			if itemReasoning.Len() == 0 && outputItem.Content != nil {
				if outputItem.Content.Text != nil {
					reasoningContent.WriteString(*outputItem.Content.Text)
					itemReasoning.WriteString(*outputItem.Content.Text)
				}
				for _, part := range outputItem.Content.Items {
					if part.Text != nil && (part.Type == "" || part.Type == "reasoning_text" || part.Type == "summary_text" || part.Type == "text") {
						reasoningContent.WriteString(*part.Text)
						itemReasoning.WriteString(*part.Text)
					}
				}
			}
			if itemReasoning.Len() == 0 && outputItem.ReasoningContent != nil {
				if outputItem.ReasoningContent.Text != nil {
					reasoningContent.WriteString(*outputItem.ReasoningContent.Text)
					itemReasoning.WriteString(*outputItem.ReasoningContent.Text)
				}
				for _, part := range outputItem.ReasoningContent.Items {
					reasoningContent.WriteString(part.Text)
					itemReasoning.WriteString(part.Text)
				}
			}

			itemSignature := ""
			if outputItem.EncryptedContent != nil && *outputItem.EncryptedContent != "" {
				reasoningSignature = shared.EncodeOpenAIEncryptedContent(outputItem.EncryptedContent)
				itemSignature = lo.FromPtr(reasoningSignature)
			}
			if itemReasoning.Len() > 0 || itemSignature != "" {
				reasoningItems = append(reasoningItems, llm.ReasoningItem{
					ID:        outputItem.ID,
					Content:   itemReasoning.String(),
					Signature: itemSignature,
				})
			}
		case "image_generation_call":
			flushText()

			imageOutputFormat := "png"

			if transformerMetadata != nil {
				if imgFmt, ok := transformerMetadata["image_output_format"].(string); ok && imgFmt != "" {
					imageOutputFormat = imgFmt
				}
			}

			if outputItem.Result != nil && *outputItem.Result != "" {
				contentParts = append(contentParts, llm.MessageContentPart{
					Type: "image_url",
					ImageURL: &llm.ImageURL{
						URL: `data:image/` + imageOutputFormat + `;base64,` + *outputItem.Result,
					},
					TransformerMetadata: map[string]any{
						"background":    outputItem.Background,
						"output_format": outputItem.OutputFormat,
						"quality":       outputItem.Quality,
						"size":          outputItem.Size,
					},
				})
			}
		case "web_search_call":
			appendResponseWebSearchCallMetadata(transformerMetadata, outputItem)
		case "compaction", "compaction_summary":
			flushText()

			encryptedContent := ""
			if outputItem.EncryptedContent != nil {
				encryptedContent = *outputItem.EncryptedContent
			}

			contentParts = append(contentParts, llm.MessageContentPart{
				Type: outputItem.Type,
				Compact: &llm.CompactContent{
					ID:               outputItem.ID,
					EncryptedContent: encryptedContent,
					CreatedBy:        outputItem.CreatedBy,
				},
			})
		case "input_image":
			flushText()

			if outputItem.ImageURL != nil && *outputItem.ImageURL != "" {
				contentParts = append(contentParts, llm.MessageContentPart{
					Type: "image_url",
					ImageURL: &llm.ImageURL{
						URL: *outputItem.ImageURL,
					},
				})
			}
		}
	}

	flushText()

	msg := llm.Message{
		ID:          messageID,
		Role:        "assistant",
		ToolCalls:   toolCalls,
		Annotations: annotations,
	}

	if reasoningContent.Len() > 0 {
		msg.ReasoningContent = lo.ToPtr(reasoningContent.String())
	}

	if reasoningSignature != nil {
		msg.ReasoningSignature = reasoningSignature
	}
	if len(reasoningItems) > 0 {
		msg.ReasoningItems = reasoningItems
	}

	if len(contentParts) == 1 && contentParts[0].Type == "text" && len(toolCalls) == 0 {
		msg.Content = llm.MessageContent{
			Content: contentParts[0].Text,
		}
	} else if len(contentParts) > 0 {
		msg.Content = llm.MessageContent{
			MultipleContent: contentParts,
		}
	}

	return msg
}
