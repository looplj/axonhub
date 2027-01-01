package responses

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xtest"
	"github.com/looplj/axonhub/llm/streams"
)

func TestClassifyStreamError_UpstreamEOF(t *testing.T) {
	tests := []struct {
		name string
		err  error
	}{
		{name: "EOF", err: io.EOF},
		{name: "unexpected EOF", err: io.ErrUnexpectedEOF},
		{name: "wrapped unexpected EOF", err: fmt.Errorf("read body: %w", io.ErrUnexpectedEOF)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			code, message := classifyStreamError(tt.err)

			require.Equal(t, "upstream_eof", code)
			require.Equal(t, "upstream connection closed unexpectedly", message)
		})
	}
}

// Compare each event.
var ignoreFields = cmp.FilterPath(func(p cmp.Path) bool {
	// Ignore dynamic fields that are generated at runtime
	if sf, ok := p.Last().(cmp.StructField); ok {
		switch sf.Name() {
		case "ID", "ItemID", "Obfuscation", "Logprobs", "Response":
			return true
		}
	}

	return false
}, cmp.Ignore())

func TestInboundTransformer_StreamTransformation_WithTestData(t *testing.T) {
	trans := NewInboundTransformer()

	tests := []struct {
		name                 string
		inputStreamFile      string
		expectedStreamFile   string
		expectedResponseFile string
	}{
		{
			name:                 "stream transformation with text and multiple tool calls",
			inputStreamFile:      "llm-tool-2.stream.jsonl",
			expectedStreamFile:   "tool-2.stream.jsonl",
			expectedResponseFile: "tool-2.response.json",
		},
		{
			name:                 "stream transformation with custom tool call",
			inputStreamFile:      "llm-custom_tool.stream.jsonl",
			expectedStreamFile:   "custom_tool.stream.jsonl",
			expectedResponseFile: "custom_tool.stream.response.json",
		},
		{
			name:                 "stream transformation with encrypted reasoning only (no summary items)",
			inputStreamFile:      "llm-encrypted_only.stream.jsonl",
			expectedStreamFile:   "encrypted_only.stream.jsonl",
			expectedResponseFile: "encrypted_only.response.json",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Load the input file (LLM format responses)
			llmResponses, err := xtest.LoadLlmResponses(t, tt.inputStreamFile)
			require.NoError(t, err)

			// Load expected events from the expected stream file
			expectedEvents, err := xtest.LoadStreamChunks(t, tt.expectedStreamFile)
			require.NoError(t, err)

			// Create a mock stream from LLM responses
			mockStream := streams.SliceStream(llmResponses)

			// Transform the stream (LLM -> OpenAI Responses API)
			transformedStream, err := trans.TransformStream(t.Context(), mockStream)
			require.NoError(t, err)

			// Collect all transformed events
			var actualEvents []StreamEvent

			for transformedStream.Next() {
				event := transformedStream.Current()

				var ev StreamEvent

				err := json.Unmarshal(event.Data, &ev)
				require.NoError(t, err)

				actualEvents = append(actualEvents, ev)
			}

			require.NoError(t, transformedStream.Err())

			// Verify event count
			require.Equal(t, len(expectedEvents), len(actualEvents), "Event count should match expected")

			for i, expectedEvent := range expectedEvents {
				var expected StreamEvent

				err := json.Unmarshal(expectedEvent.Data, &expected)
				require.NoError(t, err)

				actual := actualEvents[i]

				if !xtest.Equal(expected, actual, ignoreFields) {
					t.Fatalf("event %d mismatch:\n%s", i, cmp.Diff(expected, actual, ignoreFields))
				}
			}

			// Verify the last event is response.completed and compare with expectedResponseFile
			if tt.expectedResponseFile != "" {
				require.NotEmpty(t, actualEvents, "Expected at least one event")

				lastEvent := actualEvents[len(actualEvents)-1]
				require.Equal(t, StreamEventTypeResponseCompleted, lastEvent.Type,
					"Last event should be response.completed")
				require.NotNil(t, lastEvent.Response, "response.completed event should have Response")

				// Load expected response from file
				var expectedResponse Response

				err := xtest.LoadTestData(t, tt.expectedResponseFile, &expectedResponse)
				require.NoError(t, err)

				// Compare the response in the event with the expected response file
				// Ignore dynamic fields like ID, ItemID
				responseIgnoreFields := cmp.FilterPath(func(p cmp.Path) bool {
					if sf, ok := p.Last().(cmp.StructField); ok {
						switch sf.Name() {
						case "ID", "ItemID", "Obfuscation", "Logprobs":
							return true
						}
					}

					return false
				}, cmp.Ignore())

				if !xtest.Equal(expectedResponse, *lastEvent.Response, responseIgnoreFields) {
					t.Fatalf("response.completed response mismatch:\n%s",
						cmp.Diff(expectedResponse, *lastEvent.Response, responseIgnoreFields))
				}
			}
		})
	}
}

