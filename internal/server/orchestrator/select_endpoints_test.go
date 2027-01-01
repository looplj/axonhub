//nolint:exhaustruct_v5 // Test fixtures intentionally set only fields relevant to each scenario.
package orchestrator

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
)

func TestDecisionEndpointSelectionPrefersNativeAndRejectsLossyFallback(t *testing.T) {
	native := objects.ChannelEndpoint{APIFormat: llm.APIFormatGeminiDecisions.String()}
	system := objects.ChannelEndpoint{APIFormat: llm.APIFormatTypeSafeSystemOne.String()}
	req := &llm.Request{APIFormat: llm.APIFormatGeminiDecisions, RequestType: llm.RequestTypeGeminiDecisions,
		Decisions: &llm.DecisionsRequest{Body: []byte(`{"input":"test","questions":{"q":{"type":"noul","instructions":"ok?"}}}`)}}
	require.Equal(t, native.APIFormat, SelectAPIFormat([]objects.ChannelEndpoint{system, native}, req))
	require.Equal(t, system.APIFormat, SelectAPIFormat([]objects.ChannelEndpoint{system}, req))
	req.Decisions.Body = []byte(`{"input":"test","questions":{"q":{"type":"noul","instructions":"ok?"}},"provider_extension":true}`)
	require.Empty(t, SelectAPIFormat([]objects.ChannelEndpoint{system}, req))
	require.Equal(t, native.APIFormat, SelectAPIFormat([]objects.ChannelEndpoint{system, native}, req))
}

func TestGeminiDecisionsWithoutConvertiblePayloadRequiresNativeEndpoint(t *testing.T) {
	gemini := &llm.Request{RequestType: llm.RequestTypeGeminiDecisions, APIFormat: llm.APIFormatGeminiDecisions}
	openAI := &llm.Request{RequestType: llm.RequestTypeDecisions, APIFormat: llm.APIFormatOpenAIDecisions}
	native := biz.DefaultEndpointsForChannelType(channel.TypeGemini)
	require.Equal(t, gemini.APIFormat.String(), SelectAPIFormat(native, gemini))
	require.Empty(t, SelectAPIFormat(native, openAI))
	require.Empty(t, SelectAPIFormat(biz.DefaultEndpointsForChannelType(channel.TypeGeminiVertex), gemini))
	require.Empty(t, SelectAPIFormat([]objects.ChannelEndpoint{{APIFormat: openAI.APIFormat.String()}}, gemini))
}

func TestSelectAPIFormat(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: "openai/responses"},
		{APIFormat: "openai/embeddings"},
		{APIFormat: "openai/image_generation"},
		{APIFormat: "openai/moderations"},
	}

	require.Equal(t, "openai/responses", SelectAPIFormat(endpoints, &llm.Request{RequestType: llm.RequestTypeChat}))
	require.Equal(t, "openai/embeddings", SelectAPIFormat(endpoints, &llm.Request{RequestType: llm.RequestTypeEmbedding}))
	require.Equal(t, "openai/image_generation", SelectAPIFormat(endpoints, &llm.Request{RequestType: llm.RequestTypeImage}))
	require.Equal(t, "openai/moderations", SelectAPIFormat(endpoints, &llm.Request{RequestType: llm.RequestTypeModeration}))

	geminiEndpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatGeminiContents.String()},
		{APIFormat: llm.APIFormatGeminiEmbedding.String()},
	}

	require.Equal(t, llm.APIFormatGeminiContents.String(), SelectAPIFormat(geminiEndpoints, &llm.Request{RequestType: llm.RequestTypeChat}))
	require.Equal(t, llm.APIFormatGeminiEmbedding.String(), SelectAPIFormat(geminiEndpoints, &llm.Request{RequestType: llm.RequestTypeEmbedding}))
	require.Equal(t, llm.APIFormatGeminiContents.String(), SelectAPIFormat(geminiEndpoints, &llm.Request{RequestType: llm.RequestTypeImage}))
}

func TestSelectAPIFormat_PrefersMatchingFormat(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: "openai/responses"},
		{APIFormat: "openai/chat_completions"},
	}

	require.Equal(t, "openai/chat_completions", SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIChatCompletion,
	}))
}

