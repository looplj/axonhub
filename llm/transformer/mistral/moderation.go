// 职责: 适配 Mistral /v1/moderations 的纯文本输入归一化、metadata 注入，以及响应中缺失 flagged 字段的自动推导与用量保留。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/transformer/mistral/embedding.go
//   llm/transformer/openai/moderation.go
//   llm/moderation.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   Mistral 审核响应只返回 categories 与 category_scores，不含 OpenAI 要求的 flagged 布尔字段，需按 categories 任一项为 true 推导。
//   Mistral 不接受多模态对象数组输入；纯文本 parts 会合并为单条字符串以保持单结果基数，包含非文本 part 时明确报错。

package mistral

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

type mistralModerationResponse struct {
	ID      string                         `json:"id"`
	Model   string                         `json:"model"`
	Results []llm.ModerationClassification `json:"results"`
	Usage   *llm.Usage                     `json:"usage,omitempty"`
}

func rewriteModerationRequest(httpReq *httpclient.Request, llmReq *llm.Request) (*httpclient.Request, error) {
	if httpReq == nil {
		return nil, nil
	}

	body := httpReq.Body
	var err error

	if llmReq != nil && llmReq.Moderation != nil && len(llmReq.Moderation.Input.Parts) > 0 {
		texts := make([]string, 0, len(llmReq.Moderation.Input.Parts))
		for i, part := range llmReq.Moderation.Input.Parts {
			if strings.TrimSpace(part.Type) != "text" {
				return nil, fmt.Errorf("%w: mistral moderations only supports text input (unsupported input[%d].type=%q)", transformer.ErrInvalidRequest, i, part.Type)
			}
			texts = append(texts, part.Text)
		}
		// OpenAI multimodal input array represents one item producing one moderation result.
		body, err = sjson.SetBytes(body, "input", strings.Join(texts, "\n"))
		if err != nil {
			return nil, err
		}
	}

	if llmReq != nil && len(llmReq.Metadata) > 0 {
		body, err = applyRequestMetadata(body, llmReq.Metadata)
		if err != nil {
			return nil, err
		}
	}

	body, err = sanitizeMetadata(body)
	if err != nil {
		return nil, err
	}

	httpReq.Body = body
	return httpReq, nil
}

func (t *OutboundTransformer) transformModerationResponse(
	_ context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	if httpResp == nil {
		return nil, fmt.Errorf("http response is nil")
	}
	if len(httpResp.Body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	var modResp mistralModerationResponse
	if err := json.Unmarshal(httpResp.Body, &modResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal mistral moderation response: %w", err)
	}

	for i := range modResp.Results {
		if !modResp.Results[i].Flagged {
			for _, triggered := range modResp.Results[i].Categories {
				if triggered {
					modResp.Results[i].Flagged = true
					break
				}
			}
		}
	}

	resp := &llm.Response{
		ID:          modResp.ID,
		Model:       modResp.Model,
		RequestType: llm.RequestTypeModeration,
		APIFormat:   llm.APIFormatOpenAIModeration,
		Moderation: &llm.ModerationResponse{
			Results: modResp.Results,
		},
	}
	if modResp.Usage != nil && (modResp.Usage.PromptTokens > 0 || modResp.Usage.CompletionTokens > 0 || modResp.Usage.TotalTokens > 0) {
		resp.Usage = modResp.Usage
	}

	return resp, nil
}
