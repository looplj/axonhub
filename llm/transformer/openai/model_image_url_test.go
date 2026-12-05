// 职责: 验证 OpenAI ImageURL 同时接受 JSON 字符串和对象。
// 关联文件:
//   llm/transformer/openai/model.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package openai

import (
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
)

func TestImageURLUnmarshalJSON_AcceptsString(t *testing.T) {
	var image ImageURL
	require.NoError(t, json.Unmarshal([]byte(`"https://example.com/a.png"`), &image))
	require.Equal(t, "https://example.com/a.png", image.URL)

	require.NoError(t, image.UnmarshalJSON([]byte(`  "https://example.com/trimmed.png"  `)))
	require.Equal(t, "https://example.com/trimmed.png", image.URL)

	require.NoError(t, json.Unmarshal([]byte(`{"url":"https://example.com/b.png","detail":"high"}`), &image))
	require.Equal(t, "https://example.com/b.png", image.URL)
	require.Equal(t, "high", lo.FromPtr(image.Detail))
}
