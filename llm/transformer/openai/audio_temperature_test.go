// 职责: 验证音频转写和翻译请求拒绝非有限的 temperature 值。
// 关联文件:
//
//	llm/transformer/openai/audio_inbound.go
//	llm/transformer/openai/audio_outbound.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package openai

import (
	"context"
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

func TestAudioInboundTransformer_Temperature(t *testing.T) {
	endpoints := []struct {
		name        string
		transformer *AudioInboundTransformer
		temperature func(*llm.Request) *float64
	}{
		{"transcription", NewTranscriptionInboundTransformer(), func(r *llm.Request) *float64 { return r.Transcription.Temperature }},
		{"translation", NewTranslationInboundTransformer(), func(r *llm.Request) *float64 { return r.Translation.Temperature }},
	}

	for _, endpoint := range endpoints {
		t.Run(endpoint.name, func(t *testing.T) {
			parse := func(t *testing.T, value *string) (*llm.Request, error) {
				fields := map[string]string{"model": "whisper-1"}
				if value != nil {
					fields["temperature"] = *value
				}
				contentType, body := buildMultipartAudio(t, []byte("FAKE_AUDIO_BYTES"), "speech.mp3", fields)
				return endpoint.transformer.TransformRequest(context.Background(), &httpclient.Request{
					Body:    body,
					Headers: http.Header{"Content-Type": []string{contentType}},
				})
			}

			for _, value := range []string{"NaN", "nan", "+Inf", "-Inf", "Inf", "inf", "Infinity", "-infinity", "  NaN  ", "+Infinity", "abc", "1e309", "-1e309"} {
				t.Run("invalid/"+value, func(t *testing.T) {
					req, err := parse(t, &value)
					require.ErrorIs(t, err, transformer.ErrInvalidRequest)
					require.ErrorContains(t, err, "invalid temperature")
					require.Nil(t, req)
				})
			}

			for _, tc := range []struct {
				value string
				want  float64
			}{
				{"0", 0},
				{"0.5", 0.5},
				{"1", 1},
				{"  0.25  ", 0.25},
				{"5e-1", 0.5},
				{"-0.5", -0.5},
			} {
				t.Run("valid/"+tc.value, func(t *testing.T) {
					req, err := parse(t, &tc.value)
					require.NoError(t, err)
					require.NotNil(t, req)
					got := endpoint.temperature(req)
					require.NotNil(t, got)
					require.Equal(t, tc.want, *got)
					_, err = json.Marshal(got)
					require.NoError(t, err)
				})
			}

			for _, value := range []string{"", "   "} {
				req, err := parse(t, &value)
				require.NoError(t, err)
				require.Nil(t, endpoint.temperature(req))
			}
			req, err := parse(t, nil)
			require.NoError(t, err)
			require.Nil(t, endpoint.temperature(req))
		})
	}
}
