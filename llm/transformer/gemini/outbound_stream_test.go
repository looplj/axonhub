package gemini

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/openai"
)

func TestOutboundTransformer_PreservesMultipartResponseOrder(t *testing.T) {
	ctx := context.Background()
	outbound := &OutboundTransformer{}
	inbound := NewInboundTransformer()
	parts := []*Part{
		{Text: "First illustration:"},
		{InlineData: &Blob{MIMEType: "image/png", Data: "aW1hZ2Ux"}},
		{Text: "Second illustration:"},
		{InlineData: &Blob{MIMEType: "image/png", Data: "aW1hZ2Uy"}},
		{Text: "The end."},
	}
	body := mustMarshal(&GenerateContentResponse{
		Candidates: []*Candidate{{
			Content:      &Content{Role: "model", Parts: parts},
			FinishReason: "STOP",
		}},
	})
	checkParts := func(t *testing.T, body []byte) {
		t.Helper()
		var response GenerateContentResponse
		require.NoError(t, json.Unmarshal(body, &response))
		require.Len(t, response.Candidates, 1)
		require.NotNil(t, response.Candidates[0].Content)
		require.Equal(t, parts, response.Candidates[0].Content.Parts)
	}

	t.Run("non-streaming response", func(t *testing.T) {
		response, err := outbound.TransformResponse(ctx, &httpclient.Response{StatusCode: 200, Body: body})
		require.NoError(t, err)
		result, err := inbound.TransformResponse(ctx, response)
		require.NoError(t, err)
		checkParts(t, result.Body)
	})

	t.Run("streaming response", func(t *testing.T) {
		upstream := streams.SliceStream([]*httpclient.StreamEvent{{Data: body}})
		response, err := outbound.TransformStream(ctx, nil, upstream)
		require.NoError(t, err)
		result, err := inbound.TransformStream(ctx, response)
		require.NoError(t, err)
		require.True(t, result.Next())
		checkParts(t, result.Current().Data)
		require.False(t, result.Next())
		require.NoError(t, result.Err())
	})
}

func TestOutboundTransformer_TransformStreamChunk(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	tests := []struct {
		name           string
		event          *httpclient.StreamEvent
		expectedResp   *llm.Response
		expectedErr    bool
		validateResult func(*testing.T, *llm.Response)
	}{
		{
			name:  "nil event returns nil",
			event: nil,
			validateResult: func(t *testing.T, resp *llm.Response) {
				require.Nil(t, resp)
			},
		},
		{
			name: "empty data returns nil",
			event: &httpclient.StreamEvent{
				Data: []byte{},
			},
			validateResult: func(t *testing.T, resp *llm.Response) {
				require.Nil(t, resp)
			},
		},
		{
			name: "[DONE] marker returns DoneResponse",
			event: &httpclient.StreamEvent{
				Data: []byte("[DONE]"),
			},
			validateResult: func(t *testing.T, resp *llm.Response) {
				require.NotNil(t, resp)
				require.Equal(t, "[DONE]", resp.Object)
			},
		},
		{
			name: "simple text response",
			event: &httpclient.StreamEvent{
				Data: mustMarshal(&GenerateContentResponse{
					ResponseID:   "resp-123",
					ModelVersion: "gemini-2.0-flash",
					Candidates: []*Candidate{
						{
							Index: 0,
							Content: &Content{
								Role: "model",
								Parts: []*Part{
									{Text: "Hello, world!"},
								},
							},
							FinishReason: "STOP",
						},
					},
					UsageMetadata: &UsageMetadata{
						PromptTokenCount:     10,
						CandidatesTokenCount: 5,
						TotalTokenCount:      15,
					},
				}),
			},
			validateResult: func(t *testing.T, resp *llm.Response) {
				require.NotNil(t, resp)
				require.Equal(t, "resp-123", resp.ID)
				require.Equal(t, "gemini-2.0-flash", resp.Model)
				require.Equal(t, "chat.completion.chunk", resp.Object)
				require.Len(t, resp.Choices, 1)
				require.NotNil(t, resp.Choices[0].Delta)
				require.NotNil(t, resp.Choices[0].Delta.Content.Content)
				require.Equal(t, "Hello, world!", *resp.Choices[0].Delta.Content.Content)
				require.NotNil(t, resp.Choices[0].FinishReason)
				require.Equal(t, "stop", *resp.Choices[0].FinishReason)
				require.NotNil(t, resp.Usage)
				require.Equal(t, int64(10), resp.Usage.PromptTokens)
				require.Equal(t, int64(5), resp.Usage.CompletionTokens)
			},
		},
		{
			name: "response with thinking content",
			event: &httpclient.StreamEvent{
				Data: mustMarshal(&GenerateContentResponse{
					ResponseID:   "resp-456",
					ModelVersion: "gemini-2.0-flash-thinking",
					Candidates: []*Candidate{
						{
							Index: 0,
							Content: &Content{
								Role: "model",
								Parts: []*Part{
									{Text: "Let me think about this...", Thought: true},
									{Text: "The answer is 42."},
								},
							},
							FinishReason: "STOP",
						},
					},
				}),
			},
			validateResult: func(t *testing.T, resp *llm.Response) {
				require.NotNil(t, resp)
				require.Len(t, resp.Choices, 1)
				require.NotNil(t, resp.Choices[0].Delta)
				require.NotNil(t, resp.Choices[0].Delta.ReasoningContent)
				require.Equal(t, "Let me think about this...", *resp.Choices[0].Delta.ReasoningContent)
				require.NotNil(t, resp.Choices[0].Delta.Content.Content)
				require.Equal(t, "The answer is 42.", *resp.Choices[0].Delta.Content.Content)
			},
		},
		{
			name: "response with function call",
			event: &httpclient.StreamEvent{
				Data: mustMarshal(&GenerateContentResponse{
					ResponseID:   "resp-789",
					ModelVersion: "gemini-2.0-flash",
					Candidates: []*Candidate{
						{
							Index: 0,
							Content: &Content{
								Role: "model",
								Parts: []*Part{
									{
										FunctionCall: &FunctionCall{
											ID:   "call-123",
											Name: "get_weather",
											Args: map[string]any{"location": "Tokyo"},
										},
									},
								},
							},
							FinishReason: "STOP",
						},
					},
				}),
			},
			validateResult: func(t *testing.T, resp *llm.Response) {
				require.NotNil(t, resp)
				require.Len(t, resp.Choices, 1)
				require.NotNil(t, resp.Choices[0].Delta)
				require.Len(t, resp.Choices[0].Delta.ToolCalls, 1)
				require.Equal(t, "call-123", resp.Choices[0].Delta.ToolCalls[0].ID)
				require.Equal(t, "get_weather", resp.Choices[0].Delta.ToolCalls[0].Function.Name)
				require.Contains(t, resp.Choices[0].Delta.ToolCalls[0].Function.Arguments, "Tokyo")
			},
		},
		{
			name: "invalid JSON returns error",
			event: &httpclient.StreamEvent{
				Data: []byte("invalid json"),
			},
			expectedErr: true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			resp, err := transformer.TransformStreamChunk(context.Background(), tt.event)

			if tt.expectedErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)

			if tt.validateResult != nil {
				tt.validateResult(t, resp)
			}
		})
	}
}

