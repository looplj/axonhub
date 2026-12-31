package responses

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/coder/websocket/wsjson"
	"github.com/google/go-cmp/cmp"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xtest"
	"github.com/looplj/axonhub/llm/streams"
)

func TestOutboundTransformer_StreamTransformation_WithTestData(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name                 string
		inputStreamFile      string // OpenAI Responses API stream format
		expectedStreamFile   string // Expected LLM stream format
		expectedResponseFile string // Final LLM response format
	}{
		{
			name:                 "stream transformation with text and multiple tool calls",
			inputStreamFile:      "tool-2.stream.jsonl",
			expectedStreamFile:   "llm-tool-2.stream.jsonl",
			expectedResponseFile: "llm-tool-2.response.json",
		},
		{
			name:                 "stream transformation with encrypted reasoning",
			inputStreamFile:      "encrypted_content.stream.jsonl",
			expectedStreamFile:   "llm-encrypted_content.stream.jsonl",
			expectedResponseFile: "llm-encrypted_content.response.json",
		},
		{
			name:                 "stream transformation with custom tool call",
			inputStreamFile:      "custom_tool.stream.jsonl",
			expectedStreamFile:   "llm-custom_tool.stream.jsonl",
			expectedResponseFile: "llm-custom_tool.stream.response.json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			expectedEvents, err := xtest.LoadLlmResponses(t, tt.expectedStreamFile)
			require.NoError(t, err)

			// Load the input file (OpenAI Responses API format events)
			responsesAPIEvents, err := xtest.LoadStreamChunks(t, tt.inputStreamFile)
			require.NoError(t, err)

			// Transform the stream (OpenAI Responses API -> LLM format)
			transformedStream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(responsesAPIEvents))
			require.NoError(t, err)
			require.NoError(t, transformedStream.Err())

			// Collect all transformed events
			actualLLMResponses, err := streams.All(transformedStream)
			require.NoError(t, err)

			// Stream transformation may not be 1:1, so we verify key properties instead of exact count
			require.NotEmpty(t, actualLLMResponses, "Should have at least one response")

			// Verify the last event is DONE
			lastEvent := actualLLMResponses[len(actualLLMResponses)-1]
			require.Equal(t, llm.DoneResponse, lastEvent, "Last event should be DONE")

			// Verify non-DONE events have valid structure
			for _, resp := range actualLLMResponses {
				if resp != llm.DoneResponse {
					// Verify each response has the correct object type
					require.Contains(t, []string{"chat.completion", "chat.completion.chunk"}, resp.Object,
						"Response should be chat.completion or chat.completion.chunk")
				}
			}

			require.Len(t, actualLLMResponses, len(expectedEvents))

			// exclude the last DONE event
			for i, expectedEvent := range expectedEvents[:len(expectedEvents)-1] {
				if !xtest.Equal(expectedEvent, actualLLMResponses[i]) {
					t.Fatalf("event %d mismatch:\n%s", i, cmp.Diff(expectedEvent, actualLLMResponses[i]))
				}
			}

			// Verify the final response against expectedResponseFile
			if tt.expectedResponseFile != "" {
				// Find the last non-DONE response
				var lastResponse *llm.Response

				for i := len(actualLLMResponses) - 1; i >= 0; i-- {
					if actualLLMResponses[i] != llm.DoneResponse {
						lastResponse = actualLLMResponses[i]

						break
					}
				}

				require.NotNil(t, lastResponse, "Expected at least one non-DONE response")

				// Load expected final response from file
				var expectedFinalResponse llm.Response

				err := xtest.LoadTestData(t, tt.expectedResponseFile, &expectedFinalResponse)
				require.NoError(t, err)

				// Compare model and ID from the last response
				require.Equal(t, expectedFinalResponse.Model, lastResponse.Model,
					"Final response model should match")
				require.Equal(t, expectedFinalResponse.ID, lastResponse.ID,
					"Final response ID should match")
			}
		})
	}
}

