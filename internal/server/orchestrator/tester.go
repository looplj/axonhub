package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync/atomic"
	"time"

	"github.com/samber/lo"
	"github.com/tidwall/gjson"
	"golang.org/x/sync/errgroup"

	"github.com/looplj/axonhub/internal/authz/identity"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/pkg/xjson"
	"github.com/looplj/axonhub/internal/pkg/xsecret"
	"github.com/looplj/axonhub/internal/server/biz"
	rt "github.com/looplj/axonhub/internal/server/realtime"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/pipeline/stream"
	protocol "github.com/looplj/axonhub/llm/realtime"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/decisions"
	openairt "github.com/looplj/axonhub/llm/transformer/openai/realtime"
	"github.com/looplj/axonhub/llm/transformer/typesafe"
)

const testChannelAPIKeysMaxConcurrency = 8

const responsesWebSocketTestPrompt = "ping"

// TestChannelOrchestrator handles channel testing functionality.
// It is stateless and can be reused across multiple test requests.
type TestChannelOrchestrator struct {
	channelService              *biz.ChannelService
	requestService              *biz.RequestService
	systemService               *biz.SystemService
	usageLogService             *biz.UsageLogService
	promptProtectionRuleService *biz.PromptProtectionRuleService
	httpClient                  *httpclient.HttpClient
	modelCircuitBreaker         *biz.ModelCircuitBreaker
	modelMapper                 *ModelMapper
	loadBalancer                *LoadBalancer
	channelLimiterManager       *ChannelLimiterManager
	realtimeConfig              rt.Config
}

// NewTestChannelOrchestrator creates a new TestChannelOrchestrator.
func NewTestChannelOrchestrator(
	channelService *biz.ChannelService,
	requestService *biz.RequestService,
	systemService *biz.SystemService,
	usageLogService *biz.UsageLogService,
	promptProtectionRuleService *biz.PromptProtectionRuleService,
	httpClient *httpclient.HttpClient,
) *TestChannelOrchestrator {
	return &TestChannelOrchestrator{
		channelService:              channelService,
		requestService:              requestService,
		systemService:               systemService,
		usageLogService:             usageLogService,
		promptProtectionRuleService: promptProtectionRuleService,
		httpClient:                  httpClient,
		modelCircuitBreaker:         biz.NewModelCircuitBreaker(),
		modelMapper:                 NewModelMapper(),
		loadBalancer:                NewLoadBalancer(nil, channelService, NewWeightStrategy()),
		channelLimiterManager:       NewChannelLimiterManager(),
	}
}

// WithRealtimeConfig configures the baseline Realtime settings inherited by probes.
func (processor *TestChannelOrchestrator) WithRealtimeConfig(config rt.Config) *TestChannelOrchestrator {
	processor.realtimeConfig = config
	return processor
}

// TestChannelRequest represents a channel test request.
type TestChannelRequest struct {
	ChannelID objects.GUID
	ModelID   *string
}

// buildChannelTestRequest creates the request used by channel tests.
func buildChannelTestRequest(model string, useStream bool, systemPrompt string, userPrompt string, responsesWebSocket bool, apiFormat llm.APIFormat) *llm.Request {
	if apiFormat == llm.APIFormatOpenAIDecisions {
		body := xjson.MustMarshal(map[string]any{
			"model": model,
			"input": userPrompt,
			"questions": []map[string]any{{
				"name":      "answer",
				"type":      "predicate",
				"predicate": "Is this a channel connectivity test?",
			}},
		})
		return &llm.Request{
			Model:       model,
			RequestType: llm.RequestTypeDecisions,
			APIFormat:   llm.APIFormatOpenAIDecisions,
			Stream:      lo.ToPtr(false),
			Decisions: &llm.DecisionsRequest{
				Body: body,
			},
		}
	}

	req := &llm.Request{
		Model: model,
		Messages: []llm.Message{
			{
				Role:    "system",
				Content: llm.MessageContent{Content: lo.ToPtr(systemPrompt)},
			},
			{
				Role:    "user",
				Content: llm.MessageContent{Content: lo.ToPtr(userPrompt)},
			},
		},
		MaxCompletionTokens: lo.ToPtr(int64(256)),
		Stream:              lo.ToPtr(useStream),
	}

	if responsesWebSocket {
		req.Messages = []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: lo.ToPtr(responsesWebSocketTestPrompt)},
		}}
		req.MaxCompletionTokens = nil
		req.Stream = lo.ToPtr(true)
	}

	return req
}