func TestOutboundTransformer_TransformStream(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	// Create test stream events
	events := []*httpclient.StreamEvent{
		{
			Data: mustMarshal(&GenerateContentResponse{
				ResponseID:   "resp-stream-1",
				ModelVersion: "gemini-2.0-flash",
				Candidates: []*Candidate{
					{
						Index: 0,
						Content: &Content{
							Role:  "model",
							Parts: []*Part{{Text: "Hello"}},
						},
					},
				},
			}),
		},
		{
			Data: mustMarshal(&GenerateContentResponse{
				ResponseID:   "resp-stream-1",
				ModelVersion: "gemini-2.0-flash",
				Candidates: []*Candidate{
					{
						Index: 0,
						Content: &Content{
							Role:  "model",
							Parts: []*Part{{Text: ", world!"}},
						},
						FinishReason: "STOP",
					},
				},
				UsageMetadata: &UsageMetadata{
					PromptTokenCount:     10,
					CandidatesTokenCount: 5,
					TotalTokenCount:      15,
				},
			}),
		},
	}

	// Create a stream from the events
	inputStream := streams.SliceStream(events)

	// Transform the stream
	outputStream, err := transformer.TransformStream(context.Background(), nil, inputStream)
	require.NoError(t, err)
	require.NotNil(t, outputStream)

	// Collect results
	var results []*llm.Response
	for outputStream.Next() {
		results = append(results, outputStream.Current())
	}

	require.NoError(t, outputStream.Err())

	// Verify results - streaming uses Delta instead of Message
	require.GreaterOrEqual(t, len(results), 2)
	require.NotNil(t, results[0].Choices[0].Delta)
	require.Equal(t, "Hello", *results[0].Choices[0].Delta.Content.Content)
	require.NotNil(t, results[1].Choices[0].Delta)
	require.Equal(t, ", world!", *results[1].Choices[0].Delta.Content.Content)
}

