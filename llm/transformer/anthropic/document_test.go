// 职责: 验证 document 块经入站和各协议出站转换后不丢失。
// 关联文件:
//
//	llm/transformer/anthropic/document.go
//	llm/transformer/openai/responses/outbound_convert.go
package anthropic_test

import (
	"net/http"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

const (
	pdfData  = "JVBERi0xLjQ="
	question = `{"type":"text","text":"What does it say?"}`
	pdfBlock = `{"type":"document","title":"Q3 report","source":{"type":"base64","media_type":"application/pdf","data":"` + pdfData + `"}}`
)

func userTurn(blocks string) string {
	return `{"model":"m","max_tokens":10,"messages":[{"role":"user","content":[` + blocks + `]}]}`
}

func toolTurn(result, beside string) string {
	return `{"model":"m","max_tokens":10,"messages":[
		{"role":"user","content":"Read the file"},
		{"role":"assistant","content":[{"type":"tool_use","id":"toolu_1","name":"Read","input":{}}]},
		{"role":"user","content":[{"type":"tool_result","tool_use_id":"toolu_1","content":[` + result + `]}` + beside + `]}
	]}`
}

func convert(t *testing.T, inbound transformer.Inbound, outbound transformer.Outbound, body string) (gjson.Result, error) {
	t.Helper()

	req, err := inbound.TransformRequest(t.Context(), &httpclient.Request{
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(body),
	})
	if err != nil {
		return gjson.Result{}, err
	}

	httpReq, err := outbound.TransformRequest(t.Context(), req)
	if err != nil {
		return gjson.Result{}, err
	}

	return gjson.ParseBytes(httpReq.Body), nil
}

func anthropicOutbound(t *testing.T) transformer.Outbound {
	t.Helper()

	outbound, err := anthropic.NewOutboundTransformer("https://api.anthropic.com", "key")
	require.NoError(t, err)

	return outbound
}

// An Anthropic channel must receive every kind of document as the client sent it.
func TestDocument_AnthropicRoundTrip(t *testing.T) {
	blocks := map[string]string{
		"base64": pdfBlock,
		"url":    `{"type":"document","source":{"type":"url","url":"https://example.com/a.pdf"}}`,
		"text":   `{"type":"document","source":{"type":"text","media_type":"text/plain","data":"Plain notes"}}`,
		"content": `{"type":"document","title":"Chunks","source":{"type":"content","content":[
			{"type":"text","text":"one"},
			{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw=="}},
			{"type":"text","text":"two"}]}}`,
		"content string": `{"type":"document","source":{"type":"content","content":"one"}}`,
		"file":           `{"type":"document","source":{"type":"file","file_id":"file_1"}}`,
		"all fields": `{"type":"document","title":"Q3 report","context":"Internal","citations":{"enabled":true},
			"cache_control":{"type":"ephemeral"},"source":{"type":"text","media_type":"text/plain","data":"Plain notes"}}`,
	}

	for name, block := range blocks {
		t.Run(name, func(t *testing.T) {
			body, err := convert(t, anthropic.NewInboundTransformer(), anthropicOutbound(t), userTurn(block+","+question))
			require.NoError(t, err)
			require.JSONEq(t, "["+block+","+question+"]", body.Get("messages.0.content").Raw)

			body, err = convert(t, anthropic.NewInboundTransformer(), anthropicOutbound(t), userTurn(block))
			require.NoError(t, err)
			require.JSONEq(t, "["+block+"]", body.Get("messages.0.content").Raw)

			body, err = convert(t, anthropic.NewInboundTransformer(), anthropicOutbound(t), toolTurn(block, ""))
			require.NoError(t, err)
			require.JSONEq(t, "["+block+"]", body.Get("messages.2.content.0.content").Raw)

			body, err = convert(t, anthropic.NewInboundTransformer(), anthropicOutbound(t), toolTurn(question, ","+block))
			require.NoError(t, err)
			require.JSONEq(t, block, body.Get("messages.2.content.1").Raw)
		})
	}
}

func TestDocument_AnthropicToOtherProtocols(t *testing.T) {
	chat, err := openai.NewOutboundTransformer("https://api.openai.com/v1", "key")
	require.NoError(t, err)
	resp, err := responses.NewOutboundTransformer("https://api.openai.com/v1", "key")
	require.NoError(t, err)
	gem, err := gemini.NewOutboundTransformer("https://generativelanguage.googleapis.com", "key")
	require.NoError(t, err)

	const dataURL = "data:application/pdf;base64," + pdfData

	textBlock := `{"type":"document","title":"Notes","context":"Internal","source":{"type":"text","media_type":"text/plain","data":"Plain notes"}}`

	tests := []struct {
		name     string
		outbound transformer.Outbound
		body     string
		path     string
		want     string
	}{
		{"chat pdf", chat, userTurn(pdfBlock + "," + question), "messages.0.content.0", `{"type":"file","file":{"filename":"Q3 report.pdf","file_data":"` + dataURL + `"}}`},
		{"responses pdf", resp, userTurn(pdfBlock + "," + question), "input.0.content.0", `{"type":"input_file","filename":"Q3 report.pdf","file_data":"` + dataURL + `"}`},
		{"responses pdf in tool result", resp, toolTurn(pdfBlock, ""), "input.2.output.0", `{"type":"input_file","filename":"Q3 report.pdf","file_data":"` + dataURL + `"}`},
		{"gemini pdf", gem, userTurn(pdfBlock + "," + question), "contents.0.parts.0", `{"inlineData":{"mimeType":"application/pdf","data":"` + pdfData + `"}}`},
		{"chat text", chat, userTurn(textBlock), "messages.0.content.#.text", `["Notes","Internal","Plain notes"]`},
		{"responses text", resp, userTurn(textBlock), "input.0.content.#.text", `["Notes","Internal","Plain notes"]`},
		{"gemini text", gem, userTurn(textBlock), "contents.0.parts.#.text", `["Notes","Internal","Plain notes"]`},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := convert(t, anthropic.NewInboundTransformer(), tt.outbound, tt.body)
			require.NoError(t, err)
			require.JSONEq(t, tt.want, body.Get(tt.path).Raw)
		})
	}
}

