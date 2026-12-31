package orchestrator

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/mistral"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
	responsestransformer "github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func testHTTPStream(events []*httpclient.StreamEvent) streams.Stream[*httpclient.StreamEvent] {
	return streams.SliceStream(events)
}

// === captureRawProviderResponse tests ===

func TestCaptureRawProviderResponse_StoresResponse(t *testing.T) {
	ctx := context.Background()
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{
			Channel: &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "test",
					Settings: &objects.ChannelSettings{
						PassThroughBody: lo.ToPtr(true),
					},
				},
			},
		},
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	mw := captureRawProviderResponse(outbound)
	resp := &httpclient.Response{StatusCode: 200, Body: []byte("ok")}

	result, err := mw.OnOutboundRawResponse(ctx, resp)
	require.NoError(t, err)
	assert.Equal(t, resp, result)
	assert.Equal(t, resp, state.RawProviderResponse)
}

// === applyPassThroughResponse tests ===

func TestApplyPassThroughResponse_Disabled(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{ID: 1, Name: "test"},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	mw := applyPassThroughResponse(outbound)
	transformed := &httpclient.Response{StatusCode: 200, Body: []byte("transformed")}
	state.RawProviderResponse = &httpclient.Response{StatusCode: 200, Body: []byte("raw")}

	result, err := mw.OnInboundRawResponse(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, transformed, result)
}

func TestApplyPassThroughResponse_Enabled_ReturnsRaw(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: nil,
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion},
		state:   state,
	}

	mw := applyPassThroughResponse(outbound)
	transformed := &httpclient.Response{StatusCode: 200, Body: []byte("transformed")}
	rawResp := &httpclient.Response{
		StatusCode: 200,
		Body:       []byte("raw"),
	}
	state.RawProviderResponse = rawResp

	result, err := mw.OnInboundRawResponse(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, rawResp, result)
}

func TestApplyPassThroughResponse_ResponsePolicy(t *testing.T) {
	tests := []struct {
		name       string
		allow      bool
		expectBody string
	}{
		{name: "allowed restores raw response", allow: true, expectBody: "raw"},
		{name: "vetoed keeps transformed response", allow: false, expectBody: "transformed"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "test",
					Settings: &objects.ChannelSettings{
						PassThroughBody: lo.ToPtr(true),
					},
				},
			}
			llmReq := &llm.Request{
				APIFormat: llm.APIFormatTypeSafeSystemOne,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatTypeSafeSystemOne),
					Body:      []byte(`{"model":"@cf/cloudflare/clef","questions":{}}`),
				},
			}
			rawProviderReq := &httpclient.Request{
				APIFormat: string(llm.APIFormatTypeSafeSystemOne),
			}
			state := &PersistenceState{
				CurrentCandidate:   &ChannelModelsCandidate{Channel: channel},
				LlmRequest:         llmReq,
				RawProviderRequest: rawProviderReq,
				RawProviderResponse: &httpclient.Response{
					StatusCode: http.StatusOK,
					Body:       []byte("raw"),
				},
			}
			policy := &passthroughResponsePolicyOutbound{
				passthroughOutbound: passthroughOutbound{format: llm.APIFormatTypeSafeSystemOne},
				allow:               tt.allow,
			}
			outbound := &PersistentOutboundTransformer{
				wrapped: policy,
				state:   state,
			}

			transformed := &httpclient.Response{StatusCode: http.StatusOK, Body: []byte("transformed")}
			result, err := applyPassThroughResponse(outbound).OnInboundRawResponse(ctx, transformed)
			require.NoError(t, err)
			assert.Equal(t, tt.expectBody, string(result.Body))
			assert.Same(t, llmReq, policy.gotLlmReq)
			assert.Same(t, rawProviderReq, policy.gotProviderReq)
		})
	}
}

func TestApplyPassThroughResponse_MismatchedAPIFormat(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest:       &llm.Request{APIFormat: llm.APIFormatOpenAIChatCompletion},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatAnthropicMessage),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion},
		state:   state,
	}

	mw := applyPassThroughResponse(outbound)
	transformed := &httpclient.Response{StatusCode: 200, Body: []byte("transformed")}
	rawResp := &httpclient.Response{
		StatusCode: 200,
		Body:       []byte("raw"),
	}
	state.RawProviderResponse = rawResp

	result, err := mw.OnInboundRawResponse(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, transformed, result, "return transformed when formats mismatch")
}

func TestApplyPassThroughResponse_NilLlmRequest(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	mw := applyPassThroughResponse(outbound)
	transformed := &httpclient.Response{StatusCode: 200, Body: []byte("transformed")}
	state.RawProviderResponse = &httpclient.Response{
		StatusCode: 200,
		Body:       []byte("raw"),
	}

	result, err := mw.OnInboundRawResponse(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, transformed, result)
}

func TestApplyPassThroughResponse_UsesRawProviderRequestAPIFormat(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: nil,
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatAnthropicMessage},
		state:   state,
	}

	mw := applyPassThroughResponse(outbound)
	transformed := &httpclient.Response{StatusCode: 200, Body: []byte("transformed")}
	rawResp := &httpclient.Response{
		StatusCode: 200,
		Body:       []byte("raw"),
		Request:    &httpclient.Request{APIFormat: string(llm.APIFormatAnthropicMessage)},
	}
	state.RawProviderResponse = rawResp

	result, err := mw.OnInboundRawResponse(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, rawResp, result)
}

func TestResponsesCrossTransportBodyPreservation(t *testing.T) {
	tests := []struct {
		name   string
		source llm.APIFormat
		target llm.APIFormat
	}{
		{name: "http to http", source: llm.APIFormatOpenAIResponse, target: llm.APIFormatOpenAIResponse},
		{name: "websocket to websocket", source: llm.APIFormatOpenAIResponseWebSocket, target: llm.APIFormatOpenAIResponseWebSocket},
		{name: "websocket to http", source: llm.APIFormatOpenAIResponseWebSocket, target: llm.APIFormatOpenAIResponse},
		{name: "http to websocket", source: llm.APIFormatOpenAIResponse, target: llm.APIFormatOpenAIResponseWebSocket},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &biz.Channel{Channel: &ent.Channel{
				ID:       1,
				Name:     "responses",
				Settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)},
			}}
			state := &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest: &llm.Request{
					APIFormat:  tt.source,
					Model:      "mapped-model",
					RawRequest: &httpclient.Request{APIFormat: tt.source.String(), Body: []byte(`{"model":"client-model","input":[{"type":"function_call_output","call_id":"call_provider","output":"tool-value","item_id":"item_provider"}],"provider_canary":"keep"}`)},
				},
				RawProviderRequest: &httpclient.Request{APIFormat: tt.target.String()},
			}
			outbound := &PersistentOutboundTransformer{state: state}
			request := &httpclient.Request{APIFormat: tt.target.String()}

			body, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(context.Background(), request)
			require.NoError(t, err)
			adapted, err := applyResponsesTransportRequestBody(outbound).OnOutboundRawRequest(context.Background(), body)
			require.NoError(t, err)
			expectedBody := `{"model":"mapped-model","input":[{"type":"function_call_output","call_id":"call_provider","output":"tool-value","item_id":"item_provider"}],"provider_canary":"keep"}`
			if tt.source != tt.target && tt.target == llm.APIFormatOpenAIResponseWebSocket {
				expectedBody = `{"model":"mapped-model","input":[{"type":"function_call_output","call_id":"call_provider","output":"tool-value","item_id":"item_provider"}],"provider_canary":"keep","type":"response.create"}`
			}
			require.JSONEq(t, expectedBody,
				string(adapted.Body))

			providerResponse := &httpclient.Response{Body: []byte(`{"id":"resp_provider","status":"completed","output":[{"id":"item_provider","type":"message","provider_canary":"keep"}]}`)}
			_, err = captureRawProviderResponse(outbound).OnOutboundRawResponse(context.Background(), providerResponse)
			require.NoError(t, err)
			clientResponse, err := applyPassThroughResponse(outbound).OnInboundRawResponse(context.Background(), &httpclient.Response{Body: []byte(`{"id":"converted"}`)})
			require.NoError(t, err)
			require.JSONEq(t, string(providerResponse.Body), string(clientResponse.Body))
		})
	}
}

func TestResponsesCrossTransportBodySkipsCodexBlockedPassThroughFields(t *testing.T) {
	codexOutbound, err := codex.NewOutboundTransformer(codex.Params{
		BaseURL:       "https://chatgpt.com/backend-api/codex",
		TokenProvider: oauth.NewStaticTokenProvider(&oauth.OAuthCredentials{AccessToken: "test-token"}),
	})
	require.NoError(t, err)
	state := &PersistenceState{
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIResponseWebSocket,
			Model:     "mapped-model",
			RawRequest: &httpclient.Request{
				APIFormat: llm.APIFormatOpenAIResponseWebSocket.String(),
				Body:      []byte(`{"model":"client-model","max_output_tokens":32,"input":"hello"}`),
			},
		},
		RawProviderRequest: &httpclient.Request{APIFormat: llm.APIFormatOpenAIResponse.String()},
	}
	outbound := &PersistentOutboundTransformer{state: state, wrapped: codexOutbound}
	request := &httpclient.Request{APIFormat: llm.APIFormatOpenAIResponse.String(), Body: []byte(`{"model":"mapped-model","input":"hello"}`)}

	result, err := applyResponsesTransportRequestBody(outbound).OnOutboundRawRequest(context.Background(), request)
	require.NoError(t, err)
	require.Same(t, request, result)
	require.JSONEq(t, `{"model":"mapped-model","input":"hello"}`, string(result.Body))
}