func TestOutboundTransformer_TransformStream_AllowsMissingResponseID(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	events := []*httpclient.StreamEvent{
		{
			Data: mustMarshal(&GenerateContentResponse{
				ModelVersion: "gemini-2.5-flash",
				Candidates: []*Candidate{{
					Index: 0,
					Content: &Content{
						Role:  "model",
						Parts: []*Part{{Text: "第一段"}},
					},
				}},
			}),
		},
		{
			Data: mustMarshal(&GenerateContentResponse{
				ModelVersion: "gemini-2.5-flash",
				Candidates: []*Candidate{{
					Index: 0,
					Content: &Content{
						Role:  "model",
						Parts: []*Part{{Text: "第二段"}},
					},
					FinishReason: "STOP",
				}},
			}),
		},
	}

	stream, err := transformer.TransformStream(context.Background(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	var responses []*llm.Response
	for stream.Next() {
		if response := stream.Current(); response != nil && response.Object != "[DONE]" {
			responses = append(responses, response)
		}
	}

	require.NoError(t, stream.Err())
	require.Len(t, responses, 2)
	require.NotEmpty(t, responses[0].ID)
	require.Equal(t, responses[0].ID, responses[1].ID)
}

func TestOutboundTransformer_TransformStream_ToolCallIndexAccumulation(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	// Create test stream events with tool calls across multiple events
	// This tests that tool call index accumulates across the entire stream
	events := []*httpclient.StreamEvent{
		{
			Data: mustMarshal(&GenerateContentResponse{
				ResponseID:   "resp-tool-stream-1",
				ModelVersion: "gemini-2.0-flash",
				Candidates: []*Candidate{
					{
						Index: 0,
						Content: &Content{
							Role: "model",
							Parts: []*Part{
								{
									FunctionCall: &FunctionCall{
										ID:   "call-1",
										Name: "get_weather",
										Args: map[string]any{"location": "Tokyo"},
									},
								},
							},
						},
					},
				},
			}),
		},
		{
			Data: mustMarshal(&GenerateContentResponse{
				ResponseID:   "resp-tool-stream-1",
				ModelVersion: "gemini-2.0-flash",
				Candidates: []*Candidate{
					{
						Index: 0,
						Content: &Content{
							Role: "model",
							Parts: []*Part{
								{
									FunctionCall: &FunctionCall{
										ID:   "call-2",
										Name: "get_time",
										Args: map[string]any{"timezone": "JST"},
									},
								},
							},
						},
						FinishReason: "STOP",
					},
				},
			}),
		},
	}

	// Create a stream from the events
	inputStream := streams.SliceStream(events)

	// Transform the stream
	outputStream, err := transformer.TransformStream(context.Background(), nil, inputStream)
	require.NoError(t, err)
	require.NotNil(t, outputStream)

	// Collect results
	var results []*llm.Response

	for outputStream.Next() {
		resp := outputStream.Current()
		if resp != nil {
			results = append(results, resp)
		}
	}

	require.NoError(t, outputStream.Err())

	// Filter out [DONE] response
	var toolCallResults []*llm.Response

	for _, r := range results {
		if r.Object != "[DONE]" {
			toolCallResults = append(toolCallResults, r)
		}
	}

	// Verify we have 2 tool call responses
	require.Len(t, toolCallResults, 2)

	// First event: tool call with index 0
	require.Len(t, toolCallResults[0].Choices[0].Delta.ToolCalls, 1)
	require.Equal(t, 0, toolCallResults[0].Choices[0].Delta.ToolCalls[0].Index)
	require.Equal(t, "call-1", toolCallResults[0].Choices[0].Delta.ToolCalls[0].ID)
	require.Equal(t, "get_weather", toolCallResults[0].Choices[0].Delta.ToolCalls[0].Function.Name)

	// Second event: tool call with index 1 (accumulated from previous event)
	require.Len(t, toolCallResults[1].Choices[0].Delta.ToolCalls, 1)
	require.Equal(t, 1, toolCallResults[1].Choices[0].Delta.ToolCalls[0].Index)
	require.Equal(t, "call-2", toolCallResults[1].Choices[0].Delta.ToolCalls[0].ID)
	require.Equal(t, "get_time", toolCallResults[1].Choices[0].Delta.ToolCalls[0].Function.Name)
}

func TestOutboundTransformer_TransformStream_MultipleToolCallsInSingleEvent(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	// Create test stream event with multiple tool calls in a single event
	events := []*httpclient.StreamEvent{
		{
			Data: mustMarshal(&GenerateContentResponse{
				ResponseID:   "resp-multi-tool-1",
				ModelVersion: "gemini-2.0-flash",
				Candidates: []*Candidate{
					{
						Index: 0,
						Content: &Content{
							Role: "model",
							Parts: []*Part{
								{
									FunctionCall: &FunctionCall{
										ID:   "call-a",
										Name: "func_a",
										Args: map[string]any{"param": "value_a"},
									},
								},
								{
									FunctionCall: &FunctionCall{
										ID:   "call-b",
										Name: "func_b",
										Args: map[string]any{"param": "value_b"},
									},
								},
							},
						},
						FinishReason: "STOP",
					},
				},
			}),
		},
	}

	// Create a stream from the events
	inputStream := streams.SliceStream(events)

	// Transform the stream
	outputStream, err := transformer.TransformStream(context.Background(), nil, inputStream)
	require.NoError(t, err)
	require.NotNil(t, outputStream)

	// Collect results
	var results []*llm.Response

	for outputStream.Next() {
		resp := outputStream.Current()
		if resp != nil && resp.Object != "[DONE]" {
			results = append(results, resp)
		}
	}

	require.NoError(t, outputStream.Err())
	require.Len(t, results, 1)

	// Verify both tool calls have correct indices within the same event
	require.Len(t, results[0].Choices[0].Delta.ToolCalls, 2)
	require.Equal(t, 0, results[0].Choices[0].Delta.ToolCalls[0].Index)
	require.Equal(t, "call-a", results[0].Choices[0].Delta.ToolCalls[0].ID)
	require.Equal(t, 1, results[0].Choices[0].Delta.ToolCalls[1].Index)
	require.Equal(t, "call-b", results[0].Choices[0].Delta.ToolCalls[1].ID)
}

func TestOutboundTransformer_AggregateStreamChunks(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	tests := []struct {
		name           string
		chunks         []*httpclient.StreamEvent
		validateResult func(*testing.T, []byte, llm.ResponseMeta)
		expectedErr    bool
	}{
		{
			name:   "empty chunks returns empty response",
			chunks: nil,
			validateResult: func(t *testing.T, data []byte, meta llm.ResponseMeta) {
				var resp llm.Response

				err := json.Unmarshal(data, &resp)
				require.NoError(t, err)
			},
		},
		{
			name: "aggregate simple text chunks",
			chunks: []*httpclient.StreamEvent{
				{
					Data: mustMarshal(&GenerateContentResponse{
						ResponseID:   "resp-agg-1",
						ModelVersion: "gemini-2.0-flash",
						Candidates: []*Candidate{
							{
								Index: 0,
								Content: &Content{
									Role:  "model",
									Parts: []*Part{{Text: "Hello"}},
								},
							},
						},
					}),
				},
				{
					Data: mustMarshal(&GenerateContentResponse{
						ResponseID:   "resp-agg-1",
						ModelVersion: "gemini-2.0-flash",
						Candidates: []*Candidate{
							{
								Index: 0,
								Content: &Content{
									Role:  "model",
									Parts: []*Part{{Text: ", world!"}},
								},
								FinishReason: "STOP",
							},
						},
						UsageMetadata: &UsageMetadata{
							PromptTokenCount:     10,
							CandidatesTokenCount: 5,
							TotalTokenCount:      15,
						},
					}),
				},
			},
			validateResult: func(t *testing.T, data []byte, meta llm.ResponseMeta) {
				// First parse as Gemini format
				var geminiResp GenerateContentResponse

				err := json.Unmarshal(data, &geminiResp)
				require.NoError(t, err)

				// Convert to LLM format (non-streaming for aggregated result)
				llmResp := convertGeminiToLLMResponse(&geminiResp, false)

				require.Equal(t, "resp-agg-1", llmResp.ID)
				require.Len(t, llmResp.Choices, 1)
				require.NotNil(t, llmResp.Choices[0].Message.Content.Content)
				require.Equal(t, "Hello, world!", *llmResp.Choices[0].Message.Content.Content)
				require.NotNil(t, llmResp.Usage)
				require.Equal(t, int64(10), llmResp.Usage.PromptTokens)
			},
		},
		{
			name: "aggregate with thinking content",
			chunks: []*httpclient.StreamEvent{
				{
					Data: mustMarshal(&GenerateContentResponse{
						ResponseID:   "resp-think-1",
						ModelVersion: "gemini-2.0-flash-thinking",
						Candidates: []*Candidate{
							{
								Index: 0,
								Content: &Content{
									Role:  "model",
									Parts: []*Part{{Text: "Let me think...", Thought: true}},
								},
							},
						},
					}),
				},
				{
					Data: mustMarshal(&GenerateContentResponse{
						ResponseID:   "resp-think-1",
						ModelVersion: "gemini-2.0-flash-thinking",
						Candidates: []*Candidate{
							{
								Index: 0,
								Content: &Content{
									Role:  "model",
									Parts: []*Part{{Text: "The answer is 42."}},
								},
								FinishReason: "STOP",
							},
						},
					}),
				},
			},
			validateResult: func(t *testing.T, data []byte, meta llm.ResponseMeta) {
				// First parse as Gemini format
				var geminiResp GenerateContentResponse

				err := json.Unmarshal(data, &geminiResp)
				require.NoError(t, err)

				// Convert to LLM format (non-streaming for aggregated result)
				llmResp := convertGeminiToLLMResponse(&geminiResp, false)

				require.Len(t, llmResp.Choices, 1)
				require.NotNil(t, llmResp.Choices[0].Message.ReasoningContent)
				require.Equal(t, "Let me think...", *llmResp.Choices[0].Message.ReasoningContent)
				require.NotNil(t, llmResp.Choices[0].Message.Content.Content)
				require.Equal(t, "The answer is 42.", *llmResp.Choices[0].Message.Content.Content)
			},
		},
		{
			name: "aggregate with tool calls",
			chunks: []*httpclient.StreamEvent{
				{
					Data: mustMarshal(&GenerateContentResponse{
						ResponseID:   "resp-tool-1",
						ModelVersion: "gemini-2.0-flash",
						Candidates: []*Candidate{
							{
								Index: 0,
								Content: &Content{
									Role: "model",
									Parts: []*Part{
										{
											FunctionCall: &FunctionCall{
												ID:   "call-1",
												Name: "get_weather",
												Args: map[string]any{"location": "Tokyo"},
											},
										},
									},
								},
								FinishReason: "STOP",
							},
						},
					}),
				},
			},
			validateResult: func(t *testing.T, data []byte, meta llm.ResponseMeta) {
				// First parse as Gemini format
				var geminiResp GenerateContentResponse

				err := json.Unmarshal(data, &geminiResp)
				require.NoError(t, err)

				// Convert to LLM format (non-streaming for aggregated result)
				llmResp := convertGeminiToLLMResponse(&geminiResp, false)

				require.Len(t, llmResp.Choices, 1)
				require.Len(t, llmResp.Choices[0].Message.ToolCalls, 1)
				require.Equal(t, "call-1", llmResp.Choices[0].Message.ToolCalls[0].ID)
				require.Equal(t, "get_weather", llmResp.Choices[0].Message.ToolCalls[0].Function.Name)
			},
		},
		{
			name: "skip [DONE] marker",
			chunks: []*httpclient.StreamEvent{
				{
					Data: mustMarshal(&GenerateContentResponse{
						ResponseID:   "resp-done-1",
						ModelVersion: "gemini-2.0-flash",
						Candidates: []*Candidate{
							{
								Index: 0,
								Content: &Content{
									Role:  "model",
									Parts: []*Part{{Text: "Hello"}},
								},
								FinishReason: "STOP",
							},
						},
					}),
				},
				{
					Data: []byte("[DONE]"),
				},
			},
			validateResult: func(t *testing.T, data []byte, meta llm.ResponseMeta) {
				// First parse as Gemini format
				var geminiResp GenerateContentResponse

				err := json.Unmarshal(data, &geminiResp)
				require.NoError(t, err)

				// Convert to LLM format (non-streaming for aggregated result)
				llmResp := convertGeminiToLLMResponse(&geminiResp, false)

				require.Len(t, llmResp.Choices, 1)
				require.Equal(t, "Hello", *llmResp.Choices[0].Message.Content.Content)
			},
		},
		{
			name: "skip invalid JSON chunks",
			chunks: []*httpclient.StreamEvent{
				{
					Data: []byte("invalid json"),
				},
				{
					Data: mustMarshal(&GenerateContentResponse{
						ResponseID:   "resp-skip-1",
						ModelVersion: "gemini-2.0-flash",
						Candidates: []*Candidate{
							{
								Index: 0,
								Content: &Content{
									Role:  "model",
									Parts: []*Part{{Text: "Valid response"}},
								},
								FinishReason: "STOP",
							},
						},
					}),
				},
			},
			validateResult: func(t *testing.T, data []byte, meta llm.ResponseMeta) {
				// First parse as Gemini format
				var geminiResp GenerateContentResponse

				err := json.Unmarshal(data, &geminiResp)
				require.NoError(t, err)

				// Convert to LLM format (non-streaming for aggregated result)
				llmResp := convertGeminiToLLMResponse(&geminiResp, false)

				require.Len(t, llmResp.Choices, 1)
				require.Equal(t, "Valid response", *llmResp.Choices[0].Message.Content.Content)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			data, meta, err := transformer.AggregateStreamChunks(context.Background(), nil, tt.chunks)

			if tt.expectedErr {
				require.Error(t, err)
				return
			}

			require.NoError(t, err)

			if tt.validateResult != nil {
				tt.validateResult(t, data, meta)
			}
		})
	}
}

func TestOutboundTransformer_TransformStreamChunk_FinishReasons(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	tests := []struct {
		name                 string
		geminiFinishReason   string
		expectedFinishReason string
	}{
		{"STOP to stop", "STOP", "stop"},
		{"MAX_TOKENS to length", "MAX_TOKENS", "length"},
		{"SAFETY to content_filter", "SAFETY", "content_filter"},
		{"RECITATION to content_filter", "RECITATION", "content_filter"},
		{"LANGUAGE to content_filter", "LANGUAGE", "content_filter"},
		{"BLOCKLIST to content_filter", "BLOCKLIST", "content_filter"},
		{"PROHIBITED_CONTENT to content_filter", "PROHIBITED_CONTENT", "content_filter"},
		{"SPII to content_filter", "SPII", "content_filter"},
		{"IMAGE_SAFETY to content_filter", "IMAGE_SAFETY", "content_filter"},
		{"IMAGE_PROHIBITED_CONTENT to content_filter", "IMAGE_PROHIBITED_CONTENT", "content_filter"},
		{"IMAGE_RECITATION to content_filter", "IMAGE_RECITATION", "content_filter"},
		{"unknown to stop", "UNKNOWN", "stop"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			event := &httpclient.StreamEvent{
				Data: mustMarshal(&GenerateContentResponse{
					ResponseID: "test-response-id",
					Candidates: []*Candidate{
						{
							Index: 0,
							Content: &Content{
								Role:  "model",
								Parts: []*Part{{Text: "test"}},
							},
							FinishReason: tt.geminiFinishReason,
						},
					},
				}),
			}

			resp, err := transformer.TransformStreamChunk(context.Background(), event)
			require.NoError(t, err)
			require.NotNil(t, resp)
			require.NotNil(t, resp.Choices[0].FinishReason)
			require.Equal(t, tt.expectedFinishReason, *resp.Choices[0].FinishReason)
		})
	}
}

func TestOutboundTransformer_TransformStream_FinishReasonAfterEarlierToolCall(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	functionCall := func(name string) *Content {
		return &Content{
			Role:  "model",
			Parts: []*Part{{FunctionCall: &FunctionCall{ID: "call-" + name, Name: name, Args: map[string]any{}}}},
		}
	}
	text := &Content{Role: "model", Parts: []*Part{{Text: "Hello"}}}

	tests := []struct {
		name     string
		chunks   [][]*Candidate
		expected map[int]string
	}{
		{
			// Shape of testdata/gemini-tool2.stream.jsonl: STOP arrives in a chunk without parts.
			name: "STOP in a later chunk than the function call",
			chunks: [][]*Candidate{
				{{Index: 0, Content: functionCall("get_weather")}},
				{{Index: 0, FinishReason: "STOP"}},
			},
			expected: map[int]string{0: "tool_calls"},
		},
		{
			name: "each candidate keeps its own finish reason",
			chunks: [][]*Candidate{
				{{Index: 0, Content: functionCall("get_weather")}, {Index: 1, Content: text}},
				{{Index: 0, FinishReason: "STOP"}, {Index: 1, FinishReason: "STOP"}},
			},
			expected: map[int]string{0: "tool_calls", 1: "stop"},
		},
		{
			name: "MAX_TOKENS after a function call stays length",
			chunks: [][]*Candidate{
				{{Index: 0, Content: functionCall("get_weather")}},
				{{Index: 0, FinishReason: "MAX_TOKENS"}},
			},
			expected: map[int]string{0: "length"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			events := make([]*httpclient.StreamEvent, 0, len(tt.chunks))
			for _, candidates := range tt.chunks {
				events = append(events, &httpclient.StreamEvent{
					Data: mustMarshal(&GenerateContentResponse{ResponseID: "resp-split-finish", Candidates: candidates}),
				})
			}

			stream, err := transformer.TransformStream(context.Background(), nil, streams.SliceStream(events))
			require.NoError(t, err)

			finishReasons := map[int]string{}
			for stream.Next() {
				resp := stream.Current()
				if resp == nil {
					continue
				}

				for _, choice := range resp.Choices {
					if choice.FinishReason != nil {
						finishReasons[choice.Index] = *choice.FinishReason
					}
				}
			}

			require.NoError(t, stream.Err())
			require.Equal(t, tt.expected, finishReasons)
		})
	}
}

func TestOutboundTransformer_StreamTransformation_WithTestData(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	tests := []struct {
		name               string
		inputStreamFile    string
		expectedStreamFile string
		expectedAggregated func(t *testing.T, result *llm.Response)
	}{
		{
			name:               "stream transformation with stop finish reason",
			inputStreamFile:    "gemini-stop.stream.jsonl",
			expectedStreamFile: "llm-stop.stream.jsonl",
			expectedAggregated: func(t *testing.T, result *llm.Response) {
				t.Helper()
				require.Equal(t, "resp-gemini-stop-1", result.ID)
				require.Equal(t, "gemini-2.0-flash", result.Model)
				require.Equal(t, "chat.completion", result.Object)
				require.Len(t, result.Choices, 1)
				require.NotNil(t, result.Choices[0].Message)
				require.NotNil(t, result.Choices[0].Message.Content.Content)
				require.Equal(t, "Hello, world!", *result.Choices[0].Message.Content.Content)
				require.NotNil(t, result.Choices[0].FinishReason)
				require.Equal(t, "stop", *result.Choices[0].FinishReason)

				// Verify usage
				require.NotNil(t, result.Usage)
				require.Equal(t, int64(10), result.Usage.PromptTokens)
				require.Equal(t, int64(5), result.Usage.CompletionTokens)
			},
		},
		{
			name:               "stream transformation with tool calls",
			inputStreamFile:    "gemini-tool.stream.jsonl",
			expectedStreamFile: "llm-tool.stream.jsonl",
			expectedAggregated: func(t *testing.T, result *llm.Response) {
				t.Helper()
				require.Equal(t, "resp-gemini-tool-1", result.ID)
				require.Len(t, result.Choices, 1)

				// Should have tool calls (when tool calls present, content is nil per aggregator logic)
				require.Len(t, result.Choices[0].Message.ToolCalls, 1)
				require.Equal(t, "get_weather", result.Choices[0].Message.ToolCalls[0].Function.Name)
				require.Contains(t, result.Choices[0].Message.ToolCalls[0].Function.Arguments, "Tokyo")

				require.NotNil(t, result.Choices[0].FinishReason)
				require.Equal(t, "tool_calls", *result.Choices[0].FinishReason)
			},
		},
		{
			name:               "stream transformation with thinking content",
			inputStreamFile:    "gemini-think.stream.jsonl",
			expectedStreamFile: "llm-think.stream.jsonl",
			expectedAggregated: func(t *testing.T, result *llm.Response) {
				t.Helper()
				require.Equal(t, "resp-gemini-think-1", result.ID)
				require.Len(t, result.Choices, 1)

				// Should have reasoning content
				require.NotNil(t, result.Choices[0].Message.ReasoningContent)
				require.Contains(t, *result.Choices[0].Message.ReasoningContent, "think")

				// Should have text content
				require.NotNil(t, result.Choices[0].Message.Content.Content)
				require.Equal(t, "The answer is 42.", *result.Choices[0].Message.Content.Content)

				require.NotNil(t, result.Choices[0].FinishReason)
				require.Equal(t, "stop", *result.Choices[0].FinishReason)
			},
		},
		{
			name:               "stream transformation with parallel tool calls",
			inputStreamFile:    "gemini-parallel_tool.stream.jsonl",
			expectedStreamFile: "llm-parallel_tool.stream.jsonl",
			expectedAggregated: func(t *testing.T, result *llm.Response) {
				t.Helper()
				require.Equal(t, "resp-gemini-parallel-1", result.ID)
				require.Len(t, result.Choices, 1)

				// Should have 2 tool calls with correct indices
				require.Len(t, result.Choices[0].Message.ToolCalls, 2)
				require.Equal(t, 0, result.Choices[0].Message.ToolCalls[0].Index)
				require.Equal(t, "get_weather", result.Choices[0].Message.ToolCalls[0].Function.Name)
				require.Equal(t, 1, result.Choices[0].Message.ToolCalls[1].Index)
				require.Equal(t, "get_time", result.Choices[0].Message.ToolCalls[1].Function.Name)

				require.NotNil(t, result.Choices[0].FinishReason)
				require.Equal(t, "tool_calls", *result.Choices[0].FinishReason)
			},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			// Load Gemini format stream events
			geminiEvents, err := loadGeminiStreamChunks(t, tt.inputStreamFile)
			require.NoError(t, err)

			// Create a mock stream from Gemini events
			mockStream := streams.SliceStream(geminiEvents)

			// Transform the stream (Gemini -> LLM)
			transformedStream, err := transformer.TransformStream(t.Context(), nil, mockStream)
			require.NoError(t, err)

			// Collect all transformed responses
			var actualResponses []*llm.Response

			for transformedStream.Next() {
				resp := transformedStream.Current()
				if resp != nil {
					actualResponses = append(actualResponses, resp)
				}
			}

			require.NoError(t, transformedStream.Err())

			// Test aggregation
			aggregatedBytes, meta, err := transformer.AggregateStreamChunks(t.Context(), nil, geminiEvents)
			require.NoError(t, err)
			require.NotEmpty(t, meta.ID)

			// First parse as Gemini format
			var geminiResp GenerateContentResponse

			err = json.Unmarshal(aggregatedBytes, &geminiResp)
			require.NoError(t, err)

			// Convert to LLM format (non-streaming for aggregated result)
			aggregatedResp := convertGeminiToLLMResponse(&geminiResp, false)

			// Run custom validation if provided
			if tt.expectedAggregated != nil {
				tt.expectedAggregated(t, aggregatedResp)
			}
		})
	}
}

