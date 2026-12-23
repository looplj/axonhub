package biz

import (
	"context"
	"net/http"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/jina"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
	"github.com/looplj/axonhub/llm/transformer/openai/decisions"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	verceltransformer "github.com/looplj/axonhub/llm/transformer/vercel"
)

func TestOpenAICompatibleChannel_BuildChannelWithOutbounds(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Vercel Multi Endpoint Channel").
		SetType(channel.TypeVercel).
		SetBaseURL("https://ai-gateway.vercel.sh/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gpt-4o-mini"}).
		SetDefaultTestModel("gpt-4o-mini").
		SaveX(ctx)

	channelSvc := NewChannelServiceForTest(client)

	built, err := channelSvc.buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)
	require.NotNil(t, built)
	require.NotNil(t, built.Outbound)
	require.Len(t, built.Outbounds, 10)

	require.Equal(t, llm.APIFormatOpenAIChatCompletion, built.Outbound.APIFormat())
	_, ok := built.Outbound.(*verceltransformer.OutboundTransformer)
	require.True(t, ok)

	responsesOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIResponse.String())
	require.NoError(t, err)
	require.NotNil(t, responsesOutbound)
	_, ok = responsesOutbound.(*responses.OutboundTransformer)
	require.True(t, ok)

	compactOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIResponseCompact.String())
	require.NoError(t, err)
	require.NotNil(t, compactOutbound)
	_, ok = compactOutbound.(*responses.OutboundTransformer)
	require.True(t, ok)

	embeddingOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIEmbedding.String())
	require.NoError(t, err)
	require.NotNil(t, embeddingOutbound)
	_, ok = embeddingOutbound.(*verceltransformer.OutboundTransformer)
	require.True(t, ok)

	moderationOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIModeration.String())
	require.NoError(t, err)
	require.NotNil(t, moderationOutbound)
	_, ok = moderationOutbound.(*verceltransformer.OutboundTransformer)
	require.True(t, ok)

	imageOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIImageGeneration.String())
	require.NoError(t, err)
	require.NotNil(t, imageOutbound)
	_, ok = imageOutbound.(*verceltransformer.OutboundTransformer)
	require.True(t, ok)

	decisionsOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIDecisions.String())
	require.NoError(t, err)
	require.NotNil(t, decisionsOutbound)
	_, ok = decisionsOutbound.(*decisions.OutboundTransformer)
	require.True(t, ok)

	anthropicOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatAnthropicMessage.String())
	require.NoError(t, err)
	require.NotNil(t, anthropicOutbound)
	_, ok = anthropicOutbound.(*anthropic.OutboundTransformer)
	require.True(t, ok)

	rerankOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatJinaRerank.String())
	require.NoError(t, err)
	require.NotNil(t, rerankOutbound)
	_, ok = rerankOutbound.(*jina.OutboundTransformer)
	require.True(t, ok)
}

func TestAtlasCloudChannel_BuildChannelWithOutbounds(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("AtlasCloud Channel").
		SetType(channel.TypeAtlascloud).
		SetBaseURL("https://api.atlascloud.ai/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"deepseek-v3"}).
		SetDefaultTestModel("deepseek-v3").
		SaveX(ctx)

	channelSvc := NewChannelServiceForTest(client)

	built, err := channelSvc.buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)
	require.NotNil(t, built)
	require.NotNil(t, built.Outbound)
	require.Len(t, built.Outbounds, 7)

	require.Equal(t, llm.APIFormatOpenAIChatCompletion, built.Outbound.APIFormat())

	embeddingOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIEmbedding.String())
	require.NoError(t, err)
	require.NotNil(t, embeddingOutbound)
	_, ok := embeddingOutbound.(*openai.OutboundTransformer)
	require.True(t, ok)

	moderationOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIModeration.String())
	require.NoError(t, err)
	require.NotNil(t, moderationOutbound)
	_, ok = moderationOutbound.(*openai.OutboundTransformer)
	require.True(t, ok)
}

func TestOpenAIResponsesEndpoint_InheritsWebSocketTransportFromBaseURL(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Responses WebSocket Channel").
		SetType(channel.TypeOpenaiResponses).
		SetBaseURL("wss://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gpt-5"}).
		SetDefaultTestModel("gpt-5").
		SetEndpoints([]objects.ChannelEndpoint{{
			APIFormat: llm.APIFormatOpenAIResponse.String(),
			Path:      "/custom/responses",
		}}).
		SaveX(ctx)

	channelSvc := NewChannelServiceForTest(client)

	built, err := channelSvc.buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)

	outbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIResponse.String())
	require.NoError(t, err)
	custom, ok := outbound.(pipeline.ChannelCustomizedExecutor)
	require.True(t, ok)

	executor := custom.CustomizeExecutor(nil)
	_, ok = executor.(*responses.WebSocketExecutor)
	require.True(t, ok)
}

