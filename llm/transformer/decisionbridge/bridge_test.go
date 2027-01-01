// 职责: 用真实协议转换器验证六种决策转换方向、顺序、重试隔离及拒绝条件。
// 关联文件:
//
//	llm/transformer/decisionbridge/request.go
//	llm/transformer/decisionbridge/response.go
//	llm/transformer/gemini/decisions.go
//	llm/transformer/typesafe/outbound.go
//	llm/transformer/openai/decisions/outbound.go
package decisionbridge

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	google "github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai/decisions"
	"github.com/looplj/axonhub/llm/transformer/typesafe"
)

func TestBinaryRoundTrips(t *testing.T) {
	ctx := t.Context()
	system, err := typesafe.NewOutboundTransformer("https://example.test", "key")
	require.NoError(t, err)
	open, err := decisions.NewOutboundTransformer("https://example.test", "key")
	require.NoError(t, err)
	const questions = `"questions":{"a":{"type":"noul","instructions":"A?"},"b":{"type":"noul","instructions":"B?"}}`
	const answers = `"answers":{"b":{"noul":0},"a":{"noul":0.8}}`
	protocols := []struct {
		in                transformer.Inbound
		out               transformer.Outbound
		request, response string
	}{
		{google.DecisionsInbound{}, google.NewDecisionsOutbound("", "", auth.NewStaticKeyProvider("key")), `{"model":"judge","input":"test",` + questions + `}`, `{"model":"provider",` + answers + `,"usage":{"total_input_tokens":42}}`},
		{typesafe.NewSystemOneInboundTransformer(), system, `{"model":"judge","state":"test",` + questions + `}`, `{"model":"provider",` + answers + `,"usage":{"input_tokens":42}}`},
		{decisions.NewInboundTransformer(), open, `{"model":"judge","input":"test","questions":[{"name":"b","type":"predicate","instructions":"B?"},{"name":"a","type":"predicate","instructions":"A?"}]}`, `{"model":"provider","answers":[{"name":"b","type":"predicate","probability":0},{"name":"a","type":"predicate","probability":0.8}],"usage":{"input_tokens":42,"output_tokens":3,"total_tokens":45}}`},
	}
	for _, source := range protocols {
		for _, target := range protocols {
			from, to := source.out.APIFormat(), target.out.APIFormat()
			if from == to {
				continue
			}
			t.Run(from.String()+" to "+to.String(), func(t *testing.T) {
				raw := &httpclient.Request{Headers: http.Header{"Content-Type": {"application/json"}}, Body: []byte(source.request)}
				req, err := source.in.TransformRequest(ctx, raw)
				require.NoError(t, err)
				req.Model = "provider"
				require.True(t, CanConvert(req, to))
				converted, batch, err := Convert(req, to)
				require.NoError(t, err)
				httpReq, err := target.out.TransformRequest(ctx, converted)
				require.NoError(t, err)
				require.Equal(t, "provider", gjson.GetBytes(httpReq.Body, "model").String())
				if to == openAI {
					require.Equal(t, "a", gjson.GetBytes(httpReq.Body, "questions.0.name").String())
				} else {
					require.Equal(t, "B?", gjson.GetBytes(httpReq.Body, "questions.b.instructions").String())
				}
				require.Equal(t, from, req.APIFormat)
				require.Equal(t, source.request, string(req.RawRequest.Body))
				retry, same, err := Convert(req, from)
				require.NoError(t, err)
				require.Same(t, req, retry)
				require.Nil(t, same)
				resp, err := target.out.TransformResponse(ctx, &httpclient.Response{StatusCode: 200, Body: []byte(target.response)})
				require.NoError(t, err)
				result, err := batch.Response(resp, []byte(target.response))
				require.NoError(t, err)
				require.EqualValues(t, 42, result.Usage.PromptTokens)
				if to == openAI {
					require.EqualValues(t, 3, result.Usage.CompletionTokens)
					require.EqualValues(t, 45, result.Usage.TotalTokens)
				}
				client, err := source.in.TransformResponse(ctx, result)
				require.NoError(t, err)
				a := gjson.GetBytes(client.Body, "answers")
				if from == openAI {
					require.Equal(t, "b", a.Get("0.name").String())
					require.Equal(t, "0", a.Get("0.probability").Raw)
					require.Equal(t, 0.8, a.Get("1.probability").Float())
				} else {
					require.Equal(t, 0.8, a.Get("a.noul").Float())
					require.Equal(t, "0", a.Get("b.noul").Raw)
				}
			})
		}
	}
}