func TestSelectAPIFormat_PrefersResponsesProtocolMatchingInboundTransport(t *testing.T) {
	// Given both Responses endpoint protocols on one channel and a WS request
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIResponse.String()},
		{APIFormat: llm.APIFormatOpenAIResponseWebSocket.String()},
	}

	// When the candidate format is selected
	format := SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIResponseWebSocket,
	})

	// Then the exact downstream protocol wins instead of the first endpoint
	require.Equal(t, llm.APIFormatOpenAIResponseWebSocket.String(), format)
}

func TestPopulateAPIFormat_PrefersResponsesWebSocketOnlyWhenOptedIn(t *testing.T) {
	httpFormat := llm.APIFormatOpenAIResponse.String()
	wsFormat := llm.APIFormatOpenAIResponseWebSocket.String()
	dual := []objects.ChannelEndpoint{{APIFormat: httpFormat}, {APIFormat: wsFormat}}

	for _, tc := range []struct {
		name       string
		configured []objects.ChannelEndpoint
		inbound    llm.APIFormat
		preferWS   bool
		forced     []string
		want       string
	}{
		{
			name: "built-in WebSocket keeps HTTP priority by default", inbound: llm.APIFormatOpenAIResponse, want: httpFormat,
		},
		{
			name: "saved dual endpoints keep HTTP priority by default", configured: dual,
			inbound: llm.APIFormatOpenAIResponse, want: httpFormat,
		},
		{
			name: "WebSocket clients keep WebSocket with the preference off", configured: dual,
			inbound: llm.APIFormatOpenAIResponseWebSocket, want: wsFormat,
		},
		{
			name: "HTTP only keeps HTTP even with preference enabled", configured: dual[:1],
			inbound: llm.APIFormatOpenAIResponse, preferWS: true, want: httpFormat,
		},
		{
			name:    "opt-in prefers built-in WebSocket over HTTP",
			inbound: llm.APIFormatOpenAIResponse, preferWS: true, want: wsFormat,
		},
		{
			name: "opt-in prefers saved WebSocket over HTTP fallback", configured: dual,
			inbound: llm.APIFormatOpenAIChatCompletion, preferWS: true, want: wsFormat,
		},
		{
			name: "opt-in respects a model protocol override", configured: dual,
			inbound: llm.APIFormatOpenAIResponse, preferWS: true, forced: []string{httpFormat, wsFormat}, want: httpFormat,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const model = "test-model"

			ch := &biz.Channel{Channel: &ent.Channel{Type: channel.TypeCodex, Endpoints: tc.configured}}
			if tc.preferWS || len(tc.forced) > 0 {
				ch.Settings = &objects.ChannelSettings{PreferResponsesWebSocket: tc.preferWS}
				if len(tc.forced) > 0 {
					ch.Settings.ModelProtocols = []objects.ModelProtocol{{Model: model, APIFormats: tc.forced}}
				}
			}
			candidate := &ChannelModelsCandidate{
				Channel: ch,
				Models:  []biz.ChannelModelEntry{{ActualModel: model}},
			}
			got := populateAPIFormat(t.Context(), []*ChannelModelsCandidate{candidate}, &llm.Request{
				Model: model, RequestType: llm.RequestTypeChat, APIFormat: tc.inbound,
			})

			require.Len(t, got, 1)
			require.Equal(t, tc.want, got[0].APIFormat)
			require.Equal(t, []string{tc.want}, got[0].modelAPIFormats)
		})
	}
}

func TestSelectAPIFormat_PrefersResponsesTransportFamilyOverUnrelatedFormat(t *testing.T) {
	tests := []struct {
		name   string
		source llm.APIFormat
		want   llm.APIFormat
	}{
		{
			name:   "websocket request uses legacy HTTP endpoint",
			source: llm.APIFormatOpenAIResponseWebSocket,
			want:   llm.APIFormatOpenAIResponse,
		},
		{
			name:   "HTTP request uses WebSocket endpoint",
			source: llm.APIFormatOpenAIResponse,
			want:   llm.APIFormatOpenAIResponseWebSocket,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			endpoints := []objects.ChannelEndpoint{
				{APIFormat: llm.APIFormatAnthropicMessage.String()},
				{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
				{APIFormat: tt.want.String()},
			}

			format := SelectAPIFormat(endpoints, &llm.Request{
				RequestType: llm.RequestTypeChat,
				APIFormat:   tt.source,
			})

			require.Equal(t, tt.want.String(), format)
		})
	}
}