func TestDocument_OpenAIFileToAnthropic(t *testing.T) {
	tests := []struct {
		name string
		file string
		want string
		err  string
	}{
		{
			name: "pdf",
			file: `{"filename":"a.pdf","file_data":"data:application/pdf;base64,` + pdfData + `"}`,
			want: `{"type":"document","title":"a.pdf","source":{"type":"base64","media_type":"application/pdf","data":"` + pdfData + `"}}`,
		},
		{
			name: "text",
			file: `{"filename":"a.md","file_data":"data:text/markdown;base64,2YXYsdit2KjYpw=="}`,
			want: `{"type":"document","title":"a.md","source":{"type":"text","media_type":"text/plain","data":"مرحبا"}}`,
		},
		{
			name: "word",
			file: `{"filename":"a.doc","file_data":"data:application/msword;base64,0M8R4A=="}`,
			err:  "application/msword",
		},
		{name: "file id", file: `{"file_id":"file-1"}`, err: "file_id"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body, err := convert(t, openai.NewInboundTransformer(), anthropicOutbound(t),
				`{"model":"m","messages":[{"role":"user","content":[{"type":"file","file":`+tt.file+`},`+question+`]}]}`)
			if tt.err != "" {
				require.ErrorIs(t, err, transformer.ErrInvalidRequest)
				require.ErrorContains(t, err, tt.err)

				return
			}

			require.NoError(t, err)
			require.JSONEq(t, "["+tt.want+","+question+"]", body.Get("messages.0.content").Raw)
		})
	}
}

func TestDocument_UnsupportedSource(t *testing.T) {
	for _, source := range []string{`{"type":"base64","media_type":"application/pdf","data":""}`, `{"type":"unknown"}`} {
		_, err := convert(t, anthropic.NewInboundTransformer(), anthropicOutbound(t),
			userTurn(`{"type":"document","source":`+source+`},`+question))
		require.ErrorIs(t, err, transformer.ErrInvalidRequest)
		require.ErrorContains(t, err, "document source")
	}
}

// MaxImages replaces old images with a text placeholder. Restoring the original
// document would bring the image back, and losing its first part would drop the
// rest of the document.
func TestDocument_ReplacedImage(t *testing.T) {
	const (
		removed = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORw=="}}`
		kept    = `{"type":"image","source":{"type":"base64","media_type":"image/png","data":"iVBORxo="}}`
		text    = `{"type":"text","text":"one"}`
	)

	for name, tt := range map[string]struct{ content, left string }{
		"image first": {removed + "," + text + "," + kept, text + "," + kept},
		"text first":  {text + "," + removed + "," + kept, text + "," + kept},
		"image last":  {text + "," + kept + "," + removed, text + "," + kept},
	} {
		block := `{"type":"document","title":"Report","citations":{"enabled":true},"source":{"type":"content","content":[` + tt.content + `]}}`
		want := `{"type":"document","citations":{"enabled":true},"source":{"type":"content","content":[{"type":"text","text":"Report"},` + tt.left + `]}}`

		for path, body := range map[string]string{
			"messages.0.content":           userTurn(block),
			"messages.2.content.0.content": toolTurn(block, ""),
			"messages.2.content":           toolTurn(question, ","+block),
		} {
			t.Run(name+" "+path, func(t *testing.T) {
				req, err := anthropic.NewInboundTransformer().TransformRequest(t.Context(), &httpclient.Request{
					Headers: http.Header{"Content-Type": []string{"application/json"}},
					Body:    []byte(body),
				})
				require.NoError(t, err)

				for i := range req.Messages {
					parts := req.Messages[i].Content.MultipleContent
					for j := range parts {
						if parts[j].ImageURL != nil && strings.HasSuffix(parts[j].ImageURL.URL, "iVBORw==") {
							parts[j] = llm.MessageContentPart{Type: "text", Text: lo.ToPtr("[image removed]")}
						}
					}
				}

				httpReq, err := anthropicOutbound(t).TransformRequest(t.Context(), req)
				require.NoError(t, err)

				blocks := gjson.GetBytes(httpReq.Body, path)
				require.JSONEq(t, want, blocks.Get(`#(type=="document")`).Raw)
				require.Equal(t, "[image removed]", blocks.Get(`#(text=="[image removed]").text`).String())
			})
		}
	}
}