func TestInboundTransformer_TransformStream_KeepsResponsesReasoningItemsSeparate(t *testing.T) {
	trans := NewInboundTransformer()

	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant"},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: responsesReasoningItemMetadata{ID: "rs_1", Done: true},
			},
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{ID: "rs_1", ReasoningSignature: lo.ToPtr("gAAAA_done_1")},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: map[string]any{"id": "rs_2", "done": true},
			},
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{ID: "rs_2", ReasoningSignature: lo.ToPtr("gAAAA_done_2")},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index:        0,
				Delta:        &llm.Message{},
				FinishReason: lo.ToPtr("stop"),
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_reasoning_multi",
			Created: 1700000000,
			Model:   "gpt-5",
			Usage:   &llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
		},
	}))
	require.NoError(t, err)

	var actualEvents []StreamEvent
	for stream.Next() {
		event := stream.Current()
		var ev StreamEvent
		err := json.Unmarshal(event.Data, &ev)
		require.NoError(t, err)
		actualEvents = append(actualEvents, ev)
	}
	require.NoError(t, stream.Err())

	var doneItems []Item
	for _, event := range actualEvents {
		if event.Type == StreamEventTypeOutputItemDone && event.Item != nil && event.Item.Type == "reasoning" {
			doneItems = append(doneItems, *event.Item)
		}
	}

	require.Len(t, doneItems, 2)
	require.Equal(t, "rs_1", doneItems[0].ID)
	require.Equal(t, "gAAAA_done_1", lo.FromPtr(doneItems[0].EncryptedContent))
	require.Equal(t, "rs_2", doneItems[1].ID)
	require.Equal(t, "gAAAA_done_2", lo.FromPtr(doneItems[1].EncryptedContent))

	lastEvent := actualEvents[len(actualEvents)-1]
	require.Equal(t, StreamEventTypeResponseCompleted, lastEvent.Type)
	require.NotNil(t, lastEvent.Response)
	require.Len(t, lastEvent.Response.Output, 2)
	require.Equal(t, "rs_1", lastEvent.Response.Output[0].ID)
	require.Equal(t, "gAAAA_done_1", lo.FromPtr(lastEvent.Response.Output[0].EncryptedContent))
	require.Equal(t, "rs_2", lastEvent.Response.Output[1].ID)
	require.Equal(t, "gAAAA_done_2", lo.FromPtr(lastEvent.Response.Output[1].EncryptedContent))
}

func TestInboundTransformer_TransformStream_ReplacesItemScopedProvisionalSignature(t *testing.T) {
	trans := NewInboundTransformer()
	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object: "chat.completion.chunk",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: responsesReasoningItemMetadata{ID: "rs_1"},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{
				ID:                 "rs_1",
				ReasoningSignature: lo.ToPtr("gAAAA_PROVISIONAL_BLOB"),
			}}},
		},
		{
			Object: "chat.completion.chunk",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: responsesReasoningItemMetadata{ID: "rs_1", Done: true},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{
				ID:                 "rs_1",
				ReasoningSignature: lo.ToPtr("gAAAA_FINAL_BLOB"),
			}}},
		},
		{Object: "chat.completion.chunk", Choices: []llm.Choice{{Delta: &llm.Message{}, FinishReason: lo.ToPtr("stop")}}},
		{Object: "chat.completion.chunk", Usage: &llm.Usage{}},
	}))
	require.NoError(t, err)

	var doneItems []Item
	for stream.Next() {
		var event StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &event))
		if event.Type == StreamEventTypeOutputItemDone && event.Item != nil && event.Item.Type == "reasoning" {
			doneItems = append(doneItems, *event.Item)
		}
	}
	require.NoError(t, stream.Err())
	require.Len(t, doneItems, 1)
	require.Equal(t, "rs_1", doneItems[0].ID)
	require.Equal(t, "gAAAA_FINAL_BLOB", lo.FromPtr(doneItems[0].EncryptedContent))
	require.NotEqual(t, "gAAAA_PROVISIONAL_BLOBgAAAA_FINAL_BLOB", lo.FromPtr(doneItems[0].EncryptedContent))
}

func TestInboundTransformer_TransformStream_UsesItemMetadataForSummaryDeltas(t *testing.T) {
	trans := NewInboundTransformer()
	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object: "chat.completion.chunk",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: map[string]any{"id": "rs_first"},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{ReasoningContent: lo.ToPtr("first")}}},
		},
		{
			Object: "chat.completion.chunk",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: map[string]any{"id": "rs_second"},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{ReasoningContent: lo.ToPtr("second")}}},
		},
		{
			Object: "chat.completion.chunk",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: map[string]any{"id": "rs_first", "done": true},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{ID: "rs_first", ReasoningSignature: lo.ToPtr("gAAAA_FIRST_BLOB")}}},
		},
		{
			Object: "chat.completion.chunk",
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: map[string]any{"id": "rs_second", "done": true},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{ID: "rs_second", ReasoningSignature: lo.ToPtr("gAAAA_SECOND_BLOB")}}},
		},
		{Object: "chat.completion.chunk", Choices: []llm.Choice{{Delta: &llm.Message{}, FinishReason: lo.ToPtr("stop")}}},
		{Object: "chat.completion.chunk", Usage: &llm.Usage{}},
	}))
	require.NoError(t, err)

	var doneItems []Item
	for stream.Next() {
		var event StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &event))
		if event.Type == StreamEventTypeOutputItemDone && event.Item != nil && event.Item.Type == "reasoning" {
			doneItems = append(doneItems, *event.Item)
		}
	}
	require.NoError(t, stream.Err())
	require.Len(t, doneItems, 2)
	require.Equal(t, "rs_first", doneItems[0].ID)
	require.Equal(t, "first", doneItems[0].Summary[0].Text)
	require.Equal(t, "gAAAA_FIRST_BLOB", lo.FromPtr(doneItems[0].EncryptedContent))
	require.Equal(t, "rs_second", doneItems[1].ID)
	require.Equal(t, "second", doneItems[1].Summary[0].Text)
	require.Equal(t, "gAAAA_SECOND_BLOB", lo.FromPtr(doneItems[1].EncryptedContent))
}

