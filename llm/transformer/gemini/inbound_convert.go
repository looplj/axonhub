package gemini

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm/internal/pkg/xmap"
	"github.com/looplj/axonhub/llm/internal/pkg/xurl"
	geminioai "github.com/looplj/axonhub/llm/transformer/gemini/openai"
)

// convertGeminiToLLMRequest converts Gemini GenerateContentRequest to unified Request.
//
//nolint:maintidx // Checked.
func convertGeminiToLLMRequest(geminiReq *GenerateContentRequest) (*llm.Request, error) {
	chatReq := &llm.Request{
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatGeminiContents,
	}

	// Convert generation config
	if geminiReq.GenerationConfig != nil {
		gc := geminiReq.GenerationConfig

		if gc.MaxOutputTokens > 0 {
			chatReq.MaxTokens = lo.ToPtr(gc.MaxOutputTokens)
		}

		if gc.Temperature != nil {
			chatReq.Temperature = lo.ToPtr(*gc.Temperature)
		}

		if gc.TopP != nil {
			chatReq.TopP = lo.ToPtr(*gc.TopP)
		}

		if gc.PresencePenalty != nil {
			chatReq.PresencePenalty = lo.ToPtr(*gc.PresencePenalty)
		}

		if gc.FrequencyPenalty != nil {
			chatReq.FrequencyPenalty = lo.ToPtr(*gc.FrequencyPenalty)
		}

		if gc.Seed != nil {
			chatReq.Seed = lo.ToPtr(*gc.Seed)
		}

		if len(gc.StopSequences) > 0 {
			if len(gc.StopSequences) == 1 {
				chatReq.Stop = &llm.Stop{Stop: &gc.StopSequences[0]}
			} else {
				chatReq.Stop = &llm.Stop{MultipleStop: gc.StopSequences}
			}
		}

		// Convert thinking config to reasoning effort and preserve budget
		// Priority 1: Use ThinkingLevel if provided
		// Priority 2: Convert from ThinkingBudget if provided
		if gc.ThinkingConfig != nil {
			rawExtraBody, err := convertGeminiThinkingConfigToGeminiOpenAIExtraBody(gc.ThinkingConfig)
			if err != nil {
				return nil, err
			}

			chatReq.ExtraBody = rawExtraBody

			if gc.ThinkingConfig.ThinkingLevel != "" {
				// ThinkingLevel has priority - use it directly
				chatReq.ReasoningEffort = strings.ToLower(gc.ThinkingConfig.ThinkingLevel)
				// Gemini "minimal" maps to LLM "low" for consistency.
				if chatReq.ReasoningEffort == "minimal" {
					chatReq.ReasoningEffort = "low"
				}
			} else if gc.ThinkingConfig.ThinkingBudget != nil {
				// No ThinkingLevel, convert from ThinkingBudget
				chatReq.ReasoningEffort = thinkingBudgetToReasoningEffort(*gc.ThinkingConfig.ThinkingBudget)
			}
			// A config with neither level nor budget only selects thought summaries,
			// which ExtraBody carries; leave the effort to the provider default.
			// Always preserve the original budget if present
			if gc.ThinkingConfig.ThinkingBudget != nil {
				chatReq.ReasoningBudget = gc.ThinkingConfig.ThinkingBudget
			}
		}

		// Convert responseModalities to modalities
		if len(gc.ResponseModalities) > 0 {
			chatReq.Modalities = convertGeminiModalitiesToLLM(gc.ResponseModalities)
		}

		// Convert ResponseSchema/ResponseJsonSchema to ResponseFormat json_schema
		if len(gc.ResponseJsonSchema) > 0 {
			chatReq.ResponseFormat = geminiJSONSchemaResponseFormat(gc.ResponseJsonSchema)
		} else if len(gc.ResponseSchema) > 0 {
			chatReq.ResponseFormat = geminiJSONSchemaResponseFormat(gc.ResponseSchema)
		} else if gc.ResponseMIMEType == "application/json" {
			// If only ResponseMIMEType is set to JSON, use json_object
			chatReq.ResponseFormat = &llm.ResponseFormat{
				Type: "json_object",
			}
		}
	}

	// Convert system instruction
	messages := make([]llm.Message, 0)

	if geminiReq.SystemInstruction != nil {
		systemText := extractTextFromContent(geminiReq.SystemInstruction)
		if systemText != "" {
			messages = append(messages, llm.Message{
				Role: "system",
				Content: llm.MessageContent{
					Content: &systemText,
				},
			})
		}
	}

	// Convert contents to messages
	if generatedIDs := resolveFunctionCallIDs(geminiReq.Contents); len(generatedIDs) > 0 {
		chatReq.TransformerMetadata = map[string]any{transformerMetadataKeyGeneratedFunctionCallIDs: generatedIDs}
	}

	for _, content := range geminiReq.Contents {
		converted, err := convertGeminiContentToLLMMessages(content)
		if err != nil {
			return nil, err
		}
		messages = append(messages, converted...)
	}

	chatReq.Messages = messages

	// Convert tools
	if len(geminiReq.Tools) > 0 {
		tools := make([]llm.Tool, 0)

		for _, tool := range geminiReq.Tools {
			// Handle function declarations
			if tool.FunctionDeclarations != nil {
				for _, fd := range tool.FunctionDeclarations {
					// The gemini sdk use UPPER case for type, but the unified format use lower case.
					transform := func(schema json.RawMessage) json.RawMessage {
						if schema == nil {
							return nil
						}

						transformed, err := xjson.Transform(unquoteSchemaIntegers(schema), func(s *jsonschema.Schema) {
							s.Type = strings.ToLower(s.Type)
						})
						if err != nil {
							return schema // fallback to original on error
						}

						return transformed
					}

					// Determine which format was used and preserve it
					var parameters, parametersJsonSchema json.RawMessage

					if fd.Parameters != nil {
						// Old format
						parameters = transform(fd.Parameters)
					} else if fd.ParametersJsonSchema != nil {
						// New format
						parametersJsonSchema = transform(fd.ParametersJsonSchema)
					}

					llmTool := llm.Tool{
						Type: "function",
						Function: llm.Function{
							Name:                 fd.Name,
							Description:          fd.Description,
							Parameters:           parameters,
							ParametersJsonSchema: parametersJsonSchema,
						},
					}
					tools = append(tools, llmTool)
				}
			}

			// Handle Google Search tool
			if tool.GoogleSearch != nil {
				llmTool := llm.Tool{
					Type: llm.ToolTypeGoogleSearch,
					Google: &llm.GoogleTools{
						Search: &llm.GoogleSearch{},
					},
				}
				tools = append(tools, llmTool)
			}

			// Handle Code Execution tool
			if tool.CodeExecution != nil {
				llmTool := llm.Tool{
					Type: llm.ToolTypeGoogleCodeExecution,
					Google: &llm.GoogleTools{
						CodeExecution: &llm.GoogleCodeExecution{},
					},
				}
				tools = append(tools, llmTool)
			}

			// Handle URL Context tool
			if tool.UrlContext != nil {
				llmTool := llm.Tool{
					Type: llm.ToolTypeGoogleUrlContext,
					Google: &llm.GoogleTools{
						UrlContext: &llm.GoogleUrlContext{},
					},
				}
				tools = append(tools, llmTool)
			}
		}

		chatReq.Tools = tools
	}

	// Convert tool config
	if geminiReq.ToolConfig != nil && geminiReq.ToolConfig.FunctionCallingConfig != nil {
		fcc := geminiReq.ToolConfig.FunctionCallingConfig
		chatReq.ToolChoice = convertGeminiFunctionCallingConfigToToolChoice(fcc)
	}

	// Convert safety settings to TransformerMetadata
	if len(geminiReq.SafetySettings) > 0 {
		if chatReq.TransformerMetadata == nil {
			chatReq.TransformerMetadata = make(map[string]any)
		}

		chatReq.TransformerMetadata[TransformerMetadataKeySafetySettings] = geminiReq.SafetySettings
	}

	// Convert image config to TransformerMetadata
	if geminiReq.GenerationConfig != nil && geminiReq.GenerationConfig.ImageConfig != nil {
		if chatReq.TransformerMetadata == nil {
			chatReq.TransformerMetadata = make(map[string]any)
		}

		chatReq.TransformerMetadata[TransformerMetadataKeyImageConfig] = geminiReq.GenerationConfig.ImageConfig
	}

	return chatReq, nil
}