func TestSelectForcedAPIFormat_PrefersResponsesTransportFamily(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatAnthropicMessage.String()},
		{APIFormat: llm.APIFormatOpenAIResponse.String()},
	}

	format := selectForcedAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIResponseWebSocket,
	})

	require.Equal(t, llm.APIFormatOpenAIResponse.String(), format)
}

func TestSelectAPIFormat_KeepsUnrelatedFallbackWithoutResponsesFamilyEndpoint(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatAnthropicMessage.String()},
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
	}

	format := SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIResponseWebSocket,
	})

	require.Equal(t, llm.APIFormatAnthropicMessage.String(), format)
}

func TestResponsesEndpointProtocolMatrix(t *testing.T) {
	tests := []struct {
		name   string
		source llm.APIFormat
		target llm.APIFormat
		want   string
	}{
		{name: "http to http", source: llm.APIFormatOpenAIResponse, target: llm.APIFormatOpenAIResponse, want: llm.APIFormatOpenAIResponse.String()},
		{name: "websocket to websocket", source: llm.APIFormatOpenAIResponseWebSocket, target: llm.APIFormatOpenAIResponseWebSocket, want: llm.APIFormatOpenAIResponseWebSocket.String()},
		{name: "websocket to http", source: llm.APIFormatOpenAIResponseWebSocket, target: llm.APIFormatOpenAIResponse, want: llm.APIFormatOpenAIResponse.String()},
		{name: "http to websocket", source: llm.APIFormatOpenAIResponse, target: llm.APIFormatOpenAIResponseWebSocket, want: llm.APIFormatOpenAIResponseWebSocket.String()},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			format := SelectAPIFormat([]objects.ChannelEndpoint{{APIFormat: tt.target.String()}}, &llm.Request{RequestType: llm.RequestTypeChat, APIFormat: tt.source})

			require.Equal(t, tt.want, format)
		})
	}
}

func TestSelectAPIFormat_FallsBackWhenNoMatch(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: "openai/responses"},
	}

	require.Equal(t, "openai/responses", SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIChatCompletion,
	}))
}

func TestSelectAPIFormat_Video(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: "openai/video"},
		{APIFormat: "seedance/video"},
	}

	require.Equal(t, "openai/video", SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeVideo,
		APIFormat:   llm.APIFormatOpenAIVideo,
	}))

	require.Equal(t, "seedance/video", SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeVideo,
		APIFormat:   llm.APIFormatSeedanceVideo,
	}))
}

func TestSelectAPIFormat_Compact(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: "openai/responses"},
		{APIFormat: "openai/responses_compact"},
	}

	require.Equal(t, "openai/responses_compact", SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeCompact,
		APIFormat:   llm.APIFormatOpenAIResponseCompact,
	}))
}

func TestSelectAPIFormat_AlphaSearchRequiresExplicitEndpoint(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
	}

	require.Empty(t, SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeAlphaSearch,
		APIFormat:   llm.APIFormatOpenAIAlphaSearch,
	}))
}

func TestSelectAPIFormat_DecisionsRequiresExplicitEndpoint(t *testing.T) {
	// Given a chat-only channel surface and a Decisions request
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
	}

	// When the request is routed
	format := SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeDecisions,
		APIFormat:   llm.APIFormatOpenAIDecisions,
	})

	// Then no incompatible fallback format is selected
	require.Empty(t, format)
}

func TestSpecifiedChannelSelector_DecisionsWithoutEndpointReturnsNoCandidate(t *testing.T) {
	// Given a specified channel with a model and only a Chat endpoint
	ctx := authz.WithTestBypass(context.Background())
	client := enttest.NewEntClient(t, "sqlite3", "file:specified-channel-decisions?mode=memory&_fk=1")
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	channelEntity, err := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("chat-only").
		SetBaseURL("https://example.test").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"decisions-model"}).
		SetDefaultTestModel("decisions-model").
		SetEndpoints([]objects.ChannelEndpoint{{APIFormat: llm.APIFormatOpenAIChatCompletion.String()}}).
		Save(ctx)
	require.NoError(t, err)

	channelService := biz.NewChannelServiceForTest(client)
	t.Cleanup(channelService.Stop)
	selector := NewSpecifiedChannelSelector(channelService, objects.GUID{Type: "Channel", ID: channelEntity.ID})

	// When the specified selector receives a forced Decisions request
	candidates, err := selector.Select(ctx, &llm.Request{
		Model:       "decisions-model",
		RequestType: llm.RequestTypeDecisions,
		APIFormat:   llm.APIFormatOpenAIDecisions,
	})

	// Then the incompatible channel is not retained with an empty API format
	require.NoError(t, err)
	require.Empty(t, candidates)
}

