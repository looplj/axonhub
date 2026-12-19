// 职责: 识别请求协议中的内嵌媒体，为持久化生成不含媒体的副本并识别不可恢复的历史。
// 关联文件:
//
//	internal/server/biz/request.go
//	llm/model.go
//	llm/transformer/openai/responses/model.go
//	llm/transformer/gemini/model.go
//
// 注意事项: 请求字节与转发、重试共享，不能原地改写。只沿协议容器遍历，不进入工具参数。
package requestmedia

import (
	"bytes"
	"encoding/json"
	"strings"
	"unsafe"

	"github.com/tidwall/gjson"
)

const Marker = "[AxonHub: Base64 media discarded]"

type replacement struct {
	start, end int
	mime       string
}

// Discard returns the original slice when nothing changed. Invalid JSON is
// reported separately so it cannot bypass the policy through external storage.
func Discard(body []byte) ([]byte, bool) {
	if !json.Valid(body) {
		return nil, false
	}

	var edits []replacement
	size := len(body)
	walk(parse(body), "", func(v gjson.Result, raw bool) {
		s := v.Str
		if s == "" || discarded(s) {
			return
		}
		var mime string
		if len(s) >= 5 && strings.EqualFold(s[:5], "data:") {
			header, payload, ok := strings.Cut(s[5:], ",")
			if !ok || payload == "" || !strings.HasSuffix(strings.ToLower(header), ";base64") {
				return
			}
			mime, _, _ = strings.Cut(header, ";")
			if !mediaType(mime) {
				return
			}
		} else if !raw || strings.Contains(s, ":") {
			return
		}
		edits = append(edits, replacement{v.Index, v.Index + len(v.Raw), mime})
		size += len(Marker) + 2 - len(v.Raw)
		if mime != "" {
			size += 1 + len(mime)
		}
	})
	if len(edits) == 0 {
		return body, true
	}
	out := make([]byte, 0, size)
	last := 0
	for _, e := range edits {
		out = append(out, body[last:e.start]...)
		out = append(out, '"')
		out = append(out, Marker...)
		if e.mime != "" {
			out = append(out, ' ')
			out = append(out, e.mime...)
		}
		out = append(out, '"')
		last = e.end
	}
	return append(out, body[last:]...), true
}

func HasDiscarded(body []byte) bool {
	if !bytes.Contains(body, []byte(Marker)) && !bytes.Contains(body, []byte(`\u`)) {
		return false
	}
	found := false
	walk(parse(body), "", func(v gjson.Result, _ bool) { found = found || discarded(v.Str) })
	return found
}

func discarded(s string) bool {
	return s == Marker || strings.HasPrefix(s, Marker+" ") && mediaType(s[len(Marker)+1:])
}

func parse(body []byte) gjson.Result {
	// Read-only view scoped to the synchronous walk. ParseBytes copies the
	// entire request, including the payload we are about to discard.
	return gjson.Parse(unsafe.String(unsafe.SliceData(body), len(body)))
}

func mediaType(s string) bool {
	kind, subtype, ok := strings.Cut(s, "/")
	if !ok || subtype == "" || (!strings.EqualFold(kind, "image") && !strings.EqualFold(kind, "audio") && !strings.EqualFold(kind, "video")) {
		return false
	}
	// Only MIME tokens may be copied verbatim into the output JSON string.
	for _, c := range subtype {
		if (c < 'a' || c > 'z') && (c < 'A' || c > 'Z') && (c < '0' || c > '9') && !strings.ContainsRune("!#$&^_.+-", c) {
			return false
		}
	}
	return true
}

func walk(node gjson.Result, field string, visit func(gjson.Result, bool)) {
	if node.Type == gjson.String {
		switch field {
		case "image_url", "video_url", "audio_url", "image", "images", "mask", "file_data", "input_reference":
			visit(node, false)
		}
		return
	}
	if node.IsArray() {
		node.ForEach(func(_, item gjson.Result) bool {
			walk(item, field, visit)
			return true
		})
		return
	}
	if !node.IsObject() {
		return
	}
	node.ForEach(func(k, v gjson.Result) bool {
		switch k.Str {
		case "messages", "contents", "content", "parts", "steps", "system", "systemInstruction", "system_instruction", "instances", "request", "requests", "response":
			walk(v, k.Str, visit)
		case "input":
			if field == "" || field == "request" || field == "response" {
				walk(v, k.Str, visit)
			}
		case "output":
			// Typed tool results may carry media; tool arguments and plain output text stay untouched.
			switch node.Get("type").Str {
			case "function_call_output", "custom_tool_call_output":
				walk(v, k.Str, visit)
			}
		case "image_url", "video_url", "audio_url", "image", "images", "mask", "file_data", "input_reference", "file", "input_audio", "audio", "source", "inlineData", "inline_data":
			walk(v, k.Str, visit)

		case "url":
			if v.Type != gjson.String {
				break
			}
			switch field {
			case "image_url", "video_url", "audio_url", "source":
				visit(v, false)
			case "parts":
				if node.Get("type").Str == "file" && strings.HasPrefix(strings.ToLower(node.Get("mediaType").Str), "image/") {
					visit(v, false)
				}
			}
		case "data":
			if v.Type != gjson.String {
				break
			}
			switch field {
			case "input_audio", "audio":
				visit(v, true)
			case "source":
				if node.Get("type").Str == "base64" && mediaType(node.Get("media_type").Str) {
					visit(v, true)
				}
			case "inlineData", "inline_data":
				if mediaType(node.Get("mimeType").Str) || mediaType(node.Get("mime_type").Str) {
					visit(v, true)
				}
			case "input", "content":
				switch node.Get("type").Str {
				case "image", "audio", "video":
					visit(v, true)
				}
			}
		}
		return true
	})
}
