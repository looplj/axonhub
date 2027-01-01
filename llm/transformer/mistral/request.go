// 职责: 把 OpenAI Chat Completions 出站 JSON 改写成 Mistral 接受的字段名、消息角色和思考块。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/model.go
//   llm/transformer/openai/outbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   配对时 system 与 developer 都视为 system。developer 改名为 system 后，多余的 system 会按 OpenAI mergeSystemMessages 的规则合成一条并放到最前。
//   客户端若把 image_url 写成 JSON 字符串，出站仍发字符串，不改成 {url}。

package mistral

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
)

const mistralVibeCallSource = "vibe_code"

var droppedTopLevelKeys = []string{
	"user", "logit_bias", "store", "safety_identifier", "verbosity",
	"thinking", "reasoning_budget", "reasoning_summary",
}

var passthroughTopLevelKeys = []string{
	"safe_prompt", "guardrails", "prediction", "repetition_penalty", "n",
}

func rewriteRequestBody(body []byte, source []llm.Message, raw []byte) ([]byte, error) {
	var err error
	if gjson.GetBytes(body, "max_completion_tokens").Exists() {
		if !gjson.GetBytes(body, "max_tokens").Exists() {
			body, err = sjson.SetRawBytes(body, "max_tokens", []byte(gjson.GetBytes(body, "max_completion_tokens").Raw))
			if err != nil {
				return nil, err
			}
		}
		body, err = sjson.DeleteBytes(body, "max_completion_tokens")
		if err != nil {
			return nil, err
		}
	}
	if value := gjson.GetBytes(raw, "random_seed"); len(raw) > 0 && value.Exists() && !gjson.GetBytes(body, "random_seed").Exists() {
		body, err = sjson.SetRawBytes(body, "random_seed", []byte(value.Raw))
		if err != nil {
			return nil, err
		}
	}
	if gjson.GetBytes(body, "seed").Exists() {
		if !gjson.GetBytes(body, "random_seed").Exists() {
			body, err = sjson.SetRawBytes(body, "random_seed", []byte(gjson.GetBytes(body, "seed").Raw))
			if err != nil {
				return nil, err
			}
		}
		body, err = sjson.DeleteBytes(body, "seed")
		if err != nil {
			return nil, err
		}
	}
	body, err = normalizeGreedyTopP(body)
	if err != nil {
		return nil, err
	}
	for _, key := range droppedTopLevelKeys {
		body, err = sjson.DeleteBytes(body, key)
		if err != nil {
			return nil, err
		}
	}
	if tier := gjson.GetBytes(body, "service_tier"); tier.Exists() && !isSupportedMistralServiceTier(tier.String()) {
		body, err = sjson.DeleteBytes(body, "service_tier")
		if err != nil {
			return nil, err
		}
	}
	body, err = copyAllowlistedRawFields(body, raw)
	if err != nil {
		return nil, err
	}
	body, err = sanitizeMetadata(body)
	if err != nil {
		return nil, err
	}

	sourceNonSystem := make([]llm.Message, 0, len(source))
	for _, msg := range source {
		if !isSystemRole(msg.Role) {
			sourceNonSystem = append(sourceNonSystem, msg)
		}
	}
	outputCount := int(gjson.GetBytes(body, "messages.#").Int())
	for i := 0; i < outputCount; i++ {
		base := fmt.Sprintf("messages.%d", i)
		role := gjson.GetBytes(body, base+".role").String()
		if role == "developer" {
			body, err = sjson.SetBytes(body, base+".role", "system")
			if err != nil {
				return nil, err
			}
		}
		if role != "tool" {
			body, err = sjson.DeleteBytes(body, base+".name")
			if err != nil {
				return nil, err
			}
		}
		body, err = sjson.DeleteBytes(body, base+".reasoning")
		if err != nil {
			return nil, err
		}
		body, err = sjson.DeleteBytes(body, base+".reasoning_content")
		if err != nil {
			return nil, err
		}
		body, err = encodeToolArguments(body, base)
		if err != nil {
			return nil, err
		}
	}
	body, err = collapseSystemMessages(body)
	if err != nil {
		return nil, err
	}
	outputCount = int(gjson.GetBytes(body, "messages.#").Int())
	nonSystemStart := 0
	if outputCount > 0 && gjson.GetBytes(body, "messages.0.role").String() == "system" {
		nonSystemStart = 1
	}
	rawNonSystem := rawNonSystemMessages(raw)
	rawAligned := len(rawNonSystem) == len(sourceNonSystem)
	for i := nonSystemStart; i < outputCount; i++ {
		base := fmt.Sprintf("messages.%d", i)
		sourceIndex := i - nonSystemStart
		if sourceIndex < 0 || sourceIndex >= len(sourceNonSystem) {
			return nil, fmt.Errorf("mistral message %d has no source message", i)
		}
		var rawMsg gjson.Result
		if rawAligned && rawNonSystem[sourceIndex].Get("role").String() == sourceNonSystem[sourceIndex].Role {
			rawMsg = rawNonSystem[sourceIndex]
		}
		body, err = applyThinkingBlock(body, base, sourceNonSystem[sourceIndex], rawMsg)
		if err != nil {
			return nil, err
		}
		body, err = applyPrefix(body, base, rawMsg)
		if err != nil {
			return nil, err
		}
		body, err = applyImageURLShapes(body, base, rawMsg)
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

func isSystemRole(role string) bool {
	return role == "system" || role == "developer"
}

// normalizeGreedyTopP forces top_p to 1 when temperature is 0, because Mistral
// rejects greedy sampling paired with top_p != 1.
func normalizeGreedyTopP(body []byte) ([]byte, error) {
	temp := gjson.GetBytes(body, "temperature")
	if temp.Type != gjson.Number || temp.Float() != 0 {
		return body, nil
	}
	topP := gjson.GetBytes(body, "top_p")
	if topP.Exists() && topP.Type == gjson.Number && topP.Float() == 1 {
		return body, nil
	}

	return sjson.SetBytes(body, "top_p", 1)
}

func isSupportedMistralServiceTier(tier string) bool {
	switch tier {
	case "auto", "standard_only", "priority", "fast":
		return true
	default:
		return false
	}
}

func collapseSystemMessages(body []byte) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body, nil
	}
	var (
		systems    []gjson.Result
		rest       []gjson.Result
		systemText strings.Builder
	)
	messages.ForEach(func(_, message gjson.Result) bool {
		if message.Get("role").String() != "system" {
			rest = append(rest, message)
			return true
		}
		systems = append(systems, message)
		for _, text := range jsonMessageTextParts(message) {
			if systemText.Len() > 0 {
				systemText.WriteString("\n\n")
			}
			systemText.WriteString(text)
		}
		return true
	})
	if len(systems) == 0 {
		return body, nil
	}
	merged := []byte(systems[0].Raw)
	if len(systems) > 1 {
		var err error
		merged, err = sjson.SetBytes(merged, "content", systemText.String())
		if err != nil {
			return nil, err
		}
	}
	parts := make([][]byte, 0, 1+len(rest))
	parts = append(parts, merged)
	for _, message := range rest {
		parts = append(parts, []byte(message.Raw))
	}
	return sjson.SetRawBytes(body, "messages", append(append([]byte{'['}, bytes.Join(parts, []byte{','})...), ']'))
}

