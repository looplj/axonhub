package responses

import (
	"encoding/json"
	"strconv"
	"testing"

	"github.com/google/go-cmp/cmp"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xtest"
)

func TestAggregateStreamChunks(t *testing.T) {
	tests := []struct {
		name      string
		chunks    []*httpclient.StreamEvent
		assertErr assert.ErrorAssertionFunc
	}{
		{
			name:   "empty chunks",
			chunks: []*httpclient.StreamEvent{},
			assertErr: func(t assert.TestingT, err error, args ...any) bool {
				return assert.ErrorContains(t, err, "empty stream chunks")
			},
		},
		{
			name:   "nil chunks",
			chunks: nil,
			assertErr: func(t assert.TestingT, err error, args ...any) bool {
				return assert.ErrorContains(t, err, "empty stream chunks")
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, _, err := AggregateStreamChunks(t.Context(), tt.chunks)
			tt.assertErr(t, err)
		})
	}
}

func TestAggregateStreamChunks_CancelledFallbackUsesCanonicalStatus(t *testing.T) {
	resultBytes, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
		{Type: "response.cancelled", Data: []byte(`{"type":"response.cancelled","response":{"id":"resp_canceled","object":"response","created_at":1700000000,"model":"gpt-5","output":[]}}`)},
	})
	require.NoError(t, err)

	var body Response
	require.NoError(t, json.Unmarshal(resultBytes, &body))
	require.NotNil(t, body.Status)
	require.Equal(t, "canceled", *body.Status)
}

func TestAggregateStreamChunks_TerminalUsageIsExplicitFinal(t *testing.T) {
	for _, terminal := range []string{"response.completed", "response.failed", "response.incomplete", "response.cancelled"} {
		t.Run(terminal, func(t *testing.T) {
			for _, usage := range []struct {
				name   string
				input  int64
				output int64
			}{
				{name: "nonzero", input: 12, output: 34},
				{name: "zero"},
			} {
				t.Run(usage.name, func(t *testing.T) {
					_, meta, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{{
						Type: terminal,
						Data: []byte(`{"type":"` + terminal + `","response":{"id":"resp","status":"failed","usage":{"input_tokens":` + strconv.FormatInt(usage.input, 10) + `,"output_tokens":` + strconv.FormatInt(usage.output, 10) + `,"total_tokens":` + strconv.FormatInt(usage.input+usage.output, 10) + `}}}`),
					}})
					require.NoError(t, err)
					require.Equal(t, llm.AccountingEvidenceExplicitFinal, meta.AccountingEvidence)
					require.Equal(t, usage.input+usage.output, meta.Usage.TotalTokens)
				})
			}
		})
	}
}

func TestAggregateStreamChunks_ErrorEventPreservesError(t *testing.T) {
	for _, tt := range []struct {
		name  string
		chunk *httpclient.StreamEvent
	}{
		{
			name: "nested error",
			chunk: &httpclient.StreamEvent{
				Type: "error",
				Data: []byte(`{"error":{"type":"invalid_request_error","code":"context_length_exceeded","message":"context too long"}}`),
			},
		},
		{
			name: "flat error",
			chunk: &httpclient.StreamEvent{
				Data: []byte(`{"type":"error","code":"stream_error","message":"stream failed"}`),
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			body, meta, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{tt.chunk})
			require.NoError(t, err)
			require.False(t, meta.Completed)

			var resp Response
			require.NoError(t, json.Unmarshal(body, &resp))
			require.NotNil(t, resp.Status)
			require.Equal(t, "failed", *resp.Status)
			require.NotNil(t, resp.Error)
		})
	}
}

func TestAggregateStreamChunks_MissingTerminalUsageIsUnavailable(t *testing.T) {
	_, meta, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
		{Type: "response.in_progress", Data: []byte(`{"type":"response.in_progress","response":{"id":"resp","usage":{"input_tokens":12,"output_tokens":34,"total_tokens":46}}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp","status":"completed"}}`)},
	})
	require.NoError(t, err)
	require.Equal(t, llm.AccountingEvidenceUnavailable, meta.AccountingEvidence)
	require.NotNil(t, meta.Usage)
}

func TestAggregateStreamChunks_CompletedEventPreservesResponseSnapshot(t *testing.T) {
	tests := []struct {
		name   string
		fields string
		status string
	}{
		{"no status", "", "completed"},
		{"empty status", `,"status":""`, "completed"},
		{"stale in-progress status", `,"status":"in_progress"`, "completed"},
		{"completed", `,"status":"completed"`, "completed"},
		{"incomplete", `,"status":"incomplete","incomplete_details":{"reason":"max_output_tokens"}`, "incomplete"},
		{"content filter", `,"status":"incomplete","incomplete_details":{"reason":"content_filter"}`, "incomplete"},
		{"failed", `,"status":"failed","error":{"type":"server_error","code":"provider_error","message":"provider failed"}`, "failed"},
		{"canceled", `,"status":"canceled"`, "canceled"},
		{"canceled", `,"status":"canceled"`, "canceled"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			snapshot := `{"id":"resp_terminal","model":"gpt-5","created_at":1700000001,"previous_response_id":"resp_previous","output":[],"usage":{"input_tokens":10,"output_tokens":2,"total_tokens":12}` + tt.fields + `}`
			body, meta, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
				{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":` + snapshot + `}`)},
			})
			require.NoError(t, err)
			var expected, actual Response
			require.NoError(t, json.Unmarshal([]byte(snapshot), &expected))
			require.NoError(t, json.Unmarshal(body, &actual))
			require.NotNil(t, actual.Status)
			require.Equal(t, tt.status, *actual.Status)
			require.Equal(t, expected.ID, actual.ID)
			require.Equal(t, expected.Model, actual.Model)
			require.Equal(t, expected.CreatedAt, actual.CreatedAt)
			require.Equal(t, expected.PreviousResponseID, actual.PreviousResponseID)
			require.Equal(t, expected.Error, actual.Error)
			require.Equal(t, expected.IncompleteDetails, actual.IncompleteDetails)
			require.Equal(t, expected.Usage, actual.Usage)
			require.Equal(t, expected.ID, meta.ID)
			require.Equal(t, expected.Usage.ToUsage(), meta.Usage)
		})
	}
}

