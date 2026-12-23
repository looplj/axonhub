// 职责: 验证 OpenAI Responses 流式转换器与聚合器对 OpenResponses 推理事件及结构化 error.param 的兼容性。
// 关联文件:
//   llm/transformer/openai/responses/stream_event.go
//   llm/transformer/openai/responses/outbound_stream.go
//   llm/transformer/openai/responses/aggregator.go
//   llm/transformer/openai/responses/outbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package responses

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

func TestOutboundStreamAndAggregator_OpenResponsesReasoningEvents(t *testing.T) {
	rawEvents := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_vercel_1","object":"response","created_at":1700000000,"status":"in_progress","model":"zai/glm-5.3","output":[]}}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[]}}`),
		},
		{
			Type: "response.reasoning.delta",
			Data: []byte(`{"type":"response.reasoning.delta","sequence_number":2,"item_id":"rs_1","output_index":0,"content_index":0,"delta":"First thought. "}`),
		},
		{
			Type: "response.reasoning.delta",
			Data: []byte(`{"type":"response.reasoning.delta","sequence_number":3,"item_id":"rs_1","output_index":0,"content_index":0,"delta":"Second thought."}`),
		},
		{
			Type: "response.reasoning.done",
			Data: []byte(`{"type":"response.reasoning.done","sequence_number":4,"item_id":"rs_1","output_index":0,"content_index":0,"text":"First thought. Second thought."}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{"type":"response.output_item.added","sequence_number":5,"output_index":1,"item":{"id":"msg_1","type":"message","status":"in_progress","role":"assistant","content":[]}}`),
		},
		{
			Type: "response.content_part.added",
			Data: []byte(`{"type":"response.content_part.added","sequence_number":6,"item_id":"msg_1","output_index":1,"content_index":0,"part":{"type":"output_text","text":""}}`),
		},
		{
			Type: "response.output_text.delta",
			Data: []byte(`{"type":"response.output_text.delta","sequence_number":7,"item_id":"msg_1","output_index":1,"content_index":0,"delta":"Final answer."}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{"type":"response.completed","sequence_number":8,"response":{"id":"resp_vercel_1","object":"response","created_at":1700000000,"status":"completed","model":"zai/glm-5.3","output":[],"usage":{"input_tokens":12,"output_tokens":18,"total_tokens":30}}}`),
		},
	}

	outbound, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)

	stream, err := outbound.TransformStream(context.Background(), nil, streams.SliceStream(rawEvents))
	require.NoError(t, err)

	var gotReasoning string
	var gotText string
	for stream.Next() {
		chunk := stream.Current()
		if chunk == nil || chunk == llm.DoneResponse {
			continue
		}
		for _, choice := range chunk.Choices {
			if choice.Delta == nil {
				continue
			}
			if choice.Delta.ReasoningContent != nil {
				gotReasoning += *choice.Delta.ReasoningContent
			}
			if choice.Delta.Content.Content != nil {
				gotText += *choice.Delta.Content.Content
			}
		}
	}
	require.NoError(t, stream.Err())
	require.Equal(t, "First thought. Second thought.", gotReasoning)
	require.Equal(t, "Final answer.", gotText)

	aggBody, meta, err := AggregateStreamChunks(context.Background(), rawEvents)
	require.NoError(t, err)
	require.True(t, meta.Completed)
	require.Equal(t, "resp_vercel_1", meta.ID)

	var aggregated Response
	require.NoError(t, json.Unmarshal(aggBody, &aggregated))
	require.Len(t, aggregated.Output, 2)
	require.Equal(t, "reasoning", aggregated.Output[0].Type)
	require.NotNil(t, aggregated.Output[0].Content)
	require.Len(t, aggregated.Output[0].Content.Items, 1)
	require.NotNil(t, aggregated.Output[0].Content.Items[0].Text)
	require.Equal(t, "First thought. Second thought.", *aggregated.Output[0].Content.Items[0].Text)
}

