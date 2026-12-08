// 职责: 适配 Mistral /v1/audio/speech 的请求字段（voice_id、stream、剥离 OpenAI 扩展字段）与 JSON/SSE base64 audio_data 响应解码及流式聚合。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/transformer/mistral/error.go
//   llm/transformer/openai/audio_outbound.go
//   llm/transformer/openai/audio_inbound.go
//   llm/audio.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   Mistral 对 /v1/audio/speech 执行 extra_forbidden 校验，OpenAI 的 speed、instructions、stream_format 会返回 422。
//   非流式响应为 JSON {"audio_data":"<base64>"} 而非裸音频字节；流式 SSE 增量字段名为 audio_data 而非 OpenAI 的 audio。
//   当入站使用 stream_format="audio" 时，需把上游 SSE 中的 audio_data 逐块解码为二进制 SpeechAudioChunk 并在结束时发 [DONE]。

package mistral

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

const (
	mistralSpeechContentTypeKey  = "mistral_speech_content_type"
	mistralSpeechBinaryStreamKey = "mistral_speech_binary_stream"
)

type mistralSpeechRequest struct {
	Model          string            `json:"model"`
	Input          string            `json:"input"`
	VoiceID        string            `json:"voice_id"`
	ResponseFormat string            `json:"response_format,omitempty"`
	Stream         bool              `json:"stream"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

type mistralSpeechStreamEvent struct {
	Type      string     `json:"type"`
	AudioData string     `json:"audio_data,omitempty"`
	Audio     string     `json:"audio,omitempty"`
	Usage     *llm.Usage `json:"usage,omitempty"`
}

func rewriteSpeechRequest(httpReq *httpclient.Request, llmReq *llm.Request) (*httpclient.Request, error) {
	if httpReq == nil || llmReq == nil || llmReq.Speech == nil {
		return httpReq, nil
	}

	responseFormat := strings.ToLower(strings.TrimSpace(llmReq.Speech.ResponseFormat))
	if responseFormat == "" {
		responseFormat = "mp3"
	}

	streamFormat := strings.ToLower(strings.TrimSpace(llmReq.Speech.StreamFormat))
	isStream := (llmReq.Stream != nil && *llmReq.Stream) || streamFormat == "sse" || streamFormat == "audio"

	var cleanMeta map[string]string
	if len(llmReq.Metadata) > 0 {
		cleanMeta = make(map[string]string, len(llmReq.Metadata))
		for k, v := range llmReq.Metadata {
			if v != "" {
				cleanMeta[k] = v
			}
		}
		if len(cleanMeta) == 0 {
			cleanMeta = nil
		}
	}

	body, err := json.Marshal(mistralSpeechRequest{
		Model:          llmReq.Model,
		Input:          llmReq.Speech.Input,
		VoiceID:        llmReq.Speech.Voice,
		ResponseFormat: responseFormat,
		Stream:         isStream,
		Metadata:       cleanMeta,
	})
	if err != nil {
		return nil, fmt.Errorf("failed to marshal mistral speech request: %w", err)
	}

	httpReq.Body = body
	if httpReq.Headers == nil {
		httpReq.Headers = make(http.Header)
	}
	httpReq.Headers.Set("Content-Type", "application/json")
	if isStream {
		httpReq.Headers.Set("Accept", "text/event-stream")
	} else {
		httpReq.Headers.Set("Accept", "application/json")
	}

	if httpReq.Metadata == nil {
		httpReq.Metadata = map[string]string{}
	}
	httpReq.Metadata[mistralSpeechContentTypeKey] = speechContentTypeForFormat(responseFormat)
	if streamFormat == "audio" {
		httpReq.Metadata[mistralSpeechBinaryStreamKey] = "true"
	}

	return httpReq, nil
}

func speechContentTypeForFormat(format string) string {
	switch strings.ToLower(strings.TrimSpace(format)) {
	case "wav":
		return "audio/wav"
	case "opus":
		return "audio/opus"
	case "flac":
		return "audio/flac"
	case "pcm":
		return "audio/pcm"
	case "mp3", "":
		return "audio/mpeg"
	default:
		return "audio/mpeg"
	}
}

func decodeBase64Audio(encoded string) ([]byte, error) {
	trimmed := strings.TrimSpace(encoded)
	if trimmed == "" {
		return nil, nil
	}
	if decoded, err := base64.StdEncoding.DecodeString(trimmed); err == nil {
		return decoded, nil
	}
	return base64.RawStdEncoding.DecodeString(trimmed)
}

func resolveSpeechContentType(req *httpclient.Request) string {
	if req != nil {
		if len(req.Body) > 0 {
			if format := strings.TrimSpace(gjson.GetBytes(req.Body, "response_format").String()); format != "" {
				return speechContentTypeForFormat(format)
			}
		}
		if req.Metadata != nil {
			if ct := req.Metadata[mistralSpeechContentTypeKey]; ct != "" {
				return ct
			}
		}
	}
	return "audio/mpeg"
}

func (t *OutboundTransformer) transformSpeechResponse(
	ctx context.Context,
	httpResp *httpclient.Response,
) (*llm.Response, error) {
	if httpResp == nil {
		return nil, fmt.Errorf("http response is nil")
	}
	if len(httpResp.Body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	trimmed := bytes.TrimSpace(httpResp.Body)
	respContentType := ""
	if httpResp.Headers != nil {
		respContentType = strings.ToLower(httpResp.Headers.Get("Content-Type"))
	}
	isJSON := strings.Contains(respContentType, "application/json") || strings.Contains(respContentType, "+json")
	if !isJSON && !strings.HasPrefix(respContentType, "audio/") {
		isJSON = len(trimmed) > 0 && trimmed[0] == '{' && json.Valid(trimmed)
	}
	if isJSON {
		if !json.Valid(trimmed) {
			return nil, fmt.Errorf("invalid mistral speech JSON response")
		}
		audioField := gjson.GetBytes(trimmed, "audio_data")
		if !audioField.Exists() {
			if detail, ok := parseStructuredMistralErrorDetail(trimmed); ok {
				return nil, &llm.ResponseError{
					StatusCode: http.StatusBadGateway,
					Detail:     detail,
				}
			}
			return nil, fmt.Errorf("mistral speech JSON response missing audio_data")
		}
		if audioField.Type != gjson.String {
			return nil, fmt.Errorf("mistral speech response audio_data must be a base64 string")
		}
		audioBytes, err := decodeBase64Audio(audioField.String())
		if err != nil {
			return nil, fmt.Errorf("failed to decode mistral speech audio_data: %w", err)
		}
		if len(audioBytes) == 0 {
			return nil, fmt.Errorf("mistral speech response contained empty audio_data")
		}

		return &llm.Response{
			RequestType: llm.RequestTypeSpeech,
			APIFormat:   llm.APIFormatOpenAISpeech,
			Speech: &llm.SpeechResponse{
				Audio:       audioBytes,
				ContentType: resolveSpeechContentType(httpResp.Request),
			},
		}, nil
	}

	// Fallback for relays or proxies that already return raw binary audio bytes.
	return t.Outbound.TransformResponse(ctx, httpResp)
}

func (t *OutboundTransformer) transformSpeechStream(
	ctx context.Context,
	req *httpclient.Request,
	stream streams.Stream[*httpclient.StreamEvent],
) (streams.Stream[*llm.Response], error) {
	if req != nil && req.Metadata != nil && req.Metadata[mistralSpeechBinaryStreamKey] == "true" {
		return transformMistralSpeechBinaryStream(req, stream), nil
	}

	rewritten := streams.Map(stream, rewriteSpeechStreamEvent)
	return t.Outbound.TransformStream(ctx, req, rewritten)
}

func transformMistralSpeechBinaryStream(
	req *httpclient.Request,
	stream streams.Stream[*httpclient.StreamEvent],
) streams.Stream[*llm.Response] {
	contentType := resolveSpeechContentType(req)

	sentDone := false
	return streams.NoNil(streams.MapErr(stream, func(event *httpclient.StreamEvent) (*llm.Response, error) {
		if event == nil {
			//nolint:nilnil // skip empty heartbeats
			return nil, nil
		}
		if event.Type == httpclient.BinaryStreamDoneEventType {
			if sentDone {
				//nolint:nilnil // avoid duplicate done marker
				return nil, nil
			}
			sentDone = true
			return &llm.Response{
				Object:      "[DONE]",
				RequestType: llm.RequestTypeSpeech,
				APIFormat:   llm.APIFormatOpenAISpeech,
			}, nil
		}
		if event.IsBinaryAudioChunk() {
			if len(event.Data) == 0 {
				//nolint:nilnil // skip empty chunks
				return nil, nil
			}
			ct := strings.TrimSpace(event.Type)
			if ct == "" {
				ct = contentType
			}
			return &llm.Response{
				RequestType: llm.RequestTypeSpeech,
				APIFormat:   llm.APIFormatOpenAISpeech,
				SpeechAudioChunk: &llm.SpeechAudioChunk{
					Audio:       bytes.Clone(event.Data),
					ContentType: ct,
				},
			}, nil
		}
		if len(event.Data) == 0 {
			if event.Type == "error" {
				return nil, &llm.ResponseError{
					Detail: llm.ErrorDetail{Message: "stream error", Type: "stream_error"},
				}
			}
			//nolint:nilnil // skip empty heartbeats
			return nil, nil
		}
		if bytes.HasPrefix(event.Data, []byte("[DONE]")) {
			if sentDone {
				//nolint:nilnil // avoid duplicate done marker
				return nil, nil
			}
			sentDone = true
			return &llm.Response{
				Object:      "[DONE]",
				RequestType: llm.RequestTypeSpeech,
				APIFormat:   llm.APIFormatOpenAISpeech,
			}, nil
		}
		if event.Type == "error" {
			return nil, &llm.ResponseError{Detail: parseMistralErrorDetail(event.Data)}
		}
		if detail, ok := parseMistralStreamErrorDetail(event); ok {
			return nil, &llm.ResponseError{Detail: detail}
		}

		var ev mistralSpeechStreamEvent
		if err := json.Unmarshal(event.Data, &ev); err != nil {
			return nil, fmt.Errorf("failed to decode mistral speech stream event: %w", err)
		}

		if ev.Type == "speech.audio.done" {
			if sentDone {
				//nolint:nilnil // avoid duplicate done marker
				return nil, nil
			}
			sentDone = true
			return &llm.Response{
				Object:      "[DONE]",
				RequestType: llm.RequestTypeSpeech,
				APIFormat:   llm.APIFormatOpenAISpeech,
				Usage:       ev.Usage,
			}, nil
		}

		encoded := ev.AudioData
		if encoded == "" {
			encoded = ev.Audio
		}
		if encoded == "" {
			//nolint:nilnil // skip non-audio metadata events
			return nil, nil
		}

		decoded, err := decodeBase64Audio(encoded)
		if err != nil {
			return nil, fmt.Errorf("failed to decode mistral speech stream audio_data: %w", err)
		}

		return &llm.Response{
			RequestType: llm.RequestTypeSpeech,
			APIFormat:   llm.APIFormatOpenAISpeech,
			SpeechAudioChunk: &llm.SpeechAudioChunk{
				Audio:       decoded,
				ContentType: contentType,
			},
		}, nil
	}))
}

func rewriteSpeechStreamEvent(event *httpclient.StreamEvent) *httpclient.StreamEvent {
	if event == nil || len(event.Data) == 0 || bytes.HasPrefix(event.Data, []byte("[DONE]")) {
		return event
	}
	if event.Type == httpclient.BinaryStreamDoneEventType || event.IsBinaryAudioChunk() {
		return event
	}

	// Normalize Mistral/FastAPI stream error payloads (e.g. {"object":"error",...} or
	// {"detail":[...]}) to OpenAI {"error":{...}} so openai.OutboundTransformer's
	// stream error detector catches them cleanly.
	if normalized, ok := normalizeMistralStreamErrorEvent(event); ok {
		return normalized
	}

	audioData := gjson.GetBytes(event.Data, "audio_data")
	if !audioData.Exists() || gjson.GetBytes(event.Data, "audio").Exists() {
		return event
	}

	body, err := sjson.SetRawBytes(event.Data, "audio", []byte(audioData.Raw))
	if err != nil {
		return event
	}
	body, err = sjson.DeleteBytes(body, "audio_data")
	if err != nil {
		return event
	}

	cloned := *event
	cloned.Data = body
	return &cloned
}

func (t *OutboundTransformer) aggregateSpeechStreamChunks(
	ctx context.Context,
	req *httpclient.Request,
	chunks []*httpclient.StreamEvent,
) ([]byte, llm.ResponseMeta, error) {
	rewritten := make([]*httpclient.StreamEvent, len(chunks))
	for i, chunk := range chunks {
		rewritten[i] = rewriteSpeechStreamEvent(chunk)
	}
	return t.Outbound.AggregateStreamChunks(ctx, req, rewritten)
}
