// 职责: 验证 DataURL.Base64Data 对 base64 与百分号编码负载的输出。
// 关联文件:
//
//	llm/internal/pkg/xurl/dataurl.go
package xurl

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestDataURLBase64Data(t *testing.T) {
	tests := []struct {
		name     string
		url      string
		expected string
	}{
		{
			name:     "base64 payload is returned unchanged",
			url:      "data:image/png;base64,iVBORw0KGgo=",
			expected: "iVBORw0KGgo=",
		},
		{
			name:     "uppercase base64 token is not encoded twice",
			url:      "data:image/png;BASE64,iVBORw0KGgo=",
			expected: "iVBORw0KGgo=",
		},
		{
			name:     "mixed-case base64 token is not encoded twice",
			url:      "data:image/png;Base64,iVBORw0KGgo=",
			expected: "iVBORw0KGgo=",
		},
		{
			name:     "percent-encoded payload is decoded and base64-encoded",
			url:      "data:text/plain,Hello%20World",
			expected: "SGVsbG8gV29ybGQ=",
		},
		{
			name:     "svg payload without base64 token",
			url:      "data:image/svg+xml,%3Csvg%3E%3C/svg%3E",
			expected: "PHN2Zz48L3N2Zz4=",
		},
		{
			name:     "malformed escapes are kept literally",
			url:      "data:text/plain,100%25%zz%4",
			expected: "MTAwJSV6eiU0",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			parsed := ParseDataURL(tt.url)
			require.NotNil(t, parsed)
			assert.Equal(t, tt.expected, parsed.Base64Data())
		})
	}
}

func TestParseDataURL_Base64TokenIgnoresUnicodeLookalikes(t *testing.T) {
	parsed := ParseDataURL("data:image/png;baſe64,iVBORw0KGgo=")
	require.NotNil(t, parsed)
	assert.False(t, parsed.IsBase64)
}
