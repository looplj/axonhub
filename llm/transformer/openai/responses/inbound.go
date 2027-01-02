package responses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"strings"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/internal/pkg/xmap"
	"github.com/looplj/axonhub/llm/internal/pkg/xurl"
	"github.com/looplj/axonhub/llm/transformer"
)

var (
	_ transformer.Inbound            = (*InboundTransformer)(nil)
	_ transformer.PassThroughInbound = (*InboundTransformer)(nil)
)

// InboundTransformer implements transformer.Inbound for OpenAI Responses API format.
type InboundTransformer struct {
	webSocket bool
}

// NewInboundTransformer creates a new OpenAI Responses InboundTransformer.
func NewInboundTransformer() *InboundTransformer {
	return &InboundTransformer{}
}

func NewWebSocketInboundTransformer() *InboundTransformer {
	return &InboundTransformer{webSocket: true}
}

// APIFormat returns the API format of the transformer.
func (t *InboundTransformer) APIFormat() llm.APIFormat {
	if t.webSocket {
		return llm.APIFormatOpenAIResponseWebSocket
	}
	return llm.APIFormatOpenAIResponse
}

// ExtractRequestMetadata extracts minimal routing metadata from an OpenAI Responses
// API HTTP request without converting the full body into llm.Request.
func (t *InboundTransformer) ExtractRequestMetadata(_ context.Context, httpReq *httpclient.Request) (*transformer.InboundRequestMetadata, error) {
	if httpReq == nil {
		return nil, fmt.Errorf("%w: http request is nil", transformer.ErrInvalidRequest)
	}

	if len(httpReq.Body) == 0 {
		return nil, fmt.Errorf("%w: request body is empty", transformer.ErrInvalidRequest)
	}

	body := httpReq.Body
	if t.webSocket {
		adapted, err := AdaptRequestBody(httpReq.Body, t.APIFormat(), llm.APIFormatOpenAIResponse)
		if err != nil {
			return nil, err
		}
		body = adapted
	}

	if gjson.GetBytes(body, "stream_id").Exists() {
		return nil, &llm.ResponseError{
			StatusCode: http.StatusBadRequest,
			Detail: llm.ErrorDetail{
				Message: "Unsupported parameter: stream_id",
				Type:    "invalid_request_error",
				Param:   "stream_id",
			},
		}
	}

	contentType := httpReq.Headers.Get("Content-Type")
	if contentType != "" && !strings.Contains(strings.ToLower(contentType), "application/json") {
		return nil, fmt.Errorf("%w: unsupported content type: %s", transformer.ErrInvalidRequest, contentType)
	}

	if !gjson.ValidBytes(body) {
		return nil, fmt.Errorf("%w: invalid responses api request json", transformer.ErrInvalidRequest)
	}

	model := gjson.GetBytes(body, "model").String()
	if model == "" {
		return nil, fmt.Errorf("%w: model is required", transformer.ErrInvalidRequest)
	}

	var stream *bool
	if s := gjson.GetBytes(body, "stream"); s.Exists() {
		stream = lo.ToPtr(s.Bool())
	}

	return &transformer.InboundRequestMetadata{
		APIFormat:       t.APIFormat(),
		RequestType:     llm.RequestTypeChat,
		Model:           model,
		Stream:          stream,
		ReasoningEffort: gjson.GetBytes(body, "reasoning.effort").String(),
	}, nil
}

// TransformRequest transforms OpenAI Responses API HTTP request to llm.Request.
func (t *InboundTransformer) TransformRequest(ctx context.Context, httpReq *httpclient.Request) (*llm.Request, error) {
	if httpReq == nil {
		return nil, fmt.Errorf("%w: http request is nil", transformer.ErrInvalidRequest)
	}

	if len(httpReq.Body) == 0 {
		return nil, fmt.Errorf("%w: request body is empty", transformer.ErrInvalidRequest)
	}
	if t.webSocket {
		body, err := AdaptRequestBody(httpReq.Body, t.APIFormat(), llm.APIFormatOpenAIResponse)
		if err != nil {
			return nil, err
		}
		cloned := *httpReq
		cloned.Body = body
		httpReq = &cloned
	}
	if gjson.GetBytes(httpReq.Body, "stream_id").Exists() {
		return nil, &llm.ResponseError{
			StatusCode: http.StatusBadRequest,
			Detail: llm.ErrorDetail{
				Message: "Unsupported parameter: stream_id",
				Type:    "invalid_request_error",
				Param:   "stream_id",
			},
		}
	}

	// Check content type
	contentType := httpReq.Headers.Get("Content-Type")
	if contentType != "" && !strings.Contains(strings.ToLower(contentType), "application/json") {
		return nil, fmt.Errorf("%w: unsupported content type: %s", transformer.ErrInvalidRequest, contentType)
	}

	var req Request
	if err := json.Unmarshal(httpReq.Body, &req); err != nil {
		return nil, fmt.Errorf("%w: failed to decode responses api request: %w", transformer.ErrInvalidRequest, err)
	}

	// Validate required fields
	if req.Model == "" {
		return nil, fmt.Errorf("%w: model is required", transformer.ErrInvalidRequest)
	}

	converted, err := convertToLLMRequest(&req, httpReq.Body)
	if err != nil {
		return nil, err
	}
	converted.APIFormat = t.APIFormat()
	return converted, nil
}