func TestReasoningDeltasStreamBeforeInterleavedItemsFinish(t *testing.T) {
	source := []string{
		`{"type":"response.created","response":{"id":"resp_1","model":"test","output":[]}}`,
		`{"type":"response.reasoning_summary_text.delta","item_id":"rs_a","output_index":0,"delta":"one"}`,
		`{"type":"response.reasoning_summary_text.delta","item_id":"rs_b","output_index":1,"delta":"two"}`,
		`{"type":"response.reasoning_summary_text.delta","item_id":"rs_a","output_index":0,"delta":" more"}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"rs_b","type":"reasoning","encrypted_content":"gAAAA_B"}}`,
		`{"type":"response.output_item.done","output_index":0,"item":{"id":"rs_a","type":"reasoning","encrypted_content":"gAAAA_A"}}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[]}}`,
	}
	consumed := 0
	wire := streams.Map(streams.SliceStream(source), func(raw string) *httpclient.StreamEvent {
		consumed++
		return &httpclient.StreamEvent{Data: []byte(raw)}
	})
	out, err := NewOutboundTransformer("https://example.com", "test")
	require.NoError(t, err)
	unified, err := out.TransformStream(t.Context(), nil, wire)
	require.NoError(t, err)
	stream, err := NewInboundTransformer().TransformStream(t.Context(), unified)
	require.NoError(t, err)
	defer stream.Close()

	var events []StreamEvent
	var emitted []*httpclient.StreamEvent
	var deltas, doneIDs []string
	for stream.Next() {
		event := stream.Current()
		emitted = append(emitted, event)
		var ev StreamEvent
		require.NoError(t, json.Unmarshal(event.Data, &ev))
		events = append(events, ev)
		switch ev.Type {
		case StreamEventTypeReasoningSummaryTextDelta:
			deltas = append(deltas, lo.FromPtr(ev.ItemID)+":"+ev.Delta)
			require.Equal(t, 1+len(deltas), consumed, "delta must be emitted before reading the next event")
		case StreamEventTypeOutputItemDone:
			doneIDs = append(doneIDs, ev.Item.ID)
		}
	}
	require.NoError(t, stream.Err())
	require.Equal(t, []string{"rs_a:one", "rs_b:two", "rs_a: more"}, deltas)
	require.Equal(t, []string{"rs_b", "rs_a"}, doneIDs)
	last := events[len(events)-1]
	require.Equal(t, StreamEventTypeResponseCompleted, last.Type)
	output := last.Response.Output
	require.Len(t, output, 2)
	requireStreamOutputIndexes(t, events, output)
	require.Equal(t, "rs_a", output[0].ID)
	require.Equal(t, "one more", output[0].Summary[0].Text)
	require.Equal(t, "gAAAA_A", lo.FromPtr(output[0].EncryptedContent))
	require.Equal(t, "rs_b", output[1].ID)
	require.Equal(t, "two", output[1].Summary[0].Text)
	require.Equal(t, "gAAAA_B", lo.FromPtr(output[1].EncryptedContent))

	body, _, err := AggregateStreamChunks(t.Context(), emitted)
	require.NoError(t, err)
	var saved Response
	require.NoError(t, json.Unmarshal(body, &saved))
	require.Equal(t, output, saved.Output)
}

