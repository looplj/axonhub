package biz

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/antigravity"
)

func TestClaudeCodeAccessOnlyInference(t *testing.T) {
	const token = "fixture"
	for _, tt := range []struct {
		name    string
		creds   objects.ChannelCredentials
		expired bool
	}{
		{"legacy JSON", objects.ChannelCredentials{APIKey: `{"access_token":"fixture"}`}, false},
		{"structured", objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{AccessToken: token}}, false},
		{"unexpired", objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{AccessToken: token, ExpiresAt: time.Now().Add(time.Hour)}}, false},
		{"expired", objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{AccessToken: token, ExpiresAt: time.Now().Add(-time.Hour)}}, true},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ch, err := (&ChannelService{}).buildChannelWithTransformer(&ent.Channel{
				Type:        channel.TypeClaudecode,
				BaseURL:     claudeCodeAPI,
				Credentials: tt.creds,
			})
			require.NoError(t, err)
			req, err := ch.Outbound.TransformRequest(t.Context(), &llm.Request{
				Model:    "fixture-model",
				Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: new("hello")}}},
			})
			if tt.expired {
				require.ErrorContains(t, err, "refresh_token is empty")
				return
			}
			require.NoError(t, err)
			require.Equal(t, httpclient.AuthTypeBearer, req.Auth.Type)
			require.Equal(t, token, req.Auth.APIKey)
		})
	}
}

func TestChannelService_BuildResponsesWebSocketOutbound(t *testing.T) {
	// Given a channel with a WebSocket Responses endpoint and a usable key
	entity := &ent.Channel{
		ID:          1,
		Name:        "responses-ws",
		Type:        channel.TypeOpenaiResponses,
		BaseURL:     "https://provider.test",
		Credentials: objects.ChannelCredentials{APIKeys: []string{"test-key"}},
	}
	ch := &Channel{Channel: entity, cachedEnabledAPIKeys: []string{"test-key"}}

	// When the endpoint-specific outbound is built
	outbound, err := (&ChannelService{}).buildNonDefaultEndpointOutbound(entity, ch, objects.ChannelEndpoint{
		APIFormat: llm.APIFormatOpenAIResponseWebSocket.String(),
		BaseURL:   entity.BaseURL,
	})

	// Then the transformer reports the exact selected protocol
	require.NoError(t, err)
	require.Equal(t, llm.APIFormatOpenAIResponseWebSocket, outbound.APIFormat())
}

func TestBuildNonDefaultEndpointOutbound_OAuthOnlyChannelReturnsError(t *testing.T) {
	entity := &ent.Channel{
		ID:      1,
		Name:    "Google",
		Type:    channel.TypeAntigravity,
		BaseURL: "https://upstream.example",
		Credentials: objects.ChannelCredentials{
			APIKey: "refresh-token|project-id",
			OAuth: &objects.OAuthCredentials{
				AccessToken:  "access-token",
				RefreshToken: "refresh-token",
			},
		},
	}
	ch := &Channel{Channel: entity}

	for _, format := range []string{
		llm.APIFormatOpenAIChatCompletion.String(),
		llm.APIFormatOpenAIResponse.String(),
		llm.APIFormatAnthropicMessage.String(),
	} {
		outbound, err := (&ChannelService{}).buildNonDefaultEndpointOutbound(entity, ch, objects.ChannelEndpoint{
			APIFormat: format,
		})
		require.Error(t, err)
		require.Nil(t, outbound)
		require.ErrorContains(t, err, `no enabled api key`)
		require.ErrorContains(t, err, format)
	}
}

func TestBuildNonDefaultEndpointOutbound_CodexOAuthResponsesKeepsTokenProvider(t *testing.T) {
	entity := &ent.Channel{
		ID:      1,
		Name:    "codex",
		Type:    channel.TypeCodex,
		BaseURL: "https://chatgpt.com/backend-api/codex",
		Credentials: objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{
				AccessToken:  "access-token",
				RefreshToken: "refresh-token",
			},
		},
	}
	ch := &Channel{Channel: entity}

	outbound, err := (&ChannelService{}).buildNonDefaultEndpointOutbound(entity, ch, objects.ChannelEndpoint{
		APIFormat: llm.APIFormatOpenAIResponse.String(),
	})
	require.NoError(t, err)
	require.Equal(t, llm.APIFormatOpenAIResponse, outbound.APIFormat())
}