func channelTestAPIFormat(channel *biz.Channel, model string) llm.APIFormat {
	if channel != nil {
		if channel.RealtimeOnly() {
			return llm.APIFormat(channel.Settings.Realtime.Protocol)
		}
		endpoints := channel.ResolveEndpoints()
		entry, ok := channel.GetModelEntries()[model]
		if !ok {
			entry = channel.GetDirectModelEntries()[model]
		}
		if entry.ActualModel == openairt.TranslationModel && channel.RealtimeEndpoint() != nil && channel.RealtimeEndpoint().APIFormat == llm.APIFormatOpenAIRealtimeWebSocket.String() {
			return llm.APIFormatOpenAIRealtimeWebSocket
		}
		// A model pinned by modelProtocols to an endpoint is tested with it: a
		// model that cannot serve chat (an embedding model on openai/embeddings, a
		// decision model on typesafe/systemone) would otherwise always fail its own
		// test.
		if forced := forcedAPIFormatsForCandidate(channel, []biz.ChannelModelEntry{entry}, model); len(forced) > 0 {
			if filtered := FilterEndpointsByAPIFormats(endpoints, forced); len(filtered) > 0 {
				return llm.APIFormat(filtered[0].APIFormat)
			}
		}

		for _, endpoint := range endpoints {
			if endpoint.APIFormat == llm.APIFormatGeminiDecisions.String() &&
				(strings.HasPrefix(entry.ActualModel, "gemini-decision-") || strings.HasPrefix(model, "gemini-decision-")) {
				return llm.APIFormatGeminiDecisions
			}
			if endpoint.APIFormat == llm.APIFormatOpenAIDecisions.String() {
				return llm.APIFormatOpenAIDecisions
			}
		}

		if _, err := openairt.NewAdapter(entry.ActualModel); err == nil {
			for _, endpoint := range endpoints {
				if endpoint.APIFormat == llm.APIFormatOpenAIRealtimeWebSocket.String() {
					return llm.APIFormatOpenAIRealtimeWebSocket
				}
			}
		}
		if _, err := protocol.NewAdapter(entry.ActualModel, false); err == nil {
			for _, endpoint := range endpoints {
				if endpoint.APIFormat == llm.APIFormatQwenRealtimeWebSocket.String() {
					return llm.APIFormatQwenRealtimeWebSocket
				}
			}
		}

		// Chat is the default test surface, and it wins over System One unless the
		// channel serves nothing else. Workers AI hosts System One decision models
		// next to its OpenAI-compatible API, so an unpinned chat or embedding model
		// on such a channel must not be tested as System One.
		for _, endpoint := range endpoints {
			if endpoint.APIFormat == llm.APIFormatOpenAIChatCompletion.String() {
				return llm.APIFormatOpenAIChatCompletion
			}
		}
		for _, endpoint := range endpoints {
			if endpoint.APIFormat == llm.APIFormatTypeSafeSystemOne.String() {
				return llm.APIFormatTypeSafeSystemOne
			}
		}
	}
	return llm.APIFormatOpenAIChatCompletion
}

func channelTestInbound(apiFormat llm.APIFormat) transformer.Inbound {
	if apiFormat == llm.APIFormatOpenAIDecisions {
		return decisions.NewInboundTransformer()
	}
	return openai.NewInboundTransformer()
}

func parseDecisionsTestResponse(body []byte) (string, error) {
	var response llm.DecisionsResponse
	if err := json.Unmarshal(body, &response); err != nil {
		return "", fmt.Errorf("invalid Decisions response: %w", err)
	}
	if len(response.Answers) == 0 {
		return "", fmt.Errorf("no answers in Decisions response")
	}
	return string(body), nil
}

