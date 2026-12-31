// 职责: 把 Mistral 上游错误正文解析成统一的 llm.ResponseError，并提供结构化错误文案提取。
// 关联文件:
//   llm/transformer/mistral/outbound.go
//   llm/httpclient/errors.go
//   llm/model.go
//   internal/server/orchestrator/request_execution.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   TransformError 在解析不出结构化字段时回退到原始 body 字符串；ErrorMessage 只在命中结构化字段时返回非空，避免污染全局 ExtractErrorMessage 的状态行回退。

package mistral

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func (t *OutboundTransformer) TransformError(_ context.Context, rawErr *httpclient.Error) *llm.ResponseError {
	if rawErr == nil {
		return &llm.ResponseError{
			StatusCode: http.StatusInternalServerError,
			Detail: llm.ErrorDetail{
				Message: http.StatusText(http.StatusInternalServerError),
			},
		}
	}

	return &llm.ResponseError{
		StatusCode: rawErr.StatusCode,
		Detail:     parseMistralErrorDetail(rawErr.Body),
	}
}

// ErrorMessage extracts a structured Mistral/FastAPI error message when present,
// or returns empty string so callers can apply their own fallback.
func ErrorMessage(body []byte) string {
	detail, ok := parseStructuredMistralErrorDetail(body)
	if !ok {
		return ""
	}
	return detail.Message
}

func parseMistralErrorDetail(body []byte) llm.ErrorDetail {
	if detail, ok := parseStructuredMistralErrorDetail(body); ok {
		return detail
	}
	return llm.ErrorDetail{Message: string(body)}
}

// parseMistralStreamErrorDetail matches explicit Mistral/FastAPI error frames in
// SSE streams without misclassifying future metadata events that happen to carry
// a top-level "message" field.
func parseMistralStreamErrorDetail(event *httpclient.StreamEvent) (llm.ErrorDetail, bool) {
	if event == nil || len(event.Data) == 0 {
		return llm.ErrorDetail{}, false
	}

	root := gjson.ParseBytes(event.Data)
	isExplicitError := event.Type == "error" ||
		root.Get("object").String() == "error" ||
		root.Get("type").String() == "error" ||
		root.Get("error").Exists() ||
		root.Get("detail").Exists()
	if !isExplicitError {
		return llm.ErrorDetail{}, false
	}

	return parseStructuredMistralErrorDetail(event.Data)
}

// normalizeMistralStreamErrorEvent wraps Mistral/FastAPI stream error frames
// into OpenAI {"error":{...}} so openai.OutboundTransformer's stream error
// detector surfaces them cleanly.
func normalizeMistralStreamErrorEvent(event *httpclient.StreamEvent) (*httpclient.StreamEvent, bool) {
	if event == nil || len(event.Data) == 0 || bytes.HasPrefix(event.Data, []byte("[DONE]")) {
		return event, false
	}
	if gjson.GetBytes(event.Data, "error").Exists() {
		return event, false
	}
	detail, ok := parseMistralStreamErrorDetail(event)
	if !ok {
		return event, false
	}
	wrapped, err := json.Marshal(map[string]any{"error": detail})
	if err != nil {
		return event, false
	}
	cloned := *event
	cloned.Data = wrapped
	return &cloned, true
}

func parseStructuredMistralErrorDetail(body []byte) (llm.ErrorDetail, bool) {
	root := gjson.ParseBytes(body)
	if detail, ok := errorDetailFromValue(root.Get("error")); ok {
		return detail, true
	}
	if detail, ok := errorDetailFromValue(root); ok {
		return detail, true
	}
	if msg := firstDetailMsg(root.Get("detail")); msg != "" {
		return llm.ErrorDetail{Message: msg}, true
	}
	return llm.ErrorDetail{}, false
}

func errorDetailFromValue(v gjson.Result) (llm.ErrorDetail, bool) {
	if !v.IsObject() {
		return llm.ErrorDetail{}, false
	}

	message := v.Get("message")
	if message.Type == gjson.String {
		if message.String() == "" {
			return llm.ErrorDetail{}, false
		}
		return llm.ErrorDetail{
			Message: message.String(),
			Type:    v.Get("type").String(),
			Code:    jsonCode(v.Get("code")),
			Param:   v.Get("param").String(),
		}, true
	}

	if message.IsObject() {
		msg := firstDetailMsg(message.Get("detail"))
		if msg == "" {
			return llm.ErrorDetail{}, false
		}
		errType := v.Get("type").String()
		if errType == "" {
			errType = message.Get("type").String()
		}
		errCode := jsonCode(v.Get("code"))
		if errCode == "" {
			errCode = jsonCode(message.Get("code"))
		}
		errParam := v.Get("param").String()
		if errParam == "" {
			errParam = message.Get("param").String()
		}
		return llm.ErrorDetail{
			Message: msg,
			Type:    errType,
			Code:    errCode,
			Param:   errParam,
		}, true
	}

	return llm.ErrorDetail{}, false
}

func firstDetailMsg(detail gjson.Result) string {
	if detail.Type == gjson.String {
		return detail.String()
	}
	if !detail.IsArray() {
		return ""
	}
	msg := detail.Get("0.msg")
	if msg.Type != gjson.String {
		return ""
	}
	return msg.String()
}

func jsonCode(v gjson.Result) string {
	if !v.Exists() || v.Type == gjson.Null {
		return ""
	}
	if v.Type == gjson.String {
		return v.String()
	}
	return fmt.Sprint(v.Value())
}