func TestUnsignedReasoningItemsCloseAtOutputBoundaries(t *testing.T) {
	reasoning := func(id, text string) *llm.Response {
		return &llm.Response{
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: responsesReasoningItemMetadata{ID: id},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{ReasoningContent: &text}}},
		}
	}
	source := []*llm.Response{
		reasoning("rs_a", "one"),
		reasoning("rs_b", "two"),
		reasoning("rs_a", " more"),
		{Choices: []llm.Choice{{Delta: &llm.Message{ToolCalls: []llm.ToolCall{{
			ID: "call_1", Type: "function", Function: llm.FunctionCall{Name: "search", Arguments: "{}"},
		}}}}}},
		reasoning("rs_c", "three"),
		{Choices: []llm.Choice{{Delta: &llm.Message{Content: llm.MessageContent{Content: lo.ToPtr("answer")}}}}},
		reasoning("rs_d", "four"),
		{Choices: []llm.Choice{{FinishReason: lo.ToPtr("stop")}}},
	}
	stream, err := NewInboundTransformer().TransformStream(t.Context(), streams.SliceStream(source))
	require.NoError(t, err)
	defer stream.Close()

	var events []StreamEvent
	var closed []string
	for stream.Next() {
		var ev StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
		events = append(events, ev)
		if ev.Type == StreamEventTypeOutputItemDone {
			closed = append(closed, ev.Item.ID)
		}
	}
	require.NoError(t, stream.Err())
	last := events[len(events)-1]
	require.Equal(t, StreamEventTypeResponseCompleted, last.Type)
	output := last.Response.Output
	require.Len(t, output, 6)
	requireStreamOutputIndexes(t, events, output)
	require.Equal(t, []string{"rs_a", "rs_b", "call_1", "rs_c", output[4].ID, "rs_d"}, closed)
	require.Equal(t, "message", output[4].Type)
	for index, text := range map[int]string{0: "one more", 1: "two", 3: "three", 5: "four"} {
		require.Equal(t, text, output[index].Summary[0].Text)
		require.Nil(t, output[index].EncryptedContent)
	}
}

func TestReasoningWithoutItemMetadataKeepsSignatureFragmentsTogether(t *testing.T) {
	source := []*llm.Response{
		{
			TransformerMetadata: map[string]any{
				responsesReasoningItemTransformerMetadataKey: responsesReasoningItemMetadata{ID: "rs_1"},
			},
			Choices: []llm.Choice{{Delta: &llm.Message{ReasoningContent: lo.ToPtr("named")}}},
		},
		{Choices: []llm.Choice{{Delta: &llm.Message{ReasoningContent: lo.ToPtr("thinking")}}}},
		{Choices: []llm.Choice{{Delta: &llm.Message{ID: "sig", ReasoningSignature: lo.ToPtr("part1")}}}},
		{Choices: []llm.Choice{{Delta: &llm.Message{ID: "sig", ReasoningSignature: lo.ToPtr("part2")}}}},
		{Choices: []llm.Choice{{FinishReason: lo.ToPtr("stop")}}},
	}
	stream, err := NewInboundTransformer().TransformStream(t.Context(), streams.SliceStream(source))
	require.NoError(t, err)
	defer stream.Close()

	var done []Item
	for stream.Next() {
		var ev StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
		if ev.Type == StreamEventTypeOutputItemDone {
			done = append(done, *ev.Item)
		}
	}
	require.NoError(t, stream.Err())
	require.Len(t, done, 2)
	require.Equal(t, "rs_1", done[0].ID)
	require.Equal(t, "named", done[0].Summary[0].Text)
	require.Nil(t, done[0].EncryptedContent)
	require.Equal(t, "thinking", done[1].Summary[0].Text)
	require.Equal(t, "part1part2", lo.FromPtr(done[1].EncryptedContent))
}

func TestInboundTransformer_TransformStream_PreservesWebSearchCallsFromChunkMetadata(t *testing.T) {
	trans := NewInboundTransformer()

	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_stream_web_search_no_annotations",
			Created: 1700000000,
			Model:   "gpt-4o-search-preview",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{
					Content: llm.MessageContent{Content: lo.ToPtr("Search result without inline citations")},
				},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_stream_web_search_no_annotations",
			Created: 1700000000,
			Model:   "gpt-4o-search-preview",
			TransformerMetadata: map[string]any{
				responsesWebSearchCallsTransformerMetadataKey: []Item{{
					ID:     "ws_456",
					Type:   "web_search_call",
					Status: lo.ToPtr("completed"),
					Action: NewWebSearchAction(&WebSearchAction{
						Type:  "search",
						Query: "latest ai news",
						Sources: []WebSearchSource{{
							Type:  "url",
							URL:   "https://example.com/source",
							Title: "Example Source",
						}},
					}),
				}},
			},
			Choices: []llm.Choice{{
				Index:        0,
				FinishReason: lo.ToPtr("stop"),
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_stream_web_search_no_annotations",
			Created: 1700000000,
			Model:   "gpt-4o-search-preview",
			Usage:   &llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
		},
	}))
	require.NoError(t, err)

	var actualEvents []StreamEvent
	for stream.Next() {
		event := stream.Current()
		var ev StreamEvent
		err := json.Unmarshal(event.Data, &ev)
		require.NoError(t, err)
		actualEvents = append(actualEvents, ev)
	}
	require.NoError(t, stream.Err())
	require.NotEmpty(t, actualEvents)

	lastEvent := actualEvents[len(actualEvents)-1]
	require.Equal(t, StreamEventTypeResponseCompleted, lastEvent.Type)
	require.NotNil(t, lastEvent.Response)
	require.Len(t, lastEvent.Response.Output, 2)
	output := lastEvent.Response.Output
	require.Equal(t, "message", output[0].Type)
	require.Equal(t, "Search result without inline citations", lo.FromPtr(output[0].Content.Items[0].Text))
	require.Equal(t, "ws_456", output[1].ID)
	require.Equal(t, "latest ai news", output[1].Action.WebSearch.Query)
	requireStreamOutputIndexes(t, actualEvents, output)
}