// usesResponsesWebSocket reports whether a channel routes Responses requests over WebSocket.
func usesResponsesWebSocket(channel *biz.Channel) bool {
	if channel == nil {
		return false
	}

	for _, endpoint := range channel.ResolveEndpoints() {
		if endpoint.APIFormat == llm.APIFormatOpenAIResponseWebSocket.String() {
			return true
		}
		if endpoint.APIFormat != llm.APIFormatOpenAIResponse.String() && endpoint.APIFormat != llm.APIFormatOpenAIResponseCompact.String() {
			continue
		}

		transport := strings.ToLower(strings.TrimSpace(endpoint.Transport))
		if transport == objects.ChannelEndpointTransportWebSocket {
			return true
		}
		if transport != "" {
			continue
		}

		baseURL := endpoint.BaseURL
		if baseURL == "" {
			baseURL = channel.BaseURL
		}
		baseURL = strings.ToLower(strings.TrimSpace(baseURL))
		if strings.HasPrefix(baseURL, "ws://") || strings.HasPrefix(baseURL, "wss://") {
			return true
		}
	}

	return false
}

func (processor *TestChannelOrchestrator) buildChannelTestInput(ctx context.Context, model string, useStream bool, systemPrompt, userPrompt string, responsesWebSocket bool, apiFormat llm.APIFormat) (transformer.Inbound, []byte, error) {
	if apiFormat == llm.APIFormatGeminiDecisions {
		if useStream {
			return nil, nil, fmt.Errorf("Gemini Decisions does not support streaming")
		}
		body, err := json.Marshal(map[string]any{
			"model": model,
			"input": systemPrompt + "\n\n" + userPrompt,
			"questions": map[string]any{"connection": map[string]string{
				"type": "noul", "instructions": "Does the input contain a test prompt?",
			}},
		})
		return gemini.DecisionsInbound{}, body, err
	}
	if apiFormat == llm.APIFormatTypeSafeSystemOne {
		if useStream {
			return nil, nil, fmt.Errorf("systemone does not support streaming")
		}
		// Protect role-scoped prompts before System One combines them into State.
		prompts := buildChannelTestRequest(model, false, systemPrompt, userPrompt, false, llm.APIFormatOpenAIChatCompletion)
		protected, err := processor.promptProtectionRuleService.Protect(ctx, prompts)
		if err != nil {
			return nil, nil, err
		}
		body, err := json.Marshal(struct {
			llm.SystemOneRequest

			Model string `json:"model"`
		}{
			Model: model,
			SystemOneRequest: llm.SystemOneRequest{
				State: lo.FromPtr(protected.Messages[0].Content.Content) + "\n\n" + lo.FromPtr(protected.Messages[1].Content.Content),
				Questions: map[string]llm.SystemOneQuestion{
					"connection": {Type: "noul", Instructions: "Does the state contain a test prompt?"},
				},
			},
		})
		return typesafe.NewSystemOneInboundTransformer(), body, err
	}
	if apiFormat == llm.APIFormatOpenAIEmbedding {
		if useStream {
			return nil, nil, fmt.Errorf("embeddings do not support streaming")
		}

		// Protect role-scoped prompts before they are combined into the single
		// embedding input, mirroring the System One branch.
		prompts := buildChannelTestRequest(model, false, systemPrompt, userPrompt, false, llm.APIFormatOpenAIChatCompletion)
		protected, err := processor.promptProtectionRuleService.Protect(ctx, prompts)
		if err != nil {
			return nil, nil, err
		}

		// Mirror the /v1/embeddings path: the embedding inbound transformer
		// consumes the OpenAI embedding payload.
		body, err := json.Marshal(openai.EmbeddingRequest{
			Model: model,
			Input: llm.EmbeddingInput{String: lo.FromPtr(protected.Messages[0].Content.Content) + "\n\n" + lo.FromPtr(protected.Messages[1].Content.Content)},
		})
		if err != nil {
			return nil, nil, err
		}

		return openai.NewEmbeddingInboundTransformer(), body, nil
	}
	request := buildChannelTestRequest(model, useStream, systemPrompt, userPrompt, responsesWebSocket, apiFormat)
	body, err := json.Marshal(request)
	return channelTestInbound(apiFormat), body, err
}

