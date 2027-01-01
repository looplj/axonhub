// 职责: 验证 Mistral Responses、Embeddings、Moderations、Audio Speech 与 Transcriptions 出站协议适配逻辑。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/transformer/mistral/responses.go
//   llm/transformer/mistral/embedding.go
//   llm/transformer/mistral/moderation.go
//   llm/transformer/mistral/audio.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package mistral

import (
	"encoding/base64"
	"encoding/binary"
	"math"
	"net/http"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

func testResponsesOutbound(t *testing.T) *ResponsesOutboundTransformer {
	t.Helper()
	out, err := NewResponsesOutboundTransformerWithConfig(&responses.Config{
		BaseURL:        "https://api.mistral.ai/v1",
		APIKeyProvider: auth.NewStaticKeyProvider("sk-test"),
	})
	require.NoError(t, err)
	return out
}

func TestResponsesOutbound_NormalizesStatelessFieldsAndPreservesSemanticErrors(t *testing.T) {
	out := testResponsesOutbound(t)

	httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:              "mistral-small-latest",
		Stream:             lo.ToPtr(false),
		Store:              lo.ToPtr(true),
		TopLogprobs:        lo.ToPtr(int64(3)),
		PreviousResponseID: lo.ToPtr("resp_prev_123"),
		ReasoningEffort:    "medium",
		Metadata: map[string]string{
			"trace_id": "trace-1",
			"empty":    "",
		},
		TransformerMetadata: map[string]any{
			"truncation": lo.ToPtr("auto"),
		},
		Tools: []llm.Tool{
			{Type: llm.ToolTypeWebSearch},
			{
				Type: "function",
				Function: llm.Function{
					Name: "lookup",
				},
			},
		},
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hello")}},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/responses", httpReq.URL)
	require.Equal(t, "application/json", httpReq.Headers.Get("Accept"))
	require.False(t, out.AllowPassThroughBody(t.Context(), nil, httpReq))
	require.False(t, out.AllowPassThroughResponse(t.Context(), nil, httpReq))

	// Normalized fields
	require.Equal(t, gjson.False, gjson.GetBytes(httpReq.Body, "store").Type)
	require.False(t, gjson.GetBytes(httpReq.Body, "truncation").Exists())
	require.False(t, gjson.GetBytes(httpReq.Body, "top_logprobs").Exists())
	require.Equal(t, "trace-1", gjson.GetBytes(httpReq.Body, "metadata.trace_id").String())
	require.False(t, gjson.GetBytes(httpReq.Body, "metadata.empty").Exists())

	greedyRewritten, err := rewriteResponsesRequestBody([]byte(`{"model":"mistral-small-latest","temperature":0,"top_p":0.9}`))
	require.NoError(t, err)
	require.Equal(t, float64(1), gjson.GetBytes(greedyRewritten, "top_p").Float())

	// Preserved semantic fields (so Mistral surfaces clear errors instead of silent drift)
	require.Equal(t, "resp_prev_123", gjson.GetBytes(httpReq.Body, "previous_response_id").String())
	require.Equal(t, "medium", gjson.GetBytes(httpReq.Body, "reasoning.effort").String())
	require.Equal(t, "web_search", gjson.GetBytes(httpReq.Body, "tools.0.type").String())
	require.Equal(t, "function", gjson.GetBytes(httpReq.Body, "tools.1.type").String())
}