func TestApplyResponsesTransportRequestBody_SkipsWhenSkipRequestBodyPassThrough(t *testing.T) {
	state := &PersistenceState{
		SkipRequestBodyPassThrough: true,
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIResponseWebSocket,
			Model:     "mapped-model",
			RawRequest: &httpclient.Request{
				APIFormat: llm.APIFormatOpenAIResponseWebSocket.String(),
				Body:      []byte(`{"model":"client-model","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/old.png"}]}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{APIFormat: llm.APIFormatOpenAIResponse.String()},
	}
	outbound := &PersistentOutboundTransformer{state: state, wrapped: &mockTransformer{}}
	prunedBody := `{"model":"mapped-model","input":[{"role":"user","content":[{"type":"input_text","text":"[Image removed: earlier image omitted]"}]}]}`
	request := &httpclient.Request{
		APIFormat: llm.APIFormatOpenAIResponse.String(),
		Body:      []byte(prunedBody),
	}

	result, err := applyResponsesTransportRequestBody(outbound).OnOutboundRawRequest(context.Background(), request)
	require.NoError(t, err)
	require.Same(t, request, result)
	require.JSONEq(t, prunedBody, string(result.Body))
}

func TestApplyResponsesContinuationBody_PreservesPrunedInputWhenSkipRequestBodyPassThrough(t *testing.T) {
	prunedInput := `[{"role":"user","content":[{"type":"input_text","text":"[Image removed: earlier image omitted]"}]}]`

	t.Run("expanded continuation deletes previous_response_id without restoring unpruned input", func(t *testing.T) {
		state := &PersistenceState{
			SkipRequestBodyPassThrough: true,
			LlmRequest:                 &llm.Request{APIFormat: llm.APIFormatOpenAIResponse},
			ResponsesContinuation: &responsesContinuation{
				previous:  "resp_prev",
				complete:  true,
				effective: []byte(`{"model":"mistral-small-2603","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/old.png"}]}]}`),
			},
		}
		outbound := &PersistentOutboundTransformer{state: state}
		request := &httpclient.Request{
			APIFormat: llm.APIFormatOpenAIResponse.String(),
			Body:      []byte(`{"model":"mistral-small-2603","previous_response_id":"resp_prev","input":` + prunedInput + `}`),
		}

		result, err := applyResponsesContinuationBody(outbound).OnOutboundRawRequest(t.Context(), request)
		require.NoError(t, err)
		require.False(t, gjson.GetBytes(result.Body, "previous_response_id").Exists())
		require.JSONEq(t, prunedInput, gjson.GetBytes(result.Body, "input").Raw)
	})

	t.Run("native continuation preserves previous_response_id without restoring unpruned input", func(t *testing.T) {
		state := &PersistenceState{
			SkipRequestBodyPassThrough: true,
			LlmRequest:                 &llm.Request{APIFormat: llm.APIFormatOpenAIResponse},
			ResponsesContinuation: &responsesContinuation{
				previous:  "resp_prev",
				complete:  false,
				effective: []byte(`{"model":"gpt-5","previous_response_id":"resp_prev","input":[{"role":"user","content":[{"type":"input_image","image_url":"https://example.com/old.png"}]}]}`),
			},
		}
		outbound := &PersistentOutboundTransformer{state: state}
		request := &httpclient.Request{
			APIFormat: llm.APIFormatOpenAIResponse.String(),
			Body:      []byte(`{"model":"gpt-5","input":` + prunedInput + `}`),
		}

		result, err := applyResponsesContinuationBody(outbound).OnOutboundRawRequest(t.Context(), request)
		require.NoError(t, err)
		require.Equal(t, "resp_prev", gjson.GetBytes(result.Body, "previous_response_id").String())
		require.JSONEq(t, prunedInput, gjson.GetBytes(result.Body, "input").Raw)
	})
}

func TestPassThroughRequestHeadersSupportsResponsesWebSocket(t *testing.T) {
	state := &PersistenceState{
		PassThroughApplied: true,
		LlmRequest: &llm.Request{
			APIFormat:  llm.APIFormatOpenAIResponseWebSocket,
			RawRequest: &httpclient.Request{Headers: http.Header{"X-Codex-Turn-Metadata": {"metadata"}}},
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}
	result, err := applyPassThroughRequestHeaders(outbound).OnOutboundRawRequest(context.Background(), &httpclient.Request{Headers: make(http.Header)})
	require.NoError(t, err)
	require.Equal(t, []string{"metadata"}, result.Headers.Values("X-Codex-Turn-Metadata"))
}

func TestApplyPassThroughResponse_PreservesIdentityAndBackMapsModel(t *testing.T) {
	channel := &biz.Channel{Channel: &ent.Channel{
		ID:       1,
		Name:     "responses",
		Settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)},
	}}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIResponse,
			Model:     "mapped-model",
			RawRequest: &httpclient.Request{
				APIFormat: llm.APIFormatOpenAIResponse.String(),
				Body:      []byte(`{"model":"client-model","input":"hello"}`),
			},
		},
		RawProviderRequest: &httpclient.Request{APIFormat: llm.APIFormatOpenAIResponse.String()},
	}
	outbound := &PersistentOutboundTransformer{state: state}
	providerResponse := &httpclient.Response{Body: []byte(`{"id":"provider-response","model":"mapped-model","status":"completed","vendor_unknown":{"keep":true}}`)}
	state.RawProviderResponse = providerResponse

	result, err := applyPassThroughResponse(outbound).OnInboundRawResponse(
		context.Background(),
		&httpclient.Response{Body: []byte(`{"id":"converted"}`)},
	)

	require.NoError(t, err)
	require.JSONEq(t, `{"id":"provider-response","model":"client-model","status":"completed","vendor_unknown":{"keep":true}}`, string(result.Body))
}

func TestApplyPassThroughResponse_CrossFormatBackMapsModel(t *testing.T) {
	channel := &biz.Channel{Channel: &ent.Channel{
		ID:       1,
		Name:     "responses",
		Settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)},
	}}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIResponse,
			Model:     "mapped-model",
			RawRequest: &httpclient.Request{
				APIFormat: llm.APIFormatOpenAIResponse.String(),
				Body:      []byte(`{"model":"client-model","input":"hello"}`),
			},
		},
		RawProviderRequest: &httpclient.Request{APIFormat: llm.APIFormatOpenAIResponseWebSocket.String()},
	}
	outbound := &PersistentOutboundTransformer{state: state}
	state.RawProviderResponse = &httpclient.Response{Body: []byte(`{"id":"provider-response","model":"mapped-model","status":"completed","vendor_unknown":{"keep":true}}`)}

	result, err := applyPassThroughResponse(outbound).OnInboundRawResponse(
		context.Background(),
		&httpclient.Response{Body: []byte(`{"id":"converted"}`)},
	)

	require.NoError(t, err)
	require.JSONEq(t, `{"id":"provider-response","model":"client-model","status":"completed","vendor_unknown":{"keep":true}}`, string(result.Body))
}

func TestApplyPassThroughResponse_RestoresModelFromJSONBody(t *testing.T) {
	channel := &biz.Channel{Channel: &ent.Channel{
		ID:       1,
		Name:     "responses",
		Settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)},
	}}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIResponse,
			Model:     "mapped-model",
			RawRequest: &httpclient.Request{
				APIFormat: llm.APIFormatOpenAIResponse.String(),
				JSONBody:  []byte(`{"model":"client-json-model","input":"hello"}`),
			},
		},
		RawProviderRequest: &httpclient.Request{APIFormat: llm.APIFormatOpenAIResponse.String()},
	}
	outbound := &PersistentOutboundTransformer{state: state}
	state.RawProviderResponse = &httpclient.Response{Body: []byte(`{"id":"provider-response","model":"mapped-model","status":"completed"}`)}

	result, err := applyPassThroughResponse(outbound).OnInboundRawResponse(
		context.Background(),
		&httpclient.Response{Body: []byte(`{"id":"converted"}`)},
	)

	require.NoError(t, err)
	require.JSONEq(t, `{"id":"provider-response","model":"client-json-model","status":"completed"}`, string(result.Body))
}

func TestApplyPassThroughStream_PreservesIdentityAndBackMapsModel(t *testing.T) {
	channel := &biz.Channel{Channel: &ent.Channel{
		ID:       1,
		Name:     "responses",
		Settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)},
	}}
	event := &httpclient.StreamEvent{Data: []byte(`{"type":"response.completed","response":{"id":"provider-response","model":"mapped-model","vendor_unknown":{"keep":true}}}`)}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIResponse,
			Model:     "mapped-model",
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: llm.APIFormatOpenAIResponse.String(),
				Body:      []byte(`{"model":"client-model","stream":true,"input":"hello"}`),
			},
		},
		RawProviderRequest: &httpclient.Request{APIFormat: llm.APIFormatOpenAIResponse.String()},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(context.Background(), testHTTPStream([]*httpclient.StreamEvent{event}))
	require.NoError(t, err)
	result, err := applyPassThroughStream(outbound).OnInboundRawStream(context.Background(), captured)
	require.NoError(t, err)
	require.True(t, result.Next())
	require.JSONEq(t, `{"type":"response.completed","response":{"id":"provider-response","model":"client-model","vendor_unknown":{"keep":true}}}`, string(result.Current().Data))
	require.False(t, result.Next())
}

func TestApplyPassThroughStream_TransformsPreReadAndLiveEvents(t *testing.T) {
	for _, tt := range []struct {
		name       string
		source     llm.APIFormat
		target     llm.APIFormat
		clientBody string
		provider   string
		wantTypes  []string
		wantModels []string
	}{
		{
			name:       "same format restores client model",
			source:     llm.APIFormatOpenAIResponse,
			target:     llm.APIFormatOpenAIResponse,
			clientBody: `{"model":"client-model"}`,
			provider:   `{"type":"response.created","response":{"id":"held","model":"mapped-model"}}`,
			wantTypes:  []string{"response.created", "response.completed"},
			wantModels: []string{"client-model", "client-model"},
		},
		{
			name:       "cross format adapts held and attached events",
			source:     llm.APIFormatOpenAIResponse,
			target:     llm.APIFormatOpenAIResponseWebSocket,
			clientBody: `{"model":"client-model"}`,
			provider:   `{"type":"response.created","response":{"id":"held","model":"mapped-model"}}`,
			wantTypes:  []string{"response.created", "response.completed"},
			wantModels: []string{"client-model", "client-model"},
		},
		{
			name:       "websocket same format restores client model",
			source:     llm.APIFormatOpenAIResponseWebSocket,
			target:     llm.APIFormatOpenAIResponseWebSocket,
			clientBody: `{"model":"client-model"}`,
			provider:   `{"type":"response.created","response":{"id":"held","model":"mapped-model"}}`,
			wantTypes:  []string{"", ""},
			wantModels: []string{"client-model", "client-model"},
		},
		{
			name:       "http provider to websocket client restores model",
			source:     llm.APIFormatOpenAIResponseWebSocket,
			target:     llm.APIFormatOpenAIResponse,
			clientBody: `{"model":"client-model"}`,
			provider:   `{"type":"response.created","response":{"id":"held","model":"mapped-model"}}`,
			wantTypes:  []string{"response.created", "response.completed"},
			wantModels: []string{"client-model", "client-model"},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			channel := &biz.Channel{Channel: &ent.Channel{
				ID:       1,
				Name:     "responses",
				Settings: &objects.ChannelSettings{PassThroughBody: lo.ToPtr(true)},
			}}
			state := &PersistenceState{
				CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
				OriginalRequestStream: lo.ToPtr(true),
				LlmRequest: &llm.Request{
					APIFormat: tt.source,
					Model:     "mapped-model",
					Stream:    lo.ToPtr(true),
					RawRequest: &httpclient.Request{
						APIFormat: tt.source.String(),
						Body:      []byte(tt.clientBody),
					},
				},
				RawProviderRequest: &httpclient.Request{APIFormat: tt.target.String()},
			}
			outbound := &PersistentOutboundTransformer{state: state}
			events := []*httpclient.StreamEvent{
				{Data: []byte(tt.provider), LastEventID: "held-id"},
				{Data: []byte(`{"type":"response.completed","response":{"id":"attached","model":"mapped-model","status":"completed","output":[{"id":"provider-item","vendor_unknown":{"keep":true}}]},"vendor_unknown":{"keep":true}}`), LastEventID: "attached-id"},
			}
			if tt.source == tt.target {
				for i, event := range events {
					event.Type = tt.wantTypes[i]
				}
			}
			ctx := t.Context()
			captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, testHTTPStream(events))
			require.NoError(t, err)
			recorder := state.PassThroughRecorder
			require.NotNil(t, recorder)

			// The pipeline pre-reads the first event before the consumer exists.
			require.True(t, captured.Next())
			preRead := captured.Current()
			require.Same(t, events[0], preRead)
			recorder.mu.Lock()
			heldCount, heldBytes := len(recorder.pending), recorder.bytes
			recorder.mu.Unlock()
			require.Equal(t, 1, heldCount)
			require.Equal(t, rawStreamEventSize(events[0]), heldBytes)

			result, err := applyPassThroughStream(outbound).OnInboundRawStream(ctx, streams.PrependStream(captured, preRead))
			require.NoError(t, err)
			defer result.Close()

			for i := range tt.wantTypes {
				require.True(t, result.Next())
				event := result.Current()
				assert.Equal(t, tt.wantTypes[i], event.Type)
				assert.Equal(t, tt.wantModels[i], gjson.GetBytes(event.Data, "response.model").String())
				require.Equal(t, events[i].LastEventID, event.LastEventID)
				require.Equal(t, gjson.GetBytes(events[i].Data, "response.id").String(), gjson.GetBytes(event.Data, "response.id").String())
				require.Equal(t, "mapped-model", gjson.GetBytes(events[i].Data, "response.model").String())
				require.Same(t, event, result.Current())
				if i == 1 {
					require.Equal(t, "provider-item", gjson.GetBytes(event.Data, "response.output.0.id").String())
					require.True(t, gjson.GetBytes(event.Data, "response.output.0.vendor_unknown.keep").Bool())
					require.True(t, gjson.GetBytes(event.Data, "vendor_unknown.keep").Bool())
				}
			}
			require.False(t, result.Next())
			require.NoError(t, result.Err())
			recorder.mu.Lock()
			retainedBytes, retainedCount := recorder.bytes, len(recorder.pending)
			recorder.mu.Unlock()
			require.Zero(t, retainedBytes)
			require.Zero(t, retainedCount)
		})
	}
}

func TestIsPassThroughEnabled_DisablesWhenSupportedStreamParameterChanges(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"my-alias","stream":false,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	assert.False(t, outbound.isPassThroughEnabled())
}

func TestIsPassThroughEnabled_DisablesWhenSupportedStreamParameterMissingButStreamingRequested(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"my-alias","messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	assert.False(t, outbound.isPassThroughEnabled())
}

func TestIsPassThroughEnabled_AllowsNilAndFalseStreamToAlign(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: nil,
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(false),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"my-alias","stream":false,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	assert.True(t, outbound.isPassThroughEnabled())
}

func TestIsPassThroughEnabled_DisablesWhenRequestStreamSemanticsDoNotMatchCurrentRequirement(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatGeminiContents,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatGeminiContents),
				Body:      []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatGeminiContents),
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	assert.False(t, outbound.isPassThroughEnabled())
}

func TestIsPassThroughEnabled_DisablesWhenOriginalRequestWasNonStreamingButExecutionIsForcedStreaming(t *testing.T) {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(false),
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"my-alias","messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	assert.False(t, outbound.isPassThroughEnabled())
}

func TestApplyPassThroughResponse_NilSettings(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:       1,
			Name:     "test",
			Settings: nil,
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	mw := applyPassThroughResponse(outbound)
	transformed := &httpclient.Response{StatusCode: 200, Body: []byte("transformed")}

	result, err := mw.OnInboundRawResponse(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, transformed, result)
}

// === captureRawProviderStream tests ===

func TestCaptureRawProviderStream_Disabled(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{ID: 1, Name: "test"},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	mw := captureRawProviderStream(outbound)
	original := testHTTPStream(nil)

	result, err := mw.OnOutboundRawStream(ctx, original)
	require.NoError(t, err)
	assert.Equal(t, original, result)
}

func TestCaptureRawProviderStream_NilLlmRequest(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion},
		state:   state,
	}

	mw := captureRawProviderStream(outbound)
	original := testHTTPStream(nil)

	result, err := mw.OnOutboundRawStream(ctx, original)
	require.NoError(t, err)
	assert.Equal(t, original, result)
}

func TestCaptureRawProviderStream_RecordsPreReadAndLiveEvents(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion},
		state:   state,
	}

	// The pipeline pre-reads part of the attempt before the pass-through consumer
	// exists; the rest of the stream is read while the consumer pulls it.
	const preReadCount = 100
	events := make([]*httpclient.StreamEvent, preReadCount+3)
	for i := range events {
		events[i] = &httpclient.StreamEvent{Data: fmt.Appendf(nil, `{"id":"evt%d"}`, i+1)}
	}

	captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, testHTTPStream(events))
	require.NoError(t, err)
	require.NotNil(t, state.PassThroughRecorder)

	var preRead []*httpclient.StreamEvent
	for range preReadCount {
		require.True(t, captured.Next())
		preRead = append(preRead, captured.Current())
	}

	var pipelineEvents []*httpclient.StreamEvent
	transformed := streams.Map(streams.PrependStream(captured, preRead...), func(event *httpclient.StreamEvent) *httpclient.StreamEvent {
		pipelineEvents = append(pipelineEvents, event)
		return event
	})

	passThrough, err := applyPassThroughStream(outbound).OnInboundRawStream(ctx, transformed)
	require.NoError(t, err)

	var passthroughEvents []*httpclient.StreamEvent
	for passThrough.Next() {
		passthroughEvents = append(passthroughEvents, passThrough.Current())
	}

	require.NoError(t, passThrough.Err())
	assert.Equal(t, events, pipelineEvents)
	assert.Equal(t, events, passthroughEvents)
}

func TestCaptureRawProviderStream_PropagatesError(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion},
		state:   state,
	}

	errTest := errors.New("stream error")
	src := &errorStream{err: errTest}

	mw := captureRawProviderStream(outbound)
	result, err := mw.OnOutboundRawStream(ctx, src)
	require.NoError(t, err)

	for result.Next() { //nolint:revive // intentional drain
	}

	assert.Equal(t, errTest, result.Err())
	assert.Equal(t, errTest, state.PassThroughRecorder.Err())
}

func TestCaptureRawProviderStream_ResetReleasesUpstream(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest:       &llm.Request{APIFormat: llm.APIFormatOpenAIChatCompletion},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatOpenAIChatCompletion},
		state:   state,
	}

	src := newBlockingStream()
	_, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, src)
	require.NoError(t, err)
	require.NotNil(t, state.PassThroughRecorder)

	// A retry abandons the attempt: resetting the pass-through state must release
	// the upstream stream even though nothing reads it any more.
	outbound.resetPassThroughStreamState()
	assert.Nil(t, state.PassThroughRecorder)

	select {
	case <-src.closed:
	case <-time.After(time.Second):
		t.Fatal("upstream stream was not closed")
	}
}

func TestCaptureRawProviderStream_UsesRawProviderRequestAPIFormat(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: llm.APIFormatAnthropicMessage},
		state:   state,
	}

	mw := captureRawProviderStream(outbound)
	original := testHTTPStream(nil)

	result, err := mw.OnOutboundRawStream(ctx, original)
	require.NoError(t, err)
	require.NotNil(t, result)
	assert.NotEqual(t, original, result)
	assert.NotNil(t, state.PassThroughRecorder)
}

type errorStream struct {
	err error
}

func (s *errorStream) Next() bool                       { return false }
func (s *errorStream) Current() *httpclient.StreamEvent { return nil }
func (s *errorStream) Err() error                       { return s.err }
func (s *errorStream) Close() error                     { return nil }

type blockingStream struct {
	started   chan struct{}
	closed    chan struct{}
	startOnce sync.Once
	closeOnce sync.Once
}

func newBlockingStream() *blockingStream {
	return &blockingStream{
		started: make(chan struct{}),
		closed:  make(chan struct{}),
	}
}

func (s *blockingStream) Next() bool {
	s.startOnce.Do(func() {
		close(s.started)
	})
	<-s.closed

	return false
}

func (s *blockingStream) Current() *httpclient.StreamEvent { return nil }
func (s *blockingStream) Err() error                       { return nil }
func (s *blockingStream) Close() error {
	s.closeOnce.Do(func() {
		close(s.closed)
	})

	return nil
}

// === applyPassThroughStream tests ===

func TestApplyPassThroughStream_Disabled(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{ID: 1, Name: "test"},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	mw := applyPassThroughStream(outbound)
	transformed := testHTTPStream(nil)

	result, err := mw.OnInboundRawStream(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, transformed, result)
}

func TestApplyPassThroughStream_NoRecorder(t *testing.T) {
	ctx := context.Background()
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	state := &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
	}
	outbound := &PersistentOutboundTransformer{state: state}

	mw := applyPassThroughStream(outbound)
	transformed := testHTTPStream(nil)

	result, err := mw.OnInboundRawStream(ctx, transformed)
	require.NoError(t, err)
	assert.Equal(t, transformed, result)
}

func passThroughChatState() *PersistenceState {
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	return &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: llm.APIFormatOpenAIChatCompletion,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(llm.APIFormatOpenAIChatCompletion),
				Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		},
	}
}

// reencode stands in for the transform chain: it re-encodes every raw event it reads.
func reencode(stream streams.Stream[*httpclient.StreamEvent]) streams.Stream[*httpclient.StreamEvent] {
	return streams.Map(stream, func(event *httpclient.StreamEvent) *httpclient.StreamEvent {
		return &httpclient.StreamEvent{Data: append([]byte("transformed:"), event.Data...)}
	})
}

func TestApplyPassThroughStream_ReturnsRawEvents(t *testing.T) {
	ctx := context.Background()
	state := passThroughChatState()
	outbound := &PersistentOutboundTransformer{state: state}

	rawEvents := []*httpclient.StreamEvent{
		{Data: json.RawMessage(`{"id":"r1"}`)},
		{Data: json.RawMessage(`{"id":"r2"}`)},
	}
	captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, testHTTPStream(rawEvents))
	require.NoError(t, err)

	result, err := applyPassThroughStream(outbound).OnInboundRawStream(ctx, reencode(captured))
	require.NoError(t, err)

	var passthroughEvents []*httpclient.StreamEvent
	for result.Next() {
		passthroughEvents = append(passthroughEvents, result.Current())
	}

	require.NoError(t, result.Err())
	assert.Equal(t, rawEvents, passthroughEvents)
}

func TestApplyPassThroughStream_DrainsTransformed(t *testing.T) {
	ctx := context.Background()
	state := passThroughChatState()
	outbound := &PersistentOutboundTransformer{state: state}

	captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, testHTTPStream([]*httpclient.StreamEvent{
		{Data: json.RawMessage(`{"id":"r1"}`)},
	}))
	require.NoError(t, err)

	drained := make(chan struct{})
	transformed := &doneStream{stream: reencode(captured), done: drained}

	result, err := applyPassThroughStream(outbound).OnInboundRawStream(ctx, transformed)
	require.NoError(t, err)

	for result.Next() {
	}

	select {
	case <-drained:
	default:
		t.Fatal("transformed stream was not drained")
	}
}

func TestApplyPassThroughStream_ForwardsDroppedRawEventsInOrder(t *testing.T) {
	ctx := context.Background()
	state := passThroughChatState()
	outbound := &PersistentOutboundTransformer{state: state}

	rawEvents := []*httpclient.StreamEvent{
		{Type: "ping", Data: json.RawMessage(`{"type":"ping"}`)},
		{Data: json.RawMessage(`{"id":"r1"}`)},
		{Type: "ping", Data: json.RawMessage(`{"type":"ping"}`)},
		{Data: json.RawMessage(`{"id":"r2"}`)},
		{Type: "ping", Data: json.RawMessage(`{"type":"ping"}`)},
	}
	captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, testHTTPStream(rawEvents))
	require.NoError(t, err)

	// The transform drops pings, so they reach the client with the next transformed
	// event, and trailing ones once the transformed stream ends.
	transformed := reencode(streams.Filter(captured, func(event *httpclient.StreamEvent) bool {
		return event.Type != "ping"
	}))
	result, err := applyPassThroughStream(outbound).OnInboundRawStream(ctx, transformed)
	require.NoError(t, err)

	var passthroughEvents []*httpclient.StreamEvent
	for result.Next() {
		passthroughEvents = append(passthroughEvents, result.Current())
	}

	require.NoError(t, result.Err())
	assert.Equal(t, rawEvents, passthroughEvents)
}

func TestApplyPassThroughStream_TransformErrorAfterRawEvents(t *testing.T) {
	ctx := context.Background()
	state := passThroughChatState()
	outbound := &PersistentOutboundTransformer{state: state}

	rawEvents := []*httpclient.StreamEvent{
		{Data: json.RawMessage(`{"id":"r1"}`)},
		{Type: "error", Data: json.RawMessage(`{"type":"error","error":{"type":"overloaded_error"}}`)},
	}
	captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, testHTTPStream(rawEvents))
	require.NoError(t, err)

	errOverloaded := errors.New("overloaded")
	transformed := streams.MapErr(captured, func(event *httpclient.StreamEvent) (*httpclient.StreamEvent, error) {
		if event.Type == "error" {
			return nil, errOverloaded
		}
		return event, nil
	})
	result, err := applyPassThroughStream(outbound).OnInboundRawStream(ctx, transformed)
	require.NoError(t, err)

	var passthroughEvents []*httpclient.StreamEvent
	for result.Next() {
		passthroughEvents = append(passthroughEvents, result.Current())
	}

	// The raw error event still reaches the client before the transform error.
	assert.Equal(t, rawEvents, passthroughEvents)
	require.ErrorIs(t, result.Err(), errOverloaded)
}

type doneStream struct {
	stream streams.Stream[*httpclient.StreamEvent]
	done   chan struct{}
}

func (s *doneStream) Next() bool {
	ok := s.stream.Next()
	if !ok {
		close(s.done)
	}

	return ok
}

func (s *doneStream) Current() *httpclient.StreamEvent { return s.stream.Current() }
func (s *doneStream) Err() error                       { return s.stream.Err() }
func (s *doneStream) Close() error                     { return s.stream.Close() }

// === Integration: LLM stream middleware runs during stream pass-through ===

// trackingLLM is a middleware that verifies OnOutboundLlmStream is called during pass-through.
type trackingLLM struct {
	pipeline.DummyMiddleware

	called    bool
	evtCount  int
	closeCall bool
	mu        sync.Mutex
}

func (m *trackingLLM) Name() string { return "tracking-llm" }

func (m *trackingLLM) OnOutboundLlmStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*llm.Response], error) {
	m.mu.Lock()
	m.called = true
	m.mu.Unlock()

	return &trackingWrapper{
		stream: stream,
		mw:     m,
	}, nil
}

// eventCount returns the current event count under the mutex so tests can
// safely read it without racing with trackingWrapper.Next.
func (m *trackingLLM) eventCount() int {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.evtCount
}

type trackingWrapper struct {
	stream streams.Stream[*llm.Response]
	mw     *trackingLLM
}

func (w *trackingWrapper) Next() bool {
	ok := w.stream.Next()
	if ok {
		w.mw.mu.Lock()
		w.mw.evtCount++
		w.mw.mu.Unlock()
	}

	return ok
}

func (w *trackingWrapper) Current() *llm.Response { return w.stream.Current() }
func (w *trackingWrapper) Err() error             { return w.stream.Err() }

func (w *trackingWrapper) Close() error {
	w.mw.mu.Lock()
	w.mw.closeCall = true
	w.mw.mu.Unlock()

	return w.stream.Close()
}

// passthroughOutbound is an outbound transformer that maps raw events 1:1 to llm responses.
type passthroughOutbound struct {
	format llm.APIFormat
}

type passthroughPolicyOutbound struct {
	passthroughOutbound

	allow bool
}

func (t *passthroughOutbound) APIFormat() llm.APIFormat { return t.format }

func (t *passthroughOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	return &httpclient.Request{APIFormat: t.format.String()}, nil
}

func (t *passthroughOutbound) TransformResponse(ctx context.Context, resp *httpclient.Response) (*llm.Response, error) {
	return &llm.Response{}, nil
}

func (t *passthroughOutbound) TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return streams.Map(stream, func(ev *httpclient.StreamEvent) *llm.Response {
		return &llm.Response{Model: string(ev.Data)}
	}), nil
}

func (t *passthroughOutbound) TransformError(ctx context.Context, err *httpclient.Error) *llm.ResponseError {
	return nil
}

func (t *passthroughOutbound) AggregateStreamChunks(ctx context.Context, _ *httpclient.Request, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return nil, llm.ResponseMeta{}, nil
}

func (t *passthroughPolicyOutbound) AllowPassThroughBody(ctx context.Context, llmReq *llm.Request, providerReq *httpclient.Request) bool {
	return t.allow
}

type passthroughResponsePolicyOutbound struct {
	passthroughOutbound

	allow          bool
	gotLlmReq      *llm.Request
	gotProviderReq *httpclient.Request
}

func (t *passthroughResponsePolicyOutbound) AllowPassThroughResponse(ctx context.Context, llmReq *llm.Request, providerReq *httpclient.Request) bool {
	t.gotLlmReq = llmReq
	t.gotProviderReq = providerReq

	return t.allow
}

// passthroughInbound is an inbound transformer that maps llm responses 1:1 to raw events.
type passthroughInbound struct {
	format llm.APIFormat
}

func (t *passthroughInbound) APIFormat() llm.APIFormat { return t.format }

func (t *passthroughInbound) TransformRequest(ctx context.Context, req *httpclient.Request) (*llm.Request, error) {
	return &llm.Request{APIFormat: t.format}, nil
}

func (t *passthroughInbound) TransformResponse(ctx context.Context, resp *llm.Response) (*httpclient.Response, error) {
	return &httpclient.Response{}, nil
}

func (t *passthroughInbound) TransformStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	return streams.Map(stream, func(llmResp *llm.Response) *httpclient.StreamEvent {
		return &httpclient.StreamEvent{Data: json.RawMessage(llmResp.Model)}
	}), nil
}

func (t *passthroughInbound) TransformError(ctx context.Context, err error) *httpclient.Error {
	return nil
}

func (t *passthroughInbound) AggregateStreamChunks(ctx context.Context, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return nil, llm.ResponseMeta{}, nil
}

func TestPassThroughStream_LLMMiddlewareRuns(t *testing.T) {
	ctx := context.Background()
	format := llm.APIFormatOpenAIChatCompletion

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
		Outbound: &passthroughOutbound{format: format},
	}

	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: format,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(format),
				Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(format),
		},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &passthroughOutbound{format: format},
		state:   state,
	}

	tracker := &trackingLLM{}

	rawEvents := []*httpclient.StreamEvent{
		{Data: json.RawMessage(`"evt1"`)},
		{Data: json.RawMessage(`"evt2"`)},
	}
	srcStream := testHTTPStream(rawEvents)

	capMw := captureRawProviderStream(outbound)
	pipelineStream, err := capMw.OnOutboundRawStream(ctx, srcStream)
	require.NoError(t, err)
	require.NotNil(t, state.PassThroughRecorder)

	llmStream, err := outbound.wrapped.TransformStream(ctx, nil, pipelineStream)
	require.NoError(t, err)

	trackedLLM, err := tracker.OnOutboundLlmStream(ctx, llmStream)
	require.NoError(t, err)
	require.True(t, tracker.called, "OnOutboundLlmStream should be called")

	inbound := &passthroughInbound{format: format}
	inboundStream, err := inbound.TransformStream(ctx, trackedLLM)
	require.NoError(t, err)

	applyMw := applyPassThroughStream(outbound)
	result, err := applyMw.OnInboundRawStream(ctx, inboundStream)
	require.NoError(t, err)

	var passthroughEvents []*httpclient.StreamEvent
	for result.Next() {
		passthroughEvents = append(passthroughEvents, result.Current())
	}

	require.Len(t, passthroughEvents, 2)
	assert.Equal(t, rawEvents, passthroughEvents)
	assert.Equal(t, 2, tracker.eventCount(), "tracking middleware should process 2 events")
}

// TestPassThroughResponsesStream_DeepSeekReasoningDoesNotDeadlock verifies that
// provider-specific reasoning events cannot fill the raw pass-through buffer before
// the inbound raw-stream consumer is attached.
func TestPassThroughResponsesStream_DeepSeekReasoningDoesNotDeadlock(t *testing.T) {
	const (
		model               = "deepseek-v4-flash"
		reasoningEventCount = 80
	)

	provider, err := responsestransformer.NewOutboundTransformer("https://api.deepseek.com/v1", "test-api-key")
	require.NoError(t, err)

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "deepseek-responses",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
		Outbound: provider,
	}
	candidate := &ChannelModelsCandidate{
		Channel: channel,
		Models: []biz.ChannelModelEntry{
			{RequestModel: model, ActualModel: model, Source: "direct"},
		},
		APIFormat: string(llm.APIFormatOpenAIResponse),
	}
	state := &PersistenceState{
		OriginalModel:           model,
		ChannelModelsCandidates: []*ChannelModelsCandidate{candidate},
	}
	inbound, outbound := NewPersistentTransformers(state, responsestransformer.NewInboundTransformer())
	executor := &mockExecutor{streamEvents: deepSeekResponsesReasoningEvents(reasoningEventCount)}
	tracker := &trackingLLM{}
	var consumedAtDelta []int
	observe := pipeline.OnInboundRawStream("observe-reasoning", func(_ context.Context, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*httpclient.StreamEvent], error) {
		return streams.Map(stream, func(event *httpclient.StreamEvent) *httpclient.StreamEvent {
			if event.Type == "response.reasoning_text.delta" {
				consumedAtDelta = append(consumedAtDelta, tracker.eventCount())
			}
			return event
		}), nil
	})
	pipe := pipeline.NewFactory(executor).Pipeline(
		inbound,
		outbound,
		pipeline.WithEmptyResponseDetection(),
		pipeline.WithMiddlewares(
			applyPassThroughStream(outbound),
			observe,
			tracker,
			applyPassThroughRequestBody(outbound, nil),
			captureRawProviderStream(outbound),
		),
	)

	requestBody, err := json.Marshal(map[string]any{
		"model":  model,
		"stream": true,
		"input":  "Reply with OK",
	})
	require.NoError(t, err)

	events := processPassThroughStream(t, pipe.Process, &httpclient.Request{
		Method:      http.MethodPost,
		URL:         "/v1/responses",
		ContentType: "application/json",
		Headers:     http.Header{"Content-Type": []string{"application/json"}},
		Body:        requestBody,
	})

	var eventTypes []string
	reasoningDeltaCount := 0
	for _, event := range events {
		eventTypes = append(eventTypes, event.Type)
		if event.Type == "response.reasoning_text.delta" {
			reasoningDeltaCount++
		}
	}
	require.Equal(t, reasoningEventCount, reasoningDeltaCount)
	require.Contains(t, eventTypes, "response.output_text.delta")
	// Pre-read consumes response.created and the first delta. Each subsequent
	// delta must reach the client before the next provider chunk is consumed.
	require.Len(t, consumedAtDelta, reasoningEventCount)
	for i, consumed := range consumedAtDelta {
		require.Equal(t, i+2, consumed, "LLM chunks consumed at reasoning delta %d", i+1)
	}
}

// processPassThroughStream runs a streaming pass-through pipeline and drains its
// event stream within a deadline, so a blocked pass-through stream fails the test
// instead of hanging it.
func processPassThroughStream(
	t *testing.T,
	process func(context.Context, *httpclient.Request) (*pipeline.Result, error),
	request *httpclient.Request,
) []*httpclient.StreamEvent {
	t.Helper()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	type streamOutcome struct {
		events []*httpclient.StreamEvent
		err    error
	}

	outcomeCh := make(chan streamOutcome, 1)
	go func() {
		result, err := process(ctx, request)
		if err != nil {
			outcomeCh <- streamOutcome{err: err}
			return
		}
		if !result.Stream {
			outcomeCh <- streamOutcome{err: errors.New("pipeline returned a non-stream result")}
			return
		}

		defer result.EventStream.Close()

		var events []*httpclient.StreamEvent
		for result.EventStream.Next() {
			events = append(events, result.EventStream.Current())
		}

		outcomeCh <- streamOutcome{events: events, err: result.EventStream.Err()}
	}()

	select {
	case outcome := <-outcomeCh:
		require.NoError(t, outcome.err)

		return outcome.events
	case <-time.After(2 * time.Second):
		cancel()

		select {
		case <-outcomeCh:
		case <-time.After(time.Second):
			t.Fatal("pass-through pipeline did not stop after cancellation")
		}

		t.Fatal("pass-through pipeline blocked while streaming raw provider events")

		return nil
	}
}

// TestPassThroughAnthropicStream_RetryPreReadDoesNotDeadlock verifies that a retry
// budget, which makes the pipeline pre-read until the first content event, can consume
// more raw events than the pass-through channel buffers before the inbound raw-stream
// consumer is attached.
func TestPassThroughAnthropicStream_RetryPreReadDoesNotDeadlock(t *testing.T) {
	const (
		model              = "claude-opus-4-7"
		thinkingDeltaCount = 200
	)

	provider, err := anthropic.NewOutboundTransformer("https://api.anthropic.com", "test-api-key")
	require.NoError(t, err)

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "anthropic",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
		Outbound: provider,
	}
	candidate := &ChannelModelsCandidate{
		Channel: channel,
		Models: []biz.ChannelModelEntry{
			{RequestModel: model, ActualModel: model, Source: "direct"},
		},
		APIFormat: string(llm.APIFormatAnthropicMessage),
	}
	state := &PersistenceState{
		OriginalModel:           model,
		ChannelModelsCandidates: []*ChannelModelsCandidate{candidate},
	}
	inbound, outbound := NewPersistentTransformers(state, anthropic.NewInboundTransformer())
	upstreamEvents := anthropicEmptyThinkingEvents(thinkingDeltaCount)
	pipe := pipeline.NewFactory(&mockExecutor{streamEvents: upstreamEvents}).Pipeline(
		inbound,
		outbound,
		pipeline.WithRetry(0, 1, 0),
		pipeline.WithMiddlewares(
			applyPassThroughStream(outbound),
			applyPassThroughRequestBody(outbound, nil),
			captureRawProviderStream(outbound),
		),
	)

	requestBody, err := json.Marshal(map[string]any{
		"model":      model,
		"max_tokens": 1024,
		"stream":     true,
		"messages":   []map[string]any{{"role": "user", "content": "Reply with OK"}},
	})
	require.NoError(t, err)

	events := processPassThroughStream(t, pipe.Process, &httpclient.Request{
		Method:      http.MethodPost,
		URL:         "/v1/messages",
		ContentType: "application/json",
		Headers:     http.Header{"Content-Type": []string{"application/json"}},
		Body:        requestBody,
	})

	require.Equal(t, upstreamEvents, events)
}

// anthropicEmptyThinkingEvents builds a Claude stream whose thinking block carries no
// text, as sent when the thinking display is omitted: the empty thinking deltas are not
// response content, so only the closing signature_delta commits a pre-read attempt.
func anthropicEmptyThinkingEvents(thinkingDeltaCount int) []*httpclient.StreamEvent {
	event := func(eventType, data string) *httpclient.StreamEvent {
		return &httpclient.StreamEvent{Type: eventType, Data: []byte(data)}
	}

	events := []*httpclient.StreamEvent{
		event("message_start", `{"type":"message_start","message":{"id":"msg_test","type":"message","role":"assistant","model":"claude-opus-4-7","content":[],"stop_reason":null,"stop_sequence":null,"usage":{"input_tokens":10,"output_tokens":1}}}`),
		event("content_block_start", `{"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":"","signature":""}}`),
	}
	for range thinkingDeltaCount {
		events = append(events, event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":""}}`))
	}

	return append(events,
		event("content_block_delta", `{"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"c2lnbmF0dXJl"}}`),
		event("content_block_stop", `{"type":"content_block_stop","index":0}`),
		event("content_block_start", `{"type":"content_block_start","index":1,"content_block":{"type":"text","text":""}}`),
		event("content_block_delta", `{"type":"content_block_delta","index":1,"delta":{"type":"text_delta","text":"OK"}}`),
		event("content_block_stop", `{"type":"content_block_stop","index":1}`),
		event("message_delta", `{"type":"message_delta","delta":{"stop_reason":"end_turn","stop_sequence":null},"usage":{"output_tokens":5}}`),
		event("message_stop", `{"type":"message_stop"}`),
	)
}