func channelTestResponseMessage(body []byte, apiFormat llm.APIFormat) (*string, error) {
	if apiFormat == llm.APIFormatOpenAIEmbedding {
		response, err := xjson.To[llm.EmbeddingResponse](body)
		if err != nil {
			return nil, err
		}
		if len(response.Data) == 0 {
			return nil, fmt.Errorf("No embedding in response")
		}
		if dimensions := len(response.Data[0].Embedding.Embedding); dimensions > 0 {
			return lo.ToPtr(fmt.Sprintf("Embedding OK: %d dimensions", dimensions)), nil
		}
		if response.Data[0].Embedding.Base64 != "" {
			return lo.ToPtr("Embedding OK: base64 encoded vector"), nil
		}

		return nil, fmt.Errorf("Empty embedding vector in response")
	}
	if apiFormat == llm.APIFormatGeminiDecisions {
		answer := gjson.GetBytes(body, "answers.connection.noul")
		if answer.Type != gjson.Number {
			return nil, fmt.Errorf("no connection probability in Gemini Decisions response")
		}
		return lo.ToPtr(answer.Raw), nil
	}
	if apiFormat == llm.APIFormatTypeSafeSystemOne {
		response, err := xjson.To[llm.SystemOneResponse](body)
		if err != nil {
			return nil, err
		}
		if len(response.Answers) == 0 {
			return nil, fmt.Errorf("no answers in System One response")
		}
		if _, ok := response.Answers["connection"]; !ok {
			return nil, fmt.Errorf("no connection answer in System One response")
		}
		answers, err := json.Marshal(response.Answers)
		if err != nil {
			return nil, err
		}
		return lo.ToPtr(string(answers)), nil
	}
	response, err := xjson.To[llm.Response](body)
	if err != nil {
		return nil, err
	}
	if len(response.Choices) == 0 {
		return nil, fmt.Errorf("No message in response")
	}
	return response.Choices[0].Message.Content.Content, nil
}

// TestChannelResult represents the result of a channel test.
type TestChannelResult struct {
	Latency float64
	Success bool
	Message *string
	Error   *string
}