func TestChannel_IsModelSupported_WithExtraModelPrefix(t *testing.T) {
	tests := []struct {
		name      string
		channel   *Channel
		model     string
		supported bool
	}{
		{
			name: "model without prefix is supported",
			channel: &Channel{
				Channel: &ent.Channel{
					SupportedModels: []string{"deepseek-chat", "deepseek-reasoner"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			model:     "deepseek-chat",
			supported: true,
		},
		{
			name: "model with prefix is supported",
			channel: &Channel{
				Channel: &ent.Channel{
					SupportedModels: []string{"deepseek-chat", "deepseek-reasoner"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			model:     "deepseek/deepseek-chat",
			supported: true,
		},
		{
			name: "model with prefix but not in supported models",
			channel: &Channel{
				Channel: &ent.Channel{
					SupportedModels: []string{"deepseek-chat"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			model:     "deepseek/gpt-4",
			supported: false,
		},
		{
			name: "model with wrong prefix",
			channel: &Channel{
				Channel: &ent.Channel{
					SupportedModels: []string{"deepseek-chat"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			model:     "openai/deepseek-chat",
			supported: false,
		},
		{
			name: "no extra prefix configured",
			channel: &Channel{
				Channel: &ent.Channel{
					SupportedModels: []string{"gpt-4"},
					Settings:        &objects.ChannelSettings{},
				},
			},
			model:     "openai/gpt-4",
			supported: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.channel.IsModelSupported(tt.model)
			require.Equal(t, tt.supported, result)
		})
	}
}

func TestChannel_ChooseModel_WithExtraModelPrefix(t *testing.T) {
	tests := []struct {
		name          string
		channel       *Channel
		inputModel    string
		expectedModel string
		expectError   bool
	}{
		{
			name: "model without prefix returns as-is",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"deepseek-chat", "deepseek-reasoner"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			inputModel:    "deepseek-chat",
			expectedModel: "deepseek-chat",
			expectError:   false,
		},
		{
			name: "model with prefix strips prefix",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"deepseek-chat", "deepseek-reasoner"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			inputModel:    "deepseek/deepseek-chat",
			expectedModel: "deepseek-chat",
			expectError:   false,
		},
		{
			name: "model with prefix but not supported returns error",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"deepseek-chat"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			inputModel:  "deepseek/gpt-4",
			expectError: true,
		},
		{
			name: "unsupported model returns error",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"deepseek-chat"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			inputModel:  "gpt-4",
			expectError: true,
		},
		{
			name: "model with wrong prefix returns error",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"deepseek-chat"},
					Settings: &objects.ChannelSettings{
						ExtraModelPrefix: "deepseek",
					},
				},
			},
			inputModel:  "openai/deepseek-chat",
			expectError: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tt.channel.ChooseModel(tt.inputModel)

			if tt.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.expectedModel, result)
			}
		})
	}
}

func TestChannel_GetModelEntries_HideMappedModels(t *testing.T) {
	tests := []struct {
		name             string
		channel          *Channel
		expectedModels   map[string]ChannelModelEntry
		shouldNotContain []string
	}{
		{
			name: "HideMappedModels=false shows both mapped and original models",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						ModelMappings: []objects.ModelMapping{
							{From: "gpt-4-alias", To: "gpt-4"},
							{From: "gpt-3.5-alias", To: "gpt-3.5-turbo"},
						},
						HideMappedModels: false,
					},
				},
			},
			expectedModels: map[string]ChannelModelEntry{
				"gpt-4": {
					RequestModel: "gpt-4",
					ActualModel:  "gpt-4",
					Source:       "direct",
				},
				"gpt-3.5-turbo": {
					RequestModel: "gpt-3.5-turbo",
					ActualModel:  "gpt-3.5-turbo",
					Source:       "direct",
				},
				"gpt-4-alias": {
					RequestModel: "gpt-4-alias",
					ActualModel:  "gpt-4",
					Source:       "mapping",
				},
				"gpt-3.5-alias": {
					RequestModel: "gpt-3.5-alias",
					ActualModel:  "gpt-3.5-turbo",
					Source:       "mapping",
				},
			},
		},
		{
			name: "HideMappedModels=true hides original models but shows mapped models",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						ModelMappings: []objects.ModelMapping{
							{From: "gpt-4-alias", To: "gpt-4"},
							{From: "gpt-3.5-alias", To: "gpt-3.5-turbo"},
						},
						HideMappedModels: true,
					},
				},
			},
			expectedModels: map[string]ChannelModelEntry{
				"gpt-4-alias": {
					RequestModel: "gpt-4-alias",
					ActualModel:  "gpt-4",
					Source:       "mapping",
				},
				"gpt-3.5-alias": {
					RequestModel: "gpt-3.5-alias",
					ActualModel:  "gpt-3.5-turbo",
					Source:       "mapping",
				},
			},
			shouldNotContain: []string{"gpt-4", "gpt-3.5-turbo"},
		},
		{
			name: "HideMappedModels=true with partial mappings hides only mapped original models",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo", "claude-3"},
					Settings: &objects.ChannelSettings{
						ModelMappings: []objects.ModelMapping{
							{From: "gpt-4-alias", To: "gpt-4"},
						},
						HideMappedModels: true,
					},
				},
			},
			expectedModels: map[string]ChannelModelEntry{
				"gpt-3.5-turbo": {
					RequestModel: "gpt-3.5-turbo",
					ActualModel:  "gpt-3.5-turbo",
					Source:       "direct",
				},
				"claude-3": {
					RequestModel: "claude-3",
					ActualModel:  "claude-3",
					Source:       "direct",
				},
				"gpt-4-alias": {
					RequestModel: "gpt-4-alias",
					ActualModel:  "gpt-4",
					Source:       "mapping",
				},
			},
			shouldNotContain: []string{"gpt-4"},
		},
		{
			name: "HideMappedModels=true with mapping to unsupported model does not hide original",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						ModelMappings: []objects.ModelMapping{
							{From: "gpt-4-alias", To: "gpt-4"},
							{From: "invalid-alias", To: "claude-3"},
						},
						HideMappedModels: true,
					},
				},
			},
			expectedModels: map[string]ChannelModelEntry{
				"gpt-4-alias": {
					RequestModel: "gpt-4-alias",
					ActualModel:  "gpt-4",
					Source:       "mapping",
				},
			},
			shouldNotContain: []string{"gpt-4", "invalid-alias", "claude-3"},
		},
		{
			name: "HideMappedModels=true with no mappings shows all original models",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						ModelMappings:    []objects.ModelMapping{},
						HideMappedModels: true,
					},
				},
			},
			expectedModels: map[string]ChannelModelEntry{
				"gpt-4": {
					RequestModel: "gpt-4",
					ActualModel:  "gpt-4",
					Source:       "direct",
				},
				"gpt-3.5-turbo": {
					RequestModel: "gpt-3.5-turbo",
					ActualModel:  "gpt-3.5-turbo",
					Source:       "direct",
				},
			},
		},
		{
			name: "HideMappedModels=true with HideOriginalModels=true shows only mapped models",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "Test Channel",
					SupportedModels: []string{"gpt-4", "gpt-3.5-turbo"},
					Settings: &objects.ChannelSettings{
						ModelMappings: []objects.ModelMapping{
							{From: "gpt-4-alias", To: "gpt-4"},
							{From: "gpt-3.5-alias", To: "gpt-3.5-turbo"},
						},
						HideMappedModels:   true,
						HideOriginalModels: true,
					},
				},
			},
			expectedModels: map[string]ChannelModelEntry{
				"gpt-4-alias": {
					RequestModel: "gpt-4-alias",
					ActualModel:  "gpt-4",
					Source:       "mapping",
				},
				"gpt-3.5-alias": {
					RequestModel: "gpt-3.5-alias",
					ActualModel:  "gpt-3.5-turbo",
					Source:       "mapping",
				},
			},
			shouldNotContain: []string{"gpt-4", "gpt-3.5-turbo"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := tt.channel.GetModelEntries()

			for expectedModel, expectedEntry := range tt.expectedModels {
				entry, exists := result[expectedModel]
				require.True(t, exists, "model %s should exist in result", expectedModel)
				require.Equal(t, expectedEntry.RequestModel, entry.RequestModel)
				require.Equal(t, expectedEntry.ActualModel, entry.ActualModel)
				require.Equal(t, expectedEntry.Source, entry.Source)
			}

			for _, shouldNotContain := range tt.shouldNotContain {
				_, exists := result[shouldNotContain]
				require.False(t, exists, "model %s should not exist in result", shouldNotContain)
			}
		})
	}
}