func TestAggregateStreamChunks_CancelledSnapshotPreservesStatus(t *testing.T) {
	resultBytes, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_canceled","object":"response","created_at":1700000000,"model":"gpt-5","status":"in_progress","output":[]}}`)},
		{Type: "response.cancelled", Data: []byte(`{"type":"response.cancelled","response":{"id":"resp_canceled","object":"response","created_at":1700000001,"model":"gpt-5-codex","status":"canceled","output":[]}}`)},
	})
	require.NoError(t, err)

	var body Response
	require.NoError(t, json.Unmarshal(resultBytes, &body))
	require.Equal(t, "resp_canceled", body.ID)
	require.Equal(t, "gpt-5-codex", body.Model)
	require.Equal(t, int64(1700000001), body.CreatedAt)
	require.NotNil(t, body.Status)
	require.Equal(t, "canceled", *body.Status)
}

func TestAggregateStreamChunks_WithTestData(t *testing.T) {
	tests := []struct {
		name             string
		streamFile       string
		expectedFile     string
		expectedMetaID   string
		expectedHasUsage bool
	}{
		{
			name:             "tool stream with text and multiple function calls",
			streamFile:       "tool-2.stream.jsonl",
			expectedFile:     "tool-2.response.json",
			expectedMetaID:   "resp_020592949fb9ce090069355e9a54788196911d78a6360a88f2",
			expectedHasUsage: true,
		},
		{
			name:             "custom tool call stream",
			streamFile:       "custom_tool.stream.jsonl",
			expectedFile:     "custom_tool.stream.response.json",
			expectedMetaID:   "resp_custom_tool_stream_001",
			expectedHasUsage: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Load the stream test data
			chunks, err := xtest.LoadStreamChunks(t, tt.streamFile)
			require.NoError(t, err)
			require.NotEmpty(t, chunks)

			// Aggregate the chunks
			resultBytes, meta, err := AggregateStreamChunks(t.Context(), chunks)
			require.NoError(t, err)
			require.NotNil(t, resultBytes)

			// Parse the actual result
			var actual Response

			err = json.Unmarshal(resultBytes, &actual)
			require.NoError(t, err)

			// Load expected response
			var expected Response

			err = xtest.LoadTestData(t, tt.expectedFile, &expected)
			require.NoError(t, err)

			// Compare using xtest.Equal with cmp.Diff output on mismatch
			if !xtest.Equal(expected, actual) {
				t.Fatalf("response mismatch:\n%s", cmp.Diff(expected, actual))
			}

			// Verify meta
			require.Equal(t, tt.expectedMetaID, meta.ID)

			if tt.expectedHasUsage {
				require.NotNil(t, meta.Usage)
			}
		})
	}
}