func convertGeminiContentToLLMMessages(content *Content) ([]llm.Message, error) {
	if content == nil {
		return nil, nil
	}

	hasFunctionResponse := false
	for _, part := range content.Parts {
		if part != nil && part.FunctionResponse != nil {
			hasFunctionResponse = true
			break
		}
	}
	if !hasFunctionResponse || len(content.Parts) == 1 {
		msg, err := convertGeminiContentToLLMMessage(content)
		if err != nil || msg == nil {
			return nil, err
		}
		return []llm.Message{*msg}, nil
	}

	messages := make([]llm.Message, 0, len(content.Parts))
	regularParts := make([]*Part, 0, len(content.Parts))
	flushRegularParts := func() error {
		if len(regularParts) == 0 {
			return nil
		}
		msg, err := convertGeminiContentToLLMMessage(&Content{Role: content.Role, Parts: regularParts})
		if err != nil {
			return err
		}
		if msg != nil {
			messages = append(messages, *msg)
		}
		regularParts = nil
		return nil
	}

	for _, part := range content.Parts {
		if part == nil {
			continue
		}
		if part.FunctionResponse == nil {
			regularParts = append(regularParts, part)
			continue
		}
		if err := flushRegularParts(); err != nil {
			return nil, err
		}
		msg, err := convertGeminiContentToLLMMessage(&Content{Role: content.Role, Parts: []*Part{part}})
		if err != nil {
			return nil, err
		}
		if msg != nil {
			messages = append(messages, *msg)
		}
	}
	if err := flushRegularParts(); err != nil {
		return nil, err
	}

	return messages, nil
}