func TestResponsesOutbound_KeepsDisabledTruncationAndParsesMistralErrors(t *testing.T) {
	out := testResponsesOutbound(t)

	httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "ministral-3b-2512",
		Stream:      lo.ToPtr(true),
		Store:       lo.ToPtr(false),
		TopLogprobs: lo.ToPtr(int64(0)),
		TransformerMetadata: map[string]any{
			"truncation": "disabled",
		},
		Messages: []llm.Message{
			{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "text/event-stream", httpReq.Headers.Get("Accept"))
	require.Equal(t, gjson.False, gjson.GetBytes(httpReq.Body, "store").Type)
	require.Equal(t, "disabled", gjson.GetBytes(httpReq.Body, "truncation").String())
	require.Equal(t, int64(0), gjson.GetBytes(httpReq.Body, "top_logprobs").Int())

	// Parses OpenAI-style, Mistral-style, and FastAPI validation errors.
	errResp := out.TransformError(t.Context(), &httpclient.Error{
		StatusCode: http.StatusUnprocessableEntity,
		Body:       []byte(`{"detail":[{"type":"value_error","loc":["body","metadata"],"msg":"metadata value cannot be empty"}]}`),
	})
	require.Equal(t, http.StatusUnprocessableEntity, errResp.StatusCode)
	require.Equal(t, "metadata value cannot be empty", errResp.Detail.Message)

	errResp2 := out.TransformError(t.Context(), &httpclient.Error{
		StatusCode: http.StatusBadRequest,
		Body:       []byte(`{"error":{"code":"3051","message":"store: Input should be False","param":"store","type":"invalid_request_error"}}`),
	})
	require.Equal(t, http.StatusBadRequest, errResp2.StatusCode)
	require.Equal(t, "3051", errResp2.Detail.Code)
	require.Equal(t, "store: Input should be False", errResp2.Detail.Message)

	// TransformResponse on >= 400 delegates to Mistral error parsing instead of raw error strings.
	_, err = out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusUnprocessableEntity,
		Body:       []byte(`{"detail":[{"type":"value_error","loc":["body","store"],"msg":"store must be false"}]}`),
	})
	var parsedRespErr *llm.ResponseError
	require.ErrorAs(t, err, &parsedRespErr)
	require.Equal(t, http.StatusUnprocessableEntity, parsedRespErr.StatusCode)
	require.Equal(t, "store must be false", parsedRespErr.Detail.Message)
}

func TestResponsesOutbound_ParsesFloatCreatedAtAndReasoningTextStream(t *testing.T) {
	out := testResponsesOutbound(t)

	resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Body: []byte(`{
			"id":"resp_1",
			"object":"response",
			"created_at":1796480713.0,
			"model":"mistral-small-latest",
			"status":"completed",
			"output":[
				{"id":"rs_1","type":"reasoning","status":"completed","summary":[],"content":[{"type":"reasoning_text","text":"thinking"}]},
				{"id":"msg_1","type":"message","role":"assistant","status":"completed","content":[{"type":"output_text","text":"4"}]}
			],
			"usage":{"input_tokens":5,"output_tokens":7,"total_tokens":12}
		}`),
	})
	require.NoError(t, err)
	require.Equal(t, int64(1796480713), resp.Created)
	require.Len(t, resp.Choices, 1)
	require.Equal(t, "4", lo.FromPtr(resp.Choices[0].Message.Content.Content))
	require.Equal(t, "thinking", lo.FromPtr(resp.Choices[0].Message.ReasoningContent))
}

func TestEmbeddings_RewritesFieldsAndEncodesBase64Fallback(t *testing.T) {
	out := testOutbound(t)

	httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "codestral-embed",
		RequestType: llm.RequestTypeEmbedding,
		APIFormat:   llm.APIFormatOpenAIEmbedding,
		Metadata: map[string]string{
			"trace_id": "emb-1",
			"empty":    "",
		},
		Embedding: &llm.EmbeddingRequest{
			Input:          llm.EmbeddingInput{String: "hello world"},
			EncodingFormat: "base64",
			Dimensions:     lo.ToPtr(256),
			User:           "user-123",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/embeddings", httpReq.URL)
	require.False(t, gjson.GetBytes(httpReq.Body, "dimensions").Exists())
	require.Equal(t, int64(256), gjson.GetBytes(httpReq.Body, "output_dimension").Int())
	require.False(t, gjson.GetBytes(httpReq.Body, "user").Exists())
	require.Equal(t, "emb-1", gjson.GetBytes(httpReq.Body, "metadata.trace_id").String())
	require.False(t, gjson.GetBytes(httpReq.Body, "metadata.empty").Exists())

	// Mistral returns float array even when encoding_format="base64"; adapter encodes float32 LE base64.
	llmResp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Request:    httpReq,
		Body: []byte(`{
			"id":"embd_1",
			"object":"list",
			"model":"codestral-embed",
			"data":[{"object":"embedding","index":0,"embedding":[1.0,-2.5]}],
			"usage":{"prompt_tokens":2,"total_tokens":2}
		}`),
	})
	require.NoError(t, err)
	require.NotNil(t, llmResp.Embedding)
	require.Len(t, llmResp.Embedding.Data, 1)
	require.Empty(t, llmResp.Embedding.Data[0].Embedding.Embedding)
	require.NotEmpty(t, llmResp.Embedding.Data[0].Embedding.Base64)

	rawBytes, err := base64.StdEncoding.DecodeString(llmResp.Embedding.Data[0].Embedding.Base64)
	require.NoError(t, err)
	require.Len(t, rawBytes, 8)
	require.InDelta(t, 1.0, float64(math.Float32frombits(binary.LittleEndian.Uint32(rawBytes[0:4]))), 1e-6)
	require.InDelta(t, -2.5, float64(math.Float32frombits(binary.LittleEndian.Uint32(rawBytes[4:8]))), 1e-6)

	// Roundtrip through OpenAI Embedding inbound produces string base64 embedding.
	clientResp, err := openai.NewEmbeddingInboundTransformer().TransformResponse(t.Context(), llmResp)
	require.NoError(t, err)
	require.Equal(t, llmResp.Embedding.Data[0].Embedding.Base64, gjson.GetBytes(clientResp.Body, "data.0.embedding").String())

	// If upstream already returns base64 string, preserve without double-encoding.
	nativeB64 := llmResp.Embedding.Data[0].Embedding.Base64
	nativeResp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Request:    httpReq,
		Body:       []byte(`{"object":"list","model":"codestral-embed","data":[{"object":"embedding","index":0,"embedding":"` + nativeB64 + `"}],"usage":{"prompt_tokens":2,"total_tokens":2}}`),
	})
	require.NoError(t, err)
	require.Equal(t, nativeB64, nativeResp.Embedding.Data[0].Embedding.Base64)
}