func TestOutboundTransformer_TransformError_StructuredParam(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)

	respErr := outbound.TransformError(context.Background(), &httpclient.Error{
		StatusCode: http.StatusBadRequest,
		Body:       []byte(`{"error":{"message":"Provider rejected parameters","type":"invalid_request_error","param":{"error":"unsupported field"},"code":"invalid_request_error"},"errors":[]}`),
	})
	require.Equal(t, http.StatusBadRequest, respErr.StatusCode)
	require.Equal(t, "Provider rejected parameters", respErr.Detail.Message)
	require.Equal(t, "invalid_request_error", respErr.Detail.Type)
	require.Equal(t, "invalid_request_error", respErr.Detail.Code)
	require.JSONEq(t, `{"error":"unsupported field"}`, respErr.Detail.Param)
}

func TestOutboundStreamAndAggregator_ReasoningDoneWithoutDelta(t *testing.T) {
	rawEvents := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_done_only","object":"response","created_at":1700000000,"status":"in_progress","model":"zai/glm-5.3","output":[]}}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_done","type":"reasoning","summary":[]}}`),
		},
		{
			Type: "response.reasoning.done",
			Data: []byte(`{"type":"response.reasoning.done","sequence_number":2,"item_id":"rs_done","output_index":0,"content_index":0,"text":"done-only reasoning"}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_done_only","object":"response","created_at":1700000000,"status":"completed","model":"zai/glm-5.3","output":[]}}`),
		},
	}

	outbound, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)

	stream, err := outbound.TransformStream(context.Background(), nil, streams.SliceStream(rawEvents))
	require.NoError(t, err)

	var streamedReasoning string
	for stream.Next() {
		chunk := stream.Current()
		if chunk == nil || chunk == llm.DoneResponse {
			continue
		}
		for _, choice := range chunk.Choices {
			if choice.Delta != nil && choice.Delta.ReasoningContent != nil {
				streamedReasoning += *choice.Delta.ReasoningContent
			}
		}
	}
	require.NoError(t, stream.Err())
	require.Equal(t, "done-only reasoning", streamedReasoning)

	aggBody, meta, err := AggregateStreamChunks(context.Background(), rawEvents)
	require.NoError(t, err)
	require.True(t, meta.Completed)

	var aggregated Response
	require.NoError(t, json.Unmarshal(aggBody, &aggregated))
	require.Len(t, aggregated.Output, 1)
	require.NotNil(t, aggregated.Output[0].Content)
	require.Len(t, aggregated.Output[0].Content.Items, 1)
	require.NotNil(t, aggregated.Output[0].Content.Items[0].Text)
	require.Equal(t, "done-only reasoning", *aggregated.Output[0].Content.Items[0].Text)
}