func geminiJSONSchemaResponseFormat(schema json.RawMessage) *llm.ResponseFormat {
	wrapper, _ := json.Marshal(struct {
		Name   string          `json:"name"`
		Schema json.RawMessage `json:"schema"`
	}{
		Name:   "gemini_response",
		Schema: schema,
	})

	return &llm.ResponseFormat{
		Type:       "json_schema",
		JSONSchema: wrapper,
	}
}

func convertGeminiThinkingConfigToGeminiOpenAIExtraBody(thinkingConfig *ThinkingConfig) (json.RawMessage, error) {
	if thinkingConfig == nil {
		return nil, nil
	}

	extraThinkingConfig := &geminioai.ThinkingConfig{
		IncludeThoughts: thinkingConfig.IncludeThoughts,
	}
	if thinkingConfig.ThinkingBudget != nil {
		budget := int(*thinkingConfig.ThinkingBudget)
		extraThinkingConfig.ThinkingBudget = geminioai.NewThinkingBudgetInt(budget)
	}

	if thinkingConfig.ThinkingLevel != "" {
		level := strings.ToLower(thinkingConfig.ThinkingLevel)
		if level == "minimal" {
			level = "low"
		}

		extraThinkingConfig.ThinkingLevel = level
	}

	extraBody := &geminioai.ExtraBody{
		Google: &geminioai.GoogleExtraBody{
			ThinkingConfig: extraThinkingConfig,
		},
	}

	return json.Marshal(extraBody)
}