// TestChannel tests a specific channel with a simple request.
func (processor *TestChannelOrchestrator) TestChannel(
	ctx context.Context,
	channelID objects.GUID,
	modelID *string,
	proxy *httpclient.ProxyConfig,
) (*TestChannelResult, error) {
	// Plugin channel tests are not supported yet; reject before reading credentials
	// or performing any upstream request or persistence work.
	if identity.IsPlugin(ctx) {
		return nil, xerrors.ForbiddenError("channel testing is not available to plugins")
	}

	channel, err := processor.channelService.GetChannel(ctx, channelID.ID)
	if err != nil {
		return nil, err
	}
	testModel := lo.FromPtr(modelID)
	if testModel == "" {
		testModel = channel.DefaultTestModel
	}
	if testFormat := channelTestAPIFormat(channel, testModel); testFormat == llm.APIFormatQwenRealtimeWebSocket || testFormat == llm.APIFormatOpenAIRealtimeWebSocket {
		return processor.testRealtimeChannel(ctx, channel, testModel, proxy)
	}
	systemPrompt, userPrompt, err := processor.systemService.ChannelTestPrompts(ctx)
	if err != nil {
		return nil, err
	}
	useStream := channel.Policies.Stream == objects.CapabilityPolicyRequire
	apiFormat := channelTestAPIFormat(channel, testModel)
	inbound, body, err := processor.buildChannelTestInput(ctx, testModel, useStream, systemPrompt, userPrompt, usesResponsesWebSocket(channel), apiFormat)
	if err != nil {
		return nil, err
	}
	// Create ChatCompletionOrchestrator for this test request
	chatProcessor := &ChatCompletionOrchestrator{
		channelSelector: NewSpecifiedChannelSelector(processor.channelService, channelID),
		RequestService:  processor.requestService,
		ChannelService:  processor.channelService,
		PromptProvider:  &stubPromptProvider{},
		PromptProtecter: processor.promptProtectionRuleService,
		PipelineFactory: pipeline.NewFactory(processor.httpClient),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
		Inbound:                    inbound,
		SystemService:              processor.systemService,
		UsageLogService:            processor.usageLogService,
		proxy:                      proxy,
		ModelMapper:                processor.modelMapper,
		adaptiveLoadBalancer:       processor.loadBalancer,
		failoverLoadBalancer:       processor.loadBalancer,
		circuitBreakerLoadBalancer: processor.loadBalancer,
		channelLimiterManager:      processor.channelLimiterManager,
		modelCircuitBreaker:        processor.modelCircuitBreaker,
	}

	// Measure latency
	startTime := time.Now()
	rawResponse, err := chatProcessor.Process(ctx, &httpclient.Request{
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: body,
	})

	rawErr := inbound.TransformError(ctx, err)
	message := gjson.GetBytes(rawErr.Body, "error.message").String()

	if err != nil {
		return &TestChannelResult{
			Latency: time.Since(startTime).Seconds(),
			Success: false,
			Message: new(""),
			Error:   new(message),
		}, nil
	}

	// Handle streaming response
	if rawResponse.ChatCompletionStream != nil {
		return processor.handleStreamResponse(ctx, rawResponse.ChatCompletionStream, startTime)
	}
	if apiFormat == llm.APIFormatOpenAIDecisions {
		message, err := parseDecisionsTestResponse(rawResponse.ChatCompletion.Body)
		if err != nil {
			return &TestChannelResult{
				Latency: time.Since(startTime).Seconds(),
				Message: new(""),
				Error:   lo.ToPtr(err.Error()),
			}, nil
		}
		return &TestChannelResult{
			Latency: time.Since(startTime).Seconds(),
			Success: true,
			Message: &message,
		}, nil
	}

	latency := time.Since(startTime).Seconds()

	// Handle non-streaming response
	responseMessage, err := channelTestResponseMessage(rawResponse.ChatCompletion.Body, apiFormat)
	if err != nil {
		return &TestChannelResult{
			Latency: latency,
			Success: false,
			Message: new(""),
			Error:   new(err.Error()),
		}, nil
	}

	return &TestChannelResult{
		Latency: latency,
		Success: true,
		Message: responseMessage,
		Error:   nil,
	}, nil
}

// handleStreamResponse processes a streaming response and accumulates the content.
func (processor *TestChannelOrchestrator) handleStreamResponse(
	ctx context.Context,
	stream streams.Stream[*httpclient.StreamEvent],
	startTime time.Time,
) (*TestChannelResult, error) {
	defer func() {
		_ = stream.Close()
	}()

	// Accumulate stream chunks
	var accumulatedContent string
	expectedChoices := 0
	if expected, ok := stream.(interface{ ExpectedStreamChoices() int }); ok {
		expectedChoices = expected.ExpectedStreamChoices()
	}
	terminalTracker := NewStreamTerminalTracker(expectedChoices)
	terminalSeen := false

	for stream.Next() {
		select {
		case <-ctx.Done():
			return &TestChannelResult{
				Latency: time.Since(startTime).Seconds(),
				Success: false,
				Message: lo.ToPtr(accumulatedContent),
				Error:   lo.ToPtr(ctx.Err().Error()),
			}, nil
		default:
		}

		event := stream.Current()
		if event == nil {
			continue
		}
		if !terminalSeen && terminalTracker.Observe(event) {
			terminalSeen = true
		}

		// The stream may end with a "[DONE]" message which is not valid JSON.
		if string(event.Data) == "[DONE]" {
			continue
		}

		// Parse the stream event data
		var chunk llm.Response
		if err := json.Unmarshal(event.Data, &chunk); err != nil {
			log.Warn(ctx, "failed to unmarshal stream event data", log.Cause(err), log.ByteString("data", event.Data))
			continue
		}

		// Accumulate content from the first choice
		if len(chunk.Choices) > 0 && chunk.Choices[0].Delta != nil && chunk.Choices[0].Delta.Content.Content != nil {
			accumulatedContent += *chunk.Choices[0].Delta.Content.Content
		}
	}

	// Calculate latency after processing all stream events
	latency := time.Since(startTime).Seconds()

	if err := ctx.Err(); err != nil {
		return &TestChannelResult{
			Latency: latency,
			Success: false,
			Message: lo.ToPtr(accumulatedContent),
			Error:   lo.ToPtr(err.Error()),
		}, nil
	}

	if stream.Err() != nil {
		return &TestChannelResult{
			Latency: latency,
			Success: false,
			Message: lo.ToPtr(""),
			Error:   lo.ToPtr(stream.Err().Error()),
		}, nil
	}

	if accumulatedContent == "" {
		return &TestChannelResult{
			Latency: latency,
			Success: false,
			Message: lo.ToPtr(""),
			Error:   lo.ToPtr("No content in stream response"),
		}, nil
	}
	if !terminalSeen {
		return &TestChannelResult{
			Latency: latency,
			Success: false,
			Message: lo.ToPtr(accumulatedContent),
			Error:   lo.ToPtr("Stream ended without terminal event"),
		}, nil
	}
	if observer, ok := stream.(streams.DeliveryAcknowledger); ok {
		observer.AcknowledgeDelivery()
	}

	return &TestChannelResult{
		Latency: latency,
		Success: true,
		Message: lo.ToPtr(accumulatedContent),
		Error:   nil,
	}, nil
}