func TestAggregateStreamChunks_BasicEvents(t *testing.T) {
	// Create basic stream events for a simple text response
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_test_123",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-4o",
					"status": "in_progress",
					"output": []
				}
			}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{
				"type": "response.output_item.added",
				"sequence_number": 1,
				"output_index": 0,
				"item": {
					"id": "msg_test_456",
					"type": "message",
					"status": "in_progress",
					"role": "assistant"
				}
			}`),
		},
		{
			Type: "response.content_part.added",
			Data: []byte(`{
				"type": "response.content_part.added",
				"sequence_number": 2,
				"item_id": "msg_test_456",
				"output_index": 0,
				"content_index": 0,
				"part": {
					"type": "output_text",
					"text": ""
				}
			}`),
		},
		{
			Type: "response.output_text.delta",
			Data: []byte(`{
				"type": "response.output_text.delta",
				"sequence_number": 3,
				"item_id": "msg_test_456",
				"output_index": 0,
				"content_index": 0,
				"delta": "Hello"
			}`),
		},
		{
			Type: "response.output_text.delta",
			Data: []byte(`{
				"type": "response.output_text.delta",
				"sequence_number": 4,
				"item_id": "msg_test_456",
				"output_index": 0,
				"content_index": 0,
				"delta": " World!"
			}`),
		},
		{
			Type: "response.output_text.done",
			Data: []byte(`{
				"type": "response.output_text.done",
				"sequence_number": 5,
				"item_id": "msg_test_456",
				"output_index": 0,
				"content_index": 0,
				"text": "Hello World!"
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type": "response.output_item.done",
				"sequence_number": 6,
				"output_index": 0,
				"item": {
					"id": "msg_test_456",
					"type": "message",
					"status": "completed",
					"role": "assistant"
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 7,
				"response": {
					"id": "resp_test_123",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-4o",
					"status": "completed",
					"output": [],
					"usage": {
						"input_tokens": 10,
						"output_tokens": 5,
						"total_tokens": 15
					}
				}
			}`),
		},
	}

	// Aggregate the chunks
	resultBytes, meta, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)
	require.NotNil(t, resultBytes)

	// Parse the result
	var resp Response

	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)

	// Verify response
	require.Equal(t, "response", resp.Object)
	require.Equal(t, "resp_test_123", resp.ID)
	require.Equal(t, "gpt-4o", resp.Model)
	require.NotNil(t, resp.Status)
	require.Equal(t, "completed", *resp.Status)

	// Verify output items
	require.Len(t, resp.Output, 1)
	output := resp.Output[0]
	require.Equal(t, "message", output.Type)
	require.Equal(t, "assistant", output.Role)
	require.NotEmpty(t, output.GetContentItems())
	require.Equal(t, "Hello World!", output.GetContentItems()[0].Text)

	// Verify usage
	require.NotNil(t, resp.Usage)
	require.Equal(t, int64(10), resp.Usage.InputTokens)
	require.Equal(t, int64(5), resp.Usage.OutputTokens)
	require.Equal(t, int64(15), resp.Usage.TotalTokens)

	// Verify meta
	require.Equal(t, "resp_test_123", meta.ID)
	require.NotNil(t, meta.Usage)
	require.Equal(t, int64(10), meta.Usage.PromptTokens)
	require.Equal(t, int64(5), meta.Usage.CompletionTokens)
}

func TestAggregateStreamChunks_PreservesAnnotationsFromFinalOutputItem(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_annotations_123",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-4o-search-preview",
					"status": "in_progress",
					"output": []
				}
			}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{
				"type": "response.output_item.added",
				"sequence_number": 1,
				"output_index": 0,
				"item": {
					"id": "msg_annotations_456",
					"type": "message",
					"status": "in_progress",
					"role": "assistant"
				}
			}`),
		},
		{
			Type: "response.content_part.added",
			Data: []byte(`{
				"type": "response.content_part.added",
				"sequence_number": 2,
				"item_id": "msg_annotations_456",
				"output_index": 0,
				"content_index": 0,
				"part": {
					"type": "output_text",
					"text": ""
				}
			}`),
		},
		{
			Type: "response.output_text.delta",
			Data: []byte(`{
				"type": "response.output_text.delta",
				"sequence_number": 3,
				"item_id": "msg_annotations_456",
				"output_index": 0,
				"content_index": 0,
				"delta": "Search result"
			}`),
		},
		{
			Type: "response.output_text.done",
			Data: []byte(`{
				"type": "response.output_text.done",
				"sequence_number": 4,
				"item_id": "msg_annotations_456",
				"output_index": 0,
				"content_index": 0,
				"text": "Search result"
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type": "response.output_item.done",
				"sequence_number": 5,
				"output_index": 0,
				"item": {
					"id": "msg_annotations_456",
					"type": "message",
					"status": "completed",
					"role": "assistant",
					"content": [
						{
							"type": "output_text",
							"text": "Search result",
							"annotations": [
								{
									"type": "url_citation",
									"start_index": 0,
									"end_index": 6,
									"url_citation": {
										"url": "https://example.com/result",
										"title": "Example Result"
									}
								}
							]
						}
					]
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 6,
				"response": {
					"id": "resp_annotations_123",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-4o-search-preview",
					"status": "completed",
					"output": []
				}
			}`),
		},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)

	var resp Response
	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)
	require.Len(t, resp.Output, 1)

	contentItems := resp.Output[0].GetContentItems()
	require.Len(t, contentItems, 1)
	require.Equal(t, "Search result", contentItems[0].Text)
	require.Len(t, contentItems[0].Annotations, 1)
	require.Equal(t, "url_citation", contentItems[0].Annotations[0].Type)
	require.NotNil(t, contentItems[0].Annotations[0].StartIndex)
	require.NotNil(t, contentItems[0].Annotations[0].EndIndex)
	require.Equal(t, int64(0), *contentItems[0].Annotations[0].StartIndex)
	require.Equal(t, int64(6), *contentItems[0].Annotations[0].EndIndex)
	require.NotNil(t, contentItems[0].Annotations[0].URLCitation)
	require.Equal(t, "https://example.com/result", contentItems[0].Annotations[0].URLCitation.URL)
	require.Equal(t, "Example Result", contentItems[0].Annotations[0].URLCitation.Title)
}

func TestAggregateStreamChunks_PreservesEarlierAnnotationsWhenFinalItemOmitsThem(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_annotations_preserved_123",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-4o-search-preview",
					"status": "in_progress",
					"output": []
				}
			}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{
				"type": "response.output_item.added",
				"sequence_number": 1,
				"output_index": 0,
				"item": {
					"id": "msg_annotations_preserved_456",
					"type": "message",
					"status": "in_progress",
					"role": "assistant"
				}
			}`),
		},
		{
			Type: "response.content_part.added",
			Data: []byte(`{
				"type": "response.content_part.added",
				"sequence_number": 2,
				"item_id": "msg_annotations_preserved_456",
				"output_index": 0,
				"content_index": 0,
				"part": {
					"type": "output_text",
					"text": "",
					"annotations": [
						{
							"type": "url_citation",
							"start_index": 0,
							"end_index": 6,
							"url_citation": {
								"url": "https://example.com/earlier",
								"title": "Earlier Result"
							}
						}
					]
				}
			}`),
		},
		{
			Type: "response.output_text.delta",
			Data: []byte(`{
				"type": "response.output_text.delta",
				"sequence_number": 3,
				"item_id": "msg_annotations_preserved_456",
				"output_index": 0,
				"content_index": 0,
				"delta": "Search result"
			}`),
		},
		{
			Type: "response.output_text.done",
			Data: []byte(`{
				"type": "response.output_text.done",
				"sequence_number": 4,
				"item_id": "msg_annotations_preserved_456",
				"output_index": 0,
				"content_index": 0,
				"text": "Search result"
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type": "response.output_item.done",
				"sequence_number": 5,
				"output_index": 0,
				"item": {
					"id": "msg_annotations_preserved_456",
					"type": "message",
					"status": "completed",
					"role": "assistant",
					"content": [
						{
							"type": "output_text",
							"text": "Search result"
						}
					]
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 6,
				"response": {
					"id": "resp_annotations_preserved_123",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-4o-search-preview",
					"status": "completed",
					"output": []
				}
			}`),
		},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)

	var resp Response
	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)
	require.Len(t, resp.Output, 1)

	contentItems := resp.Output[0].GetContentItems()
	require.Len(t, contentItems, 1)
	require.Equal(t, "Search result", contentItems[0].Text)
	require.Len(t, contentItems[0].Annotations, 1)
	require.Equal(t, "url_citation", contentItems[0].Annotations[0].Type)
	require.NotNil(t, contentItems[0].Annotations[0].StartIndex)
	require.NotNil(t, contentItems[0].Annotations[0].EndIndex)
	require.Equal(t, int64(0), *contentItems[0].Annotations[0].StartIndex)
	require.Equal(t, int64(6), *contentItems[0].Annotations[0].EndIndex)
	require.NotNil(t, contentItems[0].Annotations[0].URLCitation)
	require.Equal(t, "https://example.com/earlier", contentItems[0].Annotations[0].URLCitation.URL)
	require.Equal(t, "Earlier Result", contentItems[0].Annotations[0].URLCitation.Title)
}

func TestAggregateStreamChunks_PreservesPreviousResponseID(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_test_prev",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-5.4",
					"status": "in_progress",
					"previous_response_id": "resp_prev_123",
					"output": []
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 1,
				"response": {
					"id": "resp_test_prev",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-5.4",
					"status": "completed",
					"previous_response_id": "resp_prev_123",
					"output": []
				}
			}`),
		},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)

	var resp Response

	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)
	require.NotNil(t, resp.PreviousResponseID)
	require.Equal(t, "resp_prev_123", *resp.PreviousResponseID)
}