// TransformResponse transforms llm.Response to OpenAI Responses API HTTP response.
func (t *InboundTransformer) TransformResponse(ctx context.Context, chatResp *llm.Response) (*httpclient.Response, error) {
	if chatResp == nil {
		return nil, fmt.Errorf("chat completion response is nil")
	}

	// Convert to Responses API format
	resp := convertToResponsesAPIResponse(mapResponseFunctionNames(chatResp, false))

	body, err := json.Marshal(resp)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal responses api response: %w", err)
	}

	return &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
		Headers: http.Header{
			"Content-Type":  []string{"application/json"},
			"Cache-Control": []string{"no-cache"},
		},
	}, nil
}

type ResponseError struct {
	Error ResponseErrorDetail `json:"error"`
}

type ResponseErrorDetail struct {
	Message string `json:"message"`
	Type    string `json:"type"`
	Code    string `json:"code,omitempty"`
	Param   string `json:"param,omitempty"`
}

// TransformError transforms LLM error response to HTTP error response in Responses API format.
func (t *InboundTransformer) TransformError(ctx context.Context, rawErr error) *httpclient.Error {
	if rawErr == nil {
		return &httpclient.Error{
			StatusCode: http.StatusInternalServerError,
			Status:     http.StatusText(http.StatusInternalServerError),
			Body:       xjson.MustMarshal(&ResponseError{Error: ResponseErrorDetail{Message: "internal server error", Type: "internal_error"}}),
		}
	}

	if errors.Is(rawErr, transformer.ErrInvalidModel) {
		return &httpclient.Error{
			StatusCode: http.StatusUnprocessableEntity,
			Status:     http.StatusText(http.StatusUnprocessableEntity),
			Body:       xjson.MustMarshal(&ResponseError{Error: ResponseErrorDetail{Message: rawErr.Error(), Type: "invalid_model_error"}}),
		}
	}

	if llmErr, ok := errors.AsType[*llm.ResponseError](rawErr); ok {
		errResp := ResponseError{
			Error: ResponseErrorDetail{
				Message: llmErr.Detail.Message,
				Type:    llmErr.Detail.Type,
				Code:    llmErr.Detail.Code,
				Param:   llmErr.Detail.Param,
			},
		}

		return &httpclient.Error{
			StatusCode: llmErr.StatusCode,
			Status:     http.StatusText(llmErr.StatusCode),
			Body:       xjson.MustMarshal(&errResp),
		}
	}

	if httpErr, ok := errors.AsType[*httpclient.Error](rawErr); ok {
		return httpErr
	}

	// Handle validation errors
	if errors.Is(rawErr, transformer.ErrInvalidRequest) {
		errResp := ResponseError{
			Error: ResponseErrorDetail{
				Message: rawErr.Error(),
				Type:    "invalid_request_error",
			},
		}

		return &httpclient.Error{
			StatusCode: http.StatusBadRequest,
			Status:     http.StatusText(http.StatusBadRequest),
			Body:       xjson.MustMarshal(&errResp),
		}
	}

	errResp := ResponseError{
		Error: ResponseErrorDetail{
			Message: rawErr.Error(),
			Type:    "internal_error",
		},
	}

	return &httpclient.Error{
		StatusCode: http.StatusInternalServerError,
		Status:     http.StatusText(http.StatusInternalServerError),
		Body:       xjson.MustMarshal(&errResp),
	}
}