func TestSelectAPIFormat_SystemOneRequiresExplicitEndpoint(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
		{APIFormat: llm.APIFormatAnthropicMessage.String()},
	}

	require.Empty(t, SelectAPIFormat(endpoints, &llm.Request{
		RequestType: llm.RequestTypeSystemOne,
		APIFormat:   llm.APIFormatTypeSafeSystemOne,
	}))

	typesafeEndpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatTypeSafeSystemOne.String()},
	}

	require.Equal(t, llm.APIFormatTypeSafeSystemOne.String(), SelectAPIFormat(typesafeEndpoints, &llm.Request{
		RequestType: llm.RequestTypeSystemOne,
		APIFormat:   llm.APIFormatTypeSafeSystemOne,
	}))
}

func TestFilterEndpointsByAPIFormats(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: "openai/responses"},
		{APIFormat: "openai/chat_completions"},
		{APIFormat: "anthropic/messages"},
	}

	t.Run("restricts to allowed formats in allowed priority order", func(t *testing.T) {
		filtered := FilterEndpointsByAPIFormats(endpoints, []string{"anthropic/messages", "openai/chat_completions"})
		require.Equal(t, []objects.ChannelEndpoint{
			{APIFormat: "anthropic/messages"},
			{APIFormat: "openai/chat_completions"},
		}, filtered)
	})

	t.Run("drops formats the channel has no endpoint for", func(t *testing.T) {
		filtered := FilterEndpointsByAPIFormats(endpoints, []string{"gemini/contents", "openai/responses"})
		require.Equal(t, []objects.ChannelEndpoint{{APIFormat: "openai/responses"}}, filtered)
	})

	t.Run("nil allowed returns nil", func(t *testing.T) {
		require.Nil(t, FilterEndpointsByAPIFormats(endpoints, nil))
	})

	t.Run("no intersection returns nil", func(t *testing.T) {
		require.Nil(t, FilterEndpointsByAPIFormats(endpoints, []string{"gemini/contents"}))
	})
}

// TestSelectAPIFormat_ForcedModelProtocols covers the per-model protocol override
// flow: the forced format list is applied before SelectAPIFormat, so a client
// protocol inside the list is preferred and otherwise the first forced format wins.
func TestSelectAPIFormat_ForcedModelProtocols(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: "openai/chat_completions"},
		{APIFormat: "openai/responses"},
		{APIFormat: "anthropic/messages"},
	}

	claudeCode := &llm.Request{RequestType: llm.RequestTypeChat, APIFormat: llm.APIFormatAnthropicMessage}
	codex := &llm.Request{RequestType: llm.RequestTypeChat, APIFormat: llm.APIFormatOpenAIResponse}
	chatClient := &llm.Request{RequestType: llm.RequestTypeChat, APIFormat: llm.APIFormatOpenAIChatCompletion}

	forced := []string{"openai/responses", "anthropic/messages"}
	filtered := FilterEndpointsByAPIFormats(endpoints, forced)

	require.Equal(t, "anthropic/messages", selectForcedAPIFormat(filtered, claudeCode))
	require.Equal(t, "openai/responses", selectForcedAPIFormat(filtered, codex))
	require.Equal(t, "openai/responses", selectForcedAPIFormat(filtered, chatClient))
}