// TestAPIKeyResult represents the result of testing a single API key.
type TestAPIKeyResult struct {
	KeyPrefix string
	Success   bool
	Latency   float64
	Error     *string
	Disabled  bool
}

func testCredentialPrefix(ref string) string {
	if strings.HasPrefix(ref, "vertex-sa:") {
		return "vertex-sa:****" + ref[len(ref)-4:]
	}
	return xsecret.MaskAPIKey(ref)
}

// TestChannelAPIKeysResult represents the aggregated result of testing all API keys.
type TestChannelAPIKeysResult struct {
	ChannelID    objects.GUID
	Total        int
	SuccessCount int
	FailedCount  int
	Results      []*TestAPIKeyResult
}

// TestChannelAPIKeys tests all API keys for a specific channel individually.
func (processor *TestChannelOrchestrator) TestChannelAPIKeys(
	ctx context.Context,
	channelID objects.GUID,
	modelID *string,
	proxy *httpclient.ProxyConfig,
) (*TestChannelAPIKeysResult, error) {
	// Plugin channel tests are not supported yet; reject before reading credentials
	// or performing any upstream request or persistence work.
	if identity.IsPlugin(ctx) {
		return nil, xerrors.ForbiddenError("channel testing is not available to plugins")
	}

	ch, err := processor.channelService.GetChannelForCredentialTest(ctx, channelID.ID)
	if err != nil {
		return nil, err
	}

	allKeys := ch.Credentials.GetAllCredentialRefs()
	if len(allKeys) == 0 {
		return nil, fmt.Errorf("no API keys configured for channel")
	}

	// Build disabled set
	disabledSet := make(map[string]struct{}, len(ch.DisabledAPIKeys))
	for _, dk := range ch.DisabledAPIKeys {
		disabledSet[dk.Key] = struct{}{}
	}

	testModel := lo.FromPtr(modelID)
	if testModel == "" {
		testModel = ch.DefaultTestModel
	}

	useStream := ch.Policies.Stream == objects.CapabilityPolicyRequire
	apiFormat := channelTestAPIFormat(ch, testModel)
	responsesWebSocket := usesResponsesWebSocket(ch)
	systemPrompt, userPrompt, err := processor.systemService.ChannelTestPrompts(ctx)
	if err != nil {
		return nil, err
	}

	results := make([]*TestAPIKeyResult, len(allKeys))

	var (
		successCount int32
		failedCount  int32
	)

	group, groupCtx := errgroup.WithContext(ctx)
	group.SetLimit(min(testChannelAPIKeysMaxConcurrency, len(allKeys)))

	for i, key := range allKeys {
		index := i
		apiKey := key

		group.Go(func() error {
			select {
			case <-groupCtx.Done():
				errMsg := groupCtx.Err().Error()
				results[index] = &TestAPIKeyResult{
					KeyPrefix: testCredentialPrefix(apiKey),
					Success:   false,
					Error:     &errMsg,
				}

				atomic.AddInt32(&failedCount, 1)

				return nil
			default:
			}

			result := processor.testSingleKey(groupCtx, channelID, apiKey, testModel, useStream, responsesWebSocket, proxy, systemPrompt, userPrompt, apiFormat)
			_, isDisabled := disabledSet[apiKey]
			result.Disabled = isDisabled
			results[index] = result

			if result.Success {
				atomic.AddInt32(&successCount, 1)
				return nil
			}

			atomic.AddInt32(&failedCount, 1)

			return nil
		})
	}

	if err := group.Wait(); err != nil {
		return nil, err
	}

	return &TestChannelAPIKeysResult{
		ChannelID:    channelID,
		Total:        len(allKeys),
		SuccessCount: int(successCount),
		FailedCount:  int(failedCount),
		Results:      results,
	}, nil
}