// convertToLLMRequest converts OpenAI Responses API Request to llm.Request.
func convertToLLMRequest(req *Request, rawBody ...[]byte) (*llm.Request, error) {
	chatReq := &llm.Request{
		Model:               req.Model,
		Temperature:         req.Temperature,
		Stream:              req.Stream,
		Metadata:            maps.Clone(req.Metadata),
		RequestType:         llm.RequestTypeChat,
		APIFormat:           llm.APIFormatOpenAIResponse,
		MaxCompletionTokens: req.MaxOutputTokens,
		User:                req.User,
		Store:               req.Store,
		TopLogprobs:         req.TopLogprobs,
		TopP:                req.TopP,
		SafetyIdentifier:    req.SafetyIdentifier,
		ServiceTier:         req.ServiceTier,
		ParallelToolCalls:   req.ParallelToolCalls,
		PromptCacheKey:      req.PromptCacheKey,
		PreviousResponseID:  req.PreviousResponseID,
		TransformerMetadata: map[string]any{},
		TransformOptions:    llm.TransformOptions{},
	}

	// Store help fields in TransformerMetadata
	if len(req.Include) > 0 {
		chatReq.TransformerMetadata["include"] = req.Include
	}

	if req.MaxToolCalls != nil {
		chatReq.TransformerMetadata["max_tool_calls"] = req.MaxToolCalls
	}

	if req.PromptCacheRetention != nil {
		chatReq.TransformerMetadata["prompt_cache_retention"] = req.PromptCacheRetention
	}

	if req.Truncation != nil {
		chatReq.TransformerMetadata["truncation"] = req.Truncation
	}

	// Convert reasoning
	if req.Reasoning != nil {
		if req.Reasoning.Effort != "" {
			chatReq.ReasoningEffort = req.Reasoning.Effort
		}

		if req.Reasoning.MaxTokens != nil {
			chatReq.ReasoningBudget = req.Reasoning.MaxTokens
		}

		// Priority: summary > generate_summary
		if req.Reasoning.Summary != "" {
			chatReq.ReasoningSummary = lo.ToPtr(req.Reasoning.Summary)
		} else if req.Reasoning.GenerateSummary != "" {
			chatReq.ReasoningSummary = lo.ToPtr(req.Reasoning.GenerateSummary)
		}
	}

	// Convert stream options
	if req.StreamOptions != nil {
		chatReq.StreamOptions = &llm.StreamOptions{}
		if req.StreamOptions.IncludeObfuscation != nil {
			chatReq.TransformerMetadata["include_obfuscation"] = req.StreamOptions.IncludeObfuscation
		}
	}

	if len(req.Tools) > 0 {
		tools, err := convertToolsToLLM(req.Tools)
		if err != nil {
			return nil, err
		}
		chatReq.Tools = tools
	}

	// Convert instructions to system message
	messages := make([]llm.Message, 0)
	if req.Instructions != "" {
		messages = append(messages, llm.Message{
			Role: "system",
			Content: llm.MessageContent{
				Content: lo.ToPtr(req.Instructions),
			},
		})
	}

	// Decode native tool identities before normalizing their names below.
	if req.Input.Items != nil {
		chatReq.TransformOptions.ArrayInputs = lo.ToPtr(true)
	}

	inputMessages, err := convertInputToMessages(&req.Input)
	if err != nil {
		return nil, err
	}

	messages = append(messages, inputMessages...)

	chatReq.Messages = messages

	// Preserve tool selection independently of namespace declaration normalization.
	chatReq.ToolChoice = convertToolChoiceToLLM(req.ToolChoice)

	// Convert text format to response format
	if req.Text != nil && req.Text.Format != nil && req.Text.Format.Type != "" {
		chatReq.ResponseFormat = &llm.ResponseFormat{
			Type: req.Text.Format.Type,
		}

		// Reconstruct json_schema from TextFormat fields
		if req.Text.Format.Type == "json_schema" && req.Text.Format.Name != "" {
			jsonSchema := rawJSONSchema{
				Name:        req.Text.Format.Name,
				Description: req.Text.Format.Description,
				Schema:      req.Text.Format.Schema,
				Strict:      req.Text.Format.Strict,
			}
			if data, err := json.Marshal(jsonSchema); err == nil {
				chatReq.ResponseFormat.JSONSchema = data
			}
		}
	}

	// Convert text verbosity
	if req.Text != nil {
		chatReq.Verbosity = req.Text.Verbosity
	}

	if len(rawBody) > 0 {
		attachOpenAIResponsesRequestExtensions(chatReq, req, rawBody[0])
	}

	result, err := flattenRequestFunctionNames(chatReq)
	if err != nil {
		return nil, err
	}
	result.TransformerMetadata = namespaceMetadata(result)
	return result, nil
}

// convertToolChoiceToLLM preserves Responses tool selection without imposing
// Chat Completions naming or selection restrictions on other outbounds.
func convertToolChoiceToLLM(src *ToolChoice) *llm.ToolChoice {
	if src == nil {
		return nil
	}
	result := &llm.ToolChoice{ToolChoice: src.Mode}
	if src.Type != nil {
		result.NamedToolChoice = &llm.NamedToolChoice{
			Type:     *src.Type,
			Function: llm.ToolFunction{Name: lo.FromPtr(src.Name)},
		}
	}
	for _, opt := range src.Tools {
		result.Tools = append(result.Tools, llm.ToolOption{Type: opt.Type, Name: opt.Name})
	}
	return result
}

// convertInputToMessages converts Responses API input to llm.Message slice.
// It merges consecutive tool calls while preserving native local function names.
// Request and response boundaries encode names when entering the unified model.
func convertInputToMessages(input *Input) ([]llm.Message, error) {
	if input == nil {
		return nil, nil
	}

	// If input is a simple text string
	if input.Text != nil {
		return []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{
					Content: input.Text,
				},
			},
		}, nil
	}

	// If input is an array of items
	messages := make([]llm.Message, 0, len(input.Items))
	// The first item of each message maps to its one-based Chat position.
	// This also marks tool results collected ahead of the input cursor.
	emitted := make([]int, len(input.Items))
	i := 0

	for i < len(input.Items) {
		if emitted[i] != 0 {
			i++
			continue
		}

		item := &input.Items[i]

		// Handle reasoning item - merge with subsequent function_call or text items
		if item.Type == "reasoning" {
			msg, consumed, err := convertReasoningWithFollowing(input.Items, i)
			if err != nil {
				return nil, err
			}

			if msg != nil {
				messages = append(messages, *msg)
				emitted[i] = len(messages)

				outputs, err := collectToolCallOutputs(input.Items, emitted, i+consumed, len(messages), msg.ToolCalls)
				if err != nil {
					return nil, err
				}
				messages = append(messages, outputs...)
			}

			i += consumed

			continue
		}

		if item.Type == "function_call" || item.Type == "custom_tool_call" {
			msg := llm.Message{Role: "assistant"}
			emitted[i] = len(messages) + 1

			for i < len(input.Items) {
				callItem := &input.Items[i]
				if callItem.Type != "function_call" && callItem.Type != "custom_tool_call" {
					break
				}

				msg.ToolCalls = append(msg.ToolCalls, convertInputToolCall(callItem))
				i++
			}

			messages = append(messages, msg)

			outputs, err := collectToolCallOutputs(input.Items, emitted, i, len(messages), msg.ToolCalls)
			if err != nil {
				return nil, err
			}
			messages = append(messages, outputs...)

			continue
		}

		// Handle regular items
		msg, err := convertItemToMessage(item)
		if err != nil {
			return nil, err
		}

		if msg != nil {
			messages = append(messages, *msg)
			emitted[i] = len(messages)
		}
		i++
	}

	recordResponseOrder(messages, emitted)
	return messages, nil
}