func requireStreamOutputIndexes(t *testing.T, events []StreamEvent, output []Item) {
	t.Helper()
	added, done := map[string]int{}, map[string]int{}
	for _, ev := range events {
		if ev.ItemID != nil {
			require.GreaterOrEqual(t, ev.OutputIndex, 0)
			require.Less(t, ev.OutputIndex, len(output))
			require.Equal(t, *ev.ItemID, output[ev.OutputIndex].ID)
		}
		switch ev.Type {
		case StreamEventTypeOutputItemAdded:
			added[ev.Item.ID]++
		case StreamEventTypeOutputItemDone:
			done[ev.Item.ID]++
		default:
			continue
		}
		require.GreaterOrEqual(t, ev.OutputIndex, 0)
		require.Less(t, ev.OutputIndex, len(output))
		require.Equal(t, ev.Item.ID, output[ev.OutputIndex].ID)
		require.Equal(t, ev.Item.Type, output[ev.OutputIndex].Type)
	}
	for _, item := range output {
		require.Equal(t, 1, added[item.ID], item.ID)
		require.Equal(t, 1, done[item.ID], item.ID)
	}
}

func TestWebSearchRoundTripKeepsStreamOutputIndexes(t *testing.T) {
	source := []string{
		`{"type":"response.created","response":{"id":"resp_1","model":"test","output":[]}}`,
		`{"type":"response.output_text.delta","output_index":0,"delta":"Looking it up."}`,
		`{"type":"response.output_item.added","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress"}}`,
		`{"type":"response.output_text.delta","output_index":2,"delta":"The answer."}`,
		`{"type":"response.output_item.done","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"topic"}}}`,
		`{"type":"response.completed","response":{"id":"resp_1","status":"completed","output":[{"type":"web_search_call","id":"ws_1","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://example.com"}]}},{"type":"web_search_call","id":"ws_late","status":"completed","action":{"type":"search","query":"late"}}]}}`,
	}
	var wire []*httpclient.StreamEvent
	for _, raw := range source {
		wire = append(wire, &httpclient.StreamEvent{Data: []byte(raw)})
	}
	out, err := NewOutboundTransformer("https://example.com", "test")
	require.NoError(t, err)
	unified, err := out.TransformStream(t.Context(), nil, streams.SliceStream(wire))
	require.NoError(t, err)
	stream, err := NewInboundTransformer().TransformStream(t.Context(), unified)
	require.NoError(t, err)
	var events []StreamEvent
	var emitted []*httpclient.StreamEvent
	for stream.Next() {
		var ev StreamEvent
		event := stream.Current()
		emitted = append(emitted, event)
		require.NoError(t, json.Unmarshal(event.Data, &ev))
		events = append(events, ev)
	}
	require.NoError(t, stream.Err())
	last := events[len(events)-1]
	require.Equal(t, StreamEventTypeResponseCompleted, last.Type)
	output := last.Response.Output
	require.Len(t, output, 4)
	requireStreamOutputIndexes(t, events, output)
	require.Equal(t, "Looking it up.", *output[0].Content.Items[0].Text)
	require.Equal(t, "ws_1", output[1].ID)
	require.Equal(t, "topic", output[1].Action.WebSearch.Query)
	require.Len(t, output[1].Action.WebSearch.Sources, 1)
	require.Equal(t, "The answer.", *output[2].Content.Items[0].Text)
	require.Equal(t, "ws_late", output[3].ID)

	body, _, err := AggregateStreamChunks(t.Context(), emitted)
	require.NoError(t, err)
	var saved Response
	require.NoError(t, json.Unmarshal(body, &saved))
	require.Equal(t, output, saved.Output)
}

func TestUnfinishedWebSearchUsesTerminalStatus(t *testing.T) {
	for reason, want := range map[string]string{"stop": "completed", "length": "incomplete", "error": "failed", "cancelled": "incomplete"} {
		t.Run(reason, func(t *testing.T) {
			source := []*llm.Response{{
				ID: "resp_1", TransformerMetadata: map[string]any{
					responsesWebSearchCallsTransformerMetadataKey: []Item{{ID: "ws_1", Type: "web_search_call", Status: lo.ToPtr("in_progress")}},
				},
			}, {Choices: []llm.Choice{{FinishReason: &reason}}}}
			stream, err := NewInboundTransformer().TransformStream(t.Context(), streams.SliceStream(source))
			require.NoError(t, err)
			var done, final string
			for stream.Next() {
				var ev StreamEvent
				require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
				if ev.Type == StreamEventTypeOutputItemDone {
					done = lo.FromPtr(ev.Item.Status)
				}
				if ev.Response != nil && len(ev.Response.Output) == 1 {
					final = lo.FromPtr(ev.Response.Output[0].Status)
				}
			}
			require.NoError(t, stream.Err())
			require.Equal(t, want, done)
			require.Equal(t, want, final)
		})
	}
}

