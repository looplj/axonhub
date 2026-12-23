package pipeline_test

import (
	"context"
	"errors"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	llmpipeline "github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	openairesponses "github.com/looplj/axonhub/llm/transformer/openai/responses"
)

type retryTestInbound struct{ transformer.Inbound }

func (*retryTestInbound) TransformRequest(context.Context, *httpclient.Request) (*llm.Request, error) {
	stream := true
	return &llm.Request{Stream: &stream}, nil
}
func (*retryTestInbound) TransformStream(_ context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	return streams.Map(stream, func(resp *llm.Response) *httpclient.StreamEvent {
		if resp == llm.DoneResponse || (resp != nil && resp.Object == "[DONE]") {
			return &httpclient.StreamEvent{Data: []byte("[DONE]")}
		}
		for _, choice := range resp.Choices {
			if choice.Delta == nil {
				continue
			}
			if choice.Delta.Content.Content != nil {
				return &httpclient.StreamEvent{Data: []byte(*choice.Delta.Content.Content)}
			}
			if choice.Delta.ReasoningContent != nil {
				return &httpclient.StreamEvent{Data: []byte(*choice.Delta.ReasoningContent)}
			}
			if len(choice.Delta.ToolCalls) > 0 {
				return &httpclient.StreamEvent{Data: []byte("tool")}
			}
		}
		if resp.ID != "" {
			return &httpclient.StreamEvent{Data: []byte(resp.ID)}
		}
		return &httpclient.StreamEvent{Data: []byte("metadata")}
	}), nil
}

type retryTestNonStreamInbound struct{ transformer.Inbound }

func (*retryTestNonStreamInbound) TransformRequest(context.Context, *httpclient.Request) (*llm.Request, error) {
	stream := false
	return &llm.Request{Stream: &stream}, nil
}
func (*retryTestNonStreamInbound) TransformResponse(context.Context, *llm.Response) (*httpclient.Response, error) {
	return &httpclient.Response{StatusCode: http.StatusOK}, nil
}

type retryTestOutbound struct {
	transformer.Outbound
	real         transformer.Outbound
	prepareCalls *int
	canRetry     func(error) bool
}

func (o *retryTestOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	return o.real.TransformRequest(ctx, req)
}
func (o *retryTestOutbound) TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return o.real.TransformStream(ctx, req, stream)
}
func (o *retryTestOutbound) TransformResponse(ctx context.Context, resp *httpclient.Response) (*llm.Response, error) {
	return o.real.TransformResponse(ctx, resp)
}
func (o *retryTestOutbound) CanRetry(err error) bool {
	if o.canRetry != nil {
		return o.canRetry(err)
	}

	return errors.Is(err, llm.ErrStreamIncomplete) || errors.Is(err, llm.ErrEmptyResponse)
}
func (o *retryTestOutbound) PrepareForRetry(context.Context) error {
	*o.prepareCalls++
	return nil
}

type retryTestExecutor struct {
	attempts  *int
	streams   [][]*httpclient.StreamEvent
	nonStream *httpclient.Response
}

func (e *retryTestExecutor) Do(context.Context, *httpclient.Request) (*httpclient.Response, error) {
	if e.nonStream != nil {
		if e.attempts != nil {
			*e.attempts++
		}

		return e.nonStream, nil
	}

	return nil, errors.New("unexpected non-stream request")
}
func (e *retryTestExecutor) DoStream(context.Context, *httpclient.Request) (streams.Stream[*httpclient.StreamEvent], error) {
	index := *e.attempts
	*e.attempts++
	return streams.SliceStream(e.streams[index]), nil
}