// recordResponseOrder keeps only runs where Chat moved results across other
// messages. Positions are local to the run so separately decoded histories
// can be concatenated without mixing their indexes.
func recordResponseOrder(messages []llm.Message, emitted []int) {
	order := emitted[:0]
	for _, pos := range emitted {
		if pos != 0 {
			order = append(order, pos-1)
		}
	}

	for start := 0; start < len(order); {
		if order[start] == start {
			start++
			continue
		}

		// Include overlapping moves in the same permutation.
		end := order[start]
		for i := start + 1; i <= end; i++ {
			end = max(end, order[i])
		}
		group := &llm.ResponsesMessageGroup{InputOrder: make([]int, end-start+1)}
		positions := make([]llm.ResponsesMessageOrder, len(group.InputOrder))
		for i, pos := range order[start : end+1] {
			group.InputOrder[i] = pos - start
			positions[i] = llm.ResponsesMessageOrder{Group: group, GroupedIndex: i}
			messages[start+i].ResponsesOrder = &positions[i]
		}
		start = end + 1
	}
}

// collectToolCallOutputs returns the tool results belonging to toolCalls, in input
// order, and marks them emitted. Chat-compatible upstreams reject a tool message
// that is not adjacent to the assistant message carrying its tool_calls, while the
// Responses API lets a client place a message item between a call and its output.
// Outputs belonging to a different assistant message are left where they are.
func collectToolCallOutputs(items []Item, emitted []int, from, offset int, toolCalls []llm.ToolCall) ([]llm.Message, error) {
	pending := lo.KeyBy(
		lo.Filter(toolCalls, func(toolCall llm.ToolCall, _ int) bool { return toolCall.ID != "" }),
		func(toolCall llm.ToolCall) string { return toolCall.ID },
	)
	if len(pending) == 0 {
		return nil, nil
	}

	var outputs []llm.Message
	for j := from; j < len(items) && len(pending) > 0; j++ {
		if emitted[j] != 0 {
			continue
		}

		item := &items[j]
		if item.Type != "function_call_output" && item.Type != "custom_tool_call_output" {
			continue
		}
		if _, ok := pending[item.CallID]; !ok {
			continue
		}

		msg, err := convertItemToMessage(item)
		if err != nil {
			return nil, err
		}
		if msg != nil {
			outputs = append(outputs, *msg)
			emitted[j] = offset + len(outputs)
		}

		delete(pending, item.CallID)
	}

	return outputs, nil
}

// convertReasoningWithFollowing converts a reasoning item and merges it with subsequent
// function_call items or text content into a single assistant message.
// Returns the merged message and the number of items consumed.
func convertReasoningWithFollowing(items []Item, startIdx int) (*llm.Message, int, error) {
	if startIdx >= len(items) || items[startIdx].Type != "reasoning" {
		return nil, 0, nil
	}

	msg := &llm.Message{Role: "assistant"}
	consumed := 0

	// Collect all consecutive reasoning items before looking for the assistant
	// content or tool call they belong to. Each item keeps its own ID, summary,
	// and opaque encrypted content.
	for i := startIdx; i < len(items) && items[i].Type == "reasoning"; i++ {
		reasoningItem := &items[i]
		var reasoningText strings.Builder
		for _, summary := range reasoningItem.Summary {
			reasoningText.WriteString(summary.Text)
		}

		msg.ReasoningItems = append(msg.ReasoningItems, llm.ReasoningItem{
			ID:        reasoningItem.ID,
			Content:   reasoningText.String(),
			Signature: lo.FromPtr(reasoningItem.EncryptedContent),
		})
		consumed++
	}

	// Keep scalar fallbacks for Chat-compatible upstreams, which do not consume
	// ReasoningItems. The item slice remains authoritative for Responses replay.
	var aggregateReasoning strings.Builder
	for _, item := range msg.ReasoningItems {
		aggregateReasoning.WriteString(item.Content)
	}
	if aggregateReasoning.Len() > 0 {
		msg.ReasoningContent = lo.ToPtr(aggregateReasoning.String())
	}
	if signature := msg.ReasoningItems[len(msg.ReasoningItems)-1].Signature; signature != "" {
		msg.ReasoningSignature = lo.ToPtr(signature)
	}

	// Look ahead for subsequent function_call items and assistant content to merge.
	var mergedAssistantMessage bool
	for i := startIdx + consumed; i < len(items); i++ {
		nextItem := &items[i]

		switch nextItem.Type {
		case "function_call", "custom_tool_call":
			msg.ToolCalls = append(msg.ToolCalls, convertInputToolCall(nextItem))
			consumed++

		case "message", "input_text", "":
			// A Chat message has only one content field. Even without a phase,
			// consuming a second assistant item would overwrite the first.
			if nextItem.Role != "assistant" || mergedAssistantMessage {
				return msg, consumed, nil
			}
			if nextItem.Content != nil || nextItem.Text != nil {
				for j := range msg.ToolCalls {
					msg.ToolCalls[j].ResponsesBeforeContent = true
				}
			}
			applyMessageItem(msg, nextItem)
			mergedAssistantMessage = true
			consumed++

		default:
			// Any other type (including function_call_output), stop merging
			return msg, consumed, nil
		}
	}

	return msg, consumed, nil
}