// convertGeminiContentToLLMMessage converts a Gemini Content to an LLM Message.
func convertGeminiContentToLLMMessage(content *Content) (*llm.Message, error) {
	if content == nil || len(content.Parts) == 0 {
		return nil, nil
	}

	msg := &llm.Message{
		Role: convertGeminiRoleToLLMRole(content.Role),
	}

	var (
		textParts        []llm.MessageContentPart
		toolCalls        []llm.ToolCall
		reasoningContent string
	)

	for _, part := range content.Parts {
		if msg.ReasoningSignature == nil && part.ThoughtSignature != "" {
			msg.ReasoningSignature = lo.ToPtr(part.ThoughtSignature)
		}

		switch {
		case part.Text != "":
			if part.Thought {
				reasoningContent = part.Text
			} else {
				textParts = append(textParts, llm.MessageContentPart{
					Type: "text",
					Text: &part.Text,
				})
			}

		case part.InlineData != nil:
			// Convert inline data based on MIME type
			dataURL := xurl.BuildDataURL(part.InlineData.MIMEType, part.InlineData.Data, true)

			if isDocumentMIMEType(part.InlineData.MIMEType) {
				// Document type (PDF, Word, etc.)
				textParts = append(textParts, llm.MessageContentPart{
					Type: "document",
					Document: &llm.DocumentURL{
						URL:      dataURL,
						MIMEType: part.InlineData.MIMEType,
					},
				})
			} else if isVideoMIMEType(part.InlineData.MIMEType) {
				textParts = append(textParts, llm.MessageContentPart{
					Type: "video_url",
					VideoURL: &llm.VideoURL{
						URL:      dataURL,
						MIMEType: part.InlineData.MIMEType,
					},
				})
			} else if isAudioMIMEType(part.InlineData.MIMEType) {
				textParts = append(textParts, llm.MessageContentPart{
					Type: "input_audio",
					InputAudio: &llm.InputAudio{
						Format:   audioMIMETypeToFormat(part.InlineData.MIMEType),
						Data:     part.InlineData.Data,
						MIMEType: part.InlineData.MIMEType,
					},
				})
			} else {
				// Image type
				textParts = append(textParts, llm.MessageContentPart{
					Type: "image_url",
					ImageURL: &llm.ImageURL{
						URL:      dataURL,
						MIMEType: part.InlineData.MIMEType,
					},
				})
			}

		case part.FileData != nil:
			// Convert file data based on MIME type or URL extension
			mimeType := mediaMIMEType(part.FileData.MIMEType, part.FileData.FileURI, func(mediaType string) bool {
				return isDocumentMIMEType(mediaType) || isVideoMIMEType(mediaType) ||
					isAudioMIMEType(mediaType) || strings.HasPrefix(mediaType, "image/")
			})
			if isDocumentMIMEType(mimeType) {
				// Document type (PDF, Word, etc.)
				textParts = append(textParts, llm.MessageContentPart{
					Type: "document",
					Document: &llm.DocumentURL{
						URL:      part.FileData.FileURI,
						MIMEType: mimeType,
					},
				})
			} else if isVideoMIMEType(mimeType) {
				textParts = append(textParts, llm.MessageContentPart{
					Type: "video_url",
					VideoURL: &llm.VideoURL{
						URL:      part.FileData.FileURI,
						MIMEType: mimeType,
					},
				})
			} else if isAudioMIMEType(mimeType) {
				textParts = append(textParts, llm.MessageContentPart{
					Type: "input_audio",
					InputAudio: &llm.InputAudio{
						Format:   audioMIMETypeToFormat(mimeType),
						URL:      part.FileData.FileURI,
						MIMEType: mimeType,
					},
				})
			} else {
				// Image type
				textParts = append(textParts, llm.MessageContentPart{
					Type: "image_url",
					ImageURL: &llm.ImageURL{
						URL:      part.FileData.FileURI,
						MIMEType: mimeType,
					},
				})
			}

		case part.FunctionCall != nil:
			argsJSON := []byte("{}")
			if part.FunctionCall.Args != nil {
				argsJSON, _ = json.Marshal(part.FunctionCall.Args)
			}

			tc := llm.ToolCall{
				ID:   part.FunctionCall.ID,
				Type: "function",
				Function: llm.FunctionCall{
					Name:      part.FunctionCall.Name,
					Arguments: string(argsJSON),
				},
			}
			setInboundToolCallThoughtSignature(&tc, part.ThoughtSignature)
			toolCalls = append(toolCalls, tc)

		case part.FunctionResponse != nil:
			// Function response is a separate message in unified format
			responseJSON, _ := json.Marshal(part.FunctionResponse.Response)

			return &llm.Message{
				Role:         "tool",
				ToolCallID:   lo.ToPtr(part.FunctionResponse.ID),
				ToolCallName: lo.ToPtr(part.FunctionResponse.Name),
				Content: llm.MessageContent{
					Content: lo.ToPtr(string(responseJSON)),
				},
			}, nil
		}
	}

	// Set content
	if len(textParts) == 1 && textParts[0].Type == "text" {
		msg.Content = llm.MessageContent{
			Content: textParts[0].Text,
		}
	} else if len(textParts) > 0 {
		msg.Content = llm.MessageContent{
			MultipleContent: textParts,
		}
	}

	// Set tool calls
	if len(toolCalls) > 0 {
		msg.ToolCalls = toolCalls
	}

	// Set reasoning content
	if reasoningContent != "" {
		msg.ReasoningContent = &reasoningContent
	}

	return msg, nil
}