func jsonMessageTextParts(message gjson.Result) []string {
	content := message.Get("content")
	if content.IsArray() {
		var parts []string
		for _, part := range content.Array() {
			if part.Get("type").String() != "text" || !part.Get("text").Exists() {
				continue
			}
			parts = append(parts, part.Get("text").String())
		}
		return parts
	}
	if content.Type == gjson.String {
		return []string{content.String()}
	}
	return nil
}

func copyAllowlistedRawFields(body, raw []byte) ([]byte, error) {
	if len(raw) == 0 {
		return body, nil
	}
	var err error
	for _, key := range passthroughTopLevelKeys {
		value := gjson.GetBytes(raw, key)
		if !value.Exists() {
			continue
		}
		body, err = sjson.SetRawBytes(body, key, []byte(value.Raw))
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

func applyThinkingBlock(body []byte, base string, source llm.Message, rawMsg gjson.Result) ([]byte, error) {
	content := gjson.GetBytes(body, base+".content")
	blocks := thinkingBlocks(source, content, rawMsg)
	if len(blocks) == 0 {
		if !hasThinkingPart(content) {
			return body, nil
		}
		visible := visibleParts(content)
		if len(visible) == 0 {
			return sjson.SetBytes(body, base+".content", "")
		}
		return sjson.SetRawBytes(body, base+".content", append(append([]byte{'['}, bytes.Join(visible, []byte{','})...), ']'))
	}
	visible := visibleParts(content)
	if len(visible) == 0 {
		visible = append(visible, []byte(`{"type":"text","text":""}`))
	}
	parts := append(append([][]byte{}, blocks...), visible...)
	return sjson.SetRawBytes(body, base+".content", append(append([]byte{'['}, bytes.Join(parts, []byte{','})...), ']'))
}

func thinkingBlocks(source llm.Message, content gjson.Result, rawMsg gjson.Result) [][]byte {
	text := lo.FromPtr(source.ReasoningContent)
	if text == "" {
		text = lo.FromPtr(source.Reasoning)
	}
	if rawBlocks := rawThinkingBlocks(rawMsg); len(rawBlocks) > 0 {
		// Keep native Mistral thinking blocks (such as closed:true) only when
		// the reasoning text matches or the thinking content part is still
		// present on the transformed message (so middleware that stripped it
		// is not bypassed).
		if (text == "" && hasThinkingPart(content)) || (text != "" && text == rawThinkingBlocksText(rawBlocks)) {
			return rawBlocks
		}
	}
	if text == "" {
		return nil
	}
	encoded, _ := json.Marshal(map[string]any{
		"type":     "thinking",
		"thinking": []map[string]string{{"type": "text", "text": text}},
	})
	return [][]byte{encoded}
}

func rawThinkingBlocksText(blocks [][]byte) string {
	var builder strings.Builder
	for _, block := range blocks {
		for _, item := range gjson.GetBytes(block, "thinking").Array() {
			if itemText, ok := thinkingItemText(item); ok {
				builder.WriteString(itemText)
			}
		}
	}
	return builder.String()
}

func rawThinkingBlocks(message gjson.Result) [][]byte {
	content := message.Get("content")
	if !content.IsArray() {
		return nil
	}
	var blocks [][]byte
	for _, part := range content.Array() {
		if part.Get("type").String() != "thinking" || !part.Get("thinking").IsArray() {
			continue
		}
		blocks = append(blocks, []byte(part.Raw))
	}
	return blocks
}

func hasThinkingPart(content gjson.Result) bool {
	if !content.IsArray() {
		return false
	}
	for _, part := range content.Array() {
		if part.Get("type").String() == "thinking" {
			return true
		}
	}
	return false
}

func visibleParts(content gjson.Result) [][]byte {
	if !content.Exists() || content.Type == gjson.Null {
		return nil
	}
	if content.Type == gjson.String {
		encoded, _ := json.Marshal(map[string]any{"type": "text", "text": content.String()})
		return [][]byte{encoded}
	}
	if !content.IsArray() {
		return [][]byte{[]byte(content.Raw)}
	}
	var parts [][]byte
	for _, part := range content.Array() {
		if part.Get("type").String() == "thinking" {
			continue
		}
		parts = append(parts, []byte(part.Raw))
	}
	return parts
}

func applyPrefix(body []byte, base string, rawMsg gjson.Result) ([]byte, error) {
	prefix := rawMsg.Get("prefix")
	if !prefix.Exists() {
		return body, nil
	}
	return sjson.SetRawBytes(body, base+".prefix", []byte(prefix.Raw))
}

func applyImageURLShapes(body []byte, base string, rawMsg gjson.Result) ([]byte, error) {
	rawContent := rawMsg.Get("content")
	if !rawContent.IsArray() {
		return body, nil
	}
	content := gjson.GetBytes(body, base+".content")
	if !content.IsArray() {
		return body, nil
	}

	rawParts := rawContent.Array()
	contentParts := content.Array()
	if len(rawParts) == len(contentParts) {
		var err error
		for i, part := range contentParts {
			if part.Get("type").String() != "image_url" {
				continue
			}
			rawPart := rawParts[i]
			if rawPart.Get("type").String() != "image_url" || rawPart.Get("image_url").Type != gjson.String {
				continue
			}
			currentURL := part.Get("image_url.url")
			if currentURL.Type != gjson.String {
				continue
			}
			body, err = sjson.SetRawBytes(body, fmt.Sprintf("%s.content.%d.image_url", base, i), []byte(currentURL.Raw))
			if err != nil {
				return nil, err
			}
		}
		return body, nil
	}

	rawImages := rawImageURLParts(rawMsg)
	if len(rawImages) == 0 {
		return body, nil
	}
	rawIndex := 0
	var err error
	for i, part := range contentParts {
		if part.Get("type").String() != "image_url" {
			continue
		}
		currentURL := part.Get("image_url.url")
		if currentURL.Type != gjson.String {
			continue
		}
		matchedIdx := -1
		for searchIdx := rawIndex; searchIdx < len(rawImages); searchIdx++ {
			if rawImageURLValue(rawImages[searchIdx]) == currentURL.String() {
				matchedIdx = searchIdx
				break
			}
		}
		if matchedIdx < 0 {
			continue
		}
		rawURL := rawImages[matchedIdx]
		rawIndex = matchedIdx + 1
		if rawURL.Type != gjson.String {
			continue
		}
		body, err = sjson.SetRawBytes(body, fmt.Sprintf("%s.content.%d.image_url", base, i), []byte(currentURL.Raw))
		if err != nil {
			return nil, err
		}
	}

	return body, nil
}

func rawImageURLValue(imageURL gjson.Result) string {
	if imageURL.Type == gjson.String {
		return imageURL.String()
	}
	if imageURL.IsObject() {
		if urlField := imageURL.Get("url"); urlField.Type == gjson.String {
			return urlField.String()
		}
	}
	return ""
}

func rawNonSystemMessages(raw []byte) []gjson.Result {
	if len(raw) == 0 {
		return nil
	}
	messages := gjson.GetBytes(raw, "messages")
	if !messages.IsArray() {
		return nil
	}

	var result []gjson.Result
	messages.ForEach(func(_, message gjson.Result) bool {
		if !isSystemRole(message.Get("role").String()) {
			result = append(result, message)
		}
		return true
	})

	return result
}

func rawImageURLParts(message gjson.Result) []gjson.Result {
	content := message.Get("content")
	if !content.IsArray() {
		return nil
	}

	var parts []gjson.Result
	for _, part := range content.Array() {
		if part.Get("type").String() != "image_url" || !part.Get("image_url").Exists() {
			continue
		}
		parts = append(parts, part.Get("image_url"))
	}

	return parts
}

func encodeToolArguments(body []byte, base string) ([]byte, error) {
	var err error
	count := int(gjson.GetBytes(body, base+".tool_calls.#").Int())
	for i := 0; i < count; i++ {
		path := fmt.Sprintf("%s.tool_calls.%d.function.arguments", base, i)
		value := gjson.GetBytes(body, path)
		if !value.Exists() || value.Type == gjson.String {
			continue
		}
		encoded, marshalErr := json.Marshal(value.Raw)
		if marshalErr != nil {
			return nil, marshalErr
		}
		body, err = sjson.SetRawBytes(body, path, encoded)
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

// sanitizeMetadata drops non-string or empty-string values from top-level
// metadata because Mistral rejects them with HTTP 422.
func sanitizeMetadata(body []byte) ([]byte, error) {
	meta := gjson.GetBytes(body, "metadata")
	if !meta.Exists() {
		return body, nil
	}
	if !meta.IsObject() {
		return sjson.DeleteBytes(body, "metadata")
	}

	cleaned := make(map[string]string)
	dirty := false
	meta.ForEach(func(key, value gjson.Result) bool {
		if value.Type != gjson.String || value.String() == "" {
			dirty = true
			return true
		}
		cleaned[key.String()] = value.String()
		return true
	})

	if len(cleaned) == 0 {
		return sjson.DeleteBytes(body, "metadata")
	}
	if !dirty {
		return body, nil
	}

	encoded, err := json.Marshal(cleaned)
	if err != nil {
		return nil, err
	}
	return sjson.SetRawBytes(body, "metadata", encoded)
}

// stripVibeBillingAttribution removes metadata.call_source="vibe_code" so
// requests routed through mistral_studio charge api_budget rather than vibe_budget.
func stripVibeBillingAttribution(body []byte) ([]byte, error) {
	callSource := gjson.GetBytes(body, "metadata.call_source")
	if !callSource.Exists() || callSource.Type != gjson.String || !strings.EqualFold(strings.TrimSpace(callSource.String()), mistralVibeCallSource) {
		return body, nil
	}

	body, err := sjson.DeleteBytes(body, "metadata.call_source")
	if err != nil {
		return nil, err
	}
	if meta := gjson.GetBytes(body, "metadata"); meta.IsObject() && len(meta.Map()) == 0 {
		return sjson.DeleteBytes(body, "metadata")
	}

	return body, nil
}
