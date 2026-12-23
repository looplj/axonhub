// 职责: 适配 Vercel AI Gateway 的 OpenAI 兼容出站请求，覆盖 reasoning 字段映射、空消息内容归一化与 Moderation 模型前缀剥离。
// 关联文件:
//   llm/transformer/openai/outbound.go
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   Vercel Chat Completions 拒绝 user/system/developer 角色的空字符串、空数组或缺少 text 字符串的文本块，必须归一化为有效文本块 [{"type":"text","text":""}]。
//   Moderation 端点 /v1/moderations 只接受裸 OpenAI 模型名，需剥离目录中的 openai/ 前缀。
//   仅在消息内容需归一化、历史消息携带非 reasoning 字段的推理文本或走 Moderation 端点时禁用请求体直通。

package vercel

import (
	"bytes"
	"context"
	"fmt"
	"slices"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

var _ transformer.PassThroughBodyPolicy = (*OutboundTransformer)(nil)

var emptyTextPartJSON = []byte(`[{"type":"text","text":""}]`)

// Config holds configuration for the Vercel AI Gateway OpenAI-compatible outbound transformer.
type Config struct {
	BaseURL        string              `json:"base_url,omitempty"`
	EndpointPath   string              `json:"endpoint_path,omitempty"`
	APIKeyProvider auth.APIKeyProvider `json:"-"`
}

// OutboundTransformer adapts OpenAI-compatible requests for Vercel AI Gateway.
type OutboundTransformer struct {
	transformer.Outbound
}

// NewOutboundTransformer creates a new Vercel OutboundTransformer with static credentials.
func NewOutboundTransformer(baseURL, apiKey string) (transformer.Outbound, error) {
	return NewOutboundTransformerWithConfig(&Config{
		BaseURL:        baseURL,
		APIKeyProvider: auth.NewStaticKeyProvider(apiKey),
	})
}

// NewOutboundTransformerWithConfig creates a new Vercel OutboundTransformer.
func NewOutboundTransformerWithConfig(config *Config) (transformer.Outbound, error) {
	if config == nil {
		return nil, fmt.Errorf("vercel transformer config cannot be nil")
	}

	inner, err := openai.NewOutboundTransformerWithConfig(&openai.Config{
		PlatformType:   openai.PlatformOpenAI,
		BaseURL:        config.BaseURL,
		EndpointPath:   config.EndpointPath,
		APIKeyProvider: config.APIKeyProvider,
		ReasoningField: openai.ReasoningFieldReasoning,
	})
	if err != nil {
		return nil, fmt.Errorf("invalid Vercel transformer configuration: %w", err)
	}

	return &OutboundTransformer{Outbound: inner}, nil
}

// AllowPassThroughBody disables raw body reuse when Vercel-specific request normalization is required.
func (t *OutboundTransformer) AllowPassThroughBody(_ context.Context, llmReq *llm.Request, providerReq *httpclient.Request) bool {
	if providerReq == nil {
		return false
	}

	switch providerReq.APIFormat {
	case string(llm.APIFormatOpenAIModeration):
		return false
	case string(llm.APIFormatOpenAIChatCompletion):
		return !chatNeedsNormalization(llmReq)
	default:
		return true
	}
}

// TransformRequest normalizes Chat Completions empty message content and strips `openai/` on Moderation models.
func (t *OutboundTransformer) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	if llmReq != nil && llmReq.Model != "" {
		ctx = auth.WithRequestModel(ctx, llmReq.Model)
	}
	httpReq, err := t.Outbound.TransformRequest(ctx, llmReq)
	if err != nil {
		return nil, err
	}
	if err := auth.CheckModelKeyExhausted(ctx); err != nil {
		return nil, err
	}

	switch httpReq.APIFormat {
	case string(llm.APIFormatOpenAIChatCompletion):
		httpReq.Body, err = normalizeChatRequestBody(httpReq.Body)
		if err != nil {
			return nil, err
		}
	case string(llm.APIFormatOpenAIModeration):
		httpReq.Body, err = normalizeModerationRequestBody(httpReq.Body)
		if err != nil {
			return nil, err
		}
	}

	return httpReq, nil
}

