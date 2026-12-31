// 职责: 定义 Interactions API 的无状态线协议。
// 关联文件:
//
//	llm/transformer/interactions/convert.go
//	llm/transformer/interactions/outbound.go
package interactions

import "encoding/json"

type content struct {
	Type     string `json:"type"`
	Text     string `json:"text,omitempty"`
	Data     string `json:"data,omitempty"`
	URI      string `json:"uri,omitempty"`
	MIMEType string `json:"mime_type,omitempty"`
}
type step struct {
	Type      string          `json:"type"`
	Content   []content       `json:"content,omitempty"`
	ID        string          `json:"id,omitempty"`
	Name      string          `json:"name,omitempty"`
	Arguments json.RawMessage `json:"arguments,omitempty"`
	CallID    string          `json:"call_id,omitempty"`
	Result    json.RawMessage `json:"result,omitempty"`
	IsError   *bool           `json:"is_error,omitempty"`
	Signature string          `json:"signature,omitempty"`
	Summary   []content       `json:"summary,omitempty"`
}
type wireRequest struct {
	Model      string            `json:"model"`
	Input      json.RawMessage   `json:"input"`
	System     string            `json:"system_instruction,omitempty"`
	Tools      []json.RawMessage `json:"tools,omitempty"`
	Generation map[string]any    `json:"generation_config,omitempty"`
	Format     json.RawMessage   `json:"response_format,omitempty"`
	Stream     *bool             `json:"stream,omitempty"`
	Store      bool              `json:"store"`
	Background bool              `json:"background,omitempty"`
}
type usage struct {
	Input   int64 `json:"total_input_tokens"`
	Output  int64 `json:"total_output_tokens"`
	Total   int64 `json:"total_tokens"`
	Thought int64 `json:"total_thought_tokens"`
	Cached  int64 `json:"total_cached_tokens"`
}
type interaction struct {
	ID      string `json:"id"`
	Object  string `json:"object"`
	Model   string `json:"model,omitempty"`
	Status  string `json:"status"`
	Created string `json:"created,omitempty"`
	Steps   []step `json:"steps,omitempty"`
	Usage   *usage `json:"usage,omitempty"`
	Errors  []struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"errors,omitempty"`
}

func encoded(v any) json.RawMessage { b, _ := json.Marshal(v); return b }