func TestOpenAIResponsesCompactEndpoint_RejectsInheritedWebSocketTransport(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:compact_websocket?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())
	entChannel := client.Channel.Create().
		SetName("Responses Compact WebSocket Channel").
		SetType(channel.TypeOpenaiResponses).
		SetBaseURL("wss://api.openai.com/v1").
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"gpt-5"}).
		SetDefaultTestModel("gpt-5").
		SetEndpoints([]objects.ChannelEndpoint{{
			APIFormat: llm.APIFormatOpenAIResponseCompact.String(),
		}}).
		SaveX(ctx)

	_, err := NewChannelServiceForTest(client).buildChannelWithOutbounds(entChannel)
	require.ErrorContains(t, err, "websocket transport only supports api_format \"openai/responses\"")
}

func TestCodexDualEndpointSharesCredentials(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Codex OAuth WebSocket Channel").
		SetType(channel.TypeCodex).
		SetBaseURL("wss://chatgpt.com/backend-api/codex#").
		SetCredentials(objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{
				AccessToken:  "access-token",
				RefreshToken: "refresh-token",
				ExpiresAt:    time.Now().Add(time.Hour),
			},
		}).
		SetSupportedModels([]string{"gpt-5.5"}).
		SetDefaultTestModel("gpt-5.5").
		SetEndpoints([]objects.ChannelEndpoint{{
			APIFormat: llm.APIFormatOpenAIResponse.String(),
			Transport: objects.ChannelEndpointTransportWebSocket,
		}}).
		SaveX(ctx)

	channelSvc := NewChannelServiceForTest(client)

	built, err := channelSvc.buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)

	primary, ok := built.Outbound.(*codex.OutboundTransformer)
	require.True(t, ok)
	require.NotNil(t, primary.TokenProvider())

	outbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIResponse.String())
	require.NoError(t, err)
	override, ok := outbound.(*codex.OutboundTransformer)
	require.True(t, ok)
	require.True(t, primary.TokenProvider() == override.TokenProvider())

	custom, ok := outbound.(pipeline.ChannelCustomizedExecutor)
	require.True(t, ok)
	require.NotNil(t, custom.CustomizeExecutor(nil))
}

func TestCodexDualEndpointBuildsActualProtocols(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:codex_dual_protocols?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())
	entChannel := client.Channel.Create().
		SetName("Codex Dual Protocol Channel").
		SetType(channel.TypeCodex).
		SetBaseURL("https://chatgpt.com/backend-api/codex#").
		SetCredentials(objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{
			AccessToken:  "access-token",
			RefreshToken: "refresh-token",
			ExpiresAt:    time.Now().Add(time.Hour),
		}}).
		SetSupportedModels([]string{"gpt-5.5"}).
		SetDefaultTestModel("gpt-5.5").
		SetEndpoints([]objects.ChannelEndpoint{
			{APIFormat: llm.APIFormatOpenAIResponse.String()},
			{APIFormat: llm.APIFormatOpenAIResponseWebSocket.String()},
		}).
		SaveX(ctx)

	built, err := NewChannelServiceForTest(client).buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)
	primary, ok := built.Outbound.(*codex.OutboundTransformer)
	require.True(t, ok)
	websocketOutbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIResponseWebSocket.String())
	require.NoError(t, err)
	websocketTransformer, ok := websocketOutbound.(*codex.OutboundTransformer)
	require.True(t, ok)
	require.Equal(t, llm.APIFormatOpenAIResponseWebSocket, websocketTransformer.APIFormat())
	require.Same(t, primary.TokenProvider(), websocketTransformer.TokenProvider())
}