func TestInboundTransformer_TransformStream_EmitsUpstreamErrorEvents(t *testing.T) {
	tests := []struct {
		name      string
		source    streams.Stream[*llm.Response]
		wantTypes []StreamEventType
		assert    func(t *testing.T, events []StreamEvent)
	}{
		{
			name:      "emits error event before response starts",
			source:    &errorResponseStream{err: errors.New("upstream boom")},
			wantTypes: []StreamEventType{StreamEventTypeError},
			assert: func(t *testing.T, events []StreamEvent) {
				require.Equal(t, "stream_error", events[0].Code)
				require.Equal(t, "upstream boom", events[0].Message)
			},
		},
		{
			name: "emits response.failed after response starts",
			source: &errorResponseStream{
				items: []*llm.Response{{
					ID:      "resp_123",
					Model:   "gpt-test",
					Created: 123,
				}},
				err: errors.New("upstream boom"),
			},
			wantTypes: []StreamEventType{
				StreamEventTypeResponseCreated,
				StreamEventTypeResponseInProgress,
				StreamEventTypeResponseFailed,
			},
			assert: func(t *testing.T, events []StreamEvent) {
				failed := events[len(events)-1]
				require.NotNil(t, failed.Response)
				require.NotNil(t, failed.Response.Status)
				require.Equal(t, "failed", *failed.Response.Status)
				require.NotNil(t, failed.Response.Error)
				require.Equal(t, "stream_error", failed.Response.Error.Code)
				require.Equal(t, "upstream boom", failed.Response.Error.Message)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transformedStream, err := NewInboundTransformer().TransformStream(t.Context(), tt.source)
			require.NoError(t, err)

			actualEvents := make([]StreamEvent, 0, len(tt.wantTypes))
			for range 10 {
				if !transformedStream.Next() {
					break
				}

				event := transformedStream.Current()
				require.NotNil(t, event)

				var actual StreamEvent
				err := json.Unmarshal(event.Data, &actual)
				require.NoError(t, err)

				actualEvents = append(actualEvents, actual)
			}

			require.Len(t, actualEvents, len(tt.wantTypes))
			for i, wantType := range tt.wantTypes {
				require.Equal(t, wantType, actualEvents[i].Type)
			}

			require.False(t, transformedStream.Next())
			require.NoError(t, transformedStream.Err())

			tt.assert(t, actualEvents)
		})
	}
}

func TestInboundTransformer_TransformStream_DoesNotEmitFailureAfterCompleted(t *testing.T) {
	transformedStream, err := NewInboundTransformer().TransformStream(t.Context(), &errorResponseStream{
		items: []*llm.Response{
			{
				Object:  "chat.completion.chunk",
				ID:      "resp_completed_before_error",
				Created: 1700000000,
				Model:   "gpt-5",
				Choices: []llm.Choice{{Index: 0, Delta: &llm.Message{Role: "assistant"}}},
			},
			{
				Object:  "chat.completion.chunk",
				ID:      "resp_completed_before_error",
				Created: 1700000000,
				Model:   "gpt-5",
				Choices: []llm.Choice{{
					Index:        0,
					Delta:        &llm.Message{},
					FinishReason: lo.ToPtr("stop"),
				}},
			},
			{
				Object:  "chat.completion.chunk",
				ID:      "resp_completed_before_error",
				Created: 1700000000,
				Model:   "gpt-5",
				Usage:   &llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
			},
		},
		err: fmt.Errorf("read body: %w", io.ErrUnexpectedEOF),
	})
	require.NoError(t, err)

	var eventTypes []StreamEventType
	for transformedStream.Next() {
		var event StreamEvent
		require.NoError(t, json.Unmarshal(transformedStream.Current().Data, &event))
		eventTypes = append(eventTypes, event.Type)
	}

	require.NoError(t, transformedStream.Err())
	require.Contains(t, eventTypes, StreamEventTypeResponseCompleted)
	require.NotContains(t, eventTypes, StreamEventTypeResponseFailed)
	require.NotContains(t, eventTypes, StreamEventTypeError)
}

type errorResponseStream struct {
	items []*llm.Response
	index int
	err   error
}

func (s *errorResponseStream) Next() bool {
	if s.index < len(s.items) {
		s.index++
		return true
	}

	return false
}

func (s *errorResponseStream) Current() *llm.Response {
	if s.index == 0 || s.index > len(s.items) {
		return nil
	}

	return s.items[s.index-1]
}

func (s *errorResponseStream) Err() error {
	if s.index >= len(s.items) {
		return s.err
	}

	return nil
}

func (s *errorResponseStream) Close() error {
	return nil
}