// deepSeekResponsesReasoningEvents builds the provider-specific event ordering that
// exposed the pass-through deadlock: many unknown reasoning deltas precede text output.
func deepSeekResponsesReasoningEvents(reasoningCount int) []*httpclient.StreamEvent {
	events := make([]*httpclient.StreamEvent, 0, reasoningCount+3)
	events = append(events, &httpclient.StreamEvent{
		Type: "response.created",
		Data: []byte(`{"type":"response.created","sequence_number":0,"response":{"id":"resp_deepseek_test","object":"response","created_at":1700000000,"status":"in_progress","model":"deepseek-v4-flash","output":[]}}`),
	})

	for i := range reasoningCount {
		events = append(events, &httpclient.StreamEvent{
			Type: "response.reasoning_text.delta",
			Data: fmt.Appendf(
				nil,
				`{"type":"response.reasoning_text.delta","sequence_number":%d,"item_id":"reasoning_1","output_index":0,"content_index":0,"delta":"x"}`,
				i+1,
			),
		})
	}

	events = append(events,
		&httpclient.StreamEvent{
			Type: "response.output_text.delta",
			Data: fmt.Appendf(
				nil,
				`{"type":"response.output_text.delta","sequence_number":%d,"item_id":"message_1","output_index":1,"content_index":0,"delta":"OK"}`,
				reasoningCount+1,
			),
		},
		&httpclient.StreamEvent{
			Type: "response.completed",
			Data: fmt.Appendf(
				nil,
				`{"type":"response.completed","sequence_number":%d,"response":{"id":"resp_deepseek_test","object":"response","created_at":1700000000,"status":"completed","model":"deepseek-v4-flash","output":[],"usage":{"input_tokens":1,"output_tokens":1,"total_tokens":2}}}`,
				reasoningCount+2,
			),
		},
	)

	return events
}