// TestSingleAPIKey tests a single API key for a channel.
// It verifies that the provided key belongs to the channel before testing.
func (processor *TestChannelOrchestrator) TestSingleAPIKey(
	ctx context.Context,
	channelID objects.GUID,
	key string,
	modelID *string,
	proxy *httpclient.ProxyConfig,
) (*TestAPIKeyResult, error) {
	// Plugin channel tests are not supported yet; reject before reading credentials
	// or performing any upstream request or persistence work.
	if identity.IsPlugin(ctx) {
		return nil, xerrors.ForbiddenError("channel testing is not available to plugins")
	}

	ch, err := processor.channelService.GetChannelForCredentialTest(ctx, channelID.ID)
	if err != nil {
		return nil, err
	}

	// Verify the provided key is actually configured for this channel.
	channelKeys := ch.Credentials.GetAllCredentialRefs()
	if len(channelKeys) == 0 {
		return nil, fmt.Errorf("no API keys configured for channel")
	}

	keyBelongsToChannel := lo.Contains(channelKeys, key)
	if !keyBelongsToChannel {
		return nil, fmt.Errorf("the provided API key is not configured for this channel")
	}

	testModel := lo.FromPtr(modelID)
	if testModel == "" {
		testModel = ch.DefaultTestModel
	}

	useStream := ch.Policies.Stream == objects.CapabilityPolicyRequire
	apiFormat := channelTestAPIFormat(ch, testModel)
	responsesWebSocket := usesResponsesWebSocket(ch)
	systemPrompt, userPrompt, err := processor.systemService.ChannelTestPrompts(ctx)
	if err != nil {
		return nil, err
	}

	disabledSet := make(map[string]struct{}, len(ch.DisabledAPIKeys))
	for _, dk := range ch.DisabledAPIKeys {
		disabledSet[dk.Key] = struct{}{}
	}

	result := processor.testSingleKey(ctx, channelID, key, testModel, useStream, responsesWebSocket, proxy, systemPrompt, userPrompt, apiFormat)
	_, isDisabled := disabledSet[key]
	result.Disabled = isDisabled

	return result, nil
}