func TestAggregateStreamChunks_SkipsInvalidJSON(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_test",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-4o",
					"status": "in_progress"
				}
			}`),
		},
		{
			Type: "invalid",
			Data: []byte(`{invalid json}`), // Should be skipped
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 1,
				"response": {
					"id": "resp_test",
					"status": "completed"
				}
			}`),
		},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)
	require.NotNil(t, resultBytes)

	var resp Response

	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)
	require.Equal(t, "completed", *resp.Status)
}

func TestAggregateStreamChunks_SkipsDONEMarker(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_test",
					"object": "response",
					"model": "gpt-4o",
					"status": "in_progress"
				}
			}`),
		},
		{
			Type: "",
			Data: []byte(`[DONE]`), // Should be skipped
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 1,
				"response": {
					"id": "resp_test",
					"status": "completed"
				}
			}`),
		},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)
	require.NotNil(t, resultBytes)

	var resp Response

	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)
	require.Equal(t, "resp_test", resp.ID)
}

func TestAggregateStreamChunks_ReasoningSummaryMultipleParts(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_test_reasoning_multi_summary",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-5",
					"status": "in_progress",
					"output": []
				}
			}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{
				"type": "response.output_item.added",
				"sequence_number": 1,
				"output_index": 0,
				"item": {
					"id": "rs_test_multi_001",
					"type": "reasoning",
					"status": "in_progress",
					"summary": []
				}
			}`),
		},
		{
			Type: "response.reasoning_summary_part.done",
			Data: []byte(`{
				"type": "response.reasoning_summary_part.done",
				"sequence_number": 2,
				"item_id": "rs_test_multi_001",
				"output_index": 0,
				"summary_index": 0,
				"part": {
					"type": "summary_text",
					"text": "**Analyzing output logic**"
				}
			}`),
		},
		{
			Type: "response.reasoning_summary_part.added",
			Data: []byte(`{
				"type": "response.reasoning_summary_part.added",
				"sequence_number": 3,
				"item_id": "rs_test_multi_001",
				"output_index": 0,
				"summary_index": 1,
				"part": {
					"type": "summary_text",
					"text": ""
				}
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type": "response.output_item.done",
				"sequence_number": 4,
				"output_index": 0,
				"item": {
					"id": "rs_test_multi_001",
					"type": "reasoning",
					"status": "completed",
					"summary": []
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 5,
				"response": {
					"id": "resp_test_reasoning_multi_summary",
					"object": "response",
					"created_at": 1700000000,
					"model": "gpt-5",
					"status": "completed",
					"output": []
				}
			}`),
		},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)
	require.NotNil(t, resultBytes)

	var resp Response

	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)

	require.Len(t, resp.Output, 1)
	require.Equal(t, "reasoning", resp.Output[0].Type)
	require.Len(t, resp.Output[0].Summary, 2)
	require.Equal(t, "summary_text", resp.Output[0].Summary[0].Type)
	require.Equal(t, "**Analyzing output logic**", resp.Output[0].Summary[0].Text)
	require.Equal(t, "summary_text", resp.Output[0].Summary[1].Type)
	require.Equal(t, "", resp.Output[0].Summary[1].Text)
}

// TestAggregateStreamChunks_ReasoningText verifies that reasoning_text delta and
// done events are reconstructed as the official reasoning item content array.
func TestAggregateStreamChunks_ReasoningText(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_reasoning_text","object":"response","created_at":1700000000,"model":"deepseek-v4-flash","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_text","type":"reasoning","status":"in_progress","summary":[],"content":[]}}`)},
		{Type: "response.reasoning_text.delta", Data: []byte(`{"type":"response.reasoning_text.delta","sequence_number":2,"item_id":"rs_text","output_index":0,"content_index":0,"delta":"first"}`)},
		{Type: "response.reasoning_text.delta", Data: []byte(`{"type":"response.reasoning_text.delta","sequence_number":3,"item_id":"rs_text","output_index":0,"content_index":0,"delta":" second"}`)},
		{Type: "response.reasoning_text.done", Data: []byte(`{"type":"response.reasoning_text.done","sequence_number":4,"item_id":"rs_text","output_index":0,"content_index":0,"text":"first second"}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","sequence_number":5,"output_index":0,"item":{"id":"rs_text","type":"reasoning","status":"completed","summary":[]}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","sequence_number":6,"response":{"id":"resp_reasoning_text","object":"response","created_at":1700000000,"model":"deepseek-v4-flash","status":"completed","output":[]}}`)},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)

	var response Response
	require.NoError(t, json.Unmarshal(resultBytes, &response))
	require.Len(t, response.Output, 1)
	require.Equal(t, "reasoning", response.Output[0].Type)
	require.NotNil(t, response.Output[0].Content)
	require.Len(t, response.Output[0].Content.Items, 1)
	require.Equal(t, "reasoning_text", response.Output[0].Content.Items[0].Type)
	require.NotNil(t, response.Output[0].Content.Items[0].Text)
	require.Equal(t, "first second", *response.Output[0].Content.Items[0].Text)
}