func TestPassThroughStream_ErrorPropagates(t *testing.T) {
	ctx := context.Background()
	format := llm.APIFormatOpenAIChatCompletion

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: format,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(format),
				Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(format),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{apiFormat: format},
		state:   state,
	}

	errTest := errors.New("stream error")
	src := &errorStream{err: errTest}

	capMw := captureRawProviderStream(outbound)
	result, err := capMw.OnOutboundRawStream(ctx, src)
	require.NoError(t, err)

	for result.Next() { //nolint:revive // intentional drain
	}

	assert.Equal(t, errTest, result.Err())
	assert.Equal(t, errTest, state.PassThroughRecorder.Err())
}

func TestApplyPassThroughBodyPreservesMappedModel(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-model-mapping",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest: &llm.Request{
				Model:     "gpt-4o",
				APIFormat: llm.APIFormatOpenAIChatCompletion,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatOpenAIChatCompletion),
					Body:      []byte(`{"model":"my-alias","messages":[{"role":"user","content":"hi"}],"temperature":0.4}`),
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		Body:      []byte(`{"model":"gpt-4o","messages":[{"role":"user","content":"hi"}]}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.True(t, outbound.state.PassThroughApplied)
	require.Equal(t, "gpt-4o", gjson.GetBytes(processed.Body, "model").String())
	require.Equal(t, 0.4, gjson.GetBytes(processed.Body, "temperature").Float())
	require.Equal(t, "my-alias", gjson.GetBytes(outbound.state.LlmRequest.RawRequest.Body, "model").String())

	processed.Body[0] = '['
	require.Equal(t, `{"model":"my-alias","messages":[{"role":"user","content":"hi"}],"temperature":0.4}`, string(outbound.state.LlmRequest.RawRequest.Body))
}

func TestOpenAIJSONRequestBodyRoutingContracts(t *testing.T) {
	formats := []llm.APIFormat{
		llm.APIFormatOpenAIChatCompletion,
		llm.APIFormatOpenAICompletion,
		llm.APIFormatOpenAIResponse,
		llm.APIFormatOpenAIResponseCompact,
		llm.APIFormatOpenAIEmbedding,
		llm.APIFormatOpenAIModeration,
		llm.APIFormatOpenAIAlphaSearch,
		llm.APIFormatOpenAIImageGeneration,
		llm.APIFormatOpenAIVideo,
		llm.APIFormatOpenAISpeech,
	}

	for _, format := range formats {
		t.Run(format.String()+" pass-through", func(t *testing.T) {
			channel := &biz.Channel{Channel: &ent.Channel{
				ID:   1,
				Name: "openai-pass-through",
				Settings: &objects.ChannelSettings{
					PassThroughBody: lo.ToPtr(true),
				},
			}}
			outbound := &PersistentOutboundTransformer{state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest: &llm.Request{
					Model:     "provider-model",
					APIFormat: format,
					RawRequest: &httpclient.Request{
						APIFormat: format.String(),
						Body:      []byte(`{"model":"client-alias","official_future_field":{"enabled":true}}`),
					},
				},
			}}
			transformed := &httpclient.Request{
				APIFormat: format.String(),
				Body:      []byte(`{"model":"provider-model","converted_only":true}`),
			}

			processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(t.Context(), transformed)
			require.NoError(t, err)
			require.True(t, outbound.state.PassThroughApplied)
			require.Equal(t, "provider-model", gjson.GetBytes(processed.Body, "model").String())
			require.True(t, gjson.GetBytes(processed.Body, "official_future_field.enabled").Bool())
			require.False(t, gjson.GetBytes(processed.Body, "converted_only").Exists())
		})

		t.Run(format.String()+" conversion", func(t *testing.T) {
			channel := &biz.Channel{Channel: &ent.Channel{
				ID:   1,
				Name: "openai-conversion",
				Settings: &objects.ChannelSettings{
					PassThroughBody: lo.ToPtr(true),
				},
			}}
			outbound := &PersistentOutboundTransformer{state: &PersistenceState{
				CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
				LlmRequest: &llm.Request{
					Model:     "provider-model",
					APIFormat: format,
					RawRequest: &httpclient.Request{
						APIFormat: format.String(),
						Body:      []byte(`{"model":"client-alias","original_only":true}`),
					},
				},
			}}
			transformed := &httpclient.Request{
				APIFormat: llm.APIFormatAnthropicMessage.String(),
				Body:      []byte(`{"model":"provider-model","converted_only":true}`),
			}

			processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(t.Context(), transformed)
			require.NoError(t, err)
			require.False(t, outbound.state.PassThroughApplied)
			require.Equal(t, transformed, processed)
			require.True(t, gjson.GetBytes(processed.Body, "converted_only").Bool())
			require.False(t, gjson.GetBytes(processed.Body, "original_only").Exists())
		})
	}
}

func TestOpenAIResponseBodyRoutingContracts(t *testing.T) {
	formats := []llm.APIFormat{
		llm.APIFormatOpenAIChatCompletion,
		llm.APIFormatOpenAICompletion,
		llm.APIFormatOpenAIResponse,
		llm.APIFormatOpenAIResponseCompact,
		llm.APIFormatOpenAIEmbedding,
		llm.APIFormatOpenAIModeration,
		llm.APIFormatOpenAIAlphaSearch,
		llm.APIFormatOpenAIImageGeneration,
		llm.APIFormatOpenAIImageEdit,
		llm.APIFormatOpenAIVideo,
		llm.APIFormatOpenAISpeech,
		llm.APIFormatOpenAITranscription,
		llm.APIFormatOpenAITranslation,
	}

	for _, format := range formats {
		t.Run(format.String()+" pass-through", func(t *testing.T) {
			channel := &biz.Channel{Channel: &ent.Channel{
				ID:   1,
				Name: "openai-response-pass-through",
				Settings: &objects.ChannelSettings{
					PassThroughBody: lo.ToPtr(true),
				},
			}}
			raw := &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"raw":true}`)}
			outbound := &PersistentOutboundTransformer{state: &PersistenceState{
				CurrentCandidate:    &ChannelModelsCandidate{Channel: channel},
				LlmRequest:          &llm.Request{APIFormat: format},
				RawProviderRequest:  &httpclient.Request{APIFormat: format.String()},
				RawProviderResponse: raw,
			}}
			transformed := &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"transformed":true}`)}

			processed, err := applyPassThroughResponse(outbound).OnInboundRawResponse(t.Context(), transformed)
			require.NoError(t, err)
			require.Equal(t, raw, processed)
		})

		t.Run(format.String()+" conversion", func(t *testing.T) {
			channel := &biz.Channel{Channel: &ent.Channel{
				ID:   1,
				Name: "openai-response-conversion",
				Settings: &objects.ChannelSettings{
					PassThroughBody: lo.ToPtr(true),
				},
			}}
			outbound := &PersistentOutboundTransformer{state: &PersistenceState{
				CurrentCandidate:   &ChannelModelsCandidate{Channel: channel},
				LlmRequest:         &llm.Request{APIFormat: format},
				RawProviderRequest: &httpclient.Request{APIFormat: llm.APIFormatAnthropicMessage.String()},
				RawProviderResponse: &httpclient.Response{
					StatusCode: http.StatusOK,
					Body:       []byte(`{"raw":true}`),
				},
			}}
			transformed := &httpclient.Response{StatusCode: http.StatusOK, Body: []byte(`{"transformed":true}`)}

			processed, err := applyPassThroughResponse(outbound).OnInboundRawResponse(t.Context(), transformed)
			require.NoError(t, err)
			require.Equal(t, transformed, processed)
		})
	}
}

func TestApplyPassThroughBodySkipsWhenOutboundPolicyRejects(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "policy-pass-through",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	outbound := &PersistentOutboundTransformer{
		wrapped: &passthroughPolicyOutbound{
			passthroughOutbound: passthroughOutbound{format: llm.APIFormatOpenAIResponse},
			allow:               false,
		},
		state: &PersistenceState{
			CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
			OriginalRequestStream: lo.ToPtr(true),
			LlmRequest: &llm.Request{
				Model:     "gpt-5.4-mini",
				APIFormat: llm.APIFormatOpenAIResponse,
				Stream:    lo.ToPtr(true),
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatOpenAIResponse),
					Body:      []byte(`{"model":"gpt-5.4-mini","input":"hi","stream":true,"temperature":0.4}`),
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatOpenAIResponse),
		Body:      []byte(`{"model":"gpt-5.4-mini","input":[{"role":"user","content":"hi"}],"stream":true}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.False(t, outbound.state.PassThroughApplied)
	require.Equal(t, request, processed)
	require.False(t, gjson.GetBytes(processed.Body, "temperature").Exists())
}

