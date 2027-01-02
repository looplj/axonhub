// 职责: 验证非 base64 data URL 转为 Gemini inline data 时会重新编码为 base64。
// 关联文件:
//
//	llm/transformer/gemini/convert.go
//	llm/internal/pkg/xurl/dataurl.go
package gemini

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
)

// Gemini inline data must be base64; a data URL without ";base64" carries
// percent-encoded bytes and has to be re-encoded before it is sent.
func TestConvertNonBase64DataURLsToGeminiInlineData(t *testing.T) {
	image := convertImageURLToGeminiPart(&llm.ImageURL{URL: "data:image/svg+xml,%3Csvg%3E%3C/svg%3E"})
	require.NotNil(t, image)
	require.NotNil(t, image.InlineData)
	assert.Equal(t, "image/svg+xml", image.InlineData.MIMEType)
	assert.Equal(t, "PHN2Zz48L3N2Zz4=", image.InlineData.Data)

	doc := convertDocumentURLToGeminiPart(&llm.DocumentURL{URL: "data:text/plain,Hello%20World"})
	require.NotNil(t, doc)
	require.NotNil(t, doc.InlineData)
	assert.Equal(t, "text/plain", doc.InlineData.MIMEType)
	assert.Equal(t, "SGVsbG8gV29ybGQ=", doc.InlineData.Data)
}