// Chat Completions finish_reason must be propagated onto the Responses
// terminal event and status, including truncation and provider failure.
// TestInboundTransformer_TransformStream_UsesUsageFromFinalUsageOnlyChunk reproduces the
// ModelScope streaming shape on the Responses path: every chunk carries a zeroed usage
// object, including the one carrying finish_reason, and only the trailing usage-only
// chunk reports the real counts. Finalizing on the finish_reason chunk would emit the
// placeholder zeros and drop the real counts that arrive afterwards.
func TestInboundTransformer_TransformStream_UsesUsageFromFinalUsageOnlyChunk(t *testing.T) {
	trans := NewInboundTransformer()

	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_modelscope_usage",
			Created: 1700000000,
			Model:   "deepseek-v4.1-flash",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant"},
			}},
			Usage: &llm.Usage{},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_modelscope_usage",
			Created: 1700000000,
			Model:   "deepseek-v4.1-flash",
			Choices: []llm.Choice{{
				Index:        0,
				Delta:        &llm.Message{},
				FinishReason: lo.ToPtr("stop"),
			}},
			Usage: &llm.Usage{},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_modelscope_usage",
			Created: 1700000000,
			Model:   "deepseek-v4.1-flash",
			Usage: &llm.Usage{
				PromptTokens:     338678,
				CompletionTokens: 5795,
				TotalTokens:      344473,
				PromptTokensDetails: &llm.PromptTokensDetails{
					CachedTokens: 100,
				},
			},
		},
	}))
	require.NoError(t, err)

	var terminal *Response
	for stream.Next() {
		var ev StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
		if ev.Type == StreamEventTypeResponseCompleted && ev.Response != nil {
			terminal = ev.Response
		}
	}
	require.NoError(t, stream.Err())

	require.NotNil(t, terminal)
	require.NotNil(t, terminal.Usage)
	// Responses keeps cached tokens inside input_tokens and reports them separately.
	require.EqualValues(t, 338678, terminal.Usage.InputTokens)
	require.EqualValues(t, 100, terminal.Usage.InputTokenDetails.CachedTokens)
	require.EqualValues(t, 5795, terminal.Usage.OutputTokens)
}

// TestInboundTransformer_TransformStream_UsesUsageFromFinishChunk covers
// providers that report the real counts on the finish_reason chunk and never
// send a separate usage-only chunk. The terminal event must be emitted on that
// chunk rather than at clean stream end, otherwise a client that has already
// finalized its bookkeeping discards it.
//
// The trailing [DONE] item makes the assertion meaningful: with only two source
// items a clean-EOF emission would also leave the counter at 2.
func TestInboundTransformer_TransformStream_UsesUsageFromFinishChunk(t *testing.T) {
	trans := NewInboundTransformer()

	source := &countingResponseStream{items: []*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_finish_usage",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant"},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_finish_usage",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index:        0,
				Delta:        &llm.Message{},
				FinishReason: lo.ToPtr("stop"),
			}},
			Usage: &llm.Usage{
				PromptTokens:     120,
				CompletionTokens: 8,
				TotalTokens:      128,
			},
		},
		{Object: "[DONE]"},
	}}

	stream, err := trans.TransformStream(t.Context(), source)
	require.NoError(t, err)

	var terminal *Response

	terminalAt := -1

	for stream.Next() {
		var ev StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
		if ev.Type == StreamEventTypeResponseCompleted && ev.Response != nil {
			terminal = ev.Response

			if terminalAt < 0 {
				terminalAt = source.consumed
			}
		}
	}
	require.NoError(t, stream.Err())

	require.Equal(t, 2, terminalAt, "terminal response should be emitted on the usage-bearing finish chunk")
	require.NotNil(t, terminal)
	require.NotNil(t, terminal.Usage)
	require.EqualValues(t, 120, terminal.Usage.InputTokens)
	require.EqualValues(t, 8, terminal.Usage.OutputTokens)
}

// countingResponseStream records how many source items have been read when a
// transformed event surfaces, which reveals whether finalization waited for the
// stream to end.
type countingResponseStream struct {
	items    []*llm.Response
	index    int
	consumed int
}

func (s *countingResponseStream) Next() bool {
	return s.index < len(s.items)
}

func (s *countingResponseStream) Current() *llm.Response {
	if s.index >= len(s.items) {
		return nil
	}

	item := s.items[s.index]
	s.index++
	s.consumed = s.index

	return item
}

func (s *countingResponseStream) Err() error {
	return nil
}

func (s *countingResponseStream) Close() error {
	return nil
}

// TestInboundTransformer_TransformStream_FinalizesOnZeroCompletionUsage covers a
// filtered or empty response, where upstream legitimately reports a zero
// completion total. The terminal response must still be emitted on that usage
// chunk instead of waiting for clean EOF.
func TestInboundTransformer_TransformStream_FinalizesOnZeroCompletionUsage(t *testing.T) {
	trans := NewInboundTransformer()

	source := &countingResponseStream{items: []*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_filtered_usage",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index: 0,
				Delta: &llm.Message{Role: "assistant"},
			}},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_filtered_usage",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index:        0,
				Delta:        &llm.Message{},
				FinishReason: lo.ToPtr("content_filter"),
			}},
			// Filtered response: a real usage object with no completion tokens.
			Usage: &llm.Usage{PromptTokens: 120, CompletionTokens: 0, TotalTokens: 120},
		},
		{Object: "[DONE]"},
	}}

	stream, err := trans.TransformStream(t.Context(), source)
	require.NoError(t, err)

	var terminal *Response

	terminalAt := -1

	for stream.Next() {
		var ev StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
		if ev.Type == StreamEventTypeResponseIncomplete && ev.Response != nil {
			terminal = ev.Response

			if terminalAt < 0 {
				terminalAt = source.consumed
			}
		}
	}
	require.NoError(t, stream.Err())

	require.Equal(t, 2, terminalAt, "terminal response should be emitted on the zero-completion usage chunk")
	require.NotNil(t, terminal)
	require.NotNil(t, terminal.Usage)
	require.EqualValues(t, 120, terminal.Usage.InputTokens)
	require.EqualValues(t, 0, terminal.Usage.OutputTokens)
}