func TestApplyPassThroughRequestHeaders(t *testing.T) {
	inboundHeaders := http.Header{
		"X-Codex-Turn-Metadata":                  {`{"session_id":"session-123","turn_id":"turn-456"}`},
		"X-Codex-Turn-State":                     {"ts-1"},
		"X-Codex-Window-Id":                      {"window-123"},
		"X-Client-Request-Id":                    {"request-123"},
		"X-Codex-Beta-Features":                  {"js_repl"},
		"Session-Id":                             {"session-123"},
		"Originator":                             {"codex_desktop_rs"},
		"X-Openai-Internal-Codex-Responses-Lite": {"true"},
		"Thread-Id":                              {"thread-123"},
		"Authorization":                          {"Bearer inbound-secret"},
		"Cookie":                                 {"session=inbound-secret"},
		"Host":                                   {"client.example"},
		"Content-Length":                         {"12345"},
		"X-Untrusted-Custom-Header":              {"do-not-forward"},
	}
	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			PassThroughApplied: true,
			LlmRequest: &llm.Request{
				APIFormat:  llm.APIFormatOpenAIResponse,
				RawRequest: &httpclient.Request{Headers: inboundHeaders},
			},
		},
	}
	request := &httpclient.Request{Headers: http.Header{
		"Authorization": {"Bearer provider-secret"},
		"Originator":    {"axonhub"},
	}}

	processed, err := applyPassThroughRequestHeaders(outbound).OnOutboundRawRequest(context.Background(), request)
	require.NoError(t, err)

	for _, header := range codexResponsesPassThroughHeaders {
		require.Equal(t, inboundHeaders.Values(header), processed.Headers.Values(header), header)
	}
	require.Equal(t, "Bearer provider-secret", processed.Headers.Get("Authorization"))
	require.Empty(t, processed.Headers.Get("X-Openai-Internal-Codex-Responses-Lite"))
	require.Empty(t, processed.Headers.Get("Cookie"))
	require.Empty(t, processed.Headers.Get("Host"))
	require.Empty(t, processed.Headers.Get("Content-Length"))
	require.Empty(t, processed.Headers.Get("X-Untrusted-Custom-Header"))
}