func applyMessageItem(msg *llm.Message, item *Item) {
	msg.ID = item.ID
	if msg.Role == "assistant" {
		msg.ResponsesPhase = item.Phase
	}

	if item.isOutputMessageContent() {
		msg.Content = convertContentItemsToMessageContent(item.GetContentItems())
	} else if item.Content != nil {
		msg.Content = convertToMessageContent(*item.Content)
		// Only an originally empty array represents an empty message.
		// Unsupported parts may all have been dropped during conversion.
		if len(item.Content.Items) > 0 && len(msg.Content.MultipleContent) == 0 {
			msg.Content.MultipleContent = nil
		}
	} else if item.Text != nil {
		msg.Content = llm.MessageContent{Content: item.Text}
	}
}

func convertInputToolCall(item *Item) llm.ToolCall {
	call := llm.ToolCall{
		ID:                  item.CallID,
		ResponsesItemID:     item.ID,
		ResponsesItemStatus: item.Status,
	}
	if item.Type == "custom_tool_call" {
		call.Type = llm.ToolTypeResponsesCustomTool
		call.ResponseCustomToolCall = &llm.ResponseCustomToolCall{
			CallID: item.CallID,
			Name:   item.Name,
			Input:  lo.FromPtr(item.Input),
		}
	} else {
		call.Type = llm.ToolTypeFunction
		call.Function = llm.FunctionCall{
			Name:      item.Name,
			Namespace: item.Namespace,
			Arguments: item.Arguments,
		}
	}
	return call
}

// convertItemToMessage converts a single input item to an llm.Message.
func convertItemToMessage(item *Item) (*llm.Message, error) {
	if item == nil {
		return nil, nil
	}

	switch item.Type {
	case "message", "input_text", "":
		msg := &llm.Message{Role: item.Role}
		applyMessageItem(msg, item)

		return msg, nil
	case "input_image":
		// Input image as a standalone item
		if item.ImageURL != nil {
			return &llm.Message{
				Role: lo.Ternary(item.Role != "", item.Role, "user"),
				Content: llm.MessageContent{
					MultipleContent: []llm.MessageContentPart{
						{
							Type: "image_url",
							ImageURL: &llm.ImageURL{
								URL:    *item.ImageURL,
								Detail: item.Detail,
							},
						},
					},
				},
			}, nil
		}

		return nil, nil
	case "input_file":
		return responseInputFileMessage(item), nil

	case "function_call_output":
		if item.Output == nil {
			return nil, fmt.Errorf("%w: %s", transformer.ErrInvalidRequest, "function_call_output item must have non-nil Output")
		}
		// Function call output - convert to tool message
		msg := &llm.Message{
			ID:         item.ID,
			Role:       "tool",
			ToolCallID: lo.ToPtr(item.CallID),
			Content:    convertToMessageContent(*item.Output),
		}
		if item.Name != "" {
			msg.ToolCallName = lo.ToPtr(item.Name)
		}

		return msg, nil

	case "custom_tool_call_output":
		if item.Output == nil {
			return nil, fmt.Errorf("%w: %s", transformer.ErrInvalidRequest, "custom_tool_call_output item must have non-nil Output")
		}
		// Custom tool call output - convert to tool message
		msg := &llm.Message{
			ID:         item.ID,
			Role:       "tool",
			ToolCallID: lo.ToPtr(item.CallID),
			Content:    convertToMessageContent(*item.Output),
		}
		if item.Name != "" {
			msg.ToolCallName = lo.ToPtr(item.Name)
		}

		return msg, nil

	case "reasoning":
		// Reasoning is handled by convertReasoningWithFollowing in convertInputToMessages
		// This case should not be reached in normal flow, but return nil to skip if it does
		return nil, nil

	case "compaction", "compaction_summary":
		return compactionMessageFromItem(item, item.Type), nil

	default:
		// Skip unknown types
		return nil, nil
	}
}

func convertToMessageContent(content Input) llm.MessageContent {
	items := convertToMessageContentParts(content)
	// If only one text item, return simple Content
	if len(items) == 1 && (items[0].Type == "text" || items[0].Type == "input_text") && items[0].Text != nil {
		return llm.MessageContent{
			Content: items[0].Text,
		}
	}

	return llm.MessageContent{
		MultipleContent: items,
	}
}