// TestAggregateStreamChunks_ReasoningTextRejectsInvalidContentIndex verifies that
// provider-controlled indexes cannot panic or expand content storage without bounds.
func TestAggregateStreamChunks_ReasoningTextRejectsInvalidContentIndex(t *testing.T) {
	tests := []struct {
		name  string
		event *httpclient.StreamEvent
	}{
		{
			name:  "negative delta index",
			event: &httpclient.StreamEvent{Type: "response.reasoning_text.delta", Data: []byte(`{"type":"response.reasoning_text.delta","sequence_number":2,"item_id":"rs_text","output_index":0,"content_index":-1,"delta":"ignored"}`)},
		},
		{
			name:  "negative done index",
			event: &httpclient.StreamEvent{Type: "response.reasoning_text.done", Data: []byte(`{"type":"response.reasoning_text.done","sequence_number":2,"item_id":"rs_text","output_index":0,"content_index":-1,"text":"ignored"}`)},
		},
		{
			name:  "oversized delta index",
			event: &httpclient.StreamEvent{Type: "response.reasoning_text.delta", Data: []byte(`{"type":"response.reasoning_text.delta","sequence_number":2,"item_id":"rs_text","output_index":0,"content_index":1024,"delta":"ignored"}`)},
		},
		{
			name:  "oversized done index",
			event: &httpclient.StreamEvent{Type: "response.reasoning_text.done", Data: []byte(`{"type":"response.reasoning_text.done","sequence_number":2,"item_id":"rs_text","output_index":0,"content_index":1024,"text":"ignored"}`)},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			chunks := []*httpclient.StreamEvent{
				{Type: "response.created", Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_reasoning_text","object":"response","created_at":1700000000,"model":"deepseek-v4-flash","status":"in_progress","output":[]}}`)},
				{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","sequence_number":1,"output_index":0,"item":{"id":"rs_text","type":"reasoning","status":"in_progress","summary":[],"content":[]}}`)},
				tt.event,
				{Type: "response.completed", Data: []byte(`{"type":"response.completed","sequence_number":3,"response":{"id":"resp_reasoning_text","object":"response","created_at":1700000000,"model":"deepseek-v4-flash","status":"completed","output":[]}}`)},
			}

			resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
			require.NoError(t, err)

			var response Response
			require.NoError(t, json.Unmarshal(resultBytes, &response))
			require.Len(t, response.Output, 1)
			require.Nil(t, response.Output[0].Content)
		})
	}
}

func TestAggregateStreamChunks_ImageGenerationCall(t *testing.T) {
	chunks := []*httpclient.StreamEvent{
		{
			Type: "response.created",
			Data: []byte(`{
				"type": "response.created",
				"sequence_number": 0,
				"response": {
					"id": "resp_img_gen_001",
					"object": "response",
					"created_at": 1760000000,
					"model": "gpt-image-2",
					"status": "in_progress",
					"output": []
				}
			}`),
		},
		{
			Type: "response.output_item.added",
			Data: []byte(`{
				"type": "response.output_item.added",
				"sequence_number": 1,
				"output_index": 0,
				"item": {
					"id": "img_call_001",
					"type": "image_generation_call",
					"status": "in_progress",
					"call_id": "call_abc"
				}
			}`),
		},
		{
			Type: "response.output_item.done",
			Data: []byte(`{
				"type": "response.output_item.done",
				"sequence_number": 2,
				"output_index": 0,
				"item": {
					"id": "img_call_001",
					"type": "image_generation_call",
					"status": "completed",
					"call_id": "call_abc",
					"result": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg=="
				}
			}`),
		},
		{
			Type: "response.completed",
			Data: []byte(`{
				"type": "response.completed",
				"sequence_number": 3,
				"response": {
					"id": "resp_img_gen_001",
					"object": "response",
					"created_at": 1760000000,
					"model": "gpt-image-2",
					"status": "completed",
					"output": []
				}
			}`),
		},
	}

	resultBytes, _, err := AggregateStreamChunks(t.Context(), chunks)
	require.NoError(t, err)
	require.NotNil(t, resultBytes)

	var resp Response

	err = json.Unmarshal(resultBytes, &resp)
	require.NoError(t, err)

	require.Equal(t, "resp_img_gen_001", resp.ID)
	require.Len(t, resp.Output, 1)
	require.Equal(t, "image_generation_call", resp.Output[0].Type)
	require.Equal(t, "completed", *resp.Output[0].Status)
	require.Equal(t, "call_abc", resp.Output[0].CallID)
	require.NotNil(t, resp.Output[0].Result)
	require.Equal(t, "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNk+M9QDwADhgGAWjR9awAAAABJRU5ErkJggg==", *resp.Output[0].Result)
}

func TestAggregateStreamChunks_WebSearchCallDoneOnly(t *testing.T) {
	t.Run("created at declared output index", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_done","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"ws_done","type":"web_search_call","status":"completed","action":{"type":"search","query":"latest news","sources":[{"type":"url","url":"https://example.com/done","title":"Done Source"}]}}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_done","object":"response","status":"completed","output":[]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 2)
		require.Equal(t, "msg_1", resp.Output[0].ID)

		search := resp.Output[1]
		require.Equal(t, "web_search_call", search.Type)
		require.Equal(t, "ws_done", search.ID)
		require.NotNil(t, search.Status)
		require.Equal(t, "completed", *search.Status)
		require.NotNil(t, search.Action)
		require.NotNil(t, search.Action.WebSearch)
		require.Equal(t, "search", search.Action.WebSearch.Type)
		require.Equal(t, "latest news", search.Action.WebSearch.Query)
		require.Len(t, search.Action.WebSearch.Sources, 1)
		require.Equal(t, "https://example.com/done", search.Action.WebSearch.Sources[0].URL)
	})

	t.Run("does not merge into unrelated item sharing output index", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_done_idx","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","item":{"id":"ws_done","type":"web_search_call","status":"completed","action":{"type":"search","query":"same slot"}}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_done_idx","object":"response","status":"completed","output":[]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 2)
		require.Equal(t, "message", resp.Output[0].Type)
		require.Nil(t, resp.Output[0].Action)
		require.Equal(t, "web_search_call", resp.Output[1].Type)
		require.Equal(t, "ws_done", resp.Output[1].ID)
		require.NotNil(t, resp.Output[1].Action)
		require.NotNil(t, resp.Output[1].Action.WebSearch)
		require.Equal(t, "same slot", resp.Output[1].Action.WebSearch.Query)
	})

	t.Run("deduplicated with terminal snapshot", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_done_snapshot","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ws_done","type":"web_search_call","status":"completed","action":{"type":"search","query":"done query"}}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_done_snapshot","object":"response","status":"completed","output":[{"id":"ws_done","type":"web_search_call","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://example.com/snapshot"}]}}]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 1)
		require.Equal(t, "ws_done", resp.Output[0].ID)
		require.NotNil(t, resp.Output[0].Action)
		require.NotNil(t, resp.Output[0].Action.WebSearch)
		require.Equal(t, "done query", resp.Output[0].Action.WebSearch.Query)
		require.Len(t, resp.Output[0].Action.WebSearch.Sources, 1)
		require.Equal(t, "https://example.com/snapshot", resp.Output[0].Action.WebSearch.Sources[0].URL)
	})
}