func citationMetadataFromLLMAnnotations(annotations []llm.Annotation) *CitationMetadata {
	citations := make([]*Citation, 0, len(annotations))
	for _, ann := range annotations {
		if ann.URLCitation == nil || ann.URLCitation.URL == "" {
			continue
		}

		citation := &Citation{
			URI:   ann.URLCitation.URL,
			Title: ann.URLCitation.Title,
		}
		if ann.StartIndex != nil {
			citation.StartIndex = *ann.StartIndex
		}
		if ann.EndIndex != nil {
			citation.EndIndex = *ann.EndIndex
		}

		citations = append(citations, citation)
	}

	if len(citations) == 0 {
		return nil
	}

	return &CitationMetadata{Citations: citations}
}

// convertLLMToGeminiResponse converts unified Response to Gemini GenerateContentResponse.
// When isStream is true, it reads from Delta instead of Message in choices.
func convertLLMToGeminiResponse(chatResp *llm.Response, isStream bool) *GenerateContentResponse {
	resp := &GenerateContentResponse{
		ResponseID:   chatResp.ID,
		ModelVersion: chatResp.Model,
	}

	// Convert choices to candidates
	candidates := make([]*Candidate, 0, len(chatResp.Choices))
	for _, choice := range chatResp.Choices {
		candidate := convertLLMChoiceToGeminiCandidate(&choice, isStream)

		// Extract GroundingMetadata from Choice.TransformerMetadata if present
		if gm := xmap.GetPtr[GroundingMetadata](choice.TransformerMetadata, TransformerMetadataKeyGroundingMetadata); gm != nil {
			candidate.GroundingMetadata = gm
		}

		candidates = append(candidates, candidate)
	}

	resp.Candidates = candidates
	resp.UsageMetadata = convertToGeminiUsage(chatResp.Usage)

	return resp
}