// convertContentItemsToMessageContent converts []ContentItem to llm.MessageContent.
// This handles the output message format where content is an array of ContentItem.
func convertContentItemsToMessageContent(items []ContentItem) llm.MessageContent {
	// If only one text item, return simple Content
	if len(items) == 1 && (items[0].Type == "output_text" || items[0].Type == "input_text" || items[0].Type == "text") {
		return llm.MessageContent{
			Content: lo.ToPtr(items[0].Text),
		}
	}

	// Convert to MultipleContent
	parts := make([]llm.MessageContentPart, 0, len(items))
	for _, item := range items {
		switch item.Type {
		case "output_text", "input_text", "text":
			parts = append(parts, llm.MessageContentPart{
				Type: "text",
				Text: lo.ToPtr(item.Text),
			})
		}
	}

	return llm.MessageContent{
		MultipleContent: parts,
	}
}

// convertToMessageContentParts converts content items to []llm.MessageContentPart.
func convertToMessageContentParts(input Input) []llm.MessageContentPart {
	if input.Text != nil {
		return []llm.MessageContentPart{
			{
				Type: "input_text",
				Text: input.Text,
			},
		}
	}

	parts := make([]llm.MessageContentPart, 0, len(input.Items))
	for i := range input.Items {
		part, err := convertContentItemToPart(&input.Items[i])
		if err != nil || part == nil {
			continue
		}

		parts = append(parts, *part)
	}

	return parts
}

// convertContentItemToPart converts a content item to llm.MessageContentPart.
func convertContentItemToPart(item *Item) (*llm.MessageContentPart, error) {
	if item == nil {
		return nil, nil
	}

	switch item.Type {
	case "input_text", "text", "output_text":
		if item.Text != nil {
			return &llm.MessageContentPart{
				ID:   item.ID,
				Type: "text",
				Text: item.Text,
			}, nil
		}

		return nil, nil

	case "input_image":
		if item.ImageURL != nil {
			return &llm.MessageContentPart{
				ID:   item.ID,
				Type: "image_url",
				ImageURL: &llm.ImageURL{
					URL:    *item.ImageURL,
					Detail: item.Detail,
				},
			}, nil
		}

		return nil, nil

	case "input_file":
		message := responseInputFileMessage(item)
		if message == nil || len(message.Content.MultipleContent) == 0 {
			return nil, nil
		}
		return &message.Content.MultipleContent[0], nil

	case "compaction", "compaction_summary":
		return compactionContentPartFromItem(item, item.Type), nil

	default:
		return nil, nil
	}
}

func responseInputFileMessage(item *Item) *llm.Message {
	document := &llm.DocumentURL{
		FileID:   lo.FromPtr(item.FileID),
		Filename: lo.FromPtr(item.Filename),
	}
	if item.FileData != nil {
		document.URL = *item.FileData
	} else if item.FileURL != nil {
		document.URL = *item.FileURL
	}
	if parsed := xurl.ParseDataURL(document.URL); parsed != nil {
		document.MIMEType = parsed.MediaType
	}
	if document.URL == "" && document.FileID == "" {
		return nil
	}

	return &llm.Message{
		Role: lo.Ternary(item.Role != "", item.Role, "user"),
		Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{{
			ID:       item.ID,
			Type:     "document",
			Document: document,
		}}},
	}
}

// convertToolsToLLM converts Responses API tools to llm.Tool slice.
func convertToolsToLLM(tools []Tool) ([]llm.Tool, error) {
	result := make([]llm.Tool, 0, len(tools))

	for _, tool := range tools {
		switch tool.Type {
		case "function":
			params, err := json.Marshal(tool.Parameters)
			if err != nil {
				return nil, fmt.Errorf("failed to marshal function parameters: %w", err)
			}

			result = append(result, llm.Tool{
				Type: "function",
				Function: llm.Function{
					Name:        tool.Name,
					Description: tool.Description,
					Parameters:  params,
					Strict:      tool.Strict,
				},
			})

		case "image_generation":
			result = append(result, llm.Tool{
				Type: llm.ToolTypeImageGeneration,
				ImageGeneration: &llm.ImageGeneration{
					Background:        tool.Background,
					InputFidelity:     tool.InputFidelity,
					Moderation:        tool.Moderation,
					OutputCompression: tool.OutputCompression,
					OutputFormat:      tool.OutputFormat,
					PartialImages:     tool.PartialImages,
					Quality:           tool.Quality,
					Size:              tool.Size,
				},
			})

		case "web_search":
			webSearch := &llm.WebSearch{}
			if tool.Filters != nil {
				webSearch.AllowedDomains = append(webSearch.AllowedDomains, tool.Filters.AllowedDomains...)
			}
			if tool.UserLocation != nil {
				locationType := tool.UserLocation.Type
				if locationType == "" {
					locationType = "approximate"
				}
				webSearch.UserLocation = llm.WebSearchToolUserLocation{
					Type:     locationType,
					City:     tool.UserLocation.City,
					Country:  tool.UserLocation.Country,
					Region:   tool.UserLocation.Region,
					Timezone: tool.UserLocation.Timezone,
				}
			}
			result = append(result, llm.Tool{
				Type:      llm.ToolTypeWebSearch,
				WebSearch: webSearch,
			})

		case "custom":
			customTool := &llm.ResponseCustomTool{
				Name:        tool.Name,
				Description: tool.Description,
			}
			if tool.Format != nil {
				customTool.Format = &llm.ResponseCustomToolFormat{
					Type:       tool.Format.Type,
					Syntax:     tool.Format.Syntax,
					Definition: tool.Format.Definition,
				}
			}

			result = append(result, llm.Tool{
				Type:               llm.ToolTypeResponsesCustomTool,
				ResponseCustomTool: customTool,
			})

		case "namespace":
			for _, subTool := range tool.Tools {
				if subTool.Type != "function" {
					continue
				}

				params, err := json.Marshal(subTool.Parameters)
				if err != nil {
					return nil, fmt.Errorf("failed to marshal namespace tool parameters: %w", err)
				}

				result = append(result, llm.Tool{
					Type: "function",
					Function: llm.Function{
						Name:        subTool.Name,
						Namespace:   tool.Name,
						Description: subTool.Description,
						Parameters:  params,
						Strict:      subTool.Strict,
					},
				})
			}

		default:
			// Skip unsupported tool types
			continue
		}
	}

	return result, nil
}