// loadGeminiStreamChunks loads Gemini stream chunks from a JSONL file in testdata directory.
func loadGeminiStreamChunks(t *testing.T, filename string) ([]*httpclient.StreamEvent, error) {
	t.Helper()

	file, err := os.Open("testdata/" + filename)
	if err != nil {
		return nil, err
	}
	defer file.Close()

	var chunks []*httpclient.StreamEvent

	scanner := bufio.NewScanner(file)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}

		var temp struct {
			LastEventID string `json:"LastEventID"`
			Type        string `json:"Type"`
			Data        string `json:"Data"`
		}

		if err := json.Unmarshal([]byte(line), &temp); err != nil {
			return nil, err
		}

		chunks = append(chunks, &httpclient.StreamEvent{
			LastEventID: temp.LastEventID,
			Type:        temp.Type,
			Data:        []byte(temp.Data),
		})
	}

	return chunks, scanner.Err()
}

// Helper function to marshal JSON for tests.
func mustMarshal(v any) []byte {
	data, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}

	return data
}

// Ensure lo is used to satisfy linter.
var _ = lo.ToPtr[string]

func TestOutboundTransformer_PreservesMultipartThoughts(t *testing.T) {
	body := []byte(`{
		"responseId":"multipart-thoughts",
		"modelVersion":"gemini-2.5-pro",
		"candidates":[
			{"index":0,"content":{"role":"model","parts":[
				{"thought":true,"text":"First step.\n"},
				{"text":"The answer is 42."},
				{"thought":true,"text":"第二步。"},
				{"thought":true,"text":""}
			]},"finishReason":"STOP"},
			{"index":1,"content":{"role":"model","parts":[
				{"text":"Alternative answer."}
			]},"finishReason":"STOP"}
		],
		"usageMetadata":{"promptTokenCount":10,"candidatesTokenCount":5,"thoughtsTokenCount":3,"totalTokenCount":18}
	}`)

	for _, mode := range []string{"response", "stream"} {
		t.Run(mode, func(t *testing.T) {
			transformer, err := NewOutboundTransformer("", "")
			require.NoError(t, err)

			var resp *llm.Response
			if mode == "response" {
				resp, err = transformer.TransformResponse(context.Background(), &httpclient.Response{
					StatusCode: 200,
					Body:       body,
				})
				require.NoError(t, err)
			} else {
				input := streams.SliceStream([]*httpclient.StreamEvent{
					{Data: body},
					{Data: []byte(`{"candidates":[{"index":0,"content":{"role":"model","parts":[{"thought":true,"text":"Next chunk."}]}}]}`)},
				})
				output, err := transformer.TransformStream(context.Background(), nil, input)
				require.NoError(t, err)
				defer output.Close()

				var responses []*llm.Response
				for output.Next() {
					responses = append(responses, output.Current())
				}
				require.NoError(t, output.Err())
				require.Len(t, responses, 3)
				require.NotNil(t, responses[1].Choices[0].Delta.ReasoningContent)
				require.Equal(t, "Next chunk.", *responses[1].Choices[0].Delta.ReasoningContent)
				require.Equal(t, llm.DoneResponse, responses[2])
				resp = responses[0]
			}

			require.Len(t, resp.Choices, 2)
			message := resp.Choices[0].Message
			alternative := resp.Choices[1].Message
			if mode == "stream" {
				message = resp.Choices[0].Delta
				alternative = resp.Choices[1].Delta
			}
			require.NotNil(t, message)
			require.NotNil(t, message.ReasoningContent)
			require.Equal(t, "First step.\n第二步。", *message.ReasoningContent)
			require.Equal(t, lo.ToPtr("The answer is 42."), message.Content.Content)
			require.NotNil(t, alternative)
			require.Nil(t, alternative.ReasoningContent)
			require.Equal(t, lo.ToPtr("Alternative answer."), alternative.Content.Content)
			require.Equal(t, lo.ToPtr("stop"), resp.Choices[0].FinishReason)
			require.NotNil(t, resp.Usage)
			require.Equal(t, int64(10), resp.Usage.PromptTokens)
			require.Equal(t, int64(8), resp.Usage.CompletionTokens)
			require.Equal(t, int64(18), resp.Usage.TotalTokens)
		})
	}
}