func TestInboundTransformer_TransformStream_MapsFinishReasonToTerminalEvent(t *testing.T) {
	tests := []struct {
		name               string
		finishReason       string
		expectedStatus     string
		expectedType       StreamEventType
		expectedIncomplete *ResponseIncompleteDetails
	}{
		{name: "length maps to incomplete", finishReason: "length", expectedStatus: "incomplete", expectedType: StreamEventTypeResponseIncomplete, expectedIncomplete: &ResponseIncompleteDetails{Reason: "max_output_tokens"}},
		{name: "content_filter maps to incomplete", finishReason: "content_filter", expectedStatus: "incomplete", expectedType: StreamEventTypeResponseIncomplete, expectedIncomplete: &ResponseIncompleteDetails{Reason: "content_filter"}},
		{name: "error maps to failed", finishReason: "error", expectedStatus: "failed", expectedType: StreamEventTypeResponseFailed},
		{name: "cancelled maps to cancelled", finishReason: "cancelled", expectedStatus: "cancelled", expectedType: StreamEventTypeResponseCompleted},
		{name: "canceled (US spelling) maps to cancelled", finishReason: "canceled", expectedStatus: "cancelled", expectedType: StreamEventTypeResponseCompleted},
		{name: "unknown finish reason stays completed", finishReason: "bogus", expectedStatus: "completed", expectedType: StreamEventTypeResponseCompleted},
		{name: "stop stays completed", finishReason: "stop", expectedStatus: "completed", expectedType: StreamEventTypeResponseCompleted},
		{name: "tool_calls stays completed", finishReason: "tool_calls", expectedStatus: "completed", expectedType: StreamEventTypeResponseCompleted},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			trans := NewInboundTransformer()

			stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
				{
					Object:  "chat.completion.chunk",
					ID:      "resp_finish_reason_map",
					Created: 1700000000,
					Model:   "gpt-5",
					Choices: []llm.Choice{{
						Index:        0,
						Delta:        &llm.Message{Role: "assistant"},
						FinishReason: lo.ToPtr(tt.finishReason),
					}},
				},
				{
					Object:  "chat.completion.chunk",
					ID:      "resp_finish_reason_map",
					Created: 1700000000,
					Model:   "gpt-5",
					Usage:   &llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
				},
			}))
			require.NoError(t, err)

			var terminal *StreamEvent
			for stream.Next() {
				var ev StreamEvent
				require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
				if ev.Response != nil {
					terminal = &ev
				}
			}
			require.NoError(t, stream.Err())

			require.NotNil(t, terminal)
			require.Equal(t, tt.expectedType, terminal.Type)
			require.NotNil(t, terminal.Response.Status)
			require.Equal(t, tt.expectedStatus, *terminal.Response.Status)
			if tt.expectedIncomplete != nil {
				require.NotNil(t, terminal.Response.IncompleteDetails)
				require.Equal(t, tt.expectedIncomplete.Reason, terminal.Response.IncompleteDetails.Reason)
			} else {
				require.Nil(t, terminal.Response.IncompleteDetails)
			}
		})
	}
}

// When the usage chunk arrives before the finish_reason chunk, the terminal
// status mapped from finish_reason must still be preserved by the stream-end
// fallback path (it must not be overwritten with "completed").
func TestInboundTransformer_TransformStream_UsageBeforeFinishReasonKeepsMappedStatus(t *testing.T) {
	trans := NewInboundTransformer()

	stream, err := trans.TransformStream(t.Context(), streams.SliceStream([]*llm.Response{
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_usage_first",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{Index: 0, Delta: &llm.Message{Role: "assistant"}}},
		},
		// Usage arrives before the terminal finish_reason.
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_usage_first",
			Created: 1700000000,
			Model:   "gpt-5",
			Usage:   &llm.Usage{PromptTokens: 1, CompletionTokens: 1, TotalTokens: 2},
		},
		{
			Object:  "chat.completion.chunk",
			ID:      "resp_usage_first",
			Created: 1700000000,
			Model:   "gpt-5",
			Choices: []llm.Choice{{
				Index:        0,
				Delta:        &llm.Message{},
				FinishReason: lo.ToPtr("length"),
			}},
		},
	}))
	require.NoError(t, err)

	var completed *Response
	for stream.Next() {
		var ev StreamEvent
		require.NoError(t, json.Unmarshal(stream.Current().Data, &ev))
		if ev.Type == StreamEventTypeResponseIncomplete && ev.Response != nil {
			completed = ev.Response
		}
	}
	require.NoError(t, stream.Err())

	require.NotNil(t, completed)
	require.NotNil(t, completed.Status)
	require.Equal(t, "incomplete", *completed.Status)
	require.NotNil(t, completed.IncompleteDetails)
	require.Equal(t, "max_output_tokens", completed.IncompleteDetails.Reason)
}
