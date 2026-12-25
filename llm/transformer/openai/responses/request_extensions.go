package responses

import (
	"bytes"
	"encoding/json"

	"github.com/looplj/axonhub/llm"
)

var rawCreateRequestFields = []string{
	"client_metadata",
	"context_management",
	"conversation",
	"moderation",
	"prompt",
	"prompt_cache_options",
}

var rawCompactRequestFields = []string{
	"previous_response_id",
	"prompt_cache_options",
	"prompt_cache_retention",
	"service_tier",
}

const (
	explicitReplayMetadataKey = "openai_responses_explicit_item_metadata"
	droppedToolIdentityKey    = "openai_responses_dropped_tool_identity"
)

func attachOpenAIResponsesRequestExtensions(chatReq *llm.Request, req *Request, rawBody []byte) {
	if chatReq == nil || req == nil {
		return
	}

	raw := parseRawRequestFragments(rawBody)
	// Typed input conversion can drop these fields, including explicit nulls.
	// Do not interpret that loss as a client intentionally omitting them.
	for i, item := range raw.InputItems {
		if i >= len(req.Input.Items) {
			break
		}
		input := &req.Input.Items[i]
		isCall := input.Type == "function_call" || input.Type == "custom_tool_call"
		if input.Role != "assistant" && !isCall && input.Type != "reasoning" {
			continue
		}
		var fields struct {
			ID       json.RawMessage `json:"id"`
			Status   json.RawMessage `json:"status"`
			Metadata json.RawMessage `json:"metadata"`
			Internal json.RawMessage `json:"internal_chat_message_metadata_passthrough"`
		}
		if json.Unmarshal(item, &fields) != nil || fields.Metadata != nil || fields.Internal != nil {
			chatReq.TransformerMetadata[explicitReplayMetadataKey] = true
		}
		// An empty ID or a null ID/status disappears on re-encoding. Unlike
		// Codex annotations, item identity matters on every WebSocket connection.
		if isCall && ((fields.ID != nil && input.ID == "") || (fields.Status != nil && input.Status == nil)) {
			chatReq.TransformerMetadata[droppedToolIdentityKey] = true
			break
		}
	}
	reasoningContext := ""
	if req.Reasoning != nil {
		reasoningContext = req.Reasoning.Context
	}
	fragments := buildRawOnlyInputFragments(req.Input, raw.InputItems)
	requestExt := &llm.OpenAIResponsesRequestExtensions{
		ReasoningContext:        reasoningContext,
		RawFields:               selectRawRequestFields(raw.Fields, rawCreateRequestFields),
		RawTools:                buildRawOnlyToolFragments(req.Tools, raw.Tools),
		ToolSignatures:          buildRepresentedToolSignatures(req.Tools),
		RawToolChoice:           rawUnsupportedToolChoice(req.ToolChoice, raw.ToolChoice),
		RawInputItems:           fragments,
		OmittedInputItemIndices: buildOmittedInputItemIndices(req.Input, len(fragments) > 0),
	}

	if requestExt.ReasoningContext == "" && len(requestExt.RawFields) == 0 && len(requestExt.RawTools) == 0 && len(requestExt.RawToolChoice) == 0 && len(requestExt.RawInputItems) == 0 && len(requestExt.OmittedInputItemIndices) == 0 {
		return
	}

	ext := llm.EnsureOpenAIResponsesProviderExtensions(chatReq)
	if ext == nil {
		return
	}
	ext.Request = requestExt
}

type rawRequestFragments struct {
	Fields     map[string]json.RawMessage
	Tools      []json.RawMessage
	ToolChoice json.RawMessage
	InputItems []json.RawMessage
}