func TestResponsesIncompleteStreamRetriesBeforeCommit(t *testing.T) {
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	attempts, prepareCalls := 0, 0
	executor := &retryTestExecutor{
		attempts: &attempts,
		streams: [][]*httpclient.StreamEvent{
			{{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_first","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)}},
			{
				{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_second","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
				{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","item_id":"msg_second","output_index":0,"content_index":0,"delta":"ok"}`)},
				{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_second","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
			},
		},
	}
	outbound := &retryTestOutbound{real: realResponses, prepareCalls: &prepareCalls}
	p := llmpipeline.NewFactory(executor).Pipeline(&retryTestInbound{}, outbound, llmpipeline.WithRetry(0, 1, 0))

	res, err := p.Process(context.Background(), &httpclient.Request{})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	require.Equal(t, 1, prepareCalls)
	events, err := streams.All(res.EventStream)
	require.NoError(t, err)
	var payloads []string
	for _, event := range events {
		payloads = append(payloads, string(event.Data))
	}
	require.NotContains(t, payloads, "resp_first", "failed-attempt metadata must not leak")
	require.Equal(t, 1, countPayload(payloads, "ok"))
	require.Equal(t, 1, countPayload(payloads, "[DONE]"))
}

func TestResponsesIncompleteStreamRetriesAfterManyMetadataEvents(t *testing.T) {
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	firstAttempt := make([]*httpclient.StreamEvent, 0, 17)
	for i := 0; i < 17; i++ {
		firstAttempt = append(firstAttempt, &httpclient.StreamEvent{
			Type: "response.created",
			Data: []byte(`{"type":"response.created","response":{"id":"resp_first","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`),
		})
	}

	attempts, prepareCalls := 0, 0
	executor := &retryTestExecutor{
		attempts: &attempts,
		streams: [][]*httpclient.StreamEvent{
			firstAttempt,
			{
				{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_second","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
				{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","item_id":"msg_second","output_index":0,"content_index":0,"delta":"ok"}`)},
				{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_second","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
			},
		},
	}
	outbound := &retryTestOutbound{real: realResponses, prepareCalls: &prepareCalls}
	p := llmpipeline.NewFactory(executor).Pipeline(&retryTestInbound{}, outbound, llmpipeline.WithRetry(0, 1, 0))

	res, err := p.Process(context.Background(), &httpclient.Request{})
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	require.Equal(t, 1, prepareCalls)
	events, err := streams.All(res.EventStream)
	require.NoError(t, err)
	var payloads []string
	for _, event := range events {
		payloads = append(payloads, string(event.Data))
	}
	require.NotContains(t, payloads, "resp_first", "failed-attempt metadata must not leak")
	require.Equal(t, 1, countPayload(payloads, "ok"))
	require.Equal(t, 1, countPayload(payloads, "[DONE]"))
}

func countPayload(payloads []string, wanted string) int {
	count := 0
	for _, payload := range payloads {
		if payload == wanted {
			count++
		}
	}
	return count
}

func TestResponsesIncompleteStreamDoesNotRetryAfterMeaningfulOutput(t *testing.T) {
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name   string
		events []*httpclient.StreamEvent
	}{
		{name: "text", events: []*httpclient.StreamEvent{
			{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","item_id":"msg_partial","output_index":0,"content_index":0,"delta":"partial"}`)},
		}},
		{name: "reasoning", events: []*httpclient.StreamEvent{
			{Type: "response.reasoning_summary_text.delta", Data: []byte(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_partial","output_index":0,"summary_index":0,"delta":"partial reasoning"}`)},
		}},
		{name: "function call", events: []*httpclient.StreamEvent{
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_partial","type":"function_call","call_id":"call_partial","name":"write_file","arguments":""}}`)},
			{Type: "response.function_call_arguments.delta", Data: []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_partial","output_index":0,"delta":"{\"path\":\"/tmp/x\"}"}`)},
		}},
		{name: "custom tool call", events: []*httpclient.StreamEvent{
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ct_partial","type":"custom_tool_call","call_id":"custom_partial","name":"shell","input":""}}`)},
			{Type: "response.custom_tool_call_input.delta", Data: []byte(`{"type":"response.custom_tool_call_input.delta","item_id":"ct_partial","output_index":0,"delta":"pwd"}`)},
		}},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempts, prepareCalls := 0, 0
			executor := &retryTestExecutor{attempts: &attempts, streams: [][]*httpclient.StreamEvent{tt.events}}
			outbound := &retryTestOutbound{real: realResponses, prepareCalls: &prepareCalls}
			p := llmpipeline.NewFactory(executor).Pipeline(&retryTestInbound{}, outbound, llmpipeline.WithRetry(0, 1, 0))

			res, err := p.Process(context.Background(), &httpclient.Request{})
			require.NoError(t, err)
			require.Equal(t, 1, attempts)
			require.Equal(t, 0, prepareCalls)
			events, streamErr := streams.All(res.EventStream)
			require.ErrorIs(t, streamErr, llm.ErrStreamIncomplete)
			require.NotEmpty(t, events)
		})
	}
}

func TestPipelineResponsesFailedCodeRetry(t *testing.T) {
	// Given
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)
	attempts, prepareCalls := 0, 0
	executor := &retryTestExecutor{
		attempts: &attempts,
		streams: [][]*httpclient.StreamEvent{
			{{Type: "response.failed", Data: []byte(`{"type":"response.failed","response":{"error":{"type":"server_error","code":"server_is_overloaded","message":"server overloaded"}}}`)}},
			{
				{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","delta":"ok"}`)},
				{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"status":"completed"}}`)},
			},
		},
	}
	outbound := &retryTestOutbound{
		real:         realResponses,
		prepareCalls: &prepareCalls,
		canRetry: func(err error) bool {
			var responseErr *llm.ResponseError
			return errors.As(err, &responseErr) && responseErr.Detail.Code == "server_is_overloaded"
		},
	}
	p := llmpipeline.NewFactory(executor).Pipeline(&retryTestInbound{}, outbound, llmpipeline.WithRetry(0, 1, 0))

	// When
	res, err := p.Process(context.Background(), &httpclient.Request{})

	// Then
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	require.Equal(t, 1, prepareCalls)
	events, err := streams.All(res.EventStream)
	require.NoError(t, err)
	var payloads []string
	for _, event := range events {
		payloads = append(payloads, string(event.Data))
	}
	require.Equal(t, 1, countPayload(payloads, "ok"))
}

func TestPipelineResponsesFailedPreservesEmptyResponseRetry(t *testing.T) {
	// Given
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)
	attempts, prepareCalls := 0, 0
	emptyResponseMatched := false
	executor := &retryTestExecutor{
		attempts: &attempts,
		streams: [][]*httpclient.StreamEvent{
			{{Type: "response.failed", Data: []byte(`{"type":"response.failed","response":{"error":{"type":"server_error","code":"unrelated_code","message":"provider failed"}}}`)}},
			{
				{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","delta":"ok"}`)},
				{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"status":"completed"}}`)},
			},
		},
	}
	outbound := &retryTestOutbound{
		real:         realResponses,
		prepareCalls: &prepareCalls,
		canRetry: func(err error) bool {
			emptyResponseMatched = errors.Is(err, llm.ErrEmptyResponse)
			return emptyResponseMatched
		},
	}
	p := llmpipeline.NewFactory(executor).Pipeline(&retryTestInbound{}, outbound, llmpipeline.WithRetry(0, 1, 0))

	// When
	res, err := p.Process(context.Background(), &httpclient.Request{})

	// Then
	require.NoError(t, err)
	require.Equal(t, 2, attempts)
	require.Equal(t, 1, prepareCalls)
	require.True(t, emptyResponseMatched)
	events, err := streams.All(res.EventStream)
	require.NoError(t, err)
	require.NotEmpty(t, events)
}

func TestPipelineResponsesDeltaThenFailedNoRetry(t *testing.T) {
	// Given
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)
	attempts, prepareCalls := 0, 0
	executor := &retryTestExecutor{
		attempts: &attempts,
		streams: [][]*httpclient.StreamEvent{{
			{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","delta":"partial"}`)},
			{Type: "response.failed", Data: []byte(`{"type":"response.failed","response":{"error":{"type":"server_error","code":"server_is_overloaded","message":"server overloaded"}}}`)},
		}},
	}
	outbound := &retryTestOutbound{real: realResponses, prepareCalls: &prepareCalls}
	p := llmpipeline.NewFactory(executor).Pipeline(&retryTestInbound{}, outbound, llmpipeline.WithRetry(0, 1, 0))

	// When
	res, err := p.Process(context.Background(), &httpclient.Request{})
	require.NoError(t, err)
	events, streamErr := streams.All(res.EventStream)

	// Then
	require.NoError(t, streamErr)
	require.Equal(t, 1, attempts)
	require.Equal(t, 0, prepareCalls)
	var payloads []string
	for _, event := range events {
		payloads = append(payloads, string(event.Data))
	}
	require.Equal(t, 1, countPayload(payloads, "partial"))
}