func TestAggregateStreamChunks_WebSearchCallTerminalSnapshotOnly(t *testing.T) {
	body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_snapshot","object":"response","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Answer"}]}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_snapshot","object":"response","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Answer"}]},{"id":"ws_snapshot","type":"web_search_call","status":"completed","action":{"type":"search","query":"snapshot query","sources":[{"type":"url","url":"https://example.com/snapshot","title":"Snapshot Source"}]}}]}}`)},
	})
	require.NoError(t, err)

	var resp Response
	require.NoError(t, json.Unmarshal(body, &resp))
	require.Len(t, resp.Output, 2)
	require.Equal(t, "msg_1", resp.Output[0].ID)

	search := resp.Output[1]
	require.Equal(t, "web_search_call", search.Type)
	require.Equal(t, "ws_snapshot", search.ID)
	require.NotNil(t, search.Status)
	require.Equal(t, "completed", *search.Status)
	require.NotNil(t, search.Action)
	require.NotNil(t, search.Action.WebSearch)
	require.Equal(t, "snapshot query", search.Action.WebSearch.Query)
	require.Len(t, search.Action.WebSearch.Sources, 1)
	require.Equal(t, "https://example.com/snapshot", search.Action.WebSearch.Sources[0].URL)
}

func TestAggregateStreamChunks_WebSearchCallAddedAndDoneMergedWithoutDuplicates(t *testing.T) {
	body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_added_done","object":"response","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress","action":{"type":"search","query":"topic"}}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"topic"}}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_added_done","object":"response","status":"completed","output":[{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://example.com/source","title":"Source"}]}}]}}`)},
	})
	require.NoError(t, err)

	var resp Response
	require.NoError(t, json.Unmarshal(body, &resp))
	require.Len(t, resp.Output, 1)

	search := resp.Output[0]
	require.Equal(t, "web_search_call", search.Type)
	require.Equal(t, "ws_1", search.ID)
	require.NotNil(t, search.Status)
	require.Equal(t, "completed", *search.Status)
	require.NotNil(t, search.Action)
	require.NotNil(t, search.Action.WebSearch)
	require.Equal(t, "topic", search.Action.WebSearch.Query)
	require.Len(t, search.Action.WebSearch.Sources, 1)
	require.Equal(t, "https://example.com/source", search.Action.WebSearch.Sources[0].URL)
}

func TestAggregateStreamChunks_TerminalSnapshotWebSearchKeepsPublishedOrder(t *testing.T) {
	body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_order","object":"response","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress"}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"topic"}}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_order","object":"response","status":"completed","output":[{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://example.com/source"}]}},{"id":"msg_1","type":"message","role":"assistant","status":"completed"},{"id":"ws_late","type":"web_search_call","status":"completed","action":{"type":"search","query":"late"}}]}}`)},
	})
	require.NoError(t, err)

	var resp Response
	require.NoError(t, json.Unmarshal(body, &resp))
	require.Len(t, resp.Output, 3)
	require.Equal(t, "msg_1", resp.Output[0].ID)
	require.Equal(t, "ws_1", resp.Output[1].ID)
	require.Equal(t, "ws_late", resp.Output[2].ID)
	require.NotNil(t, resp.Output[1].Action)
	require.NotNil(t, resp.Output[1].Action.WebSearch)
	require.Equal(t, "topic", resp.Output[1].Action.WebSearch.Query)
	require.Len(t, resp.Output[1].Action.WebSearch.Sources, 1)
	require.NotNil(t, resp.Output[2].Action)
	require.NotNil(t, resp.Output[2].Action.WebSearch)
	require.Equal(t, "late", resp.Output[2].Action.WebSearch.Query)
}