func TestCodexAlphaSearchEndpointPreservesCustomPath(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(context.Background())

	entChannel := client.Channel.Create().
		SetName("Codex Custom Alpha Search Channel").
		SetType(channel.TypeCodex).
		SetBaseURL("https://relay.example/backend-api/codex#").
		SetCredentials(objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{
				AccessToken:  "access-token",
				RefreshToken: "refresh-token",
				ExpiresAt:    time.Now().Add(time.Hour),
			},
		}).
		SetSupportedModels([]string{"gpt-5.5"}).
		SetDefaultTestModel("gpt-5.5").
		SetEndpoints([]objects.ChannelEndpoint{{
			APIFormat: llm.APIFormatOpenAIAlphaSearch.String(),
			Path:      "/custom/search",
		}}).
		SaveX(ctx)

	channelSvc := NewChannelServiceForTest(client)
	built, err := channelSvc.buildChannelWithOutbounds(entChannel)
	require.NoError(t, err)

	outbound, err := BuildOutboundByAPIFormat(built, llm.APIFormatOpenAIAlphaSearch.String())
	require.NoError(t, err)

	request, err := outbound.TransformRequest(ctx, &llm.Request{
		Model:       "gpt-5.5",
		RequestType: llm.RequestTypeAlphaSearch,
		APIFormat:   llm.APIFormatOpenAIAlphaSearch,
		AlphaSearch: &llm.AlphaSearchRequest{Body: []byte(`{"commands":{"search_query":[]}}`)},
	})
	require.NoError(t, err)
	require.Equal(t, "https://relay.example/backend-api/codex/custom/search", request.URL)
}

type testStoppableOutbound struct {
	stops int
}

func (t *testStoppableOutbound) APIFormat() llm.APIFormat { return llm.APIFormatOpenAIResponse }

func (t *testStoppableOutbound) TransformRequest(context.Context, *llm.Request) (*httpclient.Request, error) {
	return nil, nil
}

func (t *testStoppableOutbound) TransformResponse(context.Context, *httpclient.Response) (*llm.Response, error) {
	return nil, nil
}

func (t *testStoppableOutbound) TransformStream(context.Context, *httpclient.Request, streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return nil, nil
}

func (t *testStoppableOutbound) TransformError(context.Context, *httpclient.Error) *llm.ResponseError {
	return nil
}

func (t *testStoppableOutbound) AggregateStreamChunks(context.Context, *httpclient.Request, []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return nil, llm.ResponseMeta{}, nil
}

func (t *testStoppableOutbound) Stop() {
	t.stops++
}

func TestStopChannelOutboundsStopsEachOutboundOnce(t *testing.T) {
	primary := &testStoppableOutbound{}
	secondary := &testStoppableOutbound{}

	stopChannelOutbounds(&Channel{
		Outbound: primary,
		Outbounds: map[string]transformer.Outbound{
			llm.APIFormatOpenAIResponse.String():        primary,
			llm.APIFormatOpenAIResponseCompact.String(): secondary,
		},
	})

	require.Equal(t, 1, primary.stops)
	require.Equal(t, 1, secondary.stops)
}

type closeIdleTrackingTransport struct {
	closeIdleCalls int
}

func (*closeIdleTrackingTransport) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, nil
}

func (t *closeIdleTrackingTransport) CloseIdleConnections() {
	t.closeIdleCalls++
}

func TestCleanupSwappedChannelsClosesOnlyOwnedHTTPClients(t *testing.T) {
	sharedTransport := &closeIdleTrackingTransport{}
	ownedTransport := &closeIdleTrackingTransport{}
	sharedClient := httpclient.NewHttpClientWithClient(&http.Client{Transport: sharedTransport})
	ownedClient := httpclient.NewHttpClientWithClient(&http.Client{Transport: ownedTransport})
	svc := &ChannelService{httpClient: sharedClient}

	svc.cleanupSwappedChannels([]*Channel{
		{HTTPClient: sharedClient},
		{HTTPClient: ownedClient},
		{},
	})

	require.Zero(t, sharedTransport.closeIdleCalls)
	require.Equal(t, 1, ownedTransport.closeIdleCalls)
}

func TestOnEnabledChannelsSwapDoesNotWaitForOldCleanup(t *testing.T) {
	cleanupStarted := make(chan struct{})
	releaseCleanup := make(chan struct{})
	cleanupDone := make(chan struct{})
	startCount := 0

	svc := &ChannelService{}
	old := &Channel{
		stopTokenProvider: func() {
			close(cleanupStarted)
			<-releaseCleanup
			close(cleanupDone)
		},
	}
	next := &Channel{
		startTokenProvider: func() {
			startCount++
		},
	}

	returned := make(chan struct{})
	go func() {
		svc.onEnabledChannelsSwap([]*Channel{old}, []*Channel{next})
		close(returned)
	}()

	select {
	case <-returned:
	case <-time.After(100 * time.Millisecond):
		t.Fatal("onEnabledChannelsSwap waited for old channel cleanup")
	}

	require.Equal(t, int64(1), svc.GetCacheVersion())
	require.Equal(t, 1, startCount)

	select {
	case <-cleanupStarted:
	case <-time.After(time.Second):
		t.Fatal("old channel cleanup did not start")
	}

	close(releaseCleanup)

	select {
	case <-cleanupDone:
	case <-time.After(time.Second):
		t.Fatal("old channel cleanup did not finish")
	}
}