func TestPipelineResponsesFailedWithoutCodeNotEmptyResponse(t *testing.T) {
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name  string
		event *httpclient.StreamEvent
	}{
		{
			name: "response.failed message only",
			event: &httpclient.StreamEvent{
				Type: "response.failed",
				Data: []byte(`{"type":"response.failed","response":{"id":"resp_failed","object":"response","created_at":1700000000,"model":"gpt-5","status":"failed","output":[],"error":{"message":"provider failed"}}}`),
			},
		},
		{
			name: "response.completed with failed status and message-only error",
			event: &httpclient.StreamEvent{
				Type: "response.completed",
				Data: []byte(`{"type":"response.completed","response":{"id":"resp_failed","object":"response","created_at":1700000000,"model":"gpt-5","status":"failed","output":[],"error":{"message":"provider failed"}}}`),
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			attempts, prepareCalls := 0, 0
			executor := &retryTestExecutor{
				attempts: &attempts,
				streams:  [][]*httpclient.StreamEvent{{tt.event}},
			}
			outbound := &retryTestOutbound{real: realResponses, prepareCalls: &prepareCalls}
			p := llmpipeline.NewFactory(executor).Pipeline(&retryTestInbound{}, outbound,
				llmpipeline.WithRetry(0, 0, 0),
				llmpipeline.WithEmptyResponseDetection(),
			)

			res, err := p.Process(context.Background(), &httpclient.Request{})
			require.NoError(t, err)
			require.Equal(t, 1, attempts)
			require.Equal(t, 0, prepareCalls)

			events, streamErr := streams.All(res.EventStream)
			require.NoError(t, streamErr)
			require.NotEmpty(t, events)
		})
	}
}

