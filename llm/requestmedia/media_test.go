// 职责: 验证请求存储过滤只改写协议中的内嵌媒体，保留转发字节与历史可恢复性判断。
// 关联文件:
//
//	llm/requestmedia/media.go
package requestmedia

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDiscard(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"AI SDK image", `{"messages":[{"parts":[{"url":"data:image/png;base64,QQ==","type":"file","mediaType":"Image/PNG"}]}]}`, `{"messages":[{"parts":[{"url":"@ image/png","type":"file","mediaType":"Image/PNG"}]}]}`},
		{"chat", `  {"messages":[{"content":[{"text":"keep"},{"video_url":{"url":"data:video/mp4;base64,QUJD"}},{"image_url":{"url":"data:image/png;base64,QUJD","detail":"high"}},{"input_audio":{"data":"QUJD","format":"wav"}}]}]}`, `  {"messages":[{"content":[{"text":"keep"},{"video_url":{"url":"@ video/mp4"}},{"image_url":{"url":"@ image/png","detail":"high"}},{"input_audio":{"data":"@","format":"wav"}}]}]}`},
		{"responses", `{"input":[{"content":[{"type":"input_image","image_url":"data:image\/jpeg;base64,QQ=="},{"type":"input_file","file_data":"data:audio/flac;base64,QQ=="}]}]}`, `{"input":[{"content":[{"type":"input_image","image_url":"@ image/jpeg"},{"type":"input_file","file_data":"@ audio/flac"}]}]}`},
		{"anthropic tool result", `{"messages":[{"content":[{"type":"tool_result","content":[{"type":"image","source":{"data":"QQ==","type":"base64","media_type":"image/gif"}}]}]}]}`, `{"messages":[{"content":[{"type":"tool_result","content":[{"type":"image","source":{"data":"@","type":"base64","media_type":"image/gif"}}]}]}]}`},
		{"gemini", `{"request":{"contents":[{"parts":[{"inlineData":{"mimeType":"audio/wav","data":"QQ=="}},{"inline_data":{"data":"QQ==","mime_type":"video/webm"}}]}]}}`, `{"request":{"contents":[{"parts":[{"inlineData":{"mimeType":"audio/wav","data":"@"}},{"inline_data":{"data":"@","mime_type":"video/webm"}}]}]}}`},
		{"interactions", `{"input":[{"type":"audio","data":"QQ==","mime_type":"audio/wav"}]}`, `{"input":[{"type":"audio","data":"@","mime_type":"audio/wav"}]}`},
		{"edits", `{"image":["data:image/png;base64,QQ==","https://example.org/a"],"mask":"DATA:IMAGE/PNG;charset=utf-8;BASE64,QQ=="}`, `{"image":["@ image/png","https://example.org/a"],"mask":"@ IMAGE/PNG"}`},
		{"escaped", `{"messages":[{"content":[{"input_au\u0064io":{"data":"data:audio/mpeg;base64,QU\u004aD"}}]}]}`, `{"messages":[{"content":[{"input_au\u0064io":{"data":"@ audio/mpeg"}}]}]}`},
		{"responses tool output", `{"input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"data:image/png;base64,QQ=="}]}]}`, `{"input":[{"type":"function_call_output","call_id":"c1","output":[{"type":"input_image","image_url":"@ image/png"}]}]}`},
		{"custom tool output", `{"input":[{"type":"custom_tool_call_output","call_id":"c2","output":[{"type":"input_image","image_url":"data:image/jpeg;base64,QQ=="}]}]}`, `{"input":[{"type":"custom_tool_call_output","call_id":"c2","output":[{"type":"input_image","image_url":"@ image/jpeg"}]}]}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := []byte(tc.body)
			got, ok := Discard(b)
			require.True(t, ok)
			require.Equal(t, strings.ReplaceAll(tc.want, "@", Marker), string(got))
			require.Equal(t, tc.body, string(b))
			require.True(t, json.Valid(got))
			require.True(t, HasDiscarded(got))
			again, ok := Discard(got)
			require.True(t, ok)
			require.Equal(t, got, again)
		})
	}
}

func TestPreserveNonMedia(t *testing.T) {
	for _, body := range []string{
		`{"messages":[{"parts":[{"type":"file","mediaType":"image/png","url":"https://example.org/a.png"},{"type":"file","mediaType":"application/pdf","url":"data:image/png;base64,QQ=="},{"type":"source-url","mediaType":"image/png","url":"data:image/png;base64,QQ=="}]}]}`,
		`{"input":"` + Marker + `","data":"YWJj","metadata":{"image_url":"data:image/png;base64,QQ=="}}`,
		`{"messages":[{"content":[{"text":"data:image/png;base64,QQ=="},{"image_url":{"url":"https://example.org"}},{"video_url":{"url":"http://example.org"}},{"type":"tool_use","input":{"input_audio":{"data":"QQ=="}}}],"tool_calls":[{"function":{"arguments":{"image_url":"data:image/jpeg;base64,YQ=="}}}]}]}`,
		`{"contents":[{"parts":[{"inlineData":{"mimeType":"application/pdf","data":"QQ=="}},{"functionCall":{"args":{"input_audio":{"data":"QQ=="}}}},{"fileData":{"fileUri":"gs://test","mimeType":"image/png"}}]}]}`,
		`{"input":[{"type":"input_file","file_id":"file-1"},{"image_url":"data:image/png;base64,"},{"source":{"type":"base64","data":"QQ=="}},{"input_audio":{"data":""}},{"inline_data":{"data":"QQ=="}},{"image_url":"data:image/png,raw"}]}`,
		`{"input":[{"type":"function_call_output","output":"plain text with data:image/png;base64,QQ=="}]}`,
		`{"input":[{"type":"function_call","arguments":"{\"image_url\":\"data:image/png;base64,QQ==\"}"}]}`,
		`{"output":[{"type":"input_image","image_url":"data:image/png;base64,QQ=="}]}`,
		`{"input_audio":{"data":null},"image_url":{},"video_url":false,"data":123456789123456789}`, `null`, `{}`,
	} {
		got, ok := Discard([]byte(body))
		require.True(t, ok)
		require.Equal(t, body, string(got))
		require.False(t, HasDiscarded(got))
	}
	for _, body := range []string{"", `{`, `{"image_url":"data:image/jpeg;base64,QQ=="}x`} {
		got, ok := Discard([]byte(body))
		require.False(t, ok)
		require.Nil(t, got)
	}
}

func BenchmarkDiscard(b *testing.B) {
	for _, tc := range []struct {
		name, field string
		size        int
	}{
		{"text", `"text":"`, 40}, {"largeText", `"text":"`, 262144}, {"video", `"video_url":{"url":"data:video/mp4;base64,`, 6358000},
	} {
		b.Run(tc.name, func(b *testing.B) {
			end := `"}]}]}`
			if tc.name == "video" {
				end = `"}}]}]}`
			}
			body := []byte(`{"messages":[{"content":[{` + tc.field + strings.Repeat("A", tc.size) + end)
			out, ok := Discard(body)
			if !ok || HasDiscarded(out) != (tc.name == "video") {
				b.Fatal("unexpected result")
			}
			b.ReportAllocs()
			b.SetBytes(int64(len(body)))
			for b.Loop() {
				got, valid := Discard(body)
				if !valid || len(got) != len(out) {
					b.Fatal("bad result")
				}
			}
		})
	}
}

func TestLargeVideo(t *testing.T) {
	body := []byte(`{"messages":[{"content":[{"video_url":{"url":"data:video/mp4;base64,` + strings.Repeat("QUJD", 1589500) + `"}}]}]}`)
	before := bytes.Clone(body)
	got, ok := Discard(body)
	require.True(t, ok)
	require.True(t, bytes.Equal(before, body))
	require.Equal(t, `{"messages":[{"content":[{"video_url":{"url":"`+Marker+` video/mp4"}}]}]}`, string(got))
}