func TestResponsesStream_PreservesResponseMetadata(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	metadata := []byte(`{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-1"}}`)
	created := []byte(`{"type":"response.created","response":{"id":"resp-1","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)
	completed := []byte(`{"type":"response.completed","response":{"id":"resp-1","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)

	llmStream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{
		{
			Type:    string(StreamEventTypeResponseMetadata),
			Data:    metadata,
			Headers: http.Header{"X-Codex-Turn-State": []string{"ts-1"}},
		},
		{Type: string(StreamEventTypeResponseCreated), Data: created},
		{Type: string(StreamEventTypeResponseCompleted), Data: completed},
	}))
	require.NoError(t, err)

	var responses []*llm.Response
	for llmStream.Next() {
		responses = append(responses, llmStream.Current())
	}
	require.NoError(t, llmStream.Err())

	var metadataResponse *llm.Response
	for _, response := range responses {
		if _, ok := rawResponseMetadataEvent(response.TransformerMetadata); ok {
			metadataResponse = response
			break
		}
	}
	require.NotNil(t, metadataResponse)

	downstream, err := NewInboundTransformer().TransformStream(t.Context(), streams.SliceStream(responses))
	require.NoError(t, err)
	var metadataEvent *httpclient.StreamEvent
	for downstream.Next() {
		event := downstream.Current()
		if event.Type == string(StreamEventTypeResponseMetadata) {
			metadataEvent = event
			break
		}
	}
	require.NoError(t, downstream.Err())
	require.NotNil(t, metadataEvent)
	require.JSONEq(t, string(metadata), string(metadataEvent.Data))
	require.Equal(t, "ts-1", metadataEvent.Headers.Get("X-Codex-Turn-State"))
}

func TestOutboundTransformer_TransformStream_IncompleteResponseDoesNotEmitDone(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name   string
		events []*httpclient.StreamEvent
	}{
		{name: "empty upstream stream"},
		{
			name: "with response ID",
			events: []*httpclient.StreamEvent{
				{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_incomplete","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
			},
		},
		{
			name: "with empty response ID",
			events: []*httpclient.StreamEvent{
				{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
			},
		},
		{
			name: "text delta without response ID",
			events: []*httpclient.StreamEvent{
				{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","item_id":"msg_partial","output_index":0,"content_index":0,"delta":"partial"}`)},
			},
		},
		{
			name: "reasoning delta without response ID",
			events: []*httpclient.StreamEvent{
				{Type: "response.reasoning_summary_text.delta", Data: []byte(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_partial","output_index":0,"summary_index":0,"delta":"partial"}`)},
			},
		},
		{
			name: "function call without response ID",
			events: []*httpclient.StreamEvent{
				{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_partial","type":"function_call","call_id":"call_partial","name":"write_file","arguments":""}}`)},
				{Type: "response.function_call_arguments.delta", Data: []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_partial","output_index":0,"delta":"{\"path\":\"/tmp/x\"}"}`)},
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(tt.events))
			require.NoError(t, err)

			var responses []*llm.Response
			for stream.Next() {
				responses = append(responses, stream.Current())
			}

			require.ErrorIs(t, stream.Err(), ErrStreamIncomplete)
			require.NotContains(t, responses, llm.DoneResponse)
		})
	}
}

func TestOutboundTransformer_TransformStream_ProviderDoneRequiresSemanticTerminal(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_done","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte("[DONE]")},
	}
	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.ErrorIs(t, err, ErrStreamIncomplete)
	require.Equal(t, 0, countDoneResponses(responses))
}

func TestOutboundTransformer_TransformStream_ProviderDoneBeforeSemanticTerminalPreservesLateSourceError(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	sourceErr := errors.New("late source failure after bare provider done")
	events := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_done","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte("[DONE]")},
	}
	source := &responsesErrorAfterStream{items: events, err: sourceErr}
	stream, err := trans.TransformStream(t.Context(), nil, source)
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.ErrorIs(t, err, sourceErr)
	require.Equal(t, 0, countDoneResponses(responses))
}

func TestOutboundTransformer_TransformStream_ProviderDoneAfterSemanticTerminal(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_done","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
		{Data: []byte("[DONE]")},
	}
	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)
	require.Equal(t, 1, countDoneResponses(responses))
}

func TestOutboundTransformer_TransformStream_DuplicateProviderDoneEmitsOnce(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_done","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
		{Data: []byte("[DONE]")},
		{Data: []byte("[DONE]")},
	}
	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)
	require.Equal(t, 1, countDoneResponses(responses))
}

func TestOutboundTransformer_TransformStream_SemanticTerminalWinsOverLateSourceError(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	sourceErr := errors.New("late source failure")
	events := []*httpclient.StreamEvent{
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_done","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
		{Data: []byte("[DONE]")},
		{Data: []byte("[DONE]")},
	}
	source := &responsesErrorAfterStream{items: events, err: sourceErr}
	stream, err := trans.TransformStream(t.Context(), nil, source)
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)
	require.Equal(t, 1, countDoneResponses(responses))
	require.Equal(t, 1, source.index, "Do not read the source after its semantic terminal")
}

type responsesErrorAfterStream struct {
	items   []*httpclient.StreamEvent
	index   int
	current *httpclient.StreamEvent
	err     error
}

func (s *responsesErrorAfterStream) Next() bool {
	if s.index >= len(s.items) {
		return false
	}
	s.current = s.items[s.index]
	s.index++
	return true
}

func (s *responsesErrorAfterStream) Current() *httpclient.StreamEvent { return s.current }
func (s *responsesErrorAfterStream) Err() error                       { return s.err }
func (s *responsesErrorAfterStream) Close() error                     { return nil }

func TestOutboundTransformer_TransformStream_DuplicateSemanticTerminalEmitsOnce(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_done","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_done","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}
	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)
	require.Equal(t, 1, countDoneResponses(responses))
	finishResponses := 0
	for _, response := range responses {
		if response != nil && len(response.Choices) > 0 && response.Choices[0].FinishReason != nil {
			finishResponses++
		}
	}
	require.Equal(t, 1, finishResponses)
}

func TestOutboundTransformer_TransformStream_SemanticTerminalSynthesizesOneDone(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_complete","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}
	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)
	require.Equal(t, 1, countDoneResponses(responses))
}

func countDoneResponses(responses []*llm.Response) int {
	count := 0
	for _, response := range responses {
		if response == llm.DoneResponse {
			count++
		}
	}
	return count
}

func TestOutboundTransformer_StreamTransformation_ErrorEvent(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	responsesAPIEvents, err := xtest.LoadStreamChunks(t, "error.response.stream.jsonl")
	require.NoError(t, err)

	transformedStream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(responsesAPIEvents))
	require.NoError(t, err)

	_, err = streams.All(transformedStream)
	require.Error(t, err)
	require.Contains(t, err.Error(), "Something went wrong")
}

func TestOutboundTransformer_TransformStream_UsesFinalEncryptedContentPerReasoningItem(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_reasoning_multi","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"gAAAA_added_1"}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_1","type":"reasoning","summary":[],"encrypted_content":"gAAAA_done_1"}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"rs_2","type":"reasoning","summary":[],"encrypted_content":"gAAAA_added_2"}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"rs_2","type":"reasoning","summary":[],"encrypted_content":"gAAAA_done_2"}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_reasoning_multi","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)

	var signatures []string
	var sourceIDs []string
	for _, resp := range responses {
		if resp == llm.DoneResponse || len(resp.Choices) == 0 || resp.Choices[0].Delta == nil {
			continue
		}
		if resp.Choices[0].Delta.ReasoningSignature == nil {
			continue
		}

		signatures = append(signatures, *resp.Choices[0].Delta.ReasoningSignature)
		metadata, ok := getResponsesReasoningItemMetadata(resp.TransformerMetadata)
		require.True(t, ok)
		require.True(t, metadata.Done)
		sourceIDs = append(sourceIDs, metadata.ID)
	}

	require.Equal(t, []string{"gAAAA_done_1", "gAAAA_done_2"}, signatures)
	require.Equal(t, []string{"rs_1", "rs_2"}, sourceIDs)
}

func TestOutboundTransformer_TransformStream_AssociatesReasoningSummaryWithItem(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_reasoning_summary","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_first","type":"reasoning","summary":[]}}`)},
		{Type: "response.reasoning_summary_text.delta", Data: []byte(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_first","output_index":0,"summary_index":0,"delta":"first"}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_first","type":"reasoning","summary":[],"encrypted_content":"gAAAA_FIRST_BLOB"}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"rs_second","type":"reasoning","summary":[]}}`)},
		{Type: "response.reasoning_summary_text.delta", Data: []byte(`{"type":"response.reasoning_summary_text.delta","item_id":"rs_second","output_index":1,"summary_index":0,"delta":"second"}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"rs_second","type":"reasoning","summary":[],"encrypted_content":"gAAAA_SECOND_BLOB"}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_reasoning_summary","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)

	var summaries []string
	var summaryItemIDs []string
	for _, response := range responses {
		if response == llm.DoneResponse || len(response.Choices) == 0 || response.Choices[0].Delta == nil || response.Choices[0].Delta.ReasoningContent == nil {
			continue
		}
		summaries = append(summaries, *response.Choices[0].Delta.ReasoningContent)
		metadata, ok := getResponsesReasoningItemMetadata(response.TransformerMetadata)
		require.True(t, ok)
		summaryItemIDs = append(summaryItemIDs, metadata.ID)
	}

	require.Equal(t, []string{"first", "second"}, summaries)
	require.Equal(t, []string{"rs_first", "rs_second"}, summaryItemIDs)
}

// TestOutboundTransformer_TransformStream_HandlesReasoningText verifies that
// official reasoning_text events become unified reasoning deltas without duplication.
func TestOutboundTransformer_TransformStream_HandlesReasoningText(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_reasoning_text","object":"response","created_at":1700000000,"model":"deepseek-v4-flash","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"rs_text","type":"reasoning","status":"in_progress","summary":[],"content":[]}}`)},
		{Type: "response.reasoning_text.delta", Data: []byte(`{"type":"response.reasoning_text.delta","item_id":"rs_text","output_index":0,"content_index":0,"delta":"first"}`)},
		{Type: "response.reasoning_text.delta", Data: []byte(`{"type":"response.reasoning_text.delta","item_id":"rs_text","output_index":0,"content_index":0,"delta":" second"}`)},
		{Type: "response.reasoning_text.done", Data: []byte(`{"type":"response.reasoning_text.done","item_id":"rs_text","output_index":0,"content_index":0,"text":"first second"}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_text","type":"reasoning","status":"completed","summary":[],"content":[{"type":"reasoning_text","text":"first second"}]}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_reasoning_text","object":"response","created_at":1700000000,"model":"deepseek-v4-flash","status":"completed","output":[]}}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)

	var deltas []string
	var itemIDs []string
	for _, response := range responses {
		if response == llm.DoneResponse || len(response.Choices) == 0 || response.Choices[0].Delta == nil || response.Choices[0].Delta.ReasoningContent == nil {
			continue
		}

		deltas = append(deltas, *response.Choices[0].Delta.ReasoningContent)
		metadata, ok := getResponsesReasoningItemMetadata(response.TransformerMetadata)
		require.True(t, ok)
		itemIDs = append(itemIDs, metadata.ID)
	}

	require.Equal(t, []string{"first", " second"}, deltas)
	require.Equal(t, []string{"rs_text", "rs_text"}, itemIDs)
}