func TestApplyPassThroughRequestHeadersRequiresResponsesBodyPassThrough(t *testing.T) {
	tests := []struct {
		name               string
		passThroughApplied bool
		apiFormat          llm.APIFormat
	}{
		{name: "body pass-through not applied", apiFormat: llm.APIFormatOpenAIResponse},
		{name: "different API format", passThroughApplied: true, apiFormat: llm.APIFormatOpenAIChatCompletion},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			outbound := &PersistentOutboundTransformer{
				state: &PersistenceState{
					PassThroughApplied: tt.passThroughApplied,
					LlmRequest: &llm.Request{
						APIFormat: tt.apiFormat,
						RawRequest: &httpclient.Request{Headers: http.Header{
							"X-Codex-Turn-Metadata": {"must-not-forward"},
						}},
					},
				},
			}
			request := &httpclient.Request{Headers: make(http.Header)}

			processed, err := applyPassThroughRequestHeaders(outbound).OnOutboundRawRequest(context.Background(), request)
			require.NoError(t, err)
			require.Empty(t, processed.Headers.Get("X-Codex-Turn-Metadata"))
		})
	}
}

// TestApplyPassThroughBodyMasksPromptProtectedOpenAIContent verifies that pass-through
// retains the client's JSON structure while applying prompt-protection replacements.
func TestApplyPassThroughBodyMasksPromptProtectedOpenAIContent(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-prompt-protection",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	rule := &ent.PromptProtectionRule{
		Name:    "mask-secret",
		Pattern: "secret-[0-9]+",
		Settings: &objects.PromptProtectionSettings{
			Action:      objects.PromptProtectionActionMask,
			Replacement: "[MASKED]",
			Scopes:      []objects.PromptProtectionScope{objects.PromptProtectionScopeUser},
		},
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate:          &ChannelModelsCandidate{Channel: channel},
			PromptProtectionMaskRules: []*ent.PromptProtectionRule{rule},
			LlmRequest: &llm.Request{
				Model:     "gpt-4o",
				APIFormat: llm.APIFormatOpenAIChatCompletion,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatOpenAIChatCompletion),
					Body:      []byte(`{"model":"my-alias","messages":[{"role":"system","content":"secret-001"},{"role":"user","content":"secret-002"},{"role":"user","content":[{"type":"text","text":"secret-003"},{"type":"image_url","image_url":{"url":"https://example.com/image.png"}}]}],"provider_option":{"preserve":true}}`),
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		Body:      []byte(`{"model":"gpt-4o","messages":[]}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	assert.Equal(t, "gpt-4o", gjson.GetBytes(processed.Body, "model").String())
	assert.Equal(t, "secret-001", gjson.GetBytes(processed.Body, "messages.0.content").String())
	assert.Equal(t, "[MASKED]", gjson.GetBytes(processed.Body, "messages.1.content").String())
	assert.Equal(t, "[MASKED]", gjson.GetBytes(processed.Body, "messages.2.content.0.text").String())
	assert.Equal(t, "https://example.com/image.png", gjson.GetBytes(processed.Body, "messages.2.content.1.image_url.url").String())
	assert.True(t, gjson.GetBytes(processed.Body, "provider_option.preserve").Bool())
}

// TestApplyPassThroughBodyKeepsProtectedBodyForUnsupportedPromptLayout verifies
// that an unknown raw JSON layout cannot cause protected text to be replayed.
func TestApplyPassThroughBodyKeepsProtectedBodyForUnsupportedPromptLayout(t *testing.T) {
	ctx := context.Background()
	format := llm.APIFormatAiSDKText
	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-prompt-protection-fallback",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	rule := &ent.PromptProtectionRule{
		Name:    "mask-secret",
		Pattern: "secret",
		Settings: &objects.PromptProtectionSettings{
			Action:      objects.PromptProtectionActionMask,
			Replacement: "[MASKED]",
		},
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate:          &ChannelModelsCandidate{Channel: channel},
			PromptProtectionMaskRules: []*ent.PromptProtectionRule{rule},
			LlmRequest: &llm.Request{
				APIFormat: format,
				RawRequest: &httpclient.Request{
					APIFormat: string(format),
					Body:      []byte(`{"messages":[{"role":"user","content":"secret"}]}`),
				},
			},
		},
	}
	request := &httpclient.Request{
		APIFormat: string(format),
		Body:      []byte(`{"messages":[{"role":"user","content":"[MASKED]"}]}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	assert.Equal(t, string(request.Body), string(processed.Body))
	assert.NotContains(t, string(processed.Body), `"content":"secret"`)
}

func TestApplyPassThroughBodyPreservesMappedModelForJinaRerank(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-jina-rerank-model-mapping",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest: &llm.Request{
				Model:     "Qwen/Qwen3-Reranker-8B",
				APIFormat: llm.APIFormatJinaRerank,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatJinaRerank),
					Body:      []byte(`{"model":"Qwen-3-Rerank-8B","query":"what is ai","documents":["a","b"],"top_n":2}`),
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatJinaRerank),
		Body:      []byte(`{"model":"Qwen/Qwen3-Reranker-8B","query":"what is ai","documents":["a","b"]}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.Equal(t, "Qwen/Qwen3-Reranker-8B", gjson.GetBytes(processed.Body, "model").String())
	require.Equal(t, float64(2), gjson.GetBytes(processed.Body, "top_n").Float())
	require.Equal(t, "Qwen-3-Rerank-8B", gjson.GetBytes(outbound.state.LlmRequest.RawRequest.Body, "model").String())
}

func TestApplyPassThroughBodyPreservesMappedModelForJinaEmbedding(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-jina-embedding-model-mapping",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest: &llm.Request{
				Model:     "jina-embeddings-v3",
				APIFormat: llm.APIFormatJinaEmbedding,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatJinaEmbedding),
					Body:      []byte(`{"model":"my-embedding-alias","input":"hello","task":"retrieval.query"}`),
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatJinaEmbedding),
		Body:      []byte(`{"model":"jina-embeddings-v3","input":"hello"}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.Equal(t, "jina-embeddings-v3", gjson.GetBytes(processed.Body, "model").String())
	require.Equal(t, "retrieval.query", gjson.GetBytes(processed.Body, "task").String())
	require.Equal(t, "my-embedding-alias", gjson.GetBytes(outbound.state.LlmRequest.RawRequest.Body, "model").String())
}

func TestApplyPassThroughBodySkipsPassThroughWhenSupportedStreamParameterChanges(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-stream-upgrade",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest: &llm.Request{
				Model:     "gpt-4o",
				Stream:    lo.ToPtr(true),
				APIFormat: llm.APIFormatOpenAIChatCompletion,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatOpenAIChatCompletion),
					Body:      []byte(`{"model":"my-alias","stream":false,"messages":[{"role":"user","content":"hi"}],"temperature":0.4}`),
				},
			},
		},
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.Equal(t, string(request.Body), string(processed.Body))
	require.Equal(t, "gpt-4o", gjson.GetBytes(processed.Body, "model").String())
	require.True(t, gjson.GetBytes(processed.Body, "stream").Bool())
	require.False(t, gjson.GetBytes(processed.Body, "temperature").Exists())
}

