// 职责: 验证渠道 API 密钥名称与旧存储格式的兼容性。
// 关联文件:
//
//	internal/objects/channel.go
//
// 注意事项:
//
//	读取旧凭证时，APIKeys 中的空条目和重复条目仍占用序号。
//	平铺密钥列表排除 Vertex 绑定密钥，并保留重复密钥的第一个条目。

package objects

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestChannelAPIKeysJSON(t *testing.T) {
	for _, tt := range []struct {
		input string
		want  ChannelAPIKeys
		wire  string
	}{
		{`null`, nil, `null`},
		{`[]`, ChannelAPIKeys{}, `[]`},
		{`["sk-1"]`, NewChannelAPIKeys("sk-1"), `[{"key":"sk-1"}]`},
		{`[{"key":"sk-1","name":"主账号"}]`, ChannelAPIKeys{{Key: "sk-1", Name: "主账号"}}, `[{"key":"sk-1","name":"主账号"}]`},
		{`["sk-1", {"key":"sk-2","name":"备用"}]`, ChannelAPIKeys{{Key: "sk-1"}, {Key: "sk-2", Name: "备用"}}, `[{"key":"sk-1"},{"key":"sk-2","name":"备用"}]`},
	} {
		t.Run(tt.input, func(t *testing.T) {
			keys := NewChannelAPIKeys("previous")
			require.NoError(t, json.Unmarshal([]byte(tt.input), &keys))
			require.Equal(t, tt.want, keys)
			data, err := json.Marshal(keys)
			require.NoError(t, err)
			require.JSONEq(t, tt.wire, string(data))
		})
	}

	var keys ChannelAPIKeys
	require.Error(t, json.Unmarshal([]byte(`["sk-1", 42]`), &keys))
	require.Error(t, json.Unmarshal([]byte(`[{"key":false}]`), &keys))
	require.Nil(t, NewChannelAPIKeys())
}

func TestChannelCredentialsAPIKeyHelpers(t *testing.T) {
	entries, err := ConvertChannelAPIKeyInputs([]*ChannelAPIKey{{Key: "synthetic"}, nil})
	require.ErrorContains(t, err, "API key entry 2 must not be null")
	require.Nil(t, entries)

	creds := &ChannelCredentials{
		APIKey: "legacy",
		APIKeys: ChannelAPIKeys{
			{Key: "legacy", Name: "duplicate"},
			{Key: "flat", Name: " 主账号 "},
			{Key: ""},
			{Key: "flat", Name: "duplicate"},
			{Key: "bound", Name: "excluded"},
		},
		VertexAPIKeys: []VertexAPIKey{{APIKey: "bound"}, {APIKey: "bound"}, {}},
	}
	require.Equal(t, []string{"legacy", "legacy", "flat", "", "flat", "bound", "bound", "bound"}, creds.GetAllAPIKeys())
	require.Equal(t, ChannelAPIKeys{{Key: "legacy"}, {Key: "flat", Name: " 主账号 "}}, creds.GetFlatAPIKeyEntries())
	require.Equal(t, "主账号", creds.APIKeyName("flat"))
	for _, key := range []string{"", "legacy", "bound", "unknown"} {
		require.Empty(t, creds.APIKeyName(key))
	}

	creds.APIKey = "bound"
	require.Equal(t, ChannelAPIKeys{{Key: "legacy", Name: "duplicate"}, {Key: "flat", Name: " 主账号 "}}, creds.GetFlatAPIKeyEntries())

	creds.OAuth = &OAuthCredentials{AccessToken: "oauth-token"}
	require.Nil(t, creds.GetFlatAPIKeyEntries())
	require.Empty(t, creds.APIKeyName("flat"))

	var missing *ChannelCredentials
	require.Nil(t, missing.GetFlatAPIKeyEntries())
	require.Empty(t, missing.APIKeyName("flat"))
}
