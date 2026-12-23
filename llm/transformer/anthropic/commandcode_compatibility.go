// Purpose: Apply optional compatibility fixes to Anthropic Messages requests for selected Command Code models.
// Related files:
//   llm/transformer/anthropic/outbound.go
//   internal/server/biz/channel_llm.go
// Applicable rules:
//   .agents/rules/go-general.md

package anthropic

import (
	"bytes"
	"encoding/json"
	"slices"
	"strconv"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

var _ transformer.TransportRequestFinalizer = (*OutboundTransformer)(nil)

// FinalizeTransportRequest applies opt-in Command Code Anthropic fixes after
// model mapping, pass-through, and request overrides have produced the final
// provider body. The request is cloned only when one of the selected-model
// fixes changes its JSON.
func (t *OutboundTransformer) FinalizeTransportRequest(request *httpclient.Request) *httpclient.Request {
	if t == nil || t.config == nil || t.config.Type != PlatformCommandCode ||
		request == nil || request.APIFormat != llm.APIFormatAnthropicMessage.String() ||
		len(t.config.CommandCodeCompatibilityModels) == 0 || !gjson.ValidBytes(request.Body) {
		return request
	}

	model := gjson.GetBytes(request.Body, "model")
	if model.Type != gjson.String || !slices.Contains(t.config.CommandCodeCompatibilityModels, model.String()) {
		return request
	}

	conversion, _ := request.TransformerMetadata[commandCodeConversionKey].(commandCodeConversion)
	body := normalizeCommandCodeMessages(request.Body, conversion.toolResults)
	body = normalizeCommandCodeThinking(body, conversion.defaultBudget)
	if bytes.Equal(body, request.Body) {
		return request
	}

	finalized := *request
	finalized.Body = body

	return &finalized
}

func normalizeCommandCodeMessages(body []byte, toolResults map[string]commandCodeToolResult) []byte {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body
	}

	items := messages.Array()
	normalizedMessages := make([][]byte, 0, len(items))
	changed := false
	for _, message := range items {
		messageBody := []byte(message.Raw)
		role := message.Get("role")
		roleName := role.String()
		if role.Type == gjson.String && roleName == "system" {
			content := message.Get("content")
			if content.IsArray() && len(content.Array()) == 0 {
				changed = true
				continue
			}

			updated, err := sjson.SetBytes(messageBody, "role", "user")
			if err == nil {
				messageBody = updated
				roleName = "user"
				changed = true
			}
		}

		if role.Type != gjson.String || roleName != "user" {
			normalizedMessages = append(normalizedMessages, messageBody)
			continue
		}

		content := message.Get("content")
		if !content.IsArray() {
			normalizedMessages = append(normalizedMessages, messageBody)
			continue
		}

		updatedContent, contentChanged := normalizeCommandCodeToolResultContent([]byte(content.Raw), toolResults)
		if !contentChanged {
			normalizedMessages = append(normalizedMessages, messageBody)
			continue
		}

		updated, err := sjson.SetRawBytes(messageBody, "content", updatedContent)
		if err == nil {
			messageBody = updated
			changed = true
		}
		normalizedMessages = append(normalizedMessages, messageBody)
	}

	if !changed {
		return body
	}

	updated, err := sjson.SetRawBytes(body, "messages", encodeJSONArray(normalizedMessages))
	if err != nil {
		return body
	}

	return updated
}

func normalizeCommandCodeToolResultContent(content []byte, toolResults map[string]commandCodeToolResult) ([]byte, bool) {
	var blocks []json.RawMessage
	if err := json.Unmarshal(content, &blocks); err != nil {
		return content, false
	}

	result := make([][]byte, 0, len(blocks))
	images := make([][]byte, 0)
	changed := false

	for _, rawBlock := range blocks {
		block := []byte(rawBlock)
		if gjson.GetBytes(block, "type").String() != "tool_result" {
			result = append(result, block)
			continue
		}

		innerContent := gjson.GetBytes(block, "content")
		converted, hasReferences := toolResults[gjson.GetBytes(block, "tool_use_id").String()]
		restoredReferences := hasReferences && innerContent.Raw == converted.content
		var innerBlocks []json.RawMessage
		switch {
		case restoredReferences:
			innerBlocks = converted.withReferences
		case innerContent.IsArray():
			if err := json.Unmarshal([]byte(innerContent.Raw), &innerBlocks); err != nil {
				result = append(result, block)
				continue
			}
		default:
			result = append(result, block)
			continue
		}

		kept := make([][]byte, 0, len(innerBlocks))
		refs := make([]string, 0)
		toolReferencesChanged := false
		for _, rawInnerBlock := range innerBlocks {
			innerBlock := []byte(rawInnerBlock)
			switch gjson.GetBytes(innerBlock, "type").String() {
			case "image":
				images = append(images, innerBlock)
				refs = append(refs, strconv.Itoa(len(images)))
				changed = true
				continue
			case "tool_reference":
				name := gjson.GetBytes(innerBlock, "tool_name").String()
				if name == "" {
					name = "unknown"
				}
				textBlock, err := json.Marshal(map[string]string{
					"type": "text",
					"text": "Tool reference: " + name,
				})
				if err != nil {
					return content, false
				}
				kept = append(kept, textBlock)
				toolReferencesChanged = true
				changed = true
				continue
			}
			kept = append(kept, innerBlock)
		}

		if len(refs) == 0 && !toolReferencesChanged {
			result = append(result, block)
			continue
		}

		if len(refs) != 0 {
			marker, err := json.Marshal(map[string]string{
				"type": "text",
				"text": "[Images from this tool result are appended below as image " + strings.Join(refs, ", image ") + ".]",
			})
			if err != nil {
				return content, false
			}
			kept = append(kept, marker)
		}

		updatedInnerContent := encodeJSONArray(kept)
		updatedBlock, err := sjson.SetRawBytes(block, "content", updatedInnerContent)
		if err != nil {
			return content, false
		}
		result = append(result, updatedBlock)
	}

	if !changed {
		return content, false
	}
	result = append(result, images...)

	return encodeJSONArray(result), true
}

func normalizeCommandCodeThinking(body []byte, defaultBudget int64) []byte {
	if gjson.GetBytes(body, "output_config.effort").String() == "off" {
		updated, err := sjson.DeleteBytes(body, "output_config.effort")
		if err != nil {
			return body
		}

		updated, err = sjson.SetRawBytes(updated, "thinking", []byte(`{"type":"disabled"}`))
		if err != nil {
			return body
		}

		return updated
	}

	thinking := gjson.GetBytes(body, "thinking")
	if !thinking.IsObject() {
		return body
	}

	if thinking.Get("display").String() == "updates" {
		updated, err := sjson.DeleteBytes(body, "thinking.display")
		if err == nil {
			body = updated
		}
	}

	if thinking.Get("type").String() != "enabled" {
		return body
	}

	budget := thinking.Get("budget_tokens")
	if budget.Exists() && budget.Type != gjson.Null &&
		!(budget.Type == gjson.Number && (budget.Float() == 0 || defaultBudget > 0 && budget.Float() == float64(defaultBudget))) {
		return body
	}

	updated, err := sjson.SetBytes(body, "thinking.type", "adaptive")
	if err != nil {
		return body
	}
	if budget.Exists() {
		updated, err = sjson.DeleteBytes(updated, "thinking.budget_tokens")
		if err != nil {
			return body
		}
	}

	return updated
}

func encodeJSONArray(values [][]byte) []byte {
	return append(append([]byte{'['}, bytes.Join(values, []byte{','})...), ']')
}
