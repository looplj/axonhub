// 职责: 验证图片编辑入站接受任意大小写的 data URL base64 标记。
// 关联文件:
//
//	llm/transformer/openai/image_inbound.go
//	llm/internal/pkg/xurl/dataurl.go
package openai

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// An image edit upload written as ";BASE64" is still base64 and must not be
// rejected as a non-base64 data URL.
func TestDecodeDataURLToBytes_UppercaseBase64Token(t *testing.T) {
	data, err := decodeDataURLToBytes("data:image/png;BASE64,aGVsbG8=")
	require.NoError(t, err)
	assert.Equal(t, []byte("hello"), data)
}