func TestResponsesTransformer_StreamRoundTrip_PreservesCompactionSummary(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	upstreamEvents := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_compact_1","object":"response.compaction","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","status":"completed","content":[{"type":"input_text","text":"Preserve this fact."}],"role":"user"}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"cmp_1","type":"compaction_summary","encrypted_content":"encrypted-summary"}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_compact_1","object":"response.compaction","created_at":1700000000,"model":"gpt-5","status":"completed","output":[{"id":"msg_1","type":"message","status":"completed","content":[{"type":"input_text","text":"Preserve this fact."}],"role":"user"},{"id":"cmp_1","type":"compaction_summary","encrypted_content":"encrypted-summary"}],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}}}`)},
	}

	llmStream, err := outbound.TransformStream(t.Context(), nil, streams.SliceStream(upstreamEvents))
	require.NoError(t, err)

	llmResponses, err := streams.All(llmStream)
	require.NoError(t, err)

	var compactPart *llm.MessageContentPart
	for _, resp := range llmResponses {
		if resp == llm.DoneResponse || len(resp.Choices) == 0 || resp.Choices[0].Delta == nil {
			continue
		}
		for i := range resp.Choices[0].Delta.Content.MultipleContent {
			part := &resp.Choices[0].Delta.Content.MultipleContent[i]
			if part.Type == "compaction_summary" {
				compactPart = part
			}
		}
	}
	require.NotNil(t, compactPart)
	require.NotNil(t, compactPart.Compact)
	require.Equal(t, "cmp_1", compactPart.Compact.ID)
	require.Equal(t, "encrypted-summary", compactPart.Compact.EncryptedContent)

	inboundStream, err := NewInboundTransformer().TransformStream(t.Context(), streams.SliceStream(llmResponses))
	require.NoError(t, err)

	var compactDone *Item
	var completed *Response
	for inboundStream.Next() {
		var event StreamEvent
		require.NoError(t, json.Unmarshal(inboundStream.Current().Data, &event))
		if event.Type == StreamEventTypeOutputItemDone && event.Item != nil && event.Item.Type == "compaction_summary" {
			compactDone = event.Item
		}
		if event.Type == StreamEventTypeResponseCompleted {
			completed = event.Response
		}
	}
	require.NoError(t, inboundStream.Err())
	require.NotNil(t, compactDone)
	require.Equal(t, "cmp_1", compactDone.ID)
	require.Equal(t, "encrypted-summary", lo.FromPtr(compactDone.EncryptedContent))
	require.NotNil(t, completed)
	require.Equal(t, "resp_compact_1", completed.ID)
	require.Len(t, completed.Output, 1)
	require.Equal(t, "compaction_summary", completed.Output[0].Type)
	require.Equal(t, "encrypted-summary", lo.FromPtr(completed.Output[0].EncryptedContent))
}

func TestOutboundTransformer_TransformStream_ResponseCancelledCompletes(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_cancelled","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Type: "response.cancelled", Data: []byte(`{"type":"response.cancelled","response":{"id":"resp_cancelled","object":"response","created_at":1700000000,"model":"gpt-5","status":"canceled","output":[]}}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)
	require.Len(t, responses, 3)
	require.Equal(t, llm.DoneResponse, responses[2])
	require.Equal(t, "resp_cancelled", responses[1].ID)
	require.Equal(t, "gpt-5", responses[1].Model)
	require.Equal(t, int64(1700000000), responses[1].Created)
	require.NotEmpty(t, responses[1].Choices)
	require.NotNil(t, responses[1].Choices[0].FinishReason)
	require.Equal(t, "cancelled", *responses[1].Choices[0].FinishReason)
}