func TestPipelineResponsesNonStreamFailedErrorNotEmptyResponse(t *testing.T) {
	realResponses, err := openairesponses.NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	attempts, prepareCalls := 0, 0
	executor := &retryTestExecutor{
		attempts: &attempts,
		nonStream: &httpclient.Response{
			StatusCode: http.StatusOK,
			Body:       []byte(`{"object":"response","status":"failed","error":{"message":"provider failed"}}`),
		},
	}
	outbound := &retryTestOutbound{real: realResponses, prepareCalls: &prepareCalls}
	p := llmpipeline.NewFactory(executor).Pipeline(&retryTestNonStreamInbound{}, outbound,
		llmpipeline.WithRetry(0, 0, 0),
		llmpipeline.WithEmptyResponseDetection(),
	)

	res, err := p.Process(context.Background(), &httpclient.Request{})
	require.Nil(t, res)
	require.Error(t, err)
	require.NotErrorIs(t, err, llmpipeline.ErrEmptyResponse)

	var responseErr *llm.ResponseError
	require.ErrorAs(t, err, &responseErr)
	require.Equal(t, http.StatusBadGateway, responseErr.StatusCode)
	require.Equal(t, "provider failed", responseErr.Detail.Message)
	require.Equal(t, 1, attempts)
	require.Equal(t, 0, prepareCalls)
}