func TestAggregateStreamChunks_TerminalSnapshotWebSearchPreservesPublishedIndexes(t *testing.T) {
	t.Run("late search at snapshot head does not move published items", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_head","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"first"}]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"msg_2","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"msg_2","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"second"}]}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_head","object":"response","status":"completed","output":[{"id":"ws_head","type":"web_search_call","status":"completed","action":{"type":"search","query":"head search"}},{"id":"msg_1","type":"message","role":"assistant","status":"completed"},{"id":"msg_2","type":"message","role":"assistant","status":"completed"}]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 3)
		require.Equal(t, "msg_1", resp.Output[0].ID)
		require.Equal(t, "first", *resp.Output[0].Content.Items[0].Text)
		require.Equal(t, "msg_2", resp.Output[1].ID)
		require.Equal(t, "second", *resp.Output[1].Content.Items[0].Text)
		require.Equal(t, "ws_head", resp.Output[2].ID)
		require.NotNil(t, resp.Output[2].Action)
		require.NotNil(t, resp.Output[2].Action.WebSearch)
		require.Equal(t, "head search", resp.Output[2].Action.WebSearch.Query)
	})

	t.Run("late search in snapshot middle does not move published items", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_middle","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"msg_2","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_middle","object":"response","status":"completed","output":[{"id":"msg_1","type":"message","role":"assistant","status":"completed"},{"id":"ws_middle","type":"web_search_call","status":"completed","action":{"type":"search","query":"middle search"}},{"id":"msg_2","type":"message","role":"assistant","status":"completed"}]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 3)
		require.Equal(t, "msg_1", resp.Output[0].ID)
		require.Equal(t, "msg_2", resp.Output[1].ID)
		require.Equal(t, "ws_middle", resp.Output[2].ID)
		require.NotNil(t, resp.Output[2].Action)
		require.NotNil(t, resp.Output[2].Action.WebSearch)
		require.Equal(t, "middle search", resp.Output[2].Action.WebSearch.Query)
	})

	t.Run("second snapshot search does not move later published message", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_two_searches","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress"}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"first query"}}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":2,"item":{"id":"msg_2","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_two_searches","object":"response","status":"completed","output":[{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://example.com/first","title":"First"}]}},{"id":"ws_2","type":"web_search_call","status":"completed","action":{"type":"search","query":"second query"}}]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 4)
		require.Equal(t, "msg_1", resp.Output[0].ID)
		require.Equal(t, "ws_1", resp.Output[1].ID)
		require.Equal(t, "msg_2", resp.Output[2].ID)
		require.Equal(t, "ws_2", resp.Output[3].ID)
		require.NotNil(t, resp.Output[1].Action)
		require.NotNil(t, resp.Output[1].Action.WebSearch)
		require.Equal(t, "first query", resp.Output[1].Action.WebSearch.Query)
		require.Len(t, resp.Output[1].Action.WebSearch.Sources, 1)
		require.NotNil(t, resp.Output[3].Action)
		require.NotNil(t, resp.Output[3].Action.WebSearch)
		require.Equal(t, "second query", resp.Output[3].Action.WebSearch.Query)
	})

	t.Run("done-only search index conflict appends after published items", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_done_conflict","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"msg_2","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"id":"ws_done","type":"web_search_call","status":"completed","action":{"type":"search","query":"conflict query"}}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_done_conflict","object":"response","status":"completed","output":[]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 3)
		require.Equal(t, "msg_1", resp.Output[0].ID)
		require.Equal(t, "msg_2", resp.Output[1].ID)
		require.Equal(t, "ws_done", resp.Output[2].ID)
		require.NotNil(t, resp.Output[2].Action)
		require.NotNil(t, resp.Output[2].Action.WebSearch)
		require.Equal(t, "conflict query", resp.Output[2].Action.WebSearch.Query)
	})
}