// convertLLMChoiceToGeminiCandidate converts an LLM Choice to a Gemini Candidate.
// When isStream is true, it reads from Delta instead of Message.
func convertLLMChoiceToGeminiCandidate(choice *llm.Choice, isStream bool) *Candidate {
	candidate := &Candidate{
		Index: int64(choice.Index),
	}

	var msg *llm.Message

	if isStream {
		// For streaming, prefer Delta
		if choice.Delta != nil {
			msg = choice.Delta
		} else if choice.Message != nil {
			msg = choice.Message
		}
	} else {
		// For non-streaming, prefer Message
		if choice.Message != nil {
			msg = choice.Message
		} else if choice.Delta != nil {
			msg = choice.Delta
		}
	}

	if msg != nil {
		content := &Content{
			Role: "model",
		}

		parts := make([]*Part, 0)

		var (
			lastPart              *Part
			firstFunctionCallPart *Part
		)

		// Add reasoning content (thinking) first if present
		if msg.ReasoningContent != nil && *msg.ReasoningContent != "" {
			p := &Part{
				Text:    *msg.ReasoningContent,
				Thought: true,
			}
			parts = append(parts, p)
			lastPart = p
		}

		// Add text content
		if msg.Content.Content != nil && *msg.Content.Content != "" {
			p := &Part{Text: *msg.Content.Content}
			parts = append(parts, p)
			lastPart = p
		} else if len(msg.Content.MultipleContent) > 0 {
			for _, part := range msg.Content.MultipleContent {
				switch part.Type {
				case "text":
					if part.Text != nil {
						p := &Part{Text: *part.Text}
						parts = append(parts, p)
						lastPart = p
					}
				case "image_url":
					// Handle image_url type
					if part.ImageURL != nil && part.ImageURL.URL != "" {
						geminiPart := convertImageURLToGeminiPart(part.ImageURL)
						if geminiPart != nil {
							parts = append(parts, geminiPart)
							lastPart = geminiPart
						}
					}
				case "video_url":
					if part.VideoURL != nil && part.VideoURL.URL != "" {
						geminiPart := convertVideoURLToGeminiPart(part.VideoURL)
						if geminiPart != nil {
							parts = append(parts, geminiPart)
							lastPart = geminiPart
						}
					}
				case "document":
					// Handle document type (PDF, Word, etc.)
					if part.Document != nil && part.Document.URL != "" {
						geminiPart := convertDocumentURLToGeminiPart(part.Document)
						if geminiPart != nil {
							parts = append(parts, geminiPart)
							lastPart = geminiPart
						}
					}
				}
			}
		}

		hasToolCallThoughtSignature := false

		for _, toolCall := range msg.ToolCalls {
			var args map[string]any
			if toolCall.Function.Arguments != "" {
				_ = json.Unmarshal([]byte(toolCall.Function.Arguments), &args)
			}

			part := &Part{
				FunctionCall: &FunctionCall{
					ID:   toolCall.ID,
					Name: toolCall.Function.Name,
					Args: args,
				},
			}
			if signature := getInboundGeminiToolCallThoughtSignature(toolCall); signature != nil {
				part.ThoughtSignature = *signature
				hasToolCallThoughtSignature = true
			}

			parts = append(parts, part)

			lastPart = part
			if firstFunctionCallPart == nil {
				firstFunctionCallPart = part
			}
		}

		if !hasToolCallThoughtSignature && msg.ReasoningSignature != nil && *msg.ReasoningSignature != "" {
			if firstFunctionCallPart != nil {
				firstFunctionCallPart.ThoughtSignature = *msg.ReasoningSignature
			} else if lastPart != nil {
				lastPart.ThoughtSignature = *msg.ReasoningSignature
			} else {
				parts = append(parts, &Part{ThoughtSignature: *msg.ReasoningSignature})
			}
		}

		content.Parts = parts
		candidate.Content = content
	}

	if gm := xmap.GetPtr[GroundingMetadata](choice.TransformerMetadata, TransformerMetadataKeyGroundingMetadata); gm != nil {
		candidate.GroundingMetadata = gm
	} else if msg != nil && len(msg.Annotations) > 0 {
		candidate.CitationMetadata = citationMetadataFromLLMAnnotations(msg.Annotations)
	}

	// Convert finish reason
	candidate.FinishReason = convertLLMFinishReasonToGemini(choice.FinishReason)

	return candidate
}

// transformerMetadataKeyGeneratedFunctionCallIDs lists the IDs that resolveFunctionCallIDs
// made up for this request, so that the Gemini outbound can leave them out again.
const transformerMetadataKeyGeneratedFunctionCallIDs = "gemini_generated_function_call_ids"