func TestModerations_NormalizesTextPartsRejectsImageAndSynthesizesFlagged(t *testing.T) {
	out := testOutbound(t)

	// Text-only multimodal parts collapse to a single string to preserve 1-item result cardinality.
	httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "mistral-moderation-latest",
		RequestType: llm.RequestTypeModeration,
		APIFormat:   llm.APIFormatOpenAIModeration,
		Metadata:    map[string]string{"trace_id": "mod-1", "blank": ""},
		Moderation: &llm.ModerationRequest{
			Input: llm.ModerationInput{
				Parts: []llm.ModerationMultiModalPart{
					{Type: "text", Text: "first line"},
					{Type: "text", Text: "second line"},
				},
			},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/moderations", httpReq.URL)
	require.Equal(t, "first line\nsecond line", gjson.GetBytes(httpReq.Body, "input").String())
	require.Equal(t, "mod-1", gjson.GetBytes(httpReq.Body, "metadata.trace_id").String())
	require.False(t, gjson.GetBytes(httpReq.Body, "metadata.blank").Exists())

	// Image parts fail fast with ErrInvalidRequest.
	_, err = out.TransformRequest(t.Context(), &llm.Request{
		Model:       "mistral-moderation-latest",
		RequestType: llm.RequestTypeModeration,
		APIFormat:   llm.APIFormatOpenAIModeration,
		Moderation: &llm.ModerationRequest{
			Input: llm.ModerationInput{
				Parts: []llm.ModerationMultiModalPart{
					{Type: "image_url", ImageURL: &llm.ModerationImageURLObject{URL: "https://example.com/x.png"}},
				},
			},
		},
	})
	require.ErrorIs(t, err, transformer.ErrInvalidRequest)

	// Response without flagged derives flagged from categories and preserves usage.
	llmResp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Request:    httpReq,
		Body: []byte(`{
			"id":"modr_1",
			"model":"mistral-moderation-2603",
			"results":[
				{"categories":{"sexual":false,"pii":false},"category_scores":{"sexual":0.001,"pii":0.002}},
				{"categories":{"sexual":false,"violence_and_threats":true},"category_scores":{"sexual":0.001,"violence_and_threats":0.95}}
			],
			"usage":{"prompt_tokens":10,"total_tokens":10}
		}`),
	})
	require.NoError(t, err)
	require.NotNil(t, llmResp.Moderation)
	require.Len(t, llmResp.Moderation.Results, 2)
	require.False(t, llmResp.Moderation.Results[0].Flagged)
	require.True(t, llmResp.Moderation.Results[1].Flagged)
	require.NotNil(t, llmResp.Usage)
	require.Equal(t, int64(10), llmResp.Usage.PromptTokens)

	// Roundtrip through OpenAI Moderation inbound includes flagged=true/false.
	clientResp, err := openai.NewModerationInboundTransformer().TransformResponse(t.Context(), llmResp)
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(clientResp.Body, "results.0.flagged").Bool())
	require.True(t, gjson.GetBytes(clientResp.Body, "results.1.flagged").Bool())
}