func TestOutboundTransformer_ChatCompletionsToolCallArguments(t *testing.T) {
	body := []byte(`{
		"candidates":[{"index":0,"content":{"role":"model","parts":[
			{"functionCall":{"name":"get_time"}},
			{"functionCall":{"name":"get_date","args":null}},
			{"functionCall":{"name":"get_status","args":{}}},
			{"functionCall":{"name":"get_weather","args":{"city":"Toronto"}}}
		]},"finishReason":"STOP"}]
	}`)

	outbound, err := NewOutboundTransformer("", "")
	require.NoError(t, err)
	inbound := openai.NewInboundTransformer()

	check := func(t *testing.T, message *openai.Message) {
		t.Helper()
		require.NotNil(t, message)
		var calls []openai.FunctionCall
		for _, call := range message.ToolCalls {
			calls = append(calls, call.Function)
		}
		require.Equal(t, []openai.FunctionCall{
			{Name: "get_time", Arguments: "{}"},
			{Name: "get_date", Arguments: "{}"},
			{Name: "get_status", Arguments: "{}"},
			{Name: "get_weather", Arguments: `{"city":"Toronto"}`},
		}, calls)
	}

	t.Run("response", func(t *testing.T) {
		response, err := outbound.TransformResponse(t.Context(), &httpclient.Response{StatusCode: 200, Body: body})
		require.NoError(t, err)
		wire, err := inbound.TransformResponse(t.Context(), response)
		require.NoError(t, err)
		var completion openai.Response
		require.NoError(t, json.Unmarshal(wire.Body, &completion))
		require.Len(t, completion.Choices, 1)
		check(t, completion.Choices[0].Message)
	})

	t.Run("stream", func(t *testing.T) {
		input := streams.SliceStream([]*httpclient.StreamEvent{{Data: body}})
		converted, err := outbound.TransformStream(t.Context(), nil, input)
		require.NoError(t, err)
		wire, err := inbound.TransformStream(t.Context(), converted)
		require.NoError(t, err)
		defer wire.Close()
		require.True(t, wire.Next())
		var chunk openai.Response
		require.NoError(t, json.Unmarshal(wire.Current().Data, &chunk))
		require.Len(t, chunk.Choices, 1)
		check(t, chunk.Choices[0].Delta)
	})
}