// resolveFunctionCallIDs fills in the IDs that the client left out. They are optional
// in Gemini, but the other API formats pair tool calls and results only by ID.
// Like Gemini, it matches a response by ID, or else by name to the first unanswered call.
// Generated IDs depend on the position of the call, so they stay the same when the
// client resends its history. They never equal an ID that the client sent.
// It returns the generated IDs.
func resolveFunctionCallIDs(contents []*Content) []string {
	type openCall struct {
		id, name string
		turn     int
	}

	var (
		openCalls    []openCall
		generatedIDs []string
	)

	clientIDs := make(map[string]bool)

	for _, content := range contents {
		if content == nil {
			continue
		}

		for _, part := range content.Parts {
			if part != nil && part.FunctionCall != nil {
				clientIDs[part.FunctionCall.ID] = true
			}

			if part != nil && part.FunctionResponse != nil {
				clientIDs[part.FunctionResponse.ID] = true
			}
		}
	}

	latestIDs := make(map[string]string)
	turn := 0

	for i, content := range contents {
		if content == nil {
			continue
		}

		// Clients may split the parallel calls of one turn over several model contents.
		if content.Role != "model" {
			turn++
		}

		// Take the calls answered by ID first, so the rest can be matched in order.
		for _, part := range content.Parts {
			if part != nil && part.FunctionResponse != nil && part.FunctionResponse.ID != "" {
				openCalls = lo.Reject(openCalls, func(call openCall, _ int) bool {
					return call.id == part.FunctionResponse.ID
				})
			}
		}

		for j, part := range content.Parts {
			switch {
			case part == nil:
				continue
			case part.FunctionCall != nil:
				call := part.FunctionCall
				if call.ID == "" {
					call.ID = fmt.Sprintf("gemini_call_%d_%d", i, j)
					for clientIDs[call.ID] {
						call.ID += "_"
					}

					generatedIDs = append(generatedIDs, call.ID)
				}

				openCalls = append(openCalls, openCall{id: call.ID, name: call.Name, turn: turn})
				latestIDs[call.Name] = call.ID
			case part.FunctionResponse != nil && part.FunctionResponse.ID == "":
				response := part.FunctionResponse

				// Prefer the latest turn: earlier calls may have been left without a response.
				match := -1
				for k, call := range openCalls {
					if call.name == response.Name && (match < 0 || call.turn > openCalls[match].turn) {
						match = k
					}
				}

				if match < 0 {
					// All calls are answered: treat it as a further response to the latest one.
					response.ID = latestIDs[response.Name]
					continue
				}

				response.ID = openCalls[match].id
				openCalls = slices.Delete(openCalls, match, match+1)
			}
		}
	}

	return generatedIDs
}

// unquoteSchemaIntegers rewrites quoted integer keywords as numbers. Gemini's
// Schema declares them as int64, which proto3 JSON encodes as strings
// (e.g. "minItems": "1"), and JSON Schema rejects that form.
// The input is returned unchanged if it cannot be decoded.
func unquoteSchemaIntegers(raw json.RawMessage) json.RawMessage {
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.UseNumber()

	var schema any
	if err := decoder.Decode(&schema); err != nil {
		return raw
	}

	unquoteSchemaNodeIntegers(schema)

	result, err := json.Marshal(schema)
	if err != nil {
		return raw
	}

	return result
}

func unquoteSchemaNodeIntegers(node any) {
	schema, ok := node.(map[string]any)
	if !ok {
		return
	}

	for _, key := range []string{"minItems", "maxItems", "minLength", "maxLength", "minProperties", "maxProperties"} {
		if value, ok := schema[key].(string); ok {
			if n, err := strconv.ParseInt(value, 10, 64); err == nil {
				schema[key] = n
			}
		}
	}

	// Only descend into sub-schemas, so data in default/enum/example is kept as is.
	unquoteSchemaNodeIntegers(schema["items"])
	unquoteSchemaNodeIntegers(schema["additionalProperties"])

	if properties, ok := schema["properties"].(map[string]any); ok {
		for _, property := range properties {
			unquoteSchemaNodeIntegers(property)
		}
	}

	if anyOf, ok := schema["anyOf"].([]any); ok {
		for _, variant := range anyOf {
			unquoteSchemaNodeIntegers(variant)
		}
	}
}
