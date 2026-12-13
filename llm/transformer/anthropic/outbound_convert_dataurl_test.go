package anthropic

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
)

// Anthropic base64 image sources must carry base64; a data URL without
// ";base64" carries percent-encoded bytes and has to be re-encoded.
func TestConvertImageURLToAnthropicBlock_NonBase64DataURL(t *testing.T) {
	block, ok := convertImageURLToAnthropicBlock(llm.MessageContentPart{
		Type:     "image_url",
		ImageURL: &llm.ImageURL{URL: "data:image/svg+xml,%3Csvg%3E%3C/svg%3E"},
	})
	require.True(t, ok)
	require.NotNil(t, block.Source)
	assert.Equal(t, "base64", block.Source.Type)
	assert.Equal(t, "image/svg+xml", block.Source.MediaType)
	assert.Equal(t, "PHN2Zz48L3N2Zz4=", block.Source.Data)
}