func TestForcedAPIFormatsForCandidate(t *testing.T) {
	ch := &biz.Channel{Channel: &ent.Channel{
		Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
			{Model: "glm-5.3-flash", APIFormats: []string{llm.APIFormatAnthropicMessage.String()}},
			{Model: "grok-4", APIFormats: []string{
				llm.APIFormatOpenAIResponse.String(),
				llm.APIFormatOpenAIChatCompletion.String(),
			}},
		}},
	}}

	t.Run("matches the request model name", func(t *testing.T) {
		forced := forcedAPIFormatsForCandidate(ch, []biz.ChannelModelEntry{
			{RequestModel: "glm-5.3-flash", ActualModel: "glm-5.3-flash"},
		}, "glm-5.3-flash")
		require.Equal(t, []string{llm.APIFormatAnthropicMessage.String()}, forced)
	})

	t.Run("matches the mapped actual model name", func(t *testing.T) {
		forced := forcedAPIFormatsForCandidate(ch, []biz.ChannelModelEntry{
			{RequestModel: "claude-sonnet", ActualModel: "glm-5.3-flash"},
		}, "claude-sonnet")
		require.Equal(t, []string{llm.APIFormatAnthropicMessage.String()}, forced)
	})

	t.Run("unions request and actual model overrides in config order", func(t *testing.T) {
		forced := forcedAPIFormatsForCandidate(ch, []biz.ChannelModelEntry{
			{RequestModel: "grok-4", ActualModel: "glm-5.3-flash"},
		}, "grok-4")
		require.Equal(t, []string{
			llm.APIFormatOpenAIResponse.String(),
			llm.APIFormatOpenAIChatCompletion.String(),
			llm.APIFormatAnthropicMessage.String(),
		}, forced)
	})

	t.Run("no override returns nil", func(t *testing.T) {
		forced := forcedAPIFormatsForCandidate(ch, []biz.ChannelModelEntry{
			{RequestModel: "other", ActualModel: "other-actual"},
		}, "other")
		require.Nil(t, forced)
	})

	t.Run("nil settings returns nil", func(t *testing.T) {
		require.Nil(t, forcedAPIFormatsForCandidate(&biz.Channel{Channel: &ent.Channel{}}, nil, "grok-4"))
		require.Nil(t, forcedAPIFormatsForCandidate(nil, nil, "grok-4"))
	})
}

func TestApplyForcedAPIFormats(t *testing.T) {
	ch := &biz.Channel{Channel: &ent.Channel{
		Name: "multi",
		Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
			{Model: "m", APIFormats: []string{llm.APIFormatAnthropicMessage.String()}},
		}},
	}}
	endpoints := []objects.ChannelEndpoint{
		{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
		{APIFormat: llm.APIFormatAnthropicMessage.String()},
	}
	ctx := context.Background()

	t.Run("narrows to the forced formats", func(t *testing.T) {
		filtered, forced := applyForcedAPIFormats(ctx, ch, []biz.ChannelModelEntry{{ActualModel: "m"}}, "m", endpoints)
		require.Equal(t, []objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatAnthropicMessage.String()},
		}, filtered)
		require.True(t, forced)
	})

	t.Run("falls back to all endpoints when the override matches nothing configured", func(t *testing.T) {
		drifted := &biz.Channel{Channel: &ent.Channel{
			Name: "drifted",
			Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
				{Model: "m", APIFormats: []string{llm.APIFormatGeminiContents.String()}},
			}},
		}}

		filtered, forced := applyForcedAPIFormats(ctx, drifted, nil, "m", endpoints)
		require.Equal(t, endpoints, filtered)
		require.False(t, forced)
	})

	t.Run("no override keeps all endpoints", func(t *testing.T) {
		filtered, forced := applyForcedAPIFormats(ctx, ch, nil, "other", endpoints)
		require.Equal(t, endpoints, filtered)
		require.False(t, forced)
	})
}