func BenchmarkOutboundStream_LongReasoningDeltas(b *testing.B) {
	for _, numDeltas := range []int{1000, 10000} {
		b.Run(fmt.Sprintf("deltas_%d", numDeltas), func(b *testing.B) {
			events := make([]*httpclient.StreamEvent, 0, numDeltas+4)
			events = append(events,
				&httpclient.StreamEvent{
					Type: "response.created",
					Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_bench","object":"response","created_at":1700000000,"status":"in_progress","model":"zai/glm-5.3","output":[]}}`),
				},
				&httpclient.StreamEvent{
					Type: "response.output_item.added",
					Data: []byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_bench","type":"reasoning","summary":[]}}`),
				},
			)
			const chunk = "0123456789"
			deltaPayload := []byte(`{"type":"response.reasoning.delta","sequence_number":2,"item_id":"rs_bench","output_index":0,"content_index":0,"delta":"0123456789"}`)
			for range numDeltas {
				events = append(events, &httpclient.StreamEvent{
					Type: "response.reasoning.delta",
					Data: deltaPayload,
				})
			}
			fullText := strings.Repeat(chunk, numDeltas)
			donePayload := []byte(fmt.Sprintf(`{"type":"response.reasoning.done","sequence_number":3,"item_id":"rs_bench","output_index":0,"content_index":0,"text":%q}`, fullText))
			events = append(events,
				&httpclient.StreamEvent{
					Type: "response.reasoning.done",
					Data: donePayload,
				},
				&httpclient.StreamEvent{
					Type: "response.completed",
					Data: []byte(`{"type":"response.completed","sequence_number":4,"response":{"id":"resp_bench","object":"response","created_at":1700000000,"status":"completed","model":"zai/glm-5.3","output":[]}}`),
				},
			)

			outbound, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
			if err != nil {
				b.Fatal(err)
			}

			b.ReportAllocs()
			b.ResetTimer()
			for range b.N {
				stream, err := outbound.TransformStream(context.Background(), nil, streams.SliceStream(events))
				if err != nil {
					b.Fatal(err)
				}
				for stream.Next() {
				}
				if err := stream.Err(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

func TestOutboundTransformer_TransformResponse_OpenResponsesReasoningPart(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)

	resp, err := outbound.TransformResponse(context.Background(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Body: []byte(`{
			"id": "resp_nonstream_1",
			"object": "response",
			"model": "zai/glm-5.3-flash",
			"status": "completed",
			"output": [
				{
					"type": "reasoning",
					"id": "rs_1",
					"content": [{"type": "reasoning", "text": "OpenResponses non-stream thought."}]
				},
				{
					"type": "message",
					"id": "msg_1",
					"role": "assistant",
					"content": [{"type": "output_text", "text": "Hello!"}]
				}
			]
		}`),
	})
	require.NoError(t, err)
	require.Len(t, resp.Choices, 1)
	require.NotNil(t, resp.Choices[0].Message.ReasoningContent)
	require.Equal(t, "OpenResponses non-stream thought.", *resp.Choices[0].Message.ReasoningContent)
}

func TestOutboundStreamAndAggregator_UnencryptedReasoningWithoutItemID(t *testing.T) {
	rawEvents := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_unenc","object":"response","created_at":1700000000,"status":"in_progress","model":"zai/glm-5.3","output":[]}}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_unenc_1","type":"reasoning","summary":[]}}`),
		},
		{
			Type: "response.reasoning_text.delta",
			Data: []byte(`{"type":"response.reasoning_text.delta","sequence_number":2,"output_index":0,"content_index":0,"delta":"Step 1. "}`),
		},
		{
			Type: "response.reasoning_text.done",
			Data: []byte(`{"type":"response.reasoning_text.done","sequence_number":3,"output_index":0,"content_index":0,"text":"Step 1. Step 2."}`),
		},
		{
			Type: "response.reasoning_summary_text.done",
			Data: []byte(`{"type":"response.reasoning_summary_text.done","sequence_number":4,"output_index":0,"summary_index":0,"text":"Summary."}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{"type":"response.completed","sequence_number":5,"response":{"id":"resp_unenc","object":"response","created_at":1700000000,"status":"completed","model":"zai/glm-5.3","output":[]}}`),
		},
	}

	outbound, err := NewOutboundTransformer("https://ai-gateway.vercel.sh/v1", "test-key")
	require.NoError(t, err)

	stream, err := outbound.TransformStream(context.Background(), nil, streams.SliceStream(rawEvents))
	require.NoError(t, err)

	var (
		gotReasoning string
		gotItemIDs   []string
	)
	for stream.Next() {
		chunk := stream.Current()
		if chunk == nil || chunk == llm.DoneResponse {
			continue
		}
		for _, choice := range chunk.Choices {
			if choice.Delta != nil && choice.Delta.ReasoningContent != nil {
				gotReasoning += *choice.Delta.ReasoningContent
				gotItemIDs = append(gotItemIDs, choice.Delta.ID)
			}
		}
	}
	require.NoError(t, stream.Err())
	require.Equal(t, "Step 1. Step 2.Summary.", gotReasoning)
	require.Equal(t, []string{"rs_unenc_1", "rs_unenc_1", "rs_unenc_1"}, gotItemIDs)
}