func parseRawRequestFragments(rawBody []byte) rawRequestFragments {
	if len(rawBody) == 0 {
		return rawRequestFragments{}
	}

	var raw struct {
		Tools      []json.RawMessage `json:"tools"`
		ToolChoice json.RawMessage   `json:"tool_choice"`
		Input      json.RawMessage   `json:"input"`
	}
	if err := json.Unmarshal(rawBody, &raw); err != nil {
		return rawRequestFragments{}
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(rawBody, &fields); err != nil {
		return rawRequestFragments{}
	}

	var inputItems []json.RawMessage
	if len(raw.Input) > 0 && json.Unmarshal(raw.Input, &inputItems) != nil {
		inputItems = nil
	}

	return rawRequestFragments{
		Fields:     fields,
		Tools:      raw.Tools,
		ToolChoice: raw.ToolChoice,
		InputItems: inputItems,
	}
}

func attachOpenAIResponsesRawRequestFields(chatReq *llm.Request, rawBody []byte, fieldNames []string) {
	if chatReq == nil || len(rawBody) == 0 {
		return
	}

	var fields map[string]json.RawMessage
	if json.Unmarshal(rawBody, &fields) != nil {
		return
	}
	rawFields := selectRawRequestFields(fields, fieldNames)
	if len(rawFields) == 0 {
		return
	}

	ext := llm.EnsureOpenAIResponsesProviderExtensions(chatReq)
	if ext == nil {
		return
	}
	if ext.Request == nil {
		ext.Request = &llm.OpenAIResponsesRequestExtensions{}
	}
	if ext.Request.RawFields == nil {
		ext.Request.RawFields = make(map[string]json.RawMessage, len(rawFields))
	}
	for key, value := range rawFields {
		ext.Request.RawFields[key] = value
	}
}

func selectRawRequestFields(fields map[string]json.RawMessage, fieldNames []string) map[string]json.RawMessage {
	if len(fields) == 0 || len(fieldNames) == 0 {
		return nil
	}

	selected := make(map[string]json.RawMessage, len(fieldNames))
	for _, name := range fieldNames {
		if value, ok := fields[name]; ok {
			selected[name] = cloneRaw(value)
		}
	}
	if len(selected) == 0 {
		return nil
	}

	return selected
}

func buildRepresentedToolSignatures(tools []Tool) []string {
	if len(tools) == 0 {
		return nil
	}

	signatures := make([]string, 0, len(tools))
	for _, tool := range tools {
		if tool.Type == "namespace" {
			represented := Tool{Type: "namespace", Name: tool.Name}
			for _, subTool := range tool.Tools {
				if subTool.Type == "function" {
					represented.Tools = append(represented.Tools, subTool)
				}
			}
			if len(represented.Tools) > 0 {
				signatures = append(signatures, responseToolSignature(represented))
			}
			continue
		}
		if !isStructurallyRepresentedToolType(tool.Type) {
			continue
		}
		signatures = append(signatures, responseToolSignature(tool))
	}

	return signatures
}

func buildRawOnlyToolFragments(tools []Tool, rawTools []json.RawMessage) []llm.OpenAIResponsesRawFragment {
	if len(tools) == 0 {
		return nil
	}

	fragments := make([]llm.OpenAIResponsesRawFragment, 0, len(tools))
	for i := range tools {
		if i >= len(rawTools) || len(rawTools[i]) == 0 || isStructurallyRepresentedToolType(tools[i].Type) {
			continue
		}

		fragments = append(fragments, llm.OpenAIResponsesRawFragment{
			Type:                 tools[i].Type,
			Name:                 tools[i].Name,
			OriginalIndex:        i,
			RepresentedToolCount: representedNamespaceToolCount(tools[i]),
			Raw:                  cloneRaw(rawTools[i]),
		})
	}

	return fragments
}

func representedNamespaceToolCount(tool Tool) int {
	if tool.Type != "namespace" {
		return 0
	}

	// A namespace is now represented by one grouped Responses tool.
	for _, subTool := range tool.Tools {
		if subTool.Type == "function" {
			return 1
		}
	}

	return 0
}

func isStructurallyRepresentedToolType(toolType string) bool {
	switch toolType {
	case "function", "image_generation", "web_search", "custom":
		return true
	default:
		return false
	}
}

func responseToolSignature(tool Tool) string {
	switch tool.Type {
	case "namespace":
		names := []string{tool.Name}
		for _, subTool := range tool.Tools {
			names = append(names, subTool.Type, subTool.Name)
		}
		encoded, _ := json.Marshal(names)
		return "namespace:" + string(encoded)
	case "function", "custom":
		return tool.Type + ":" + tool.Name
	default:
		return tool.Type
	}
}

func rawUnsupportedToolChoice(choice *ToolChoice, rawChoice json.RawMessage) json.RawMessage {
	if choice == nil || len(rawChoice) == 0 {
		return nil
	}

	if len(choice.Tools) > 0 {
		return cloneRaw(rawChoice)
	}

	return nil
}

func buildRawOnlyInputFragments(input Input, rawItems []json.RawMessage) []llm.OpenAIResponsesRawFragment {
	if len(input.Items) == 0 {
		return nil
	}

	fragments := make([]llm.OpenAIResponsesRawFragment, 0)
	for i := range input.Items {
		item := input.Items[i]
		if i >= len(rawItems) || len(rawItems[i]) == 0 || isStructurallyRepresentedInputItem(item.Type) {
			continue
		}

		fragments = append(fragments, llm.OpenAIResponsesRawFragment{
			Type:          item.Type,
			Name:          item.Name,
			CallID:        item.CallID,
			OriginalIndex: i,
			Raw:           cloneRaw(rawItems[i]),
		})
	}

	return fragments
}

func buildOmittedInputItemIndices(input Input, hasRawItems bool) []int {
	if len(input.Items) == 0 {
		return nil
	}

	omitted := make([]int, 0)
	for i := range input.Items {
		item := &input.Items[i]
		switch item.Type {
		case "reasoning":
			if item.EncryptedContent == nil {
				omitted = append(omitted, i)
			}
		case "", "message", "input_text":
			// System messages leave the input array. Account for their positions
			// only when merging raw items so a system-only request stays input-free.
			if hasRawItems && item.Role == "system" {
				omitted = append(omitted, i)
			}
		}
	}

	return omitted
}

// isStructurallyRepresentedInputItem reports whether an input item type is
// rebuilt from the unified request. Types that are not rebuilt are replayed
// verbatim from the raw body; see buildRawOnlyInputFragments.
func isStructurallyRepresentedInputItem(itemType string) bool {
	switch itemType {
	case "", "message", "input_text", "input_image", "function_call", "function_call_output",
		"custom_tool_call", "custom_tool_call_output", "reasoning", "compaction", "compaction_summary":
		return true
	default:
		return false
	}
}

func openAIResponsesRequestExtensions(llmReq *llm.Request) *llm.OpenAIResponsesRequestExtensions {
	if llmReq == nil || llmReq.ProviderExtensions == nil || llmReq.ProviderExtensions.OpenAIResponses == nil {
		return nil
	}
	requestExt := llmReq.ProviderExtensions.OpenAIResponses.Request

	return requestExt
}

// marshalRequestPayload marshals the unified request and replays the raw fields,
// tools and input items the caller sent so they survive the round trip.
func marshalRequestPayload(payload Request, llmReq *llm.Request) ([]byte, error) {
	requestExt := openAIResponsesRequestExtensions(llmReq)
	if requestExt == nil {
		if len(payload.Tools) == 0 {
			// Providers reject tool_choice when no tools are sent; omitting it
			// is equivalent to the default "auto".
			payload.ToolChoice = nil
		}

		if payload.Input.Reminder != nil {
			// No raw-only items to merge with, so the reminder is prepended
			// right away. marshalRequestPayload and mergeRawOnlyInputItems
			// rely on the invariant that a reminder is only ever carried on
			// an Input whose Items are the pre-reminder structured items.
			reminder := *payload.Input.Reminder
			payload.Input.Reminder = nil
			payload.Input.Items = append([]Item{reminder}, payload.Input.Items...)
		}

		return json.Marshal(payload)
	}

	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	mergeRawRequestFields(obj, requestExt)

	if tools, ok := mergeRawOnlyTools(obj["tools"], requestExt); ok {
		toolsRaw, err := json.Marshal(tools)
		if err != nil {
			return nil, err
		}
		obj["tools"] = toolsRaw
	}

	if !hasNonEmptyTools(obj["tools"]) {
		// Providers reject tool_choice when no tools are sent (Responses Lite
		// requests carry their tools inside the input instead). Omitting it is
		// equivalent to the default "auto", so drop it. This runs after raw
		// tools are restored, so requests that keep tools keep their choice.
		delete(obj, "tool_choice")
	} else if len(requestExt.RawToolChoice) > 0 &&
		rawToolChoiceMatchesCurrentTools(requestExt.RawToolChoice, payload.ToolChoice) {
		obj["tool_choice"] = cloneRaw(requestExt.RawToolChoice)
	}

	// The json_object reminder is synthetic: mergeRawOnlyInputItems interleaves
	// the raw-only fragments by their ORIGINAL indices, so it must be applied
	// after the merge, not to the structured items the cursor walks.
	if input, ok := mergeRawOnlyInputItems(obj["input"], requestExt, payload.Input.Reminder); ok {
		inputRaw, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		obj["input"] = inputRaw
	}

	return json.Marshal(obj)
}

func mergeRawRequestFields(obj map[string]json.RawMessage, requestExt *llm.OpenAIResponsesRequestExtensions) {
	if obj == nil || requestExt == nil {
		return
	}

	for key, value := range requestExt.RawFields {
		if _, exists := obj[key]; !exists && len(value) > 0 {
			obj[key] = cloneRaw(value)
		}
	}
}

func marshalCompactRequestPayload(payload CompactAPIRequest, llmReq *llm.Request) ([]byte, error) {
	body, err := json.Marshal(payload)
	if err != nil {
		return nil, err
	}

	requestExt := openAIResponsesRequestExtensions(llmReq)
	if requestExt == nil {
		return body, nil
	}

	var obj map[string]json.RawMessage
	if err := json.Unmarshal(body, &obj); err != nil {
		return nil, err
	}
	mergeRawRequestFields(obj, requestExt)
	if input, ok := mergeRawOnlyInputItems(obj["input"], requestExt, nil); ok {
		inputRaw, err := json.Marshal(input)
		if err != nil {
			return nil, err
		}
		obj["input"] = inputRaw
	}

	return json.Marshal(obj)
}

// mergeRawOnlyInputItems rebuilds the outgoing `input` array from the merged
// request: items rebuilt from messages and raw items that had no representation
// are interleaved back into the positions they were sent in. reminder is the
// synthetic json_object reminder, if any; it is prepended to the MERGED result
// because a fragment's OriginalIndex addresses the items that existed when the
// request was received, before the reminder was added. Prepending after the
// merge keeps the reminder at index 0 on every turn (pooled WebSocket prefix
// matching) without shifting the slots the cursor assigns to raw fragments.
func mergeRawOnlyInputItems(structuredRaw json.RawMessage, requestExt *llm.OpenAIResponsesRequestExtensions, reminder *Item) ([]json.RawMessage, bool) {
	if requestExt == nil ||
		(len(requestExt.RawInputItems) == 0 && len(requestExt.OmittedInputItemIndices) == 0 && reminder == nil) {
		return nil, false
	}

	fragments := requestExt.RawInputItems

	var structuredItems []json.RawMessage
	if len(structuredRaw) > 0 {
		if err := json.Unmarshal(structuredRaw, &structuredItems); err != nil {
			return nil, false
		}
	}

	maxOriginalIndex := len(structuredItems) + len(fragments) + len(requestExt.OmittedInputItemIndices) - 1
	for _, fragment := range fragments {
		if fragment.OriginalIndex > maxOriginalIndex {
			maxOriginalIndex = fragment.OriginalIndex
		}
	}
	for _, index := range requestExt.OmittedInputItemIndices {
		if index < 0 {
			return nil, false
		}
		if index > maxOriginalIndex {
			maxOriginalIndex = index
		}
	}
	items := make([]json.RawMessage, 0, len(structuredItems)+len(fragments))
	structuredIndex := 0
	rawByIndex := make(map[int]json.RawMessage, len(fragments))
	omittedByIndex := make(map[int]struct{}, len(requestExt.OmittedInputItemIndices))
	for _, fragment := range fragments {
		if len(fragment.Raw) == 0 || fragment.OriginalIndex < 0 {
			return nil, false
		}
		rawByIndex[fragment.OriginalIndex] = cloneRaw(fragment.Raw)
	}
	for _, index := range requestExt.OmittedInputItemIndices {
		omittedByIndex[index] = struct{}{}
	}

	for i := 0; i <= maxOriginalIndex; i++ {
		if _, omitted := omittedByIndex[i]; omitted {
			continue
		}
		if raw, ok := rawByIndex[i]; ok {
			items = append(items, raw)
			continue
		}
		if structuredIndex >= len(structuredItems) {
			continue
		}
		items = append(items, cloneRaw(structuredItems[structuredIndex]))
		structuredIndex++
	}

	if structuredIndex != len(structuredItems) {
		return nil, false
	}

	if reminder != nil {
		reminderRaw, err := json.Marshal(reminder)
		if err != nil {
			return nil, false
		}
		items = append([]json.RawMessage{reminderRaw}, items...)
	}

	return items, true
}

func mergeRawOnlyTools(structuredRaw json.RawMessage, requestExt *llm.OpenAIResponsesRequestExtensions) ([]json.RawMessage, bool) {
	if requestExt == nil || len(requestExt.RawTools) == 0 {
		return nil, false
	}

	var structuredTools []json.RawMessage
	if len(structuredRaw) > 0 {
		if err := json.Unmarshal(structuredRaw, &structuredTools); err != nil {
			return nil, false
		}
	}
	if !structuredToolSignaturesMatch(structuredTools, requestExt.ToolSignatures) {
		return nil, false
	}

	representedCount := 0
	for _, fragment := range requestExt.RawTools {
		if fragment.RepresentedToolCount < 0 {
			return nil, false
		}
		representedCount += fragment.RepresentedToolCount
	}
	if representedCount > len(structuredTools) {
		return nil, false
	}

	total := len(structuredTools) - representedCount + len(requestExt.RawTools)
	tools := make([]json.RawMessage, 0, total)
	structuredIndex := 0
	rawByIndex := make(map[int]llm.OpenAIResponsesRawFragment, len(requestExt.RawTools))
	for _, fragment := range requestExt.RawTools {
		if len(fragment.Raw) == 0 || fragment.OriginalIndex < 0 {
			return nil, false
		}
		rawByIndex[fragment.OriginalIndex] = fragment
	}

	for i := 0; i < total; i++ {
		if fragment, ok := rawByIndex[i]; ok {
			tools = append(tools, cloneRaw(fragment.Raw))
			structuredIndex += fragment.RepresentedToolCount
			if structuredIndex > len(structuredTools) {
				return nil, false
			}
			continue
		}
		if structuredIndex >= len(structuredTools) {
			return nil, false
		}
		tools = append(tools, cloneRaw(structuredTools[structuredIndex]))
		structuredIndex++
	}

	if structuredIndex != len(structuredTools) {
		return nil, false
	}

	return tools, true
}

func structuredToolSignaturesMatch(structuredTools []json.RawMessage, expected []string) bool {
	if len(structuredTools) != len(expected) {
		return false
	}

	for i, rawTool := range structuredTools {
		var tool Tool
		if err := json.Unmarshal(rawTool, &tool); err != nil {
			return false
		}
		if responseToolSignature(tool) != expected[i] {
			return false
		}
	}

	return true
}

// hasNonEmptyTools reports whether the marshaled request carries at least one
// tool. tool_choice must not be sent when the request has no tools.
func hasNonEmptyTools(raw json.RawMessage) bool {
	if len(raw) == 0 {
		return false
	}

	var tools []json.RawMessage
	if json.Unmarshal(raw, &tools) != nil {
		return false
	}

	return len(tools) > 0
}

func rawToolChoiceMatchesCurrentTools(raw json.RawMessage, current *ToolChoice) bool {
	var rawChoice ToolChoice
	if err := json.Unmarshal(raw, &rawChoice); err != nil {
		return false
	}

	if (rawChoice.Type != nil && *rawChoice.Type == "allowed_tools") ||
		(current != nil && current.Type != nil && *current.Type == "allowed_tools") {
		if current == nil {
			return false
		}
		// Matching only mode would restore a stale allowlist after a caller
		// changed its members or replaced it with an unrestricted string mode.
		expected, err := json.Marshal(&rawChoice)
		if err != nil {
			return false
		}
		actual, err := json.Marshal(current)
		return err == nil && bytes.Equal(expected, actual)
	}
	if current == nil {
		return true
	}

	currentSignature := toolChoiceSignature(current)
	if currentSignature == "" {
		return true
	}

	return toolChoiceSignature(&rawChoice) == currentSignature
}

func toolChoiceSignature(choice *ToolChoice) string {
	if choice == nil {
		return ""
	}

	if choice.Mode != nil {
		return "mode:" + *choice.Mode
	}

	if choice.Type != nil && choice.Name != nil {
		return "named:" + *choice.Type + ":" + *choice.Name
	}

	if len(choice.Tools) > 0 {
		return "tools"
	}

	return ""
}

func cloneRaw(src json.RawMessage) json.RawMessage {
	if len(src) == 0 {
		return nil
	}

	return append(json.RawMessage(nil), src...)
}