func TestNoulCriteriaTranslation(t *testing.T) {
	ctx := t.Context()
	googleBody := []byte(`{"model":"judge","input":"fact","questions":{"q":{"type":"noul","instructions":"ok?","criteria":{"true_description":"yes","false_description":"no"}}}}`)
	req, err := (google.DecisionsInbound{}).TransformRequest(ctx, &httpclient.Request{Body: googleBody})
	require.NoError(t, err)
	out, _, err := Convert(req, systemOne)
	require.NoError(t, err)
	require.Equal(t, map[string]string{"true": "yes", "false": "no"}, out.SystemOne.Questions["q"].Criteria)
	system, err := typesafe.NewOutboundTransformer("https://example.test", "key")
	require.NoError(t, err)
	httpReq, err := system.TransformRequest(ctx, out)
	require.NoError(t, err)
	req, err = typesafe.NewSystemOneInboundTransformer().TransformRequest(ctx, httpReq)
	require.NoError(t, err)
	require.False(t, CanConvert(req, openAI))
	out, _, err = Convert(req, gemini)
	require.NoError(t, err)
	require.JSONEq(t, string(googleBody), string(out.Decisions.Body))
}

func TestBridgeRejectsLossyConversions(t *testing.T) {
	for _, question := range []string{
		`{"type":"choice","instructions":"pick"}`,
		`{"type":"noul","instructions":"test","extension":true}`,
		`{"type":"noul","instructions":[{"type":"text","text":"a"}]}`,
		`{"type":"noul","instructions":"a","criteria":{"true_description":"yes","false_description":"no"}}`,
	} {
		req := &llm.Request{APIFormat: llm.APIFormatGeminiDecisions, Decisions: &llm.DecisionsRequest{Body: []byte(`{"input":"test","questions":{"x":` + question + `}}`)}}
		require.False(t, CanConvert(req, openAI))
		_, _, err := Convert(req, openAI)
		require.ErrorIs(t, err, transformer.ErrUnsupportedConversion)
	}
}

func TestBridgeRejectsDuplicateAnswers(t *testing.T) {
	b := Batch{ids: []string{"q"}, source: gemini}
	raw := json.RawMessage(`{"type":"predicate","name":"q","probability":0.5}`)
	resp := &llm.Response{APIFormat: openAI, Decisions: &llm.DecisionsResponse{Answers: []json.RawMessage{raw, raw}}}
	_, err := b.Response(resp, raw)
	require.ErrorIs(t, err, transformer.ErrInvalidResponse)
}

func TestBridgeRejectsInvalidAnswers(t *testing.T) {
	b := Batch{ids: []string{"q"}, source: systemOne}
	for _, raw := range []string{`{}`, `{"type":"refusal"}`, `{"type":"predicate","name":"q","probability":null}`, `{"type":"predicate","name":"x","probability":0.1}`, `{"type":"predicate","name":"q","probability":1.3}`} {
		resp := &llm.Response{APIFormat: openAI, Decisions: &llm.DecisionsResponse{Answers: []json.RawMessage{[]byte(raw)}}}
		_, err := b.Response(resp, []byte(raw))
		require.ErrorIs(t, err, transformer.ErrInvalidResponse)
	}
}
