// 职责: 把 Mistral 聊天响应和流式块改写成现有 OpenAI 解析器能读的形状。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/transformer/openai/outbound.go
//   llm/transformer/openai/model.go
//   llm/model.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   空思考文本不能写成 reasoning_content。
//   非流式工具调用标记省略出站到客户端时的 index；流式增量保留 index。

package mistral

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func rewriteResponseBody(body []byte) ([]byte, error) {
	var err error
	body, err = sjson.DeleteBytes(body, "p")
	if err != nil {
		return nil, err
	}
	count := int(gjson.GetBytes(body, "choices.#").Int())
	for i := 0; i < count; i++ {
		base := fmt.Sprintf("choices.%d", i)
		body, err = sjson.DeleteBytes(body, base+".p")
		if err != nil {
			return nil, err
		}
		body, err = sjson.DeleteBytes(body, base+".delta.p")
		if err != nil {
			return nil, err
		}
		if gjson.GetBytes(body, base+".finish_reason").String() == "model_length" {
			body, err = sjson.SetBytes(body, base+".finish_reason", "length")
			if err != nil {
				return nil, err
			}
		}
		body, err = rewriteContentBlocks(body, base+".message")
		if err != nil {
			return nil, err
		}
		body, err = rewriteContentBlocks(body, base+".delta")
		if err != nil {
			return nil, err
		}
		body, err = rewriteToolCalls(body, base+".message")
		if err != nil {
			return nil, err
		}
		body, err = rewriteToolCalls(body, base+".delta")
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

func rewriteToolCalls(body []byte, prefix string) ([]byte, error) {
	toolCalls := gjson.GetBytes(body, prefix+".tool_calls")
	if !toolCalls.IsArray() {
		return body, nil
	}

	var err error
	count := len(toolCalls.Array())
	for i := 0; i < count; i++ {
		callBase := fmt.Sprintf("%s.tool_calls.%d", prefix, i)
		if id := gjson.GetBytes(body, callBase+".id"); id.Type == gjson.String && id.String() == "null" {
			body, err = sjson.DeleteBytes(body, callBase+".id")
			if err != nil {
				return nil, err
			}
		}
		argsPath := callBase + ".function.arguments"
		args := gjson.GetBytes(body, argsPath)
		if !args.Exists() || args.Type == gjson.String || args.Type == gjson.Null {
			continue
		}
		var compact bytes.Buffer
		rawArgs := args.Raw
		if json.Compact(&compact, []byte(rawArgs)) == nil {
			rawArgs = compact.String()
		}
		encoded, marshalErr := json.Marshal(rawArgs)
		if marshalErr != nil {
			return nil, marshalErr
		}
		body, err = sjson.SetRawBytes(body, argsPath, encoded)
		if err != nil {
			return nil, err
		}
	}

	return body, nil
}

func thinkingItemText(item gjson.Result) (string, bool) {
	if item.Type == gjson.String {
		return item.String(), true
	}
	if item.IsObject() {
		if typ := item.Get("type").String(); typ != "" && typ != "text" {
			return "", false
		}
		if text := item.Get("text"); text.Type == gjson.String {
			return text.String(), true
		}
	}
	return "", false
}

func rewriteContentBlocks(body []byte, prefix string) ([]byte, error) {
	content := gjson.GetBytes(body, prefix+".content")
	if !content.IsArray() {
		return body, nil
	}
	var (
		reasoning   strings.Builder
		text        strings.Builder
		hasText     bool
		hasThinking bool
		hasNonText  bool
		otherParts  [][]byte
	)
	for _, part := range content.Array() {
		switch part.Get("type").String() {
		case "thinking":
			hasThinking = true
			for _, item := range part.Get("thinking").Array() {
				if itemText, ok := thinkingItemText(item); ok {
					reasoning.WriteString(itemText)
				}
			}
		case "text":
			hasText = true
			text.WriteString(part.Get("text").String())
			otherParts = append(otherParts, []byte(part.Raw))
		default:
			hasNonText = true
			otherParts = append(otherParts, []byte(part.Raw))
		}
	}
	// Preserve structured multimodal arrays when there are non-text parts and no thinking blocks.
	if !hasThinking && hasNonText {
		return body, nil
	}

	var err error
	switch {
	case hasNonText:
		var joined bytes.Buffer
		joined.WriteByte('[')
		for i, rawPart := range otherParts {
			if i > 0 {
				joined.WriteByte(',')
			}
			joined.Write(rawPart)
		}
		joined.WriteByte(']')
		body, err = sjson.SetRawBytes(body, prefix+".content", joined.Bytes())
	case hasText:
		body, err = sjson.SetBytes(body, prefix+".content", text.String())
	default:
		body, err = sjson.DeleteBytes(body, prefix+".content")
	}
	if err != nil {
		return nil, err
	}
	if reasoning.Len() > 0 {
		body, err = sjson.SetBytes(body, prefix+".reasoning_content", reasoning.String())
		if err != nil {
			return nil, err
		}
	}
	return body, nil
}

func markNonStreamToolCalls(resp *llm.Response) {
	if resp == nil {
		return
	}
	for i := range resp.Choices {
		msg := resp.Choices[i].Message
		if msg == nil {
			continue
		}
		for j := range msg.ToolCalls {
			msg.ToolCalls[j].Index = 0
			if msg.ToolCalls[j].TransformerMetadata == nil {
				msg.ToolCalls[j].TransformerMetadata = map[string]any{}
			}
			msg.ToolCalls[j].TransformerMetadata[openai.TransformerMetadataKeyMistralDropIndex] = true
		}
	}
}
