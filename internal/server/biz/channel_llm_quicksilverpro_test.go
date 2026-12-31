//nolint:exhaustruct_v5 // Test fixtures intentionally set only fields relevant to each scenario.
package biz

import (
	"context"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
)

// TestQuickSilverProOutboundRouting locks in the request URL of both QuickSilver Pro channel types.
func TestQuickSilverProOutboundRouting(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:channel_llm_quicksilverpro?mode=memory&_fk=0")
	t.Cleanup(func() { client.Close() })

	svc := NewChannelServiceForTest(client)

	tests := []struct {
		name    string
		typ     channel.Type
		baseURL string
		format  llm.APIFormat
		model   string
		wantURL string
	}{
		{
			name:    "openai chat completions",
			typ:     channel.TypeQuicksilverpro,
			baseURL: "https://api.quicksilverpro.io/v1",
			format:  llm.APIFormatOpenAIChatCompletion,
			model:   "deepseek-v4.1-flash",
			wantURL: "https://api.quicksilverpro.io/v1/chat/completions",
		},
		{
			name:    "anthropic messages",
			typ:     channel.TypeQuicksilverproAnthropic,
			baseURL: "https://api.quicksilverpro.io",
			format:  llm.APIFormatAnthropicMessage,
			model:   "glm-5.4",
			wantURL: "https://api.quicksilverpro.io/v1/messages",
		},
	}

	for i, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ch, err := svc.buildChannelWithOutbounds(&ent.Channel{
				ID:          i + 1,
				Name:        "qsp",
				Type:        tt.typ,
				BaseURL:     tt.baseURL,
				Credentials: objects.ChannelCredentials{APIKey: "sk-test"},
			})
			require.NoError(t, err)

			outbound := ch.Outbounds[tt.format.String()]
			require.NotNil(t, outbound)

			httpReq, err := outbound.TransformRequest(context.Background(), &llm.Request{
				Model:     tt.model,
				MaxTokens: lo.ToPtr(int64(16)),
				Messages: []llm.Message{
					{Role: "user", Content: llm.MessageContent{Content: ptrTo("Hello")}},
				},
			})
			require.NoError(t, err)
			require.Equal(t, tt.wantURL, httpReq.URL)
			require.Equal(t, "sk-test", httpReq.Auth.APIKey)
		})
	}
}