func TestOutboundTransformer_TransformStream_ErrorChunk(t *testing.T) {
	transformer := &OutboundTransformer{
		config: Config{
			BaseURL:    DefaultBaseURL,
			APIVersion: DefaultAPIVersion,
		},
	}

	events := []*httpclient.StreamEvent{
		{
			Data: mustMarshal(&GenerateContentResponse{
				ResponseID: "resp-stream-err",
				Candidates: []*Candidate{
					{
						Index: 0,
						Content: &Content{
							Role:  "model",
							Parts: []*Part{{Text: "Hello"}},
						},
					},
				},
			}),
		},
		{
			Data: []byte(`{"error":{"code":503,"message":"The model is overloaded.","status":"UNAVAILABLE"}}`),
		},
	}

	outputStream, err := transformer.TransformStream(context.Background(), nil, streams.SliceStream(events))
	require.NoError(t, err)

	var results []*llm.Response
	for outputStream.Next() {
		results = append(results, outputStream.Current())
	}

	require.Len(t, results, 1)
	require.Equal(t, "Hello", *results[0].Choices[0].Delta.Content.Content)

	var respErr *llm.ResponseError
	require.ErrorAs(t, outputStream.Err(), &respErr)
	require.Equal(t, 503, respErr.StatusCode)
	require.Equal(t, "The model is overloaded.", respErr.Detail.Message)
	require.Equal(t, "UNAVAILABLE", respErr.Detail.Type)
	require.Equal(t, "503", respErr.Detail.Code)
}