func TestAudioSpeech_NonStreamDecodesBase64JSON(t *testing.T) {
	out := testOutbound(t)

	httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "voxtral-mini-tts-latest",
		RequestType: llm.RequestTypeSpeech,
		APIFormat:   llm.APIFormatOpenAISpeech,
		Stream:      lo.ToPtr(false),
		Metadata:    map[string]string{"trace_id": "speech-1", "empty": ""},
		Speech: &llm.SpeechRequest{
			Input:          "Hello Mistral",
			Voice:          "gb_jane_neutral",
			ResponseFormat: "wav",
			Speed:          lo.ToPtr(1.2),
			Instructions:   "cheerful",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/audio/speech", httpReq.URL)
	require.Equal(t, "application/json", httpReq.Headers.Get("Accept"))
	require.Equal(t, "gb_jane_neutral", gjson.GetBytes(httpReq.Body, "voice_id").String())
	require.Equal(t, "wav", gjson.GetBytes(httpReq.Body, "response_format").String())
	require.Equal(t, gjson.False, gjson.GetBytes(httpReq.Body, "stream").Type)
	require.False(t, gjson.GetBytes(httpReq.Body, "voice").Exists())
	require.False(t, gjson.GetBytes(httpReq.Body, "speed").Exists())
	require.False(t, gjson.GetBytes(httpReq.Body, "instructions").Exists())
	require.False(t, gjson.GetBytes(httpReq.Body, "stream_format").Exists())
	require.Equal(t, "speech-1", gjson.GetBytes(httpReq.Body, "metadata.trace_id").String())
	require.False(t, gjson.GetBytes(httpReq.Body, "metadata.empty").Exists())

	rawAudio := []byte("RIFF\x24\x00\x00\x00WAVEfmt ")
	resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Request:    httpReq,
		Headers:    http.Header{"Content-Type": []string{"application/json"}},
		Body:       []byte(`{"audio_data":"` + base64.StdEncoding.EncodeToString(rawAudio) + `"}`),
	})
	require.NoError(t, err)
	require.NotNil(t, resp.Speech)
	require.Equal(t, rawAudio, resp.Speech.Audio)
	require.Equal(t, "audio/wav", resp.Speech.ContentType)

	// Roundtrip through OpenAI Speech inbound returns raw binary audio + audio/wav header.
	clientResp, err := openai.NewSpeechInboundTransformer().TransformResponse(t.Context(), resp)
	require.NoError(t, err)
	require.Equal(t, rawAudio, clientResp.Body)
	require.Equal(t, "audio/wav", clientResp.Headers.Get("Content-Type"))
}