func getResponseWebSearchCallsFromMetadata(metadata map[string]any) []Item {
	if len(metadata) == 0 {
		return nil
	}

	raw, ok := metadata[responsesWebSearchCallsTransformerMetadataKey]
	if !ok || raw == nil {
		return nil
	}

	items, ok := raw.([]Item)
	if !ok {
		data, err := json.Marshal(raw)
		if err != nil {
			return nil
		}

		if err := json.Unmarshal(data, &items); err != nil {
			return nil
		}
	}

	result := make([]Item, 0, len(items))
	for _, item := range items {
		if item.Type != "web_search_call" || item.ID == "" {
			continue
		}
		if item.Action == nil || item.Action.WebSearch == nil {
			result = append(result, Item{Type: item.Type, ID: item.ID, Status: item.Status})
			continue
		}

		src := item.Action.WebSearch
		result = append(result, Item{
			ID:     item.ID,
			Type:   item.Type,
			Status: item.Status,
			Action: NewWebSearchAction(&WebSearchAction{
				Type:    src.Type,
				Query:   src.Query,
				Queries: append([]string(nil), src.Queries...),
				Sources: append([]WebSearchSource(nil), src.Sources...),
			}),
		})
	}

	return result
}

func attachAnnotationsToFirstTextItem(items []Item, annotations []llm.Annotation) ([]Item, bool) {
	if len(items) == 0 || len(annotations) == 0 {
		return items, false
	}

	firstTextItemIdx := -1
	for i := range items {
		switch items[i].Type {
		case "output_text", "input_text", "text":
			firstTextItemIdx = i
		}

		if firstTextItemIdx >= 0 {
			break
		}
	}

	if firstTextItemIdx < 0 {
		return items, false
	}

	items[firstTextItemIdx].Annotations = lo.Map(annotations, func(annotation llm.Annotation, _ int) Annotation {
		result := Annotation{
			Type:       annotation.Type,
			StartIndex: annotation.StartIndex,
			EndIndex:   annotation.EndIndex,
		}

		if annotation.URLCitation != nil {
			result.URLCitation = &URLCitation{
				URL:   annotation.URLCitation.URL,
				Title: annotation.URLCitation.Title,
			}
		}

		return result
	})

	return items, true
}

