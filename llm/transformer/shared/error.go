// 职责: 解析 OpenAI 兼容错误响应体并将非字符串 param/code 字段归一化为稳定字符串。
// 关联文件:
//   llm/transformer/openai/error.go
//   llm/transformer/openai/responses/outbound.go
//   llm/transformer/openai/decisions/outbound.go
//   llm/transformer/jina/outbound.go
//   llm/transformer/typesafe/outbound.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package shared

import (
	"bytes"
	"encoding/json"

	"github.com/looplj/axonhub/llm"
)

type wireErrorDetail struct {
	Message   string          `json:"message"`
	Type      string          `json:"type"`
	Param     json.RawMessage `json:"param,omitempty"`
	Code      json.RawMessage `json:"code,omitempty"`
	RequestID string          `json:"request_id,omitempty"`
}

func (d wireErrorDetail) toErrorDetail() llm.ErrorDetail {
	return llm.ErrorDetail{
		Message:   d.Message,
		Type:      d.Type,
		Param:     StringifyErrorValue(d.Param),
		Code:      StringifyErrorValue(d.Code),
		RequestID: d.RequestID,
	}
}

// StringifyErrorValue converts an arbitrary JSON scalar, array, or object error field
// (such as OpenAI-compatible `param` or `code`) into a stable string representation.
func StringifyErrorValue(raw json.RawMessage) string {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return ""
	}

	if trimmed[0] == '"' {
		var s string
		if err := json.Unmarshal(trimmed, &s); err == nil {
			return s
		}
	}

	var compacted bytes.Buffer
	if err := json.Compact(&compacted, trimmed); err == nil {
		return compacted.String()
	}

	return string(trimmed)
}

func parseSingleOrSliceErrorDetail(raw json.RawMessage) (llm.ErrorDetail, bool) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return llm.ErrorDetail{}, false
	}

	switch trimmed[0] {
	case '{':
		var detail wireErrorDetail
		if err := json.Unmarshal(trimmed, &detail); err == nil && detail.Message != "" {
			return detail.toErrorDetail(), true
		}
	case '[':
		var list []wireErrorDetail
		if err := json.Unmarshal(trimmed, &list); err == nil {
			for _, detail := range list {
				if detail.Message != "" {
					return detail.toErrorDetail(), true
				}
			}
		}
	}

	return llm.ErrorDetail{}, false
}

// ParseOpenAIErrorDetail decodes an OpenAI-compatible `{"error": ...}` or `{"errors": ...}`
// payload while tolerating structured `param`, non-string `code`, and sibling `errors: []` fields.
func ParseOpenAIErrorDetail(body []byte) (llm.ErrorDetail, bool) {
	var envelope struct {
		Error  json.RawMessage `json:"error"`
		Errors json.RawMessage `json:"errors"`
	}

	if err := json.Unmarshal(body, &envelope); err != nil {
		return llm.ErrorDetail{}, false
	}

	if detail, ok := parseSingleOrSliceErrorDetail(envelope.Error); ok {
		return detail, true
	}

	if detail, ok := parseSingleOrSliceErrorDetail(envelope.Errors); ok {
		return detail, true
	}

	return llm.ErrorDetail{}, false
}