func TestApplyPassThroughBodyPreservesAlignedStreamWithoutPatchingIt(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-aligned-stream",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
			OriginalRequestStream: lo.ToPtr(true),
			LlmRequest: &llm.Request{
				Model:     "gpt-4o",
				Stream:    lo.ToPtr(true),
				APIFormat: llm.APIFormatOpenAIChatCompletion,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatOpenAIChatCompletion),
					Body:      []byte(`{"model":"my-alias","stream":true,"messages":[{"role":"user","content":"hi"}],"temperature":0.4}`),
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatOpenAIChatCompletion),
		Body:      []byte(`{"model":"gpt-4o","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.Equal(t, "gpt-4o", gjson.GetBytes(processed.Body, "model").String())
	require.True(t, gjson.GetBytes(processed.Body, "stream").Bool())
	require.Equal(t, 0.4, gjson.GetBytes(processed.Body, "temperature").Float())
}

func TestMergePassThroughBodySkipsFormatsWithoutTopLevelModel(t *testing.T) {
	rawBody := []byte(`{"contents":[{"role":"user","parts":[{"text":"hi"}]}]}`)

	merged, err := mergePassThroughRequestBody(rawBody, llm.APIFormatGeminiContents, "gemini-2.5-pro")
	require.NoError(t, err)
	require.Equal(t, string(rawBody), string(merged))
}

func TestMergePassThroughBodyPatchesModerationModel(t *testing.T) {
	rawBody := []byte(`{"model":"omni-moderation-latest","input":"hello"}`)

	merged, err := mergePassThroughRequestBody(rawBody, llm.APIFormatOpenAIModeration, "provider-moderation-v1")
	require.NoError(t, err)
	require.Equal(t, "provider-moderation-v1", gjson.GetBytes(merged, "model").String())
	require.Equal(t, "hello", gjson.GetBytes(merged, "input").String())
}

func TestMergePassThroughBodyPatchesDecisionsModel(t *testing.T) {
	rawBody := []byte(`{"model":"client-model","input":"context","x_beta":{"choice":true}}`)

	merged, err := mergePassThroughRequestBody(rawBody, llm.APIFormatOpenAIDecisions, "provider-model")
	require.NoError(t, err)
	require.Equal(t, "provider-model", gjson.GetBytes(merged, "model").String())
	require.Equal(t, "context", gjson.GetBytes(merged, "input").String())
	require.True(t, gjson.GetBytes(merged, "x_beta.choice").Bool())
}

// TestApplyUserAgentPassThrough tests the User-Agent pass-through middleware.
func TestApplyUserAgentPassThrough(t *testing.T) {
	tests := []struct {
		name             string
		channelUASetting *bool // Channel-level override
		globalUAEnabled  bool  // System-level setting
		clientUA         string
		outboundUA       string // User-Agent already set by the outbound transformer
		wantUAHeader     string
	}{
		{
			name:             "channel_disabled_ignores_global",
			channelUASetting: new(false),
			globalUAEnabled:  true,
			clientUA:         "Client/1.0",
			wantUAHeader:     "axonhub/1.0", // Pass-through disabled: middleware sets default UA
		},
		{
			name:             "channel_enabled_ignores_global",
			channelUASetting: new(true),
			globalUAEnabled:  false,
			clientUA:         "Client/1.0",
			wantUAHeader:     "Client/1.0",
		},
		{
			name:             "channel_nil_inherits_global_disabled",
			channelUASetting: nil,
			globalUAEnabled:  false,
			clientUA:         "Client/1.0",
			wantUAHeader:     "axonhub/1.0", // Pass-through disabled: middleware sets default UA
		},
		{
			name:             "channel_nil_inherits_global_enabled",
			channelUASetting: nil,
			globalUAEnabled:  true,
			clientUA:         "Client/1.0",
			wantUAHeader:     "Client/1.0",
		},
		{
			name:             "enabled_but_no_client_ua",
			channelUASetting: new(true),
			globalUAEnabled:  true,
			clientUA:         "",
			wantUAHeader:     "",
		},
		{
			// Issue #2303: provider-required UA set by the outbound transformer
			// (e.g. GitHubCopilotChat for Copilot channels) must survive when
			// pass-through is disabled; otherwise real upstream calls go out
			// with the axonhub default while channel checks use the correct UA.
			name:             "disabled_preserves_transformer_set_ua",
			channelUASetting: nil,
			globalUAEnabled:  false,
			clientUA:         "",
			outboundUA:       "GitHubCopilotChat/0.26.7",
			wantUAHeader:     "GitHubCopilotChat/0.26.7",
		},
		{
			name:             "enabled_still_overrides_transformer_set_ua",
			channelUASetting: new(true),
			globalUAEnabled:  false,
			clientUA:         "Client/1.0",
			outboundUA:       "GitHubCopilotChat/0.26.7",
			wantUAHeader:     "Client/1.0",
		},
		{
			// Issue #2635: with the switch off the codex outbound transformer
			// presents a codex-client-like default UA instead of copying the
			// client's. That transformer-owned value must survive here, so the
			// client UA never reaches the upstream. (The literal mirrors the
			// unexported codexDefaultUserAgent in the codex transformer.)
			name:             "disabled_preserves_codex_transformer_default_ua",
			channelUASetting: nil,
			globalUAEnabled:  false,
			clientUA:         "ZCode/3.14.4 (darwin arm64)",
			outboundUA:       "codex_cli_rs/0.159.0",
			wantUAHeader:     "codex_cli_rs/0.159.0",
		},
		{
			// Issue #2635: with the switch on the client UA overrides the codex
			// transformer default, which is what makes the switch effective.
			name:             "enabled_overrides_codex_transformer_default_ua",
			channelUASetting: new(true),
			globalUAEnabled:  false,
			clientUA:         "ZCode/3.14.4 (darwin arm64)",
			outboundUA:       "codex_cli_rs/0.159.0",
			wantUAHeader:     "ZCode/3.14.4 (darwin arm64)",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()

			// Create mock channel with optional pass-through setting
			channelSettings := &objects.ChannelSettings{}
			if tt.channelUASetting != nil {
				channelSettings.PassThroughUserAgent = tt.channelUASetting
			}

			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:       1,
					Name:     "test-channel",
					Settings: channelSettings,
				},
				Outbound: &mockTransformer{},
			}

			// Create raw request with client UA - RawRequest is *httpclient.Request in llm.Request
			rawHeaders := make(http.Header)
			if tt.clientUA != "" {
				rawHeaders.Set("User-Agent", tt.clientUA)
			}

			llmRequest := &llm.Request{
				Model: "gpt-4",
				RawRequest: &httpclient.Request{
					Headers: rawHeaders,
				},
			}

			// Create outbound transformer
			outbound := &PersistentOutboundTransformer{
				wrapped: &mockTransformer{},
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest:       llmRequest,
					Settings:         &RequestSettings{UserAgentPassThrough: tt.globalUAEnabled},
				},
			}

			// Create middleware
			middleware := applyUserAgentPassThrough(outbound)

			// Execute middleware
			rawRequest := &httpclient.Request{
				Headers: http.Header{"Version": {"0.160.0"}},
			}
			if tt.outboundUA != "" {
				rawRequest.Headers.Set("User-Agent", tt.outboundUA)
			}
			processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)

			require.NoError(t, err)
			require.NotNil(t, processedRequest)
			require.Equal(t, "0.160.0", processedRequest.Headers.Get("Version"))

			// Verify User-Agent header is set correctly
			if tt.wantUAHeader != "" {
				require.Equal(t, tt.wantUAHeader, processedRequest.Headers.Get("User-Agent"))
			} else {
				// When no User-Agent expected, header should be empty
				require.Empty(t, processedRequest.Headers.Get("User-Agent"))
			}
		})
	}
}

// TestApplyUserAgentPassThrough_RespectsSkipInboundHeaderFilter verifies that
// transformers owning the wire User-Agent (e.g. Mistral Vibe CLI simulation)
// are not overwritten by global or channel-level User-Agent pass-through while
// leaving the shared inbound RawRequest.Headers untouched for failovers.
func TestApplyUserAgentPassThrough_RespectsSkipInboundHeaderFilter(t *testing.T) {
	ctx := context.Background()
	ch := &biz.Channel{
		Channel: &ent.Channel{
			ID:       1,
			Name:     "vibe-channel",
			Settings: &objects.ChannelSettings{PassThroughUserAgent: lo.ToPtr(true)},
		},
		Outbound: &mockTransformer{},
	}
	rawHeaders := http.Header{"User-Agent": []string{"Mistral-Vibe/3.2.1"}}
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: ch},
			LlmRequest: &llm.Request{
				Model:      "mistral-large-4-0",
				RawRequest: &httpclient.Request{Headers: rawHeaders},
			},
			Settings: &RequestSettings{UserAgentPassThrough: true},
		},
	}

	rawRequest := &httpclient.Request{
		Headers: http.Header{"User-Agent": []string{"mistral-client-python/Mistral-Vibe/3.2.1"}},
		SkipInboundHeaderFilter: func(canonicalKey string) bool {
			return canonicalKey == "User-Agent"
		},
	}

	processed, err := applyUserAgentPassThrough(outbound).OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)
	require.Equal(t, "mistral-client-python/Mistral-Vibe/3.2.1", processed.Headers.Get("User-Agent"))
	require.Equal(t, "Mistral-Vibe/3.2.1", rawHeaders.Get("User-Agent"))
}

// TestApplyUserAgentPassThrough_NoChannel tests the middleware when no channel is selected.
func TestApplyUserAgentPassThrough_NoChannel(t *testing.T) {
	ctx := context.Background()

	// Create outbound without a channel or settings snapshot
	outbound := &PersistentOutboundTransformer{
		wrapped: &mockTransformer{},
		state:   &PersistenceState{},
	}

	// Create middleware
	middleware := applyUserAgentPassThrough(outbound)

	// Execute middleware
	rawRequest := &httpclient.Request{
		Headers: make(http.Header),
	}
	processedRequest, err := middleware.OnOutboundRawRequest(ctx, rawRequest)
	require.NoError(t, err)
	require.NotNil(t, processedRequest)
}

func TestApplyPassThroughBodySkipsMultipartFormats(t *testing.T) {
	ctx := context.Background()

	tests := []struct {
		name      string
		apiFormat llm.APIFormat
	}{
		{name: "audio transcription", apiFormat: llm.APIFormatOpenAITranscription},
		{name: "audio translation", apiFormat: llm.APIFormatOpenAITranslation},
		{name: "image edit", apiFormat: llm.APIFormatOpenAIImageEdit},
		{name: "image variation", apiFormat: llm.APIFormatOpenAIImageVariation},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			channel := &biz.Channel{
				Channel: &ent.Channel{
					ID:   1,
					Name: "pass-through-multipart",
					Settings: &objects.ChannelSettings{
						PassThroughBody: lo.ToPtr(true),
					},
				},
			}

			// The inbound multipart body uses the client boundary; the outbound transformer
			// rebuilds the multipart body with a new boundary, so the inbound bytes must not
			// replace the outbound body.
			inboundBody := []byte("--client-boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\noriginal-model\r\n--client-boundary--\r\n")
			outboundBody := []byte("--new-boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nmapped-model\r\n--new-boundary--\r\n")

			outbound := &PersistentOutboundTransformer{
				state: &PersistenceState{
					CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
					LlmRequest: &llm.Request{
						Model:     "mapped-model",
						APIFormat: tt.apiFormat,
						RawRequest: &httpclient.Request{
							APIFormat: string(tt.apiFormat),
							Body:      inboundBody,
						},
					},
				},
			}

			request := &httpclient.Request{
				APIFormat: string(tt.apiFormat),
				Body:      outboundBody,
			}

			processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
			require.NoError(t, err)
			require.Equal(t, outboundBody, processed.Body)
			require.False(t, outbound.state.PassThroughApplied)
		})
	}
}

func TestApplyPassThroughBodySkipsMultipartVideo(t *testing.T) {
	channel := &biz.Channel{Channel: &ent.Channel{
		ID:   1,
		Name: "pass-through-multipart-video",
		Settings: &objects.ChannelSettings{
			PassThroughBody: lo.ToPtr(true),
		},
	}}
	inboundBody := []byte("--client-boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nclient-alias\r\n--client-boundary--\r\n")
	outboundBody := []byte("--provider-boundary\r\nContent-Disposition: form-data; name=\"model\"\r\n\r\nprovider-model\r\n--provider-boundary--\r\n")
	outbound := &PersistentOutboundTransformer{state: &PersistenceState{
		CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
		LlmRequest: &llm.Request{
			Model:     "provider-model",
			APIFormat: llm.APIFormatOpenAIVideo,
			RawRequest: &httpclient.Request{
				APIFormat: llm.APIFormatOpenAIVideo.String(),
				Headers:   http.Header{"Content-Type": []string{"multipart/form-data; boundary=client-boundary"}},
				Body:      inboundBody,
			},
		},
	}}
	request := &httpclient.Request{
		APIFormat: llm.APIFormatOpenAIVideo.String(),
		Headers:   http.Header{"Content-Type": []string{"multipart/form-data; boundary=provider-boundary"}},
		Body:      outboundBody,
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(t.Context(), request)
	require.NoError(t, err)
	require.False(t, outbound.state.PassThroughApplied)
	require.Equal(t, outboundBody, processed.Body)
}

func TestApplyPassThroughBodyAppliesJSONImageEdit(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-json-image-edit",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	inboundBody := []byte(`{"model":"my-edit-alias","prompt":"make it blue","image":"data:image/png;base64,aGk="}`)
	outboundBody := []byte("--new-boundary\r\nContent-Disposition: form-data; name=\"prompt\"\r\n\r\nmake it blue\r\n--new-boundary--\r\n")

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest: &llm.Request{
				Model:     "sensenova-u1.5-lite",
				APIFormat: llm.APIFormatOpenAIImageEdit,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatOpenAIImageEdit),
					Headers:   http.Header{"Content-Type": []string{"application/json"}},
					Body:      inboundBody,
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat:   string(llm.APIFormatOpenAIImageEdit),
		Headers:     http.Header{"Content-Type": []string{"multipart/form-data; boundary=new-boundary"}},
		ContentType: "multipart/form-data; boundary=new-boundary",
		Body:        outboundBody,
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.True(t, outbound.state.PassThroughApplied)

	// The raw JSON body replaces the rebuilt multipart body, with the mapped model patched in.
	require.Equal(t, "sensenova-u1.5-lite", gjson.GetBytes(processed.Body, "model").String())
	require.Equal(t, "make it blue", gjson.GetBytes(processed.Body, "prompt").String())

	// Content-Type must match the replayed JSON body instead of the rebuilt multipart one.
	require.Equal(t, "application/json", processed.Headers.Get("Content-Type"))
	require.Equal(t, "application/json", processed.ContentType)
}

func TestPassThroughBodySupported_ImageEditContentType(t *testing.T) {
	tests := []struct {
		name        string
		contentType string
		supported   bool
	}{
		{name: "json", contentType: "application/json", supported: true},
		{name: "json with charset", contentType: "application/json; charset=utf-8", supported: true},
		{name: "json patch", contentType: "application/json-patch+json", supported: false},
		{name: "invalid", contentType: "application/json; charset", supported: false},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			req := &llm.Request{
				APIFormat: llm.APIFormatOpenAIImageEdit,
				RawRequest: &httpclient.Request{
					Headers: http.Header{"Content-Type": []string{tt.contentType}},
				},
			}
			require.Equal(t, tt.supported, passThroughBodySupported(req))
		})
	}
}

func TestApplyPassThroughBodyAppliesSpeechModelPatch(t *testing.T) {
	ctx := context.Background()

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "pass-through-speech",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}

	outbound := &PersistentOutboundTransformer{
		state: &PersistenceState{
			CurrentCandidate: &ChannelModelsCandidate{Channel: channel},
			LlmRequest: &llm.Request{
				Model:     "tts-1-hd",
				APIFormat: llm.APIFormatOpenAISpeech,
				RawRequest: &httpclient.Request{
					APIFormat: string(llm.APIFormatOpenAISpeech),
					Body:      []byte(`{"model":"my-tts-alias","input":"hello","voice":"alloy"}`),
				},
			},
		},
	}

	request := &httpclient.Request{
		APIFormat: string(llm.APIFormatOpenAISpeech),
		Body:      []byte(`{"model":"tts-1-hd","input":"hello","voice":"alloy"}`),
	}

	processed, err := applyPassThroughRequestBody(outbound, nil).OnOutboundRawRequest(ctx, request)
	require.NoError(t, err)
	require.Equal(t, "tts-1-hd", gjson.GetBytes(processed.Body, "model").String())
	require.Equal(t, "alloy", gjson.GetBytes(processed.Body, "voice").String())
}

// closeOrderObserver is a minimal DeliveryAcknowledger for delivery-gate tests.
type closeOrderObserver struct {
	acknowledged bool
}

func (o *closeOrderObserver) AcknowledgeDelivery() { o.acknowledged = true }

func (o *closeOrderObserver) DeliveryAcknowledged() bool { return o.acknowledged }

type acknowledgingStream struct {
	streams.Stream[*httpclient.StreamEvent]
	closeOrderObserver
}

func TestWithPassThroughDelivery_AcknowledgesTransformedStream(t *testing.T) {
	// Persistence of the attempt lives on the transformed stream, so a delivered
	// terminal raw event must be acknowledged there.
	transformed := &acknowledgingStream{Stream: testHTTPStream(nil)}
	stream := withPassThroughDelivery(context.Background(), transformed, testHTTPStream(nil))

	boundary, ok := stream.(streams.DeliveryBoundary)
	require.True(t, ok)
	require.NoError(t, boundary.Deliver(context.Background(), func() (bool, error) { return true, nil }))
	assert.True(t, transformed.acknowledged)
	assert.True(t, stream.(streams.DeliveryAcknowledger).DeliveryAcknowledged())
}

func TestPassThroughStream_ResponsePolicyVeto(t *testing.T) {
	ctx := context.Background()
	format := llm.APIFormatOpenAIChatCompletion

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   1,
			Name: "test",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
	}
	policy := &passthroughResponsePolicyOutbound{
		format: format,
		allow:  false,
	}
	state := &PersistenceState{
		CurrentCandidate:      &ChannelModelsCandidate{Channel: channel},
		OriginalRequestStream: lo.ToPtr(true),
		LlmRequest: &llm.Request{
			APIFormat: format,
			Stream:    lo.ToPtr(true),
			RawRequest: &httpclient.Request{
				APIFormat: string(format),
				Body:      []byte(`{"model":"mistral-small-latest","stream":true,"messages":[{"role":"user","content":"hi"}]}`),
			},
		},
		RawProviderRequest: &httpclient.Request{
			APIFormat: string(format),
		},
	}
	outbound := &PersistentOutboundTransformer{
		wrapped: policy,
		state:   state,
	}

	rawEvents := []*httpclient.StreamEvent{{Data: json.RawMessage(`"raw-evt"`)}}
	captured, err := captureRawProviderStream(outbound).OnOutboundRawStream(ctx, testHTTPStream(rawEvents))
	require.NoError(t, err)
	assert.Nil(t, state.PassThroughRecorder, "vetoed stream should not attach raw recorder")

	// Even if a recorder were pre-populated, applyPassThroughStream must respect the veto.
	state.PassThroughRecorder = &rawEventRecorder{source: captured}
	transformed := testHTTPStream([]*httpclient.StreamEvent{{Data: json.RawMessage(`"transformed-evt"`)}})
	result, err := applyPassThroughStream(outbound).OnInboundRawStream(ctx, transformed)
	require.NoError(t, err)
	require.True(t, result.Next())
	assert.Equal(t, `"transformed-evt"`, string(result.Current().Data))
	assert.False(t, result.Next())
}

func TestPassThroughStream_MistralChatVetoKeepsTransformedRequestAndStream(t *testing.T) {
	const model = "mistral-small-2603"

	provider, err := mistral.NewOutboundTransformer("https://api.mistral.ai/v1", "test-api-key")
	require.NoError(t, err)

	channel := &biz.Channel{
		Channel: &ent.Channel{
			ID:   2,
			Name: "mistral",
			Settings: &objects.ChannelSettings{
				PassThroughBody: lo.ToPtr(true),
			},
		},
		Outbound: provider,
	}
	candidate := &ChannelModelsCandidate{
		Channel: channel,
		Models: []biz.ChannelModelEntry{
			{RequestModel: model, ActualModel: model, Source: "direct"},
		},
		APIFormat: string(llm.APIFormatOpenAIChatCompletion),
	}
	state := &PersistenceState{
		OriginalModel:           model,
		ChannelModelsCandidates: []*ChannelModelsCandidate{candidate},
	}
	inbound, outbound := NewPersistentTransformers(state, openai.NewInboundTransformer())
	executor := &mockExecutor{
		streamEvents: []*httpclient.StreamEvent{
			{Data: json.RawMessage(`{"id":"cmpl-1","object":"chat.completion.chunk","created":1,"model":"mistral-small-2603","choices":[{"index":0,"delta":{"role":"assistant","content":[{"type":"thinking","thinking":[{"type":"text","text":"step 1"}]}]},"finish_reason":null}],"p":"abc"}`)},
			{Data: json.RawMessage(`{"id":"cmpl-1","object":"chat.completion.chunk","created":1,"model":"mistral-small-2603","choices":[{"index":0,"delta":{"content":"hello"},"finish_reason":"stop"}],"usage":{"prompt_tokens":10,"completion_tokens":5,"total_tokens":15}}`)},
			{Data: json.RawMessage(`[DONE]`)},
		},
	}
	pipe := pipeline.NewFactory(executor).Pipeline(
		inbound,
		outbound,
		pipeline.WithEmptyResponseDetection(),
		pipeline.WithMiddlewares(
			applyPassThroughStream(outbound),
			applyPassThroughRequestBody(outbound, nil),
			captureRawProviderStream(outbound),
		),
	)

	requestBody := []byte(`{"model":"mistral-small-2603","stream":true,"seed":42,"user":"u1","max_completion_tokens":64,"messages":[{"role":"developer","content":"be brief"},{"role":"user","content":"hi"}]}`)
	events := processPassThroughStream(t, pipe.Process, &httpclient.Request{
		Method:      http.MethodPost,
		URL:         "/v1/chat/completions",
		ContentType: "application/json",
		Headers:     http.Header{"Content-Type": []string{"application/json"}},
		Body:        requestBody,
	})

	// Request body pass-through was vetoed: OpenAI-only keys were rewritten/stripped.
	require.NotNil(t, executor.lastRequest)
	assert.False(t, gjson.GetBytes(executor.lastRequest.Body, "seed").Exists())
	assert.False(t, gjson.GetBytes(executor.lastRequest.Body, "user").Exists())
	assert.False(t, gjson.GetBytes(executor.lastRequest.Body, "max_completion_tokens").Exists())
	assert.Equal(t, int64(42), gjson.GetBytes(executor.lastRequest.Body, "random_seed").Int())
	assert.Equal(t, int64(64), gjson.GetBytes(executor.lastRequest.Body, "max_tokens").Int())
	assert.Equal(t, "system", gjson.GetBytes(executor.lastRequest.Body, "messages.0.role").String())

	// Response stream pass-through was vetoed: thinking chunk became OpenAI reasoning_content.
	assert.Nil(t, state.PassThroughRecorder)
	var reasoningText, contentText string
	for _, ev := range events {
		if string(ev.Data) == "[DONE]" {
			continue
		}
		assert.False(t, gjson.GetBytes(ev.Data, "choices.0.delta.content").IsArray(),
			"raw Mistral thinking content array must not leak to OpenAI client: %s", string(ev.Data))
		reasoningText += gjson.GetBytes(ev.Data, "choices.0.delta.reasoning_content").String()
		contentText += gjson.GetBytes(ev.Data, "choices.0.delta.content").String()
	}
	assert.Equal(t, "step 1", reasoningText)
	assert.Equal(t, "hello", contentText)
}