// testSingleKey tests a single API key by forcing the use of a specific key via SetAPIKey.
func (processor *TestChannelOrchestrator) testSingleKey(
	ctx context.Context,
	channelID objects.GUID,
	key string,
	testModel string,
	useStream bool,
	responsesWebSocket bool,
	proxy *httpclient.ProxyConfig,
	systemPrompt string,
	userPrompt string,
	apiFormat llm.APIFormat,
) *TestAPIKeyResult {
	keyPrefix := testCredentialPrefix(key)

	if apiFormat == llm.APIFormatQwenRealtimeWebSocket || apiFormat == llm.APIFormatOpenAIRealtimeWebSocket {
		ch, err := processor.channelService.GetChannelWithKey(ctx, channelID.ID, key)
		if err != nil {
			return &TestAPIKeyResult{KeyPrefix: keyPrefix, Error: lo.ToPtr("Realtime channel key is unavailable")}
		}
		result, err := processor.testRealtimeChannel(ctx, ch, testModel, proxy)
		if err != nil {
			return &TestAPIKeyResult{KeyPrefix: keyPrefix, Error: lo.ToPtr("Realtime key or endpoint test failed")}
		}
		return &TestAPIKeyResult{KeyPrefix: keyPrefix, Success: result.Success, Latency: result.Latency, Error: result.Error}
	}

	inbound, body, err := processor.buildChannelTestInput(ctx, testModel, useStream, systemPrompt, userPrompt, responsesWebSocket, apiFormat)
	if err != nil {
		return &TestAPIKeyResult{
			KeyPrefix: keyPrefix,
			Success:   false,
			Error:     lo.ToPtr(err.Error()),
		}
	}

	chatProcessor := &ChatCompletionOrchestrator{
		channelSelector: &SpecifiedChannelSelector{
			ChannelService: processor.channelService,
			ChannelID:      channelID,
			SelectedAPIKey: key,
		},
		RequestService:  processor.requestService,
		ChannelService:  processor.channelService,
		PromptProvider:  &stubPromptProvider{},
		PromptProtecter: processor.promptProtectionRuleService,
		PipelineFactory: pipeline.NewFactory(processor.httpClient),
		Middlewares: []pipeline.Middleware{
			stream.EnsureUsage(),
		},
		Inbound:                    inbound,
		SystemService:              processor.systemService,
		UsageLogService:            processor.usageLogService,
		proxy:                      proxy,
		ModelMapper:                processor.modelMapper,
		adaptiveLoadBalancer:       processor.loadBalancer,
		failoverLoadBalancer:       processor.loadBalancer,
		circuitBreakerLoadBalancer: processor.loadBalancer,
		channelLimiterManager:      processor.channelLimiterManager,
		modelCircuitBreaker:        processor.modelCircuitBreaker,
	}

	startTime := time.Now()

	rawResponse, err := chatProcessor.Process(ctx, &httpclient.Request{
		Headers: http.Header{
			"Content-Type": []string{"application/json"},
		},
		Body: body,
	})
	if err != nil {
		rawErr := inbound.TransformError(ctx, err)
		message := gjson.GetBytes(rawErr.Body, "error.message").String()

		return &TestAPIKeyResult{
			KeyPrefix: keyPrefix,
			Success:   false,
			Latency:   time.Since(startTime).Seconds(),
			Error:     new(message),
		}
	}

	// Handle streaming response
	if rawResponse.ChatCompletionStream != nil {
		streamResult, _ := processor.handleStreamResponse(ctx, rawResponse.ChatCompletionStream, startTime)

		return &TestAPIKeyResult{
			KeyPrefix: keyPrefix,
			Success:   streamResult.Success,
			Latency:   streamResult.Latency,
			Error:     streamResult.Error,
		}
	}
	if apiFormat == llm.APIFormatOpenAIDecisions {
		_, err := parseDecisionsTestResponse(rawResponse.ChatCompletion.Body)
		if err != nil {
			errMsg := err.Error()
			return &TestAPIKeyResult{
				KeyPrefix: keyPrefix,
				Success:   false,
				Latency:   time.Since(startTime).Seconds(),
				Error:     &errMsg,
			}
		}
		return &TestAPIKeyResult{
			KeyPrefix: keyPrefix,
			Success:   true,
			Latency:   time.Since(startTime).Seconds(),
		}
	}

	latency := time.Since(startTime).Seconds()

	// Handle non-streaming response
	_, err = channelTestResponseMessage(rawResponse.ChatCompletion.Body, apiFormat)
	if err != nil {
		errMsg := err.Error()

		return &TestAPIKeyResult{
			KeyPrefix: keyPrefix,
			Success:   false,
			Latency:   latency,
			Error:     &errMsg,
		}
	}

	return &TestAPIKeyResult{
		KeyPrefix: keyPrefix,
		Success:   true,
		Latency:   latency,
	}
}
