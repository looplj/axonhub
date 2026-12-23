// 职责: 保留 Anthropic 请求转换中会丢失的工具引用和隐式思考预算来源。
// 关联文件:
//   llm/transformer/anthropic/inbound_convert.go
//   llm/transformer/anthropic/outbound.go
//   llm/transformer/anthropic/commandcode_compatibility.go
// 注意事项: 支持列表以最终出站模型为准。转换元数据不写入请求 JSON。

package anthropic

import (
	"encoding/json"
	"maps"
	"sort"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	commandCodeConversionKey = "anthropic_commandcode_conversion"
	commandCodeReferencesKey = "anthropic_tool_references"
)

type commandCodeConversion struct {
	defaultBudget int64
	toolResults   map[string]commandCodeToolResult
}

type commandCodeToolResult struct {
	content        string
	withReferences []json.RawMessage
}

// HasCommandCodeGeneratedBudget reports whether the converter supplied the budget.
func HasCommandCodeGeneratedBudget(request *httpclient.Request) bool {
	conversion, _ := request.TransformerMetadata[commandCodeConversionKey].(commandCodeConversion)
	return conversion.defaultBudget > 0
}

// ForgetCommandCodeGeneratedBudget marks the budget as no longer owned by the
// converter. An explicit override may write the same numeric value.
func ForgetCommandCodeGeneratedBudget(request *httpclient.Request) {
	conversion, _ := request.TransformerMetadata[commandCodeConversionKey].(commandCodeConversion)
	if conversion.defaultBudget == 0 {
		return
	}

	conversion.defaultBudget = 0
	request.TransformerMetadata = maps.Clone(request.TransformerMetadata)
	request.TransformerMetadata[commandCodeConversionKey] = conversion
}

// DiscardCommandCodeConversion clears metadata for a body replaced by pass-through.
func DiscardCommandCodeConversion(request *httpclient.Request) {
	if _, ok := request.TransformerMetadata[commandCodeConversionKey]; ok {
		request.TransformerMetadata = maps.Clone(request.TransformerMetadata)
		delete(request.TransformerMetadata, commandCodeConversionKey)
	}
}

func rememberCommandCodeToolReference(request *llm.Request, toolCallID *string, index int, name string) {
	if toolCallID == nil || *toolCallID == "" {
		return
	}

	references, _ := request.TransformerMetadata[commandCodeReferencesKey].(map[string][]orderedContentBlock)
	if references == nil {
		references = make(map[string][]orderedContentBlock)
		request.TransformerMetadata[commandCodeReferencesKey] = references
	}
	references[*toolCallID] = append(references[*toolCallID], orderedContentBlock{
		idx:   index,
		block: MessageContentBlock{Type: "tool_reference", ToolName: name},
	})
}

// Preserve alternatives alongside the ordinary converted body so later model
// overrides can still determine whether compatibility applies.
func preserveCommandCodeConversion(request *httpclient.Request, source *llm.Request, converted *MessageRequest) {
	var conversion commandCodeConversion
	thinkingType, _ := source.TransformerMetadata[TransformerMetadataKeyThinkingType].(string)
	if thinkingType == "enabled" &&
		source.ReasoningBudget == nil && converted.Thinking != nil && converted.Thinking.Type == "enabled" {
		conversion.defaultBudget = converted.Thinking.BudgetTokens
	}

	references, _ := source.TransformerMetadata[commandCodeReferencesKey].(map[string][]orderedContentBlock)
	if len(references) == 0 && conversion.defaultBudget == 0 {
		return
	}

	toolMessages := make(map[string]llm.Message, len(references))
	for _, message := range source.Messages {
		if message.Role == "tool" && message.ToolCallID != nil && references[*message.ToolCallID] != nil {
			toolMessages[*message.ToolCallID] = message
		}
	}

	if len(toolMessages) > 0 {
		conversion.toolResults = make(map[string]commandCodeToolResult)
		for _, message := range converted.Messages {
			for _, block := range message.Content.MultipleContent {
				if block.Type != "tool_result" || block.ToolUseID == nil || block.Content == nil {
					continue
				}
				if toolMessage, ok := toolMessages[*block.ToolUseID]; ok {
					if result, ok := commandCodeToolResultWithReferences(toolMessage, block.Content, references[*block.ToolUseID]); ok {
						conversion.toolResults[*block.ToolUseID] = result
					}
				}
			}
		}
	}

	if conversion.defaultBudget != 0 || len(conversion.toolResults) > 0 {
		ensureMetaMap(&request.TransformerMetadata)
		request.TransformerMetadata[commandCodeConversionKey] = conversion
	}
}

func commandCodeToolResultWithReferences(message llm.Message, content *MessageContent, references []orderedContentBlock) (commandCodeToolResult, bool) {
	// Use only the parts that survived conversion and channel transforms. In
	// particular, this must not bring back images pruned from the tool result.
	blocks := make([]orderedContentBlock, 0, len(references)+len(content.MultipleContent))
	blocks = append(blocks, references...)
	next := 0
	for _, part := range message.Content.MultipleContent {
		if _, ok := convertAnthropicToolResultPart(part); !ok {
			continue
		}
		if next >= len(content.MultipleContent) {
			return commandCodeToolResult{}, false
		}
		blocks = append(blocks, orderedContentBlock{
			idx:   getAnthropicBlockIndex(part.TransformerMetadata),
			block: content.MultipleContent[next],
		})
		next++
	}
	if next != len(content.MultipleContent) {
		return commandCodeToolResult{}, false
	}

	sort.SliceStable(blocks, func(i, j int) bool { return blocks[i].idx < blocks[j].idx })
	original, err := json.Marshal(content)
	if err != nil {
		return commandCodeToolResult{}, false
	}
	result := commandCodeToolResult{content: string(original), withReferences: make([]json.RawMessage, 0, len(blocks))}
	for _, block := range blocks {
		raw, err := json.Marshal(block.block)
		if err != nil {
			return commandCodeToolResult{}, false
		}
		result.withReferences = append(result.withReferences, raw)
	}
	return result, true
}