// TestPopulateAPIFormat_AppliesModelProtocols covers the main model-selection path:
// the per-model protocol override must be applied there too, not only on the legacy
// channel fallback path.
func TestPopulateAPIFormat_AppliesModelProtocols(t *testing.T) {
	ch := &biz.Channel{Channel: &ent.Channel{
		ID:   1,
		Name: "multi",
		Type: channel.TypeZai, // defaults to openai/chat_completions
		Endpoints: []objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatAnthropicMessage.String()},
		},
		Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
			{Model: "glm-5.3-flash", APIFormats: []string{llm.APIFormatAnthropicMessage.String()}},
		}},
	}}

	t.Run("override wins over the client protocol", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{{
			Channel: ch,
			Models:  []biz.ChannelModelEntry{{RequestModel: "glm-5.3-flash", ActualModel: "glm-5.3-flash"}},
		}}
		req := &llm.Request{
			Model:       "glm-5.3-flash",
			RequestType: llm.RequestTypeChat,
			APIFormat:   llm.APIFormatOpenAIChatCompletion,
		}

		result := populateAPIFormat(context.Background(), candidates, req)
		require.Len(t, result, 1)
		require.Equal(t, llm.APIFormatAnthropicMessage.String(), result[0].APIFormat)
	})

	t.Run("override matches the mapped actual model name", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{{
			Channel: ch,
			Models:  []biz.ChannelModelEntry{{RequestModel: "axonhub/glm", ActualModel: "glm-5.3-flash"}},
		}}
		req := &llm.Request{
			Model:       "axonhub/glm",
			RequestType: llm.RequestTypeChat,
			APIFormat:   llm.APIFormatOpenAIChatCompletion,
		}

		result := populateAPIFormat(context.Background(), candidates, req)
		require.Len(t, result, 1)
		require.Equal(t, llm.APIFormatAnthropicMessage.String(), result[0].APIFormat)
	})

	t.Run("no override prefers the client protocol", func(t *testing.T) {
		other := &biz.Channel{Channel: &ent.Channel{
			ID:   2,
			Name: "plain",
			Type: channel.TypeZai,
		}}
		candidates := []*ChannelModelsCandidate{{
			Channel: other,
			Models:  []biz.ChannelModelEntry{{RequestModel: "glm-5.3-flash", ActualModel: "glm-5.3-flash"}},
		}}
		req := &llm.Request{
			Model:       "glm-5.3-flash",
			RequestType: llm.RequestTypeChat,
			APIFormat:   llm.APIFormatOpenAIChatCompletion,
		}

		result := populateAPIFormat(context.Background(), candidates, req)
		require.Len(t, result, 1)
		require.Equal(t, llm.APIFormatOpenAIChatCompletion.String(), result[0].APIFormat)
	})
}

func TestPopulateAPIFormat_ModelProtocolsPreferResponsesTransportFamily(t *testing.T) {
	newChannel := func(settings *objects.ChannelSettings) *biz.Channel {
		return &biz.Channel{Channel: &ent.Channel{
			ID:       1,
			Name:     "multi-transport",
			Type:     channel.TypeZhipuAnthropic,
			Settings: settings,
			Endpoints: []objects.ChannelEndpoint{
				{APIFormat: llm.APIFormatOpenAIResponse.String()},
			},
		}}
	}
	req := &llm.Request{
		Model:       "glm-5.3",
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIResponseWebSocket,
	}

	t.Run("without override prefers the Responses transport family", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{{
			Channel: newChannel(&objects.ChannelSettings{}),
			Models:  []biz.ChannelModelEntry{{ActualModel: "glm-5.3"}},
		}}

		result := populateAPIFormat(context.Background(), candidates, req)

		require.Len(t, result, 1)
		require.Equal(t, llm.APIFormatOpenAIResponse.String(), result[0].APIFormat)
	})

	t.Run("with override prefers Responses HTTP when allowed", func(t *testing.T) {
		candidates := []*ChannelModelsCandidate{{
			Channel: newChannel(&objects.ChannelSettings{
				ModelProtocols: []objects.ModelProtocol{{
					Model:      "glm-5.3",
					APIFormats: []string{llm.APIFormatAnthropicMessage.String(), llm.APIFormatOpenAIResponse.String()},
				}},
			}),
			Models: []biz.ChannelModelEntry{{ActualModel: "glm-5.3"}},
		}}

		result := populateAPIFormat(context.Background(), candidates, req)

		require.Len(t, result, 1)
		require.Equal(t, llm.APIFormatOpenAIResponse.String(), result[0].APIFormat)
		require.Equal(t, []string{llm.APIFormatOpenAIResponse.String()}, result[0].modelAPIFormats)
	})
}