func TestChannel_ChooseModel_AutoTrimedModelPrefixes(t *testing.T) {
	tests := []struct {
		name          string
		channel       *Channel
		inputModel    string
		expectedModel string
		expectError   bool
	}{
		{
			name: "request has prefix, channel supports trimmed",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "DeepSeek",
					SupportedModels: []string{"DeepSeek-V3.2"},
					Settings:        &objects.ChannelSettings{AutoTrimedModelPrefixes: []string{"deepseek-ai"}},
				},
			},
			inputModel:    "deepseek-ai/DeepSeek-V3.2",
			expectedModel: "",
			expectError:   true,
		},
		{
			name: "request trimmed, channel supports prefixed",
			channel: &Channel{
				Channel: &ent.Channel{
					Name:            "DeepSeek",
					SupportedModels: []string{"deepseek-ai/DeepSeek-V3.2"},
					Settings:        &objects.ChannelSettings{AutoTrimedModelPrefixes: []string{"deepseek-ai"}},
				},
			},
			inputModel:    "DeepSeek-V3.2",
			expectedModel: "deepseek-ai/DeepSeek-V3.2",
			expectError:   false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result, err := tt.channel.ChooseModel(tt.inputModel)

			if tt.expectError {
				require.Error(t, err)
			} else {
				require.NoError(t, err)
				require.Equal(t, tt.expectedModel, result)
			}
		})
	}
}