func TestAudioSpeech_RejectsInvalidJSONAndHonorsBodyOverrideFormat(t *testing.T) {
	out := testOutbound(t)

	httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "voxtral-mini-tts-latest",
		RequestType: llm.RequestTypeSpeech,
		APIFormat:   llm.APIFormatOpenAISpeech,
		Stream:      lo.ToPtr(false),
		Speech: &llm.SpeechRequest{
			Input:          "Hello",
			Voice:          "gb_jane_neutral",
			ResponseFormat: "mp3",
		},
	})
	require.NoError(t, err)

	for _, tc := range []struct {
		name        string
		contentType string
		body        string
	}{
		{name: "empty audio_data", contentType: "application/json", body: `{"audio_data":""}`},
		{name: "null audio_data", contentType: "application/json", body: `{"audio_data":null}`},
		{name: "missing audio_data", contentType: "application/json", body: `{"status":"ok"}`},
		{name: "malformed json with json content type", contentType: "application/json", body: `{"audio_data":`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
				StatusCode: http.StatusOK,
				Request:    httpReq,
				Headers:    http.Header{"Content-Type": []string{tc.contentType}},
				Body:       []byte(tc.body),
			})
			require.Error(t, err)
			require.Nil(t, resp)
		})
	}

	t.Run("200 OK JSON error payload returns typed ResponseError", func(t *testing.T) {
		_, err := out.TransformResponse(t.Context(), &httpclient.Response{
			StatusCode: http.StatusOK,
			Request:    httpReq,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"object":"error","message":"upstream overloaded","type":"server_error"}`),
		})
		var respErr *llm.ResponseError
		require.ErrorAs(t, err, &respErr)
		require.Equal(t, http.StatusBadGateway, respErr.StatusCode)
		require.Equal(t, "upstream overloaded", respErr.Detail.Message)
	})

	t.Run("raw binary audio starting with brace falls back cleanly", func(t *testing.T) {
		rawPCM := []byte{'{', 0x01, 0x02, 0xFF}
		resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
			StatusCode: http.StatusOK,
			Request:    httpReq,
			Headers:    http.Header{"Content-Type": []string{"audio/pcm"}},
			Body:       rawPCM,
		})
		require.NoError(t, err)
		require.Equal(t, rawPCM, resp.Speech.Audio)
		require.Equal(t, "audio/pcm", resp.Speech.ContentType)
	})

	t.Run("body override changing response_format updates Content-Type", func(t *testing.T) {
		overriddenReq := *httpReq
		overriddenReq.Body = []byte(`{"model":"voxtral-mini-tts-latest","input":"Hello","voice_id":"gb_jane_neutral","response_format":"flac","stream":false}`)
		rawFlac := []byte("fLaC\x00\x00\x00\x22")
		resp, err := out.TransformResponse(t.Context(), &httpclient.Response{
			StatusCode: http.StatusOK,
			Request:    &overriddenReq,
			Headers:    http.Header{"Content-Type": []string{"application/json"}},
			Body:       []byte(`{"audio_data":"` + base64.StdEncoding.EncodeToString(rawFlac) + `"}`),
		})
		require.NoError(t, err)
		require.Equal(t, rawFlac, resp.Speech.Audio)
		require.Equal(t, "audio/flac", resp.Speech.ContentType)
	})
}

func TestAudioSpeech_StreamSSEAndBinaryModesAndAggregation(t *testing.T) {
	out := testOutbound(t)
	chunk1 := []byte{0x49, 0x44, 0x33, 0x01}
	chunk2 := []byte{0xFF, 0xFB, 0x90, 0x00}
	b641 := base64.StdEncoding.EncodeToString(chunk1)
	b642 := base64.StdEncoding.EncodeToString(chunk2)

	upstreamEvents := []*httpclient.StreamEvent{
		{Type: "speech.audio.delta", Data: []byte(`{"type":"speech.audio.delta","audio_data":"` + b641 + `"}`)},
		{Type: "speech.audio.delta", Data: []byte(`{"type":"speech.audio.delta","audio_data":"` + b642 + `"}`)},
		{Type: "speech.audio.done", Data: []byte(`{"type":"speech.audio.done","usage":{"prompt_tokens":10,"completion_tokens":20,"total_tokens":30}}`)},
	}

	t.Run("sse stream_format rewrites audio_data to audio", func(t *testing.T) {
		httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
			Model:       "voxtral-mini-tts-latest",
			RequestType: llm.RequestTypeSpeech,
			APIFormat:   llm.APIFormatOpenAISpeech,
			Stream:      lo.ToPtr(true),
			Speech: &llm.SpeechRequest{
				Input:        "Hello",
				Voice:        "gb_jane_neutral",
				StreamFormat: "sse",
			},
		})
		require.NoError(t, err)
		require.Equal(t, gjson.True, gjson.GetBytes(httpReq.Body, "stream").Type)
		require.Equal(t, "mp3", gjson.GetBytes(httpReq.Body, "response_format").String())
		require.Equal(t, "text/event-stream", httpReq.Headers.Get("Accept"))
		require.False(t, gjson.GetBytes(httpReq.Body, "stream_format").Exists())

		llmStream, err := out.TransformStream(t.Context(), httpReq, streams.SliceStream(upstreamEvents))
		require.NoError(t, err)

		var got []*llm.Response
		for llmStream.Next() {
			got = append(got, llmStream.Current())
		}
		require.NoError(t, llmStream.Err())
		require.Len(t, got, 3)
		require.Equal(t, b641, got[0].SpeechStreamEvent.AudioBase64)
		require.Equal(t, b642, got[1].SpeechStreamEvent.AudioBase64)
		require.Equal(t, "speech.audio.done", got[2].SpeechStreamEvent.Type)
		require.NotNil(t, got[2].Usage)
		require.Equal(t, int64(30), got[2].Usage.TotalTokens)

		// Aggregation counts decoded audio bytes and marks completed.
		aggBody, meta, err := out.AggregateStreamChunks(t.Context(), httpReq, upstreamEvents)
		require.NoError(t, err)
		require.True(t, meta.Completed)
		require.NotNil(t, meta.Usage)
		require.Equal(t, int64(30), meta.Usage.TotalTokens)
		require.Equal(t, int64(len(chunk1)+len(chunk2)), gjson.GetBytes(aggBody, "audio_bytes").Int())
	})

	t.Run("audio stream_format decodes SSE audio_data to binary audio chunks", func(t *testing.T) {
		httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
			Model:       "voxtral-mini-tts-latest",
			RequestType: llm.RequestTypeSpeech,
			APIFormat:   llm.APIFormatOpenAISpeech,
			Stream:      lo.ToPtr(true),
			Speech: &llm.SpeechRequest{
				Input:          "Hello",
				Voice:          "gb_jane_neutral",
				ResponseFormat: "opus",
				StreamFormat:   "audio",
			},
		})
		require.NoError(t, err)
		require.Equal(t, gjson.True, gjson.GetBytes(httpReq.Body, "stream").Type)
		require.Equal(t, "text/event-stream", httpReq.Headers.Get("Accept"))

		llmStream, err := out.TransformStream(t.Context(), httpReq, streams.SliceStream(upstreamEvents))
		require.NoError(t, err)

		clientStream, err := openai.NewSpeechInboundTransformer().TransformStream(t.Context(), llmStream)
		require.NoError(t, err)

		var clientEvents []*httpclient.StreamEvent
		for clientStream.Next() {
			clientEvents = append(clientEvents, clientStream.Current())
		}
		require.NoError(t, clientStream.Err())
		require.Len(t, clientEvents, 3)
		require.Equal(t, "audio/opus", clientEvents[0].Type)
		require.Equal(t, chunk1, clientEvents[0].Data)
		require.Equal(t, "audio/opus", clientEvents[1].Type)
		require.Equal(t, chunk2, clientEvents[1].Data)
		require.Equal(t, httpclient.BinaryStreamDoneEventType, clientEvents[2].Type)
	})

	t.Run("sse stream surfaces Mistral and FastAPI error events", func(t *testing.T) {
		httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
			Model:       "voxtral-mini-tts-latest",
			RequestType: llm.RequestTypeSpeech,
			APIFormat:   llm.APIFormatOpenAISpeech,
			Stream:      lo.ToPtr(true),
			Speech: &llm.SpeechRequest{
				Input:        "Hello",
				Voice:        "gb_jane_neutral",
				StreamFormat: "sse",
			},
		})
		require.NoError(t, err)

		for _, tc := range []struct {
			name        string
			event       *httpclient.StreamEvent
			expectedMsg string
		}{
			{
				name: "mistral object error",
				event: &httpclient.StreamEvent{
					Type: "error",
					Data: []byte(`{"object":"error","message":"Vibe budget exhausted.","type":"billing_vibe_budget_exhausted","code":"2304"}`),
				},
				expectedMsg: "Vibe budget exhausted.",
			},
			{
				name: "fastapi detail array error",
				event: &httpclient.StreamEvent{
					Type: "message",
					Data: []byte(`{"detail":[{"type":"value_error","loc":["body","voice_id"],"msg":"invalid voice_id"}]}`),
				},
				expectedMsg: "invalid voice_id",
			},
		} {
			t.Run(tc.name, func(t *testing.T) {
				llmStream, err := out.TransformStream(t.Context(), httpReq, streams.SliceStream([]*httpclient.StreamEvent{tc.event}))
				require.NoError(t, err)
				for llmStream.Next() {
				}
				var respErr *llm.ResponseError
				require.ErrorAs(t, llmStream.Err(), &respErr)
				require.Equal(t, tc.expectedMsg, respErr.Detail.Message)
			})
		}

		// Non-error metadata event with a top-level "message" field must not be misclassified as a stream error.
		t.Run("non-error metadata message is not treated as stream error", func(t *testing.T) {
			binaryReq, err := out.TransformRequest(t.Context(), &llm.Request{
				Model:       "voxtral-mini-tts-latest",
				RequestType: llm.RequestTypeSpeech,
				APIFormat:   llm.APIFormatOpenAISpeech,
				Stream:      lo.ToPtr(true),
				Speech: &llm.SpeechRequest{
					Input:        "Hello",
					Voice:        "gb_jane_neutral",
					StreamFormat: "audio",
				},
			})
			require.NoError(t, err)

			events := []*httpclient.StreamEvent{
				{Type: "speech.audio.metadata", Data: []byte(`{"type":"speech.audio.metadata","message":"synthesis started"}`)},
				{Type: "speech.audio.delta", Data: []byte(`{"type":"speech.audio.delta","audio_data":"` + b641 + `"}`)},
				{Type: "speech.audio.done", Data: []byte(`{"type":"speech.audio.done","message":"completed"}`)},
			}
			llmStream, err := out.TransformStream(t.Context(), binaryReq, streams.SliceStream(events))
			require.NoError(t, err)
			var got []*llm.Response
			for llmStream.Next() {
				got = append(got, llmStream.Current())
			}
			require.NoError(t, llmStream.Err())
			require.Len(t, got, 2)
			require.Equal(t, chunk1, got[0].SpeechAudioChunk.Audio)
			require.Equal(t, "[DONE]", got[1].Object)
		})
	})
}

func TestAudioTranscription_DelegatesMultipartAndUsesMistralErrorParser(t *testing.T) {
	out := testOutbound(t).(*OutboundTransformer)

	httpReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "voxtral-mini-latest",
		RequestType: llm.RequestTypeTranscription,
		APIFormat:   llm.APIFormatOpenAITranscription,
		Transcription: &llm.TranscriptionRequest{
			File:     []byte("fake-wav"),
			FileName: "clip.wav",
			Language: "en",
		},
	})
	require.NoError(t, err)
	require.Equal(t, "https://api.mistral.ai/v1/audio/transcriptions", httpReq.URL)
	require.True(t, out.AllowPassThroughBody(t.Context(), nil, httpReq))
	require.True(t, out.AllowPassThroughResponse(t.Context(), nil, httpReq))

	_, err = out.TransformResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusPaymentRequired,
		Request:    httpReq,
		Body:       []byte(`{"object":"error","message":"API budget exhausted.","type":"billing_api_budget_exhausted","code":"2303"}`),
	})
	var respErr *llm.ResponseError
	require.ErrorAs(t, err, &respErr)
	require.Equal(t, http.StatusPaymentRequired, respErr.StatusCode)
	require.Equal(t, "API budget exhausted.", respErr.Detail.Message)
	require.Equal(t, "2303", respErr.Detail.Code)
}

func TestStudioNonChatAndResponses_StripVibeCallSource(t *testing.T) {
	respOut := testResponsesOutbound(t)
	respReq, err := respOut.TransformRequest(t.Context(), &llm.Request{
		Model: "mistral-small-latest",
		Metadata: map[string]string{
			"call_source": "vibe_code",
			"trace_id":    "resp-1",
		},
		Messages: []llm.Message{{Role: "user", Content: llm.MessageContent{Content: lo.ToPtr("hi")}}},
	})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(respReq.Body, "metadata.call_source").Exists())
	require.Equal(t, "resp-1", gjson.GetBytes(respReq.Body, "metadata.trace_id").String())

	out := testOutbound(t)

	embReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "codestral-embed",
		RequestType: llm.RequestTypeEmbedding,
		APIFormat:   llm.APIFormatOpenAIEmbedding,
		Metadata:    map[string]string{"call_source": "vibe_code"},
		Embedding:   &llm.EmbeddingRequest{Input: llm.EmbeddingInput{String: "hello"}},
	})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(embReq.Body, "metadata").Exists())

	modReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "mistral-moderation-latest",
		RequestType: llm.RequestTypeModeration,
		APIFormat:   llm.APIFormatOpenAIModeration,
		Metadata:    map[string]string{"call_source": "vibe_code", "keep": "yes"},
		Moderation:  &llm.ModerationRequest{Input: llm.ModerationInput{String: "hello"}},
	})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(modReq.Body, "metadata.call_source").Exists())
	require.Equal(t, "yes", gjson.GetBytes(modReq.Body, "metadata.keep").String())

	speechReq, err := out.TransformRequest(t.Context(), &llm.Request{
		Model:       "voxtral-mini-tts-latest",
		RequestType: llm.RequestTypeSpeech,
		APIFormat:   llm.APIFormatOpenAISpeech,
		Metadata:    map[string]string{"call_source": "vibe_code"},
		Speech:      &llm.SpeechRequest{Input: "hi", Voice: "gb_jane_neutral"},
	})
	require.NoError(t, err)
	require.False(t, gjson.GetBytes(speechReq.Body, "metadata").Exists())
}