func TestOutboundTransformer_TransformStream_EmitsArgumentsProvidedOnlyInDone(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_done_arguments","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_done_arguments","type":"function_call","call_id":"call_done_arguments","name":"collaboration.spawn_agent","arguments":""}}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_done_arguments","output_index":0,"name":"collaboration.spawn_agent","arguments":"{\"task\":\"delegate this task\"}"}`)},
		{Data: []byte(`{"type":"response.completed","response":{"id":"resp_done_arguments","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)

	var arguments string
	for _, response := range responses {
		if response == llm.DoneResponse || len(response.Choices) == 0 || response.Choices[0].Delta == nil {
			continue
		}

		for _, toolCall := range response.Choices[0].Delta.ToolCalls {
			arguments += toolCall.Function.Arguments
		}
	}

	require.JSONEq(t, `{"task":"delegate this task"}`, arguments)
}

// Chat Completions clients such as the OpenAI SDK join every string field of a tool call delta, so the
// done event must not send the id and name again (#2648).
func TestOutboundTransformer_TransformStream_DoneDoesNotRepeatToolCallIdentity(t *testing.T) {
	tests := []struct {
		name           string
		addedName      string
		addedNamespace string
		deltas         []string
		doneName       string
		doneNamespace  string
		wantName       string
		wantNamespace  string
	}{
		{name: "arguments only in done", addedName: "get_weather", doneName: "get_weather", wantName: "get_weather"},
		{name: "remaining arguments in done", addedName: "get_weather", deltas: []string{`{\"city\":`}, doneName: "get_weather", wantName: "get_weather"},
		{name: "namespace only in done", addedName: "get_weather", doneName: "get_weather", doneNamespace: "weather_tools", wantName: "get_weather", wantNamespace: "weather_tools"},
		{name: "name only in done keeps namespace", addedNamespace: "collaboration", doneName: "spawn_agent", doneNamespace: "collaboration", wantName: "collaboration__spawn_agent", wantNamespace: "collaboration"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
			require.NoError(t, err)

			events := []*httpclient.StreamEvent{
				{Data: []byte(`{"type":"response.created","response":{"id":"resp_identity","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
				{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_identity","type":"function_call","call_id":"call_identity","name":"` + tt.addedName + `","namespace":"` + tt.addedNamespace + `","arguments":""}}`)},
			}
			for _, delta := range tt.deltas {
				events = append(events, &httpclient.StreamEvent{Data: []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_identity","output_index":0,"delta":"` + delta + `"}`)})
			}
			events = append(events,
				&httpclient.StreamEvent{Data: []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_identity","output_index":0,"name":"` + tt.doneName + `","namespace":"` + tt.doneNamespace + `","arguments":"{\"city\":\"Paris\"}"}`)},
				&httpclient.StreamEvent{Data: []byte(`{"type":"response.completed","response":{"id":"resp_identity","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
			)

			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
			require.NoError(t, err)

			responses, err := streams.All(stream)
			require.NoError(t, err)

			// Join string fields the way Chat Completions clients do. Namespace has no Chat
			// Completions field; the Responses inbound stream replaces it, so keep the last one.
			var id, toolType, name, namespace, arguments string
			for _, response := range responses {
				if response == llm.DoneResponse || len(response.Choices) == 0 || response.Choices[0].Delta == nil {
					continue
				}

				for _, toolCall := range response.Choices[0].Delta.ToolCalls {
					id += toolCall.ID
					toolType += toolCall.Type
					name += toolCall.Function.Name
					if toolCall.Function.Namespace != "" {
						namespace = toolCall.Function.Namespace
					}
					arguments += toolCall.Function.Arguments
				}
			}

			require.Equal(t, "call_identity", id)
			require.Equal(t, "function", toolType)
			require.Equal(t, tt.wantName, name)
			require.Equal(t, tt.wantNamespace, namespace)
			require.JSONEq(t, `{"city":"Paris"}`, arguments)
		})
	}
}

func TestOutboundTransformer_TransformStream_AcceptsEquivalentFinalArguments(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	forwardedArguments := `{"task":"delegate this task","priority":1}`
	finalArguments := `{
  "priority": 1,
  "task": "delegate this task"
}`
	events := []*httpclient.StreamEvent{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_equivalent_arguments","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_equivalent_arguments","type":"function_call","call_id":"call_equivalent_arguments","name":"spawn_agent","arguments":""}}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_equivalent_arguments","output_index":0,"delta":"{\"task\":\"delegate this task\",\"priority\":1}"}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_equivalent_arguments","output_index":0,"arguments":"{\n  \"priority\": 1,\n  \"task\": \"delegate this task\"\n}"}`)},
		{Data: []byte(`{"type":"response.completed","response":{"id":"resp_equivalent_arguments","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	responses, err := streams.All(stream)
	require.NoError(t, err)

	var arguments string
	for _, response := range responses {
		if response == llm.DoneResponse || len(response.Choices) == 0 || response.Choices[0].Delta == nil {
			continue
		}

		for _, toolCall := range response.Choices[0].Delta.ToolCalls {
			arguments += toolCall.Function.Arguments
		}
	}

	require.Equal(t, forwardedArguments, arguments)
	require.JSONEq(t, finalArguments, arguments)
}

func TestOutboundTransformer_TransformStream_RejectsDistinctLargeJSONNumbers(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_large_numbers","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_large_numbers","type":"function_call","call_id":"call_large_numbers","name":"spawn_agent","arguments":""}}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_large_numbers","output_index":0,"delta":"{\"value\":9007199254740992}"}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_large_numbers","output_index":0,"arguments":"{\"value\":9007199254740993}"}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	_, err = streams.All(stream)
	require.ErrorContains(t, err, `function call arguments mismatch for call_id "call_large_numbers"`)
}

func TestResponsesStream_RoundTrip_PreservesToolIdentityProvidedOnlyInDone(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	upstreamEvents := []*httpclient.StreamEvent{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_done_identity","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_done_identity","type":"function_call","call_id":"call_done_identity","arguments":""}}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_done_identity","output_index":0,"name":"spawn_agent","namespace":"collaboration","arguments":"{\"task\":\"delegate this task\"}"}`)},
		{Data: []byte(`{"type":"response.completed","response":{"id":"resp_done_identity","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}

	unifiedStream, err := outbound.TransformStream(t.Context(), nil, streams.SliceStream(upstreamEvents))
	require.NoError(t, err)

	clientStream, err := NewInboundTransformer().TransformStream(t.Context(), unifiedStream)
	require.NoError(t, err)

	clientEvents, err := streams.All(clientStream)
	require.NoError(t, err)

	var addedItem *Item
	var completedItem *Item
	var completedArguments *StreamEvent
	for _, clientEvent := range clientEvents {
		if string(clientEvent.Data) == "[DONE]" {
			continue
		}

		var event StreamEvent
		require.NoError(t, json.Unmarshal(clientEvent.Data, &event))
		if event.Type == StreamEventTypeOutputItemAdded && event.Item != nil && event.Item.Type == "function_call" {
			addedItem = event.Item
		}
		if event.Type == StreamEventTypeOutputItemDone && event.Item != nil && event.Item.Type == "function_call" {
			completedItem = event.Item
		}
		if event.Type == StreamEventTypeFunctionCallArgumentsDone {
			completedArguments = &event
		}
	}

	require.NotNil(t, addedItem)
	require.NotNil(t, completedItem)
	require.NotNil(t, completedArguments)
	require.Equal(t, "call_done_identity", completedArguments.CallID)
	require.Equal(t, "spawn_agent", completedArguments.Name)
	require.Equal(t, "collaboration", completedArguments.Namespace)
	require.JSONEq(t, `{"task":"delegate this task"}`, completedArguments.Arguments)
	require.Equal(t, "spawn_agent", addedItem.Name)
	require.Equal(t, "collaboration", addedItem.Namespace)
	require.Equal(t, "spawn_agent", completedItem.Name)
	require.Equal(t, "collaboration", completedItem.Namespace)
	require.JSONEq(t, `{"task":"delegate this task"}`, completedItem.Arguments)
}

func TestResponsesStream_RoundTrip_DefersFunctionCallUntilLateIdentityArrives(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	arguments := `{"task":"delegate this task"}`
	upstreamEvents := []*httpclient.StreamEvent{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_late_identity","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_late_identity","type":"function_call","call_id":"call_late_identity","arguments":""}}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.delta","item_id":"fc_late_identity","output_index":0,"delta":"{\"task\":\"delegate this task\"}"}`)},
		{Data: []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_late_identity","output_index":0,"name":"spawn_agent","namespace":"collaboration","arguments":"{\"task\":\"delegate this task\"}"}`)},
		{Data: []byte(`{"type":"response.completed","response":{"id":"resp_late_identity","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}

	unifiedStream, err := outbound.TransformStream(t.Context(), nil, streams.SliceStream(upstreamEvents))
	require.NoError(t, err)

	clientStream, err := NewInboundTransformer().TransformStream(t.Context(), unifiedStream)
	require.NoError(t, err)

	clientEvents, err := streams.All(clientStream)
	require.NoError(t, err)

	var addedItems []*Item
	var receivedArguments string
	for _, clientEvent := range clientEvents {
		if string(clientEvent.Data) == "[DONE]" {
			continue
		}

		var event StreamEvent
		require.NoError(t, json.Unmarshal(clientEvent.Data, &event))
		if event.Type == StreamEventTypeOutputItemAdded && event.Item != nil && event.Item.Type == "function_call" {
			addedItems = append(addedItems, event.Item)
		}
		if event.Type == StreamEventTypeFunctionCallArgumentsDelta {
			receivedArguments += event.Delta
		}
	}

	require.Len(t, addedItems, 1)
	require.Equal(t, "spawn_agent", addedItems[0].Name)
	require.Equal(t, "collaboration", addedItems[0].Namespace)
	require.JSONEq(t, arguments, receivedArguments)
}

func TestResponsesStream_RoundTrip_PreservesCustomToolInputProvidedOnlyInFinalEvents(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	input := "*** Begin Patch\n*** Add File: /tmp/probe.txt\n+hello\n*** End Patch\n"
	upstreamEvents := []*httpclient.StreamEvent{
		{Data: []byte(`{"type":"response.created","response":{"id":"resp_custom_done_input","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ct_custom_done_input","type":"custom_tool_call","call_id":"call_custom_done_input","name":"apply_patch","input":""}}`)},
		{Data: []byte(`{"type":"response.custom_tool_call_input.done","item_id":"ct_custom_done_input","output_index":0,"input":"*** Begin Patch\n*** Add File: /tmp/probe.txt\n+hello\n*** End Patch\n"}`)},
		{Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ct_custom_done_input","type":"custom_tool_call","status":"completed","call_id":"call_custom_done_input","name":"apply_patch","input":"*** Begin Patch\n*** Add File: /tmp/probe.txt\n+hello\n*** End Patch\n"}}`)},
		{Data: []byte(`{"type":"response.completed","response":{"id":"resp_custom_done_input","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
	}

	unifiedStream, err := outbound.TransformStream(t.Context(), nil, streams.SliceStream(upstreamEvents))
	require.NoError(t, err)

	clientStream, err := NewInboundTransformer().TransformStream(t.Context(), unifiedStream)
	require.NoError(t, err)

	clientEvents, err := streams.All(clientStream)
	require.NoError(t, err)

	var completedInput string
	for _, clientEvent := range clientEvents {
		if string(clientEvent.Data) == "[DONE]" {
			continue
		}

		var event StreamEvent
		require.NoError(t, json.Unmarshal(clientEvent.Data, &event))
		if event.Type == StreamEventTypeOutputItemDone && event.Item != nil && event.Item.Type == "custom_tool_call" {
			completedInput = lo.FromPtr(event.Item.Input)
		}
	}

	require.Equal(t, input, completedInput)
}

func TestOutboundTransformer_TransformStream_ReconcilesCustomToolFinalInput(t *testing.T) {
	tests := []struct {
		name     string
		events   []*httpclient.StreamEvent
		expected map[string]string
	}{
		{
			name: "custom tool input done is the only final input source",
			events: []*httpclient.StreamEvent{
				{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ct_input_done","type":"custom_tool_call","call_id":"call_input_done","name":"apply_patch","input":""}}`)},
				{Data: []byte(`{"type":"response.custom_tool_call_input.done","item_id":"ct_input_done","output_index":0,"input":"complete input"}`)},
			},
			expected: map[string]string{"call_input_done": "complete input"},
		},
		{
			name: "output item done is the only final input source",
			events: []*httpclient.StreamEvent{
				{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ct_item_done","type":"custom_tool_call","call_id":"call_item_done","name":"apply_patch","input":""}}`)},
				{Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ct_item_done","type":"custom_tool_call","status":"completed","call_id":"call_item_done","name":"apply_patch","input":"complete input"}}`)},
			},
			expected: map[string]string{"call_item_done": "complete input"},
		},
		{
			name: "final input adds only the suffix missing from deltas",
			events: []*httpclient.StreamEvent{
				{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ct_partial","type":"custom_tool_call","call_id":"call_partial","name":"apply_patch","input":""}}`)},
				{Data: []byte(`{"type":"response.custom_tool_call_input.delta","item_id":"ct_partial","output_index":0,"delta":"partial"}`)},
				{Data: []byte(`{"type":"response.custom_tool_call_input.done","item_id":"ct_partial","output_index":0,"input":"partial input"}`)},
				{Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ct_partial","type":"custom_tool_call","status":"completed","call_id":"call_partial","name":"apply_patch","input":"partial input"}}`)},
			},
			expected: map[string]string{"call_partial": "partial input"},
		},
		{
			name: "multiple calls keep their final inputs isolated",
			events: []*httpclient.StreamEvent{
				{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ct_first","type":"custom_tool_call","call_id":"call_first","name":"apply_patch","input":""}}`)},
				{Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"ct_second","type":"custom_tool_call","call_id":"call_second","name":"write_file","input":""}}`)},
				{Data: []byte(`{"type":"response.custom_tool_call_input.done","item_id":"ct_second","output_index":1,"input":"second input"}`)},
				{Data: []byte(`{"type":"response.custom_tool_call_input.done","item_id":"ct_first","output_index":0,"input":"first input"}`)},
			},
			expected: map[string]string{
				"call_first":  "first input",
				"call_second": "second input",
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
			require.NoError(t, err)

			tt.events = append(tt.events,
				&httpclient.StreamEvent{Data: []byte(`{"type":"response.completed","response":{"id":"resp_custom_final_input","object":"response","created_at":1700000000,"model":"gpt-5","status":"completed","output":[]}}`)},
			)
			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(tt.events))
			require.NoError(t, err)

			responses, err := streams.All(stream)
			require.NoError(t, err)

			actual := make(map[string]string)
			for _, response := range responses {
				if response == llm.DoneResponse || len(response.Choices) == 0 || response.Choices[0].Delta == nil {
					continue
				}
				for _, toolCall := range response.Choices[0].Delta.ToolCalls {
					if toolCall.ResponseCustomToolCall != nil && toolCall.ResponseCustomToolCall.Input != "" {
						actual[toolCall.ResponseCustomToolCall.CallID] += toolCall.ResponseCustomToolCall.Input
					}
				}
			}

			require.Equal(t, tt.expected, actual)
		})
	}
}

func TestOutboundTransformer_TransformStream_RejectsConflictingCustomToolFinalInput(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ct_conflict","type":"custom_tool_call","call_id":"call_conflict","name":"apply_patch","input":""}}`)},
		{Data: []byte(`{"type":"response.custom_tool_call_input.delta","item_id":"ct_conflict","output_index":0,"delta":"forwarded input"}`)},
		{Data: []byte(`{"type":"response.custom_tool_call_input.done","item_id":"ct_conflict","output_index":0,"input":"different input"}`)},
	}

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	_, err = streams.All(stream)
	require.ErrorContains(t, err, `custom tool call input mismatch for call_id "call_conflict"`)
}

func TestOutboundTransformer_TransformStream_PreservesFinalItemAnnotations(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type":"response.created",
				"response":{
					"id":"resp_stream_annotations",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-4o-search-preview",
					"status":"in_progress",
					"output":[]
				}
			}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{
				"type":"response.output_item.added",
				"output_index":0,
				"item":{
					"id":"msg_stream_annotations",
					"type":"message",
					"status":"in_progress",
					"role":"assistant"
				}
			}`),
		},
		{
			Type: "response.content_part.added",
			Data: []byte(`{
				"type":"response.content_part.added",
				"item_id":"msg_stream_annotations",
				"output_index":0,
				"content_index":0,
				"part":{
					"type":"output_text",
					"text":""
				}
			}`),
		},
		{
			Type: "response.output_text.delta",
			Data: []byte(`{
				"type":"response.output_text.delta",
				"item_id":"msg_stream_annotations",
				"output_index":0,
				"content_index":0,
				"delta":"Search result"
			}`),
		},
		{
			Type: "response.output_text.done",
			Data: []byte(`{
				"type":"response.output_text.done",
				"item_id":"msg_stream_annotations",
				"output_index":0,
				"content_index":0,
				"text":"Search result"
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type":"response.output_item.done",
				"output_index":0,
				"item":{
					"id":"msg_stream_annotations",
					"type":"message",
					"status":"completed",
					"role":"assistant",
					"content":[{
						"type":"output_text",
						"text":"Search result",
						"annotations":[{
							"type":"url_citation",
							"start_index":0,
							"end_index":6,
							"url_citation":{
								"url":"https://example.com/result",
								"title":"Example Result"
							}
						}]
					}]
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type":"response.completed",
				"response":{
					"id":"resp_stream_annotations",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-4o-search-preview",
					"status":"completed",
					"output":[]
				}
			}`),
		},
	}

	stream, err := trans.TransformStream(context.Background(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	actual, err := streams.All(stream)
	require.NoError(t, err)
	require.NotEmpty(t, actual)

	var found []llm.Annotation
	for _, resp := range actual {
		if resp == llm.DoneResponse {
			continue
		}
		for _, choice := range resp.Choices {
			if choice.Message != nil && len(choice.Message.Annotations) > 0 {
				found = choice.Message.Annotations
				break
			}
			if choice.Delta != nil && len(choice.Delta.Annotations) > 0 {
				found = choice.Delta.Annotations
				break
			}
		}
		if len(found) > 0 {
			break
		}
	}

	require.Len(t, found, 1)
	require.Equal(t, "url_citation", found[0].Type)
	require.NotNil(t, found[0].URLCitation)
	require.Equal(t, "https://example.com/result", found[0].URLCitation.URL)
	require.Equal(t, "Example Result", found[0].URLCitation.Title)
	require.NotNil(t, found[0].StartIndex)
	require.NotNil(t, found[0].EndIndex)
	require.EqualValues(t, 0, *found[0].StartIndex)
	require.EqualValues(t, 6, *found[0].EndIndex)
}

func TestOutboundTransformer_TransformStream_PreservesWebSearchMetadataOnAnnotationChunk(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type":"response.created",
				"response":{
					"id":"resp_stream_web_search_annotations",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-4o-search-preview",
					"status":"in_progress",
					"output":[]
				}
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type":"response.output_item.done",
				"output_index":0,
				"item":{
					"id":"ws_123",
					"type":"web_search_call",
					"status":"completed",
					"action":{
						"type":"search",
						"query":"latest ai news",
						"sources":[{"type":"url","url":"https://example.com/source","title":"Example Source"}]
					}
				}
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type":"response.output_item.done",
				"output_index":1,
				"item":{
					"id":"msg_stream_web_search_annotations",
					"type":"message",
					"status":"completed",
					"role":"assistant",
					"content":[{
						"type":"output_text",
						"text":"Search result",
						"annotations":[{
							"type":"url_citation",
							"url_citation":{
								"url":"https://example.com/result",
								"title":"Example Result"
							}
						}]
					}]
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type":"response.completed",
				"response":{
					"id":"resp_stream_web_search_annotations",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-4o-search-preview",
					"status":"completed",
					"output":[]
				}
			}`),
		},
	}

	stream, err := trans.TransformStream(context.Background(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	actual, err := streams.All(stream)
	require.NoError(t, err)
	require.NotEmpty(t, actual)

	var annotationChunk *llm.Response
	for _, resp := range actual {
		if resp == llm.DoneResponse {
			continue
		}
		for _, choice := range resp.Choices {
			if choice.Delta != nil && len(choice.Delta.Annotations) > 0 {
				annotationChunk = resp
				break
			}
		}
		if annotationChunk != nil {
			break
		}
	}

	require.NotNil(t, annotationChunk)
	require.NotNil(t, annotationChunk.TransformerMetadata)
	calls, ok := annotationChunk.TransformerMetadata[responsesWebSearchCallsTransformerMetadataKey]
	require.True(t, ok)
	require.NotNil(t, calls)
}

func TestOutboundTransformer_TransformStream_PreservesWebSearchMetadataWithoutAnnotations(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type":"response.created",
				"response":{
					"id":"resp_stream_web_search_no_annotations",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-4o-search-preview",
					"status":"in_progress",
					"output":[]
				}
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type":"response.output_item.done",
				"output_index":0,
				"item":{
					"id":"ws_456",
					"type":"web_search_call",
					"status":"completed",
					"action":{
						"type":"search",
						"query":"latest ai news",
						"sources":[{"type":"url","url":"https://example.com/source","title":"Example Source"}]
					}
				}
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type":"response.output_item.done",
				"output_index":1,
				"item":{
					"id":"msg_stream_web_search_no_annotations",
					"type":"message",
					"status":"completed",
					"role":"assistant",
					"content":[{
						"type":"output_text",
						"text":"Search result without inline citations"
					}]
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type":"response.completed",
				"response":{
					"id":"resp_stream_web_search_no_annotations",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-4o-search-preview",
					"status":"completed",
					"output":[]
				}
			}`),
		},
	}

	stream, err := trans.TransformStream(context.Background(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	actual, err := streams.All(stream)
	require.NoError(t, err)
	require.NotEmpty(t, actual)

	var metadataChunk *llm.Response
	for _, resp := range actual {
		if resp == llm.DoneResponse {
			continue
		}
		if resp.TransformerMetadata != nil {
			if _, ok := resp.TransformerMetadata[responsesWebSearchCallsTransformerMetadataKey]; ok {
				metadataChunk = resp
				break
			}
		}
	}

	require.NotNil(t, metadataChunk)
	calls, ok := metadataChunk.TransformerMetadata[responsesWebSearchCallsTransformerMetadataKey]
	require.True(t, ok)
	require.NotNil(t, calls)
}

func TestOutboundTransformer_TransformStream_PreservesPreviousResponseID(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	events := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type":"response.created",
				"response":{
					"id":"resp_stream_prev",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-5.4",
					"status":"in_progress",
					"previous_response_id":"resp_prev_123",
					"output":[]
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type":"response.completed",
				"response":{
					"id":"resp_stream_prev",
					"object":"response",
					"created_at":1700000000,
					"model":"gpt-5.4",
					"status":"completed",
					"previous_response_id":"resp_prev_123",
					"output":[],
					"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}
				}
			}`),
		},
	}

	stream, err := trans.TransformStream(context.Background(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	actual, err := streams.All(stream)
	require.NoError(t, err)
	require.Len(t, actual, 4)

	require.NotNil(t, actual[0].PreviousResponseID)
	require.Equal(t, "resp_prev_123", *actual[0].PreviousResponseID)

	require.NotNil(t, actual[1].PreviousResponseID)
	require.Equal(t, "resp_prev_123", *actual[1].PreviousResponseID)

	require.NotNil(t, actual[2].PreviousResponseID)
	require.Equal(t, "resp_prev_123", *actual[2].PreviousResponseID)
	require.Equal(t, llm.DoneResponse, actual[3])
}

// Compatible providers may report abnormal statuses in response.completed.
// The finish_reason must preserve those outcomes instead of defaulting to stop.
func TestOutboundTransformer_TransformStream_MapsCompletedStatusToFinishReason(t *testing.T) {
	tests := []struct {
		name             string
		status           string
		incompleteReason string
		expectedReason   string
		withToolCalls    bool
	}{
		{name: "incomplete maps to length", status: "incomplete", expectedReason: "length"},
		{name: "incomplete with content_filter reason maps to content_filter", status: "incomplete", incompleteReason: "content_filter", expectedReason: "content_filter"},
		{name: "failed maps to error", status: "failed", expectedReason: "error"},
		{name: "cancelled maps to cancelled", status: "cancelled", expectedReason: "cancelled"},
		{name: "canceled (US spelling) maps to cancelled", status: "canceled", expectedReason: "cancelled"},
		{name: "nil status falls back to stop", status: "", expectedReason: "stop"},
		{name: "completed falls back to stop", status: "completed", expectedReason: "stop"},
		{name: "completed with tool calls maps to tool_calls", status: "completed", expectedReason: "tool_calls", withToolCalls: true},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
			require.NoError(t, err)

			events := []*httpclient.StreamEvent{
				{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_status_map","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
			}
			if tt.withToolCalls {
				events = append(events,
					&httpclient.StreamEvent{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"fc_status_map","type":"function_call","call_id":"call_status_map","name":"get_weather","arguments":""}}`)},
					&httpclient.StreamEvent{Type: "response.function_call_arguments.done", Data: []byte(`{"type":"response.function_call_arguments.done","item_id":"fc_status_map","output_index":0,"name":"get_weather","arguments":"{}"}`)},
				)
			}

			// Build the response.completed payload. A nil status is expressed by
			// omitting the field entirely.
			completePayload := fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_status_map","object":"response","created_at":1700000000,"model":"gpt-5","status":%q,"output":[]}}`, tt.status)
			if tt.status == "" {
				completePayload = `{"type":"response.completed","response":{"id":"resp_status_map","object":"response","created_at":1700000000,"model":"gpt-5","output":[]}}`
			}
			if tt.incompleteReason != "" {
				completePayload = fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_status_map","object":"response","created_at":1700000000,"model":"gpt-5","status":"incomplete","incomplete_details":{"reason":%q},"output":[]}}`, tt.incompleteReason)
			}
			events = append(events, &httpclient.StreamEvent{
				Type: "response.completed",
				Data: []byte(completePayload),
			})

			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
			require.NoError(t, err)

			responses, err := streams.All(stream)
			require.NoError(t, err)

			var finishReasons []string
			for _, resp := range responses {
				if resp == llm.DoneResponse || len(resp.Choices) == 0 || resp.Choices[0].FinishReason == nil {
					continue
				}
				finishReasons = append(finishReasons, *resp.Choices[0].FinishReason)
			}

			require.Equal(t, []string{tt.expectedReason}, finishReasons)
		})
	}
}

func TestOutboundTransformer_TransformStream_MapsIncompleteReasonToFinishReason(t *testing.T) {
	for _, tt := range []struct {
		reason string
		finish string
	}{
		{"max_output_tokens", "length"},
		{"content_filter", "content_filter"},
		{"provider_limit", "length"},
	} {
		t.Run(tt.reason, func(t *testing.T) {
			trans, err := NewOutboundTransformer("https://example.test", "test-key")
			require.NoError(t, err)
			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{
				{Type: "response.incomplete", Data: []byte(fmt.Sprintf(
					`{"type":"response.incomplete","response":{"status":"incomplete","incomplete_details":{"reason":%q}}}`, tt.reason))},
			}))
			require.NoError(t, err)
			chunks, err := streams.All(stream)
			require.NoError(t, err)
			require.Len(t, chunks, 2)
			require.Len(t, chunks[0].Choices, 1)
			require.Equal(t, tt.finish, lo.FromPtr(chunks[0].Choices[0].FinishReason))
			require.Equal(t, llm.DoneResponse, chunks[1])
		})
	}
}

func TestOutboundTransformer_TransformStream_CreatedAtCompatibility(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	cases := []struct {
		name      string
		createdAt string
	}{
		{name: "integer created_at", createdAt: "1786360449"},
		{name: "float-encoded integral created_at", createdAt: "1786360449.0"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			events := []*httpclient.StreamEvent{
				{Type: "response.created", Data: []byte(fmt.Sprintf(`{"type":"response.created","response":{"id":"resp_parallel","object":"response","created_at":%s,"model":"parallel","status":"in_progress","output":[]}}`, tc.createdAt))},
				{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"今日长鑫科技"}`)},
				{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","item_id":"msg_1","output_index":0,"content_index":0,"delta":"的收盘价是多少。"}`)},
				{Type: "response.completed", Data: []byte(fmt.Sprintf(`{"type":"response.completed","response":{"id":"resp_parallel","object":"response","created_at":%s,"model":"parallel","status":"completed","output":[]}}`, tc.createdAt))},
			}

			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream(events))
			require.NoError(t, err)

			responses, err := streams.All(stream)
			require.NoError(t, err)
			require.GreaterOrEqual(t, len(responses), 4)

			// The response.created chunk carries the parsed unix timestamp.
			require.Equal(t, int64(1786360449), responses[0].Created)
			require.Equal(t, "resp_parallel", responses[0].ID)
			require.Equal(t, "parallel", responses[0].Model)

			// output_text.delta events must keep streaming past the float-encoded created_at.
			var streamedText strings.Builder
			for _, resp := range responses {
				if len(resp.Choices) > 0 && resp.Choices[0].Delta != nil && resp.Choices[0].Delta.Content.Content != nil {
					streamedText.WriteString(*resp.Choices[0].Delta.Content.Content)
				}
			}
			require.Equal(t, "今日长鑫科技的收盘价是多少。", streamedText.String())

			// response.completed emits finish_reason stop and preserves the timestamp.
			var last *llm.Response
			for i := len(responses) - 1; i >= 0; i-- {
				if responses[i] != llm.DoneResponse {
					last = responses[i]
					break
				}
			}
			require.NotNil(t, last)
			require.Len(t, last.Choices, 1)
			require.Equal(t, "stop", lo.FromPtr(last.Choices[0].FinishReason))
			require.Equal(t, int64(1786360449), last.Created)
		})
	}
}