type failingRoundTripper struct {
	t *testing.T
}

func (f failingRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	f.t.Fatalf("unexpected HTTP request during valid OAuth reload: %s %s", req.Method, req.URL.String())
	return nil, nil
}

func TestChannelService_AntigravityReusesPersistedOAuthWithoutReloadLoop(t *testing.T) {
	ctx := authz.WithTestBypass(context.Background())
	client := enttest.Open(t, "sqlite3", "file:antigravity-reload-test?mode=memory&cache=shared&_fk=1")
	defer client.Close()

	svc := newTestChannelService(client)
	svc.httpClient = httpclient.NewHttpClientWithClient(&http.Client{Transport: failingRoundTripper{t: t}})

	expiresAt := time.Now().Add(time.Hour).UTC().Truncate(time.Second)
	created, err := client.Channel.Create().
		SetName("antigravity-oauth").
		SetType(channel.TypeAntigravity).
		SetStatus(channel.StatusEnabled).
		SetBaseURL("https://upstream.example").
		SetCredentials(objects.ChannelCredentials{
			APIKey: "refresh-token|project-1",
			OAuth: &objects.OAuthCredentials{
				AccessToken:  "persisted-access-token",
				RefreshToken: "refresh-token",
				ExpiresAt:    expiresAt,
			},
		}).
		SetSupportedModels([]string{"gemini-2.5-flash"}).
		SetDefaultTestModel("gemini-2.5-flash").
		Save(ctx)
	require.NoError(t, err)

	channels, lastUpdate, reloaded, err := svc.reloadEnabledChannels(ctx, nil, time.Time{})
	require.NoError(t, err)
	require.True(t, reloaded)
	require.Len(t, channels, 1)

	ch := channels[0]
	t.Cleanup(func() {
		svc.cleanupSwappedChannels([]*Channel{ch})
	})

	req, err := ch.Outbound.TransformRequest(ctx, &llm.Request{
		Model:    "gemini-2.5-flash",
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: new("hello")}}},
	})
	require.NoError(t, err)
	require.Equal(t, "persisted-access-token", req.Auth.APIKey)

	ch.startTokenProvider()
	agTransformer, ok := ch.Outbound.(*antigravity.Transformer)
	require.True(t, ok)
	creds, err := agTransformer.GetTokenProvider().EnsureFresh(ctx, 5*time.Minute)
	require.NoError(t, err)
	require.Equal(t, "persisted-access-token", creds.AccessToken)

	_, nextUpdate, nextReloaded, err := svc.reloadEnabledChannels(ctx, channels, lastUpdate)
	require.NoError(t, err)
	require.False(t, nextReloaded)
	require.True(t, nextUpdate.Equal(lastUpdate))

	stored, err := client.Channel.Get(ctx, created.ID)
	require.NoError(t, err)
	require.True(t, stored.UpdatedAt.Equal(created.UpdatedAt))
}