func TestAggregateStreamChunks_LateWebSearchDoesNotCaptureNoIDNonSearchEvents(t *testing.T) {
	t.Run("no-ID message done keeps message text and status", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_no_id_message","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","item":{"id":"ws_late","type":"web_search_call","status":"completed","action":{"type":"search","query":"late query"}}}`)},
			{Type: "response.content_part.added", Data: []byte(`{"type":"response.content_part.added","output_index":0,"content_index":0,"part":{"type":"output_text","text":""}}`)},
			{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"Ans"}`)},
			{Type: "response.output_text.delta", Data: []byte(`{"type":"response.output_text.delta","output_index":0,"content_index":0,"delta":"wer"}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"Answer"}]}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_no_id_message","object":"response","status":"completed","output":[]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 2)

		msg := resp.Output[0]
		require.Equal(t, "msg_1", msg.ID)
		require.Equal(t, "message", msg.Type)
		require.NotNil(t, msg.Status)
		require.Equal(t, "completed", *msg.Status)
		require.NotNil(t, msg.Content)
		require.Len(t, msg.Content.Items, 1)
		require.NotNil(t, msg.Content.Items[0].Text)
		require.Equal(t, "Answer", *msg.Content.Items[0].Text)

		search := resp.Output[1]
		require.Equal(t, "ws_late", search.ID)
		require.Equal(t, "web_search_call", search.Type)
		require.NotNil(t, search.Status)
		require.Equal(t, "completed", *search.Status)
		require.NotNil(t, search.Action)
		require.NotNil(t, search.Action.WebSearch)
		require.Equal(t, "late query", search.Action.WebSearch.Query)
	})

	t.Run("no-ID custom tool done still matches after late search", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_no_id_custom","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"type":"custom_tool_call","status":"in_progress","call_id":"call_patch","name":"apply_patch","input":""}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","item":{"id":"ws_late","type":"web_search_call","status":"completed","action":{"type":"search","query":"late query"}}}`)},
			{Type: "response.custom_tool_call_input.done", Data: []byte(`{"type":"response.custom_tool_call_input.done","item_id":"call_patch","output_index":0,"input":"complete input"}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"custom_tool_call","status":"completed","call_id":"call_patch","name":"apply_patch","input":"complete input"}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_no_id_custom","object":"response","status":"completed","output":[]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 2)

		call := resp.Output[0]
		require.Equal(t, "custom_tool_call", call.Type)
		require.Equal(t, "call_patch", call.CallID)
		require.Equal(t, "apply_patch", call.Name)
		require.NotNil(t, call.Status)
		require.Equal(t, "completed", *call.Status)
		require.NotNil(t, call.Input)
		require.Equal(t, "complete input", *call.Input)

		search := resp.Output[1]
		require.Equal(t, "ws_late", search.ID)
		require.Equal(t, "web_search_call", search.Type)
		require.NotNil(t, search.Action)
		require.NotNil(t, search.Action.WebSearch)
		require.Equal(t, "late query", search.Action.WebSearch.Query)
	})
}

func TestAggregateStreamChunks_WebSearchSameSlotDifferentIDsKeepBoth(t *testing.T) {
	body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
		{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_same_slot","object":"response","status":"in_progress","output":[]}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":0,"item":{"id":"msg_1","type":"message","role":"assistant","status":"in_progress"}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"in_progress"}}`)},
		{Type: "response.output_item.added", Data: []byte(`{"type":"response.output_item.added","output_index":2,"item":{"id":"msg_2","type":"message","role":"assistant","status":"in_progress"}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","query":"first query"}}}`)},
		{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":1,"item":{"id":"ws_2","type":"web_search_call","status":"completed","action":{"type":"search","query":"second query"}}}`)},
		{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_same_slot","object":"response","status":"completed","output":[]}}`)},
	})
	require.NoError(t, err)

	var resp Response
	require.NoError(t, json.Unmarshal(body, &resp))
	require.Len(t, resp.Output, 4)
	require.Equal(t, "msg_1", resp.Output[0].ID)
	require.Equal(t, "ws_1", resp.Output[1].ID)
	require.Equal(t, "msg_2", resp.Output[2].ID)
	require.Equal(t, "ws_2", resp.Output[3].ID)
	require.NotNil(t, resp.Output[1].Action)
	require.NotNil(t, resp.Output[1].Action.WebSearch)
	require.Equal(t, "first query", resp.Output[1].Action.WebSearch.Query)
	require.NotNil(t, resp.Output[3].Action)
	require.NotNil(t, resp.Output[3].Action.WebSearch)
	require.Equal(t, "second query", resp.Output[3].Action.WebSearch.Query)
}

func TestAggregateStreamChunks_WebSearchTerminalSnapshotBackfillsID(t *testing.T) {
	t.Run("with terminal action", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_backfill_action","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","status":"completed","action":{"type":"search","query":"done query"}}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_backfill_action","object":"response","status":"completed","output":[{"id":"ws_1","type":"web_search_call","status":"completed","action":{"type":"search","sources":[{"type":"url","url":"https://example.com/source","title":"Source"}]}}]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 1)
		require.Equal(t, "ws_1", resp.Output[0].ID)
		require.NotNil(t, resp.Output[0].Action)
		require.NotNil(t, resp.Output[0].Action.WebSearch)
		require.Equal(t, "done query", resp.Output[0].Action.WebSearch.Query)
		require.Len(t, resp.Output[0].Action.WebSearch.Sources, 1)
		require.Equal(t, "https://example.com/source", resp.Output[0].Action.WebSearch.Sources[0].URL)
	})

	t.Run("without terminal action", func(t *testing.T) {
		body, _, err := AggregateStreamChunks(t.Context(), []*httpclient.StreamEvent{
			{Type: "response.created", Data: []byte(`{"type":"response.created","response":{"id":"resp_ws_backfill_no_action","object":"response","status":"in_progress","output":[]}}`)},
			{Type: "response.output_item.done", Data: []byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","status":"completed","action":{"type":"search","query":"keep query"}}}`)},
			{Type: "response.completed", Data: []byte(`{"type":"response.completed","response":{"id":"resp_ws_backfill_no_action","object":"response","status":"completed","output":[{"id":"ws_1","type":"web_search_call","status":"completed"}]}}`)},
		})
		require.NoError(t, err)

		var resp Response
		require.NoError(t, json.Unmarshal(body, &resp))
		require.Len(t, resp.Output, 1)
		require.Equal(t, "ws_1", resp.Output[0].ID)
		require.NotNil(t, resp.Output[0].Status)
		require.Equal(t, "completed", *resp.Output[0].Status)
		require.NotNil(t, resp.Output[0].Action)
		require.NotNil(t, resp.Output[0].Action.WebSearch)
		require.Equal(t, "keep query", resp.Output[0].Action.WebSearch.Query)
	})
}

func TestStreamAggregator_WebSearchTerminalSnapshotBackfillsIDMapping(t *testing.T) {
	agg := newStreamAggregator()

	var done StreamEvent
	require.NoError(t, json.Unmarshal([]byte(`{"type":"response.output_item.done","output_index":0,"item":{"type":"web_search_call","status":"completed","action":{"type":"search","query":"mapped query"}}}`), &done))
	agg.processEvent(&done)
	require.Len(t, agg.outputItems[0], 1)
	item := agg.outputItems[0][0]
	require.Empty(t, item.ID)

	var completed StreamEvent
	require.NoError(t, json.Unmarshal([]byte(`{"type":"response.completed","response":{"id":"resp_map","status":"completed","output":[{"id":"ws_mapped","type":"web_search_call","status":"completed"}]}}`), &completed))
	agg.processEvent(&completed)
	require.Equal(t, "ws_mapped", item.ID)
	require.Same(t, item, agg.outputItemsByID["ws_mapped"])
	require.NotNil(t, item.Action)
	require.NotNil(t, item.Action.WebSearch)
	require.Equal(t, "mapped query", item.Action.WebSearch.Query)
}