func TestPopulateAPIFormat_SelectsProtocolPerRetryModel(t *testing.T) {
	ch := &biz.Channel{Channel: &ent.Channel{
		ID:   1,
		Name: "multi-model",
		Endpoints: []objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIChatCompletion.String()},
			{APIFormat: llm.APIFormatOpenAIResponse.String()},
			{APIFormat: llm.APIFormatAnthropicMessage.String()},
		},
		Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
			{Model: "model-a", APIFormats: []string{llm.APIFormatAnthropicMessage.String()}},
			{Model: "model-b", APIFormats: []string{llm.APIFormatOpenAIResponse.String()}},
		}},
	}}
	candidate := &ChannelModelsCandidate{
		Channel: ch,
		Models: []biz.ChannelModelEntry{
			{RequestModel: "model-a", ActualModel: "model-a"},
			{RequestModel: "model-b", ActualModel: "model-b"},
		},
	}
	req := &llm.Request{
		Model:       "requested-model",
		RequestType: llm.RequestTypeChat,
		APIFormat:   llm.APIFormatOpenAIChatCompletion,
	}

	result := populateAPIFormat(context.Background(), []*ChannelModelsCandidate{candidate}, req)

	require.Len(t, result, 1)
	require.Equal(t, llm.APIFormatAnthropicMessage.String(), candidate.APIFormat)
	require.Equal(t, []string{
		llm.APIFormatAnthropicMessage.String(),
		llm.APIFormatOpenAIResponse.String(),
	}, candidate.modelAPIFormats)
}

func TestPopulateAPIFormat_AlphaSearchDropsModelsWithoutAlphaEndpoint(t *testing.T) {
	ch := &biz.Channel{Channel: &ent.Channel{
		ID:   1,
		Name: "codex-multi-model",
		Type: channel.TypeCodex,
		Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
			{Model: "model-a", APIFormats: []string{llm.APIFormatOpenAIResponse.String()}},
			{Model: "model-b", APIFormats: []string{llm.APIFormatOpenAIAlphaSearch.String()}},
		}},
	}}
	candidate := &ChannelModelsCandidate{
		Channel: ch,
		Models: []biz.ChannelModelEntry{
			{RequestModel: "model-a", ActualModel: "model-a"},
			{RequestModel: "model-b", ActualModel: "model-b"},
		},
	}

	result := populateAPIFormat(context.Background(), []*ChannelModelsCandidate{candidate}, &llm.Request{
		Model:       "requested-model",
		RequestType: llm.RequestTypeAlphaSearch,
		APIFormat:   llm.APIFormatOpenAIAlphaSearch,
	})

	require.Len(t, result, 1)
	require.Equal(t, []biz.ChannelModelEntry{{RequestModel: "model-b", ActualModel: "model-b"}}, candidate.Models)
	require.Equal(t, []string{llm.APIFormatOpenAIAlphaSearch.String()}, candidate.modelAPIFormats)
	require.Equal(t, llm.APIFormatOpenAIAlphaSearch.String(), candidate.APIFormat)
}

func TestPopulateAPIFormat_DecisionsDropsModelsWithoutDecisionsEndpoint(t *testing.T) {
	// Given one model forced to Chat and one forced to Decisions
	ch := &biz.Channel{Channel: &ent.Channel{
		ID:   1,
		Name: "decisions-multi-model",
		Type: channel.TypeOpenai,
		Settings: &objects.ChannelSettings{ModelProtocols: []objects.ModelProtocol{
			{Model: "model-a", APIFormats: []string{llm.APIFormatOpenAIChatCompletion.String()}},
			{Model: "model-b", APIFormats: []string{llm.APIFormatOpenAIDecisions.String()}},
		}},
		Endpoints: []objects.ChannelEndpoint{{APIFormat: llm.APIFormatOpenAIDecisions.String()}},
	}}
	candidate := &ChannelModelsCandidate{
		Channel: ch,
		Models: []biz.ChannelModelEntry{
			{RequestModel: "model-a", ActualModel: "model-a"},
			{RequestModel: "model-b", ActualModel: "model-b"},
		},
	}

	// When a Decisions request is populated
	result := populateAPIFormat(context.Background(), []*ChannelModelsCandidate{candidate}, &llm.Request{
		Model:       "requested-model",
		RequestType: llm.RequestTypeDecisions,
		APIFormat:   llm.APIFormatOpenAIDecisions,
	})

	// Then only the compatible model remains
	require.Len(t, result, 1)
	require.Equal(t, []biz.ChannelModelEntry{{RequestModel: "model-b", ActualModel: "model-b"}}, candidate.Models)
	require.Equal(t, []string{llm.APIFormatOpenAIDecisions.String()}, candidate.modelAPIFormats)
	require.Equal(t, llm.APIFormatOpenAIDecisions.String(), candidate.APIFormat)
}