// convertToResponsesAPIResponse converts llm.Response to Responses API Response.
func convertToResponsesAPIResponse(chatResp *llm.Response) *Response {
	resp := &Response{
		Object:             "response",
		ID:                 chatResp.ID,
		Model:              chatResp.Model,
		CreatedAt:          chatResp.Created,
		Output:             append([]Item(nil), getResponseWebSearchCallsFromMetadata(chatResp.TransformerMetadata)...),
		Status:             lo.ToPtr("completed"),
		PreviousResponseID: chatResp.PreviousResponseID,
	}

	// Convert usage
	resp.Usage = ConvertLLMUsageToResponsesUsage(chatResp.Usage)

	// Convert choices to output items
	for _, choice := range chatResp.Choices {
		var message *llm.Message
		if choice.Message != nil {
			message = choice.Message
		} else if choice.Delta != nil {
			message = choice.Delta
		}

		if message == nil {
			continue
		}

		messageItemID := message.ID
		if messageItemID == "" {
			messageItemID = generateItemID()
		}

		// Handle reasoning content. A message may carry multiple independently
		// signed reasoning items, each of which must remain a separate Responses
		// output item for a later tool-result request.
		resp.Output = append(resp.Output, buildReasoningItems(*message)...)

		// Handle tool calls (function calls and custom tool calls)
		if len(message.ToolCalls) > 0 {
			for _, toolCall := range message.ToolCalls {
				if toolCall.ResponseCustomToolCall != nil {
					resp.Output = append(resp.Output, Item{
						ID:     toolCall.ID,
						Type:   "custom_tool_call",
						CallID: toolCall.ResponseCustomToolCall.CallID,
						Name:   toolCall.ResponseCustomToolCall.Name,
						Input:  lo.ToPtr(toolCall.ResponseCustomToolCall.Input),
						Status: lo.ToPtr("completed"),
					})
				} else {
					resp.Output = append(resp.Output, Item{
						ID:        toolCall.ID,
						Type:      "function_call",
						CallID:    toolCall.ID,
						Name:      toolCall.Function.Name,
						Namespace: toolCall.Function.Namespace,
						Arguments: toolCall.Function.Arguments,
						Status:    lo.ToPtr("completed"),
					})
				}
			}
		}

		// Handle text content
		if message.Content.Content != nil && *message.Content.Content != "" {
			text := *message.Content.Content
			contentItems, _ := attachAnnotationsToFirstTextItem([]Item{{
				Type:        "output_text",
				Text:        &text,
				Annotations: []Annotation{},
			}}, message.Annotations)
			resp.Output = append(resp.Output, Item{
				ID:   messageItemID,
				Type: "message",
				Role: "assistant",
				Content: &Input{
					Items: contentItems,
				},
				Status: lo.ToPtr("completed"),
			})
		} else if len(message.Content.MultipleContent) > 0 {
			contentItems := make([]Item, 0)

			for _, part := range message.Content.MultipleContent {
				switch part.Type {
				case "text":
					if part.Text != nil {
						text := *part.Text
						contentItems = append(contentItems, Item{
							Type:        "output_text",
							Text:        &text,
							Annotations: []Annotation{},
						})
					}
				case "image_url":
					// Handle image output
					if part.ImageURL != nil {
						imageItem := Item{
							ID:           generateItemID(),
							Type:         "image_generation_call",
							Role:         "assistant",
							Result:       lo.ToPtr(xurl.ExtractBase64FromDataURL(part.ImageURL.URL)),
							Status:       lo.ToPtr("completed"),
							Background:   xmap.GetStringPtr(part.TransformerMetadata, "background"),
							OutputFormat: xmap.GetStringPtr(part.TransformerMetadata, "output_format"),
							Quality:      xmap.GetStringPtr(part.TransformerMetadata, "quality"),
							Size:         xmap.GetStringPtr(part.TransformerMetadata, "size"),
						}
						resp.Output = append(resp.Output, imageItem)
					}
				case "compaction", "compaction_summary":
					if part.Compact != nil {
						resp.Output = append(resp.Output, compactionItemFromPart(part, part.Type))
					}
				}
			}

			if len(contentItems) > 0 {
				contentItems, _ = attachAnnotationsToFirstTextItem(contentItems, message.Annotations)
				resp.Output = append(resp.Output, Item{
					ID:      messageItemID,
					Type:    "message",
					Role:    "assistant",
					Content: &Input{Items: contentItems},
					Status:  lo.ToPtr("completed"),
				})
			}
		}

		// Set status based on finish reason
		if choice.FinishReason != nil {
			switch *choice.FinishReason {
			case "stop":
				resp.Status = lo.ToPtr("completed")
			case "length":
				resp.Status = lo.ToPtr("incomplete")
				resp.IncompleteDetails = &ResponseIncompleteDetails{Reason: "max_output_tokens"}
			case "content_filter":
				resp.Status = lo.ToPtr("incomplete")
				resp.IncompleteDetails = &ResponseIncompleteDetails{Reason: "content_filter"}
			case "tool_calls":
				resp.Status = lo.ToPtr("completed")
			case "error":
				resp.Status = lo.ToPtr("failed")
			case "cancelled", "canceled":
				resp.Status = lo.ToPtr("cancelled")
			}
		}
	}

	// If no output items were created, create an empty message
	if len(resp.Output) == 0 {
		emptyText := ""
		resp.Output = []Item{
			{
				ID:   generateItemID(),
				Type: "message",
				Role: "assistant",
				Content: &Input{
					Items: []Item{
						{
							Type:        "output_text",
							Text:        &emptyText,
							Annotations: []Annotation{},
						},
					},
				},
				Status: lo.ToPtr("completed"),
			},
		}
	}

	return resp
}

// generateItemID generates a unique item ID for output items.
func generateItemID() string {
	return fmt.Sprintf("item_%s", lo.RandomString(16, lo.AlphanumericCharset))
}

// buildReasoningItems creates reasoning Items from a message. ReasoningItems
// preserves the one-to-one association between a summary and its opaque
// encrypted content; the scalar fields are retained as a legacy fallback.
func buildReasoningItems(msg llm.Message) []Item {
	reasoningItems := msg.ReasoningItems
	if len(reasoningItems) == 0 {
		reasoningItems = []llm.ReasoningItem{{
			Content:   lo.FromPtr(msg.ReasoningContent),
			Signature: lo.FromPtr(msg.ReasoningSignature),
		}}
	}

	items := make([]Item, 0, len(reasoningItems))
	for _, reasoningItem := range reasoningItems {
		if reasoningItem.Content == "" && reasoningItem.Signature == "" {
			continue
		}

		summary := []ReasoningSummary{}
		if reasoningItem.Content != "" {
			summary = append(summary, ReasoningSummary{
				Type: "summary_text",
				Text: reasoningItem.Content,
			})
		}

		itemID := reasoningItem.ID
		if itemID == "" {
			itemID = generateItemID()
		}

		item := Item{
			ID:      itemID,
			Type:    "reasoning",
			Status:  lo.ToPtr("completed"),
			Summary: summary,
		}
		if reasoningItem.Signature != "" {
			item.EncryptedContent = lo.ToPtr(reasoningItem.Signature)
		}
		items = append(items, item)
	}

	return items
}