func chatNeedsNormalization(llmReq *llm.Request) bool {
	if llmReq == nil {
		return false
	}

	hasReasoningMsg := false
	for _, msg := range llmReq.Messages {
		if requiresNonEmptyContent(msg.Role) && messageContentNeedsNormalization(msg.Content) {
			return true
		}
		if (msg.ReasoningContent != nil && *msg.ReasoningContent != "") ||
			(msg.Reasoning != nil && *msg.Reasoning != "") {
			hasReasoningMsg = true
		}
		if slices.ContainsFunc(msg.Content.MultipleContent, func(part llm.MessageContentPart) bool {
			return part.Type == "compaction" || part.Type == "compaction_summary"
		}) {
			return true
		}
	}

	var rawBody []byte
	if llmReq.RawRequest != nil {
		rawBody = llmReq.RawRequest.Body
		if len(rawBody) == 0 {
			rawBody = llmReq.RawRequest.JSONBody
		}
	}

	if hasReasoningMsg && len(rawBody) == 0 {
		return true
	}

	if len(rawBody) > 0 && bytes.Contains(rawBody, []byte("reasoning")) {
		if len(gjson.GetBytes(rawBody, "messages.#.reasoning_content").Array()) > 0 ||
			len(gjson.GetBytes(rawBody, "messages.#.reasoning_text").Array()) > 0 {
			return true
		}
		if hasReasoningMsg && len(gjson.GetBytes(rawBody, "messages.#.reasoning").Array()) == 0 {
			return true
		}
	}

	return false
}

func normalizeChatRequestBody(body []byte) ([]byte, error) {
	messages := gjson.GetBytes(body, "messages")
	if !messages.IsArray() {
		return body, nil
	}

	var err error
	for idx, msg := range messages.Array() {
		if !requiresNonEmptyContent(msg.Get("role").String()) {
			continue
		}
		content := msg.Get("content")
		if isEmptyWireContent(content) {
			body, err = sjson.SetRawBytes(body, fmt.Sprintf("messages.%d.content", idx), emptyTextPartJSON)
			if err != nil {
				return nil, fmt.Errorf("failed to normalize Vercel message content at index %d: %w", idx, err)
			}
			continue
		}
		if content.IsArray() {
			for partIdx, part := range content.Array() {
				if part.Get("type").String() == "text" {
					textField := part.Get("text")
					if !textField.Exists() || textField.Type == gjson.Null {
						body, err = sjson.SetBytes(body, fmt.Sprintf("messages.%d.content.%d.text", idx, partIdx), "")
						if err != nil {
							return nil, fmt.Errorf("failed to fill empty text field at message %d part %d: %w", idx, partIdx, err)
						}
					}
				}
			}
		}
	}

	return body, nil
}

func normalizeModerationRequestBody(body []byte) ([]byte, error) {
	model := strings.TrimSpace(gjson.GetBytes(body, "model").String())
	if len(model) > len("openai/") && strings.EqualFold(model[:len("openai/")], "openai/") {
		stripped := strings.TrimSpace(model[len("openai/"):])
		if stripped != "" {
			updated, err := sjson.SetBytes(body, "model", stripped)
			if err != nil {
				return nil, fmt.Errorf("failed to strip openai/ prefix from moderation model: %w", err)
			}
			return updated, nil
		}
	}

	return body, nil
}

func requiresNonEmptyContent(role string) bool {
	switch role {
	case "user", "system", "developer":
		return true
	default:
		return false
	}
}

func messageContentNeedsNormalization(content llm.MessageContent) bool {
	if len(content.MultipleContent) > 0 {
		hasNonEmptyPart := false
		for _, part := range content.MultipleContent {
			if part.Type == "text" {
				if part.Text == nil {
					return true
				}
				if *part.Text != "" {
					hasNonEmptyPart = true
				}
				continue
			}
			hasNonEmptyPart = true
		}
		return !hasNonEmptyPart
	}

	return content.Content == nil || *content.Content == ""
}

func isEmptyWireContent(content gjson.Result) bool {
	if !content.Exists() || content.Type == gjson.Null {
		return true
	}
	if content.Type == gjson.String {
		return content.String() == ""
	}
	if content.IsArray() {
		parts := content.Array()
		if len(parts) == 0 {
			return true
		}
		return !slices.ContainsFunc(parts, func(part gjson.Result) bool {
			return part.Get("type").String() != "text" || part.Get("text").String() != ""
		})
	}
	return false
}