func TestOutboundTransformer_TransformStream_PreservesOfficialWebSocketError(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name     string
		data     string
		wantType string
	}{
		{
			name:     "official nested error",
			wantType: "invalid_request_error",
			data: `{
				"type":"error",
				"status":400,
				"error":{
					"type":"invalid_request_error",
					"code":"invalid_value",
					"message":"invalid websocket request",
					"param":"input"
				}
			}`,
		},
		{
			name:     "partial nested error retains flattened fields",
			wantType: "invalid_request_error",
			data: `{
				"type":"error",
				"status":400,
				"code":"invalid_value",
				"message":"invalid websocket request",
				"param":"input",
				"error":{"type":"invalid_request_error"}
			}`,
		},
		{
			name:     "legacy flattened code supplies the type",
			wantType: "invalid_value",
			data: `{
				"type":"error",
				"status":400,
				"code":"invalid_value",
				"message":"invalid websocket request",
				"param":"input"
			}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{{
				Type: "error",
				Data: []byte(tt.data),
			}}))
			require.NoError(t, err)
			require.False(t, stream.Next())

			var responseErr *llm.ResponseError
			require.ErrorAs(t, stream.Err(), &responseErr)
			require.Equal(t, 400, responseErr.StatusCode)
			require.Equal(t, tt.wantType, responseErr.Detail.Type)
			require.Equal(t, "invalid_value", responseErr.Detail.Code)
			require.Equal(t, "invalid websocket request", responseErr.Detail.Message)
			require.Equal(t, "input", responseErr.Detail.Param)
		})
	}
}

func TestOutboundTransformer_TransformStream_ClassifiesUnclassifiedWebSocketError(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	tests := []struct {
		name         string
		data         string
		wantStatus   int
		wantMsg      string
		wantContains []string
	}{
		{
			name:       "missing status",
			data:       `{"type":"error","message":"upstream failed"}`,
			wantStatus: http.StatusBadGateway,
			wantMsg:    "upstream failed",
		},
		{
			name:       "string status is parsed",
			data:       `{"type":"error","status":"503","message":"overloaded"}`,
			wantStatus: http.StatusServiceUnavailable,
			wantMsg:    "overloaded",
		},
		{
			name:       "numeric code decodes leniently",
			data:       `{"type":"error","code":503,"message":"overloaded"}`,
			wantStatus: http.StatusBadGateway,
			wantMsg:    "overloaded",
		},
		{
			name:       "fractional status is not a usable status",
			data:       `{"type":"error","status":400.9,"message":"fractional"}`,
			wantStatus: http.StatusBadGateway,
			wantMsg:    "fractional",
		},
		{
			name:       "empty frame falls back to the raw frame",
			data:       `{"type":"error"}`,
			wantStatus: http.StatusBadGateway,
			wantMsg:    `websocket error event: {"type":"error"}`,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{{
				Type: "error",
				Data: []byte(tt.data),
			}}))
			require.NoError(t, err)
			require.False(t, stream.Next())

			var responseErr *llm.ResponseError
			require.ErrorAs(t, stream.Err(), &responseErr)
			require.Equal(t, tt.wantStatus, responseErr.StatusCode)
			require.True(t, httpclient.IsHTTPStatusCodeRetryable(responseErr.StatusCode))

			if tt.wantMsg != "" {
				require.Equal(t, tt.wantMsg, responseErr.Detail.Message)
			}

			for _, want := range tt.wantContains {
				require.Contains(t, responseErr.Detail.Message, want)
			}
		})
	}
}

func TestOutboundTransformer_TransformStream_MalformedWebSocketErrorFrame(t *testing.T) {
	tests := []struct {
		name         string
		data         string
		wantContains []string
	}{
		{
			name:         "malformed error frame keeps the decode error and raw frame",
			data:         `{"type":"error",`,
			wantContains: []string{"failed to decode error frame", `{"type":"error",`},
		},
		{
			name:         "malformed non-error frame keeps the generic decode error",
			data:         `{"type":"response.created",`,
			wantContains: []string{"failed to unmarshal responses api stream event"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				conn, err := websocket.Accept(w, r, nil)
				require.NoError(t, err)
				defer conn.CloseNow()

				var payload map[string]any
				require.NoError(t, wsjson.Read(r.Context(), conn, &payload))
				require.NoError(t, conn.Write(r.Context(), websocket.MessageText, []byte(tt.data)))
			}))
			defer server.Close()

			trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
			require.NoError(t, err)

			executor := NewWebSocketExecutor(nil)
			source, err := executor.DoStream(webSocketTestContext(), &httpclient.Request{
				Method: http.MethodPost,
				URL:    "http" + strings.TrimPrefix(server.URL, "http") + "/v1/responses",
				Auth:   &httpclient.AuthConfig{Type: httpclient.AuthTypeBearer, APIKey: "test-key"},
				Body:   []byte(`{"model":"gpt-5"}`),
			})
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, source.Close()) })
			t.Cleanup(func() { require.NoError(t, executor.Close()) })

			stream, err := trans.TransformStream(t.Context(), nil, source)
			require.NoError(t, err)
			t.Cleanup(func() { require.NoError(t, stream.Close()) })

			_, err = streams.All(stream)
			require.Error(t, err)

			var responseErr *llm.ResponseError
			if tt.name == "malformed error frame keeps the decode error and raw frame" {
				require.ErrorAs(t, err, &responseErr)
				require.Equal(t, http.StatusBadGateway, responseErr.StatusCode)
				require.True(t, httpclient.IsHTTPStatusCodeRetryable(responseErr.StatusCode))

				for _, want := range tt.wantContains {
					require.Contains(t, responseErr.Detail.Message, want)
				}
			} else {
				require.False(t, errors.As(err, &responseErr),
					"malformed non-error frame must keep the generic decode error, got: %v", err)
				for _, want := range tt.wantContains {
					require.Contains(t, err.Error(), want)
				}
			}
		})
	}
}

func TestResponsesOutboundStreamResponseFailedPreservesCode(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{{
		Type: "response.failed",
		Data: []byte(`{"type":"response.failed","response":{"id":"resp_failed","object":"response","created_at":1700000000,"model":"gpt-5","status":"failed","output":[],"error":{"type":"server_error","code":"server_is_overloaded","message":"server overloaded"}}}`),
	}}))
	require.NoError(t, err)

	_, err = streams.All(stream)
	var responseErr *llm.ResponseError
	require.ErrorAs(t, err, &responseErr)
	require.Equal(t, "server_is_overloaded", responseErr.Detail.Code)
	require.ErrorIs(t, err, llm.ErrEmptyResponse)
	require.EqualError(t, err, "error: server overloaded, code: server_is_overloaded, type: server_error")
	require.Equal(t, "error: server overloaded, code: server_is_overloaded, type: server_error", responseErr.Error())
}

func TestResponsesOutboundStreamResponseFailedUnrelatedCode(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{{
		Type: "response.failed",
		Data: []byte(`{"type":"response.failed","response":{"id":"resp_failed","object":"response","created_at":1700000000,"model":"gpt-5","status":"failed","output":[],"error":{"type":"server_error","code":"context_length_exceeded","message":"context too long"}}}`),
	}}))
	require.NoError(t, err)

	_, err = streams.All(stream)
	var responseErr *llm.ResponseError
	require.ErrorAs(t, err, &responseErr)
	require.Equal(t, "context_length_exceeded", responseErr.Detail.Code)
	require.Equal(t, "context too long", responseErr.Detail.Message)
	require.NotErrorIs(t, err, llm.ErrEmptyResponse)
}

func TestResponsesOutboundStreamResponseFailedMessageOnlyRemainsTerminal(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{{
		Type: "response.failed",
		Data: []byte(`{"type":"response.failed","response":{"id":"resp_failed","object":"response","created_at":1700000000,"model":"gpt-5","status":"failed","output":[],"error":{"message":"provider failed"}}}`),
	}}))
	require.NoError(t, err)

	chunks, err := streams.All(stream)
	require.NoError(t, err)
	require.NotEmpty(t, chunks)
	require.Len(t, chunks[0].Choices, 1)
	require.Equal(t, "error", lo.FromPtr(chunks[0].Choices[0].FinishReason))
	require.NotNil(t, chunks[0].Error)
	require.Equal(t, "provider failed", chunks[0].Error.Detail.Message)
	require.Empty(t, chunks[0].Error.Detail.Code)
	require.NotErrorIs(t, chunks[0].Error, llm.ErrEmptyResponse)

	details, ok := chunks[0].TransformerMetadata[responsesTerminalDetailsTransformerMetadataKey].(responsesTerminalDetails)
	require.True(t, ok)
	require.NotNil(t, details.Error)
	require.Equal(t, "provider failed", details.Error.Message)
	require.Empty(t, details.Error.Code)
}

func TestResponsesOutboundStreamErrorEventWithoutType(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	for _, tt := range []struct {
		name  string
		event *httpclient.StreamEvent
	}{
		{
			name: "sse error event without payload type",
			event: &httpclient.StreamEvent{
				Type: "error",
				Data: []byte(`{"error":{"type":"invalid_request_error","code":"bad_request","message":"bad request"}}`),
			},
		},
		{
			name: "top-level error without type or event name",
			event: &httpclient.StreamEvent{
				Data: []byte(`{"error":{"type":"invalid_request_error","code":"bad_request","message":"bad request"}}`),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{tt.event}))
			require.NoError(t, err)

			_, err = streams.All(stream)
			var responseErr *llm.ResponseError
			require.ErrorAs(t, err, &responseErr)
			require.Equal(t, http.StatusBadGateway, responseErr.StatusCode)
			require.Equal(t, "invalid_request_error", responseErr.Detail.Type)
			require.Equal(t, "bad_request", responseErr.Detail.Code)
			require.Equal(t, "bad request", responseErr.Detail.Message)
			require.NotErrorIs(t, err, llm.ErrEmptyResponse)
		})
	}
}

func TestResponsesOutboundStreamResponseFailedMalformed(t *testing.T) {
	trans, err := NewOutboundTransformer("https://api.openai.com", "test-api-key")
	require.NoError(t, err)

	stream, err := trans.TransformStream(t.Context(), nil, streams.SliceStream([]*httpclient.StreamEvent{
		{Type: "response.failed", Data: []byte(`{"type":"response.failed","response":{}}`)},
	}))
	require.NoError(t, err)

	events, err := streams.All(stream)
	require.NoError(t, err)
	require.NotEmpty(t, events)
}
