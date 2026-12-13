// 职责: 验证非 base64 data URL 转为 Anthropic base64 图片块时会重新编码。
// 关联文件:
//
//	llm/transformer/anthropic/outbound_convert.go
//	llm/transformer/anthropic/inbound_convert.go
//	llm/internal/pkg/xurl/dataurl.go
package anthropic

import (
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
)

const (
	svgDataURL    = "data:image/svg+xml,%3Csvg%3E%3C/svg%3E"
	svgBase64Data = "PHN2Zz48L3N2Zz4="
)

func svgImagePart() llm.MessageContentPart {
	return llm.MessageContentPart{
		Type:     "image_url",
		ImageURL: &llm.ImageURL{URL: svgDataURL},
	}
}

// Anthropic base64 image sources must carry base64; a data URL without
// ";base64" carries percent-encoded bytes and has to be re-encoded.
func TestConvertImageURLToAnthropicBlock_NonBase64DataURL(t *testing.T) {
	block, ok := convertImageURLToAnthropicBlock(svgImagePart())
	require.True(t, ok)
	require.NotNil(t, block.Source)
	assert.Equal(t, "base64", block.Source.Type)
	assert.Equal(t, "image/svg+xml", block.Source.MediaType)
	assert.Equal(t, svgBase64Data, block.Source.Data)
}

func TestConvertMultiplePartContent_NonBase64DataURL(t *testing.T) {
	content, _ := convertMultiplePartContent(llm.Message{
		Role: "user",
		Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
			{Type: "text", Text: lo.ToPtr("describe")},
			svgImagePart(),
		}},
	})

	var image *MessageContentBlock

	for i := range content.MultipleContent {
		if content.MultipleContent[i].Type == "image" {
			image = &content.MultipleContent[i]
		}
	}

	require.NotNil(t, image)
	require.NotNil(t, image.Source)
	assert.Equal(t, "base64", image.Source.Type)
	assert.Equal(t, svgBase64Data, image.Source.Data)
}

func TestConvertToAnthropicResponse_NonBase64DataURL(t *testing.T) {
	resp := convertToAnthropicResponse(&llm.Response{
		ID:    "msg_1",
		Model: "test-model",
		Choices: []llm.Choice{{
			Message: &llm.Message{
				Role: "assistant",
				Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
					{Type: "text", Text: lo.ToPtr("here")},
					svgImagePart(),
				}},
			},
		}},
	})
	require.NotNil(t, resp)

	body, err := json.Marshal(resp)
	require.NoError(t, err)
	assert.Contains(t, string(body), "\"data\":\"" + svgBase64Data + "\"")
	assert.NotContains(t, string(body), "%3Csvg")
}
