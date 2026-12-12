// 职责: 接收无状态 Interactions 输入并返回原生响应。
// 关联文件:
//
//	llm/transformer/interactions/convert.go
//	llm/transformer/interactions/stream.go
package interactions

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

type InboundTransformer struct{}

const (
	formatKey     = "interactions.response_format"
	generationKey = "interactions.generation_config"
)

var _ transformer.Inbound = (*InboundTransformer)(nil)
var _ transformer.PassThroughBodyPolicy = (*OutboundTransformer)(nil)
var _ transformer.PassThroughResponsePolicy = (*OutboundTransformer)(nil)

func NewInboundTransformer() *InboundTransformer { return &InboundTransformer{} }
func (t *OutboundTransformer) AllowPassThroughBody(context.Context, *llm.Request, *httpclient.Request) bool {
	return false
}
func (t *OutboundTransformer) AllowPassThroughResponse(context.Context, *llm.Request, *httpclient.Request) bool {
	return false
}
func (t *InboundTransformer) TransformRequest(ctx context.Context, h *httpclient.Request) (result *llm.Request, err error) {
	defer func() {
		if err != nil {
			err = fmt.Errorf("%w: %w", transformer.ErrInvalidRequest, err)
		}
	}()
	if h == nil {
		return nil, fmt.Errorf("request is nil")
	}
	var raw map[string]json.RawMessage
	if e := json.Unmarshal(h.Body, &raw); e != nil {
		return nil, e
	}
	allowed := map[string]bool{"model": true, "input": true, "system_instruction": true, "tools": true, "generation_config": true, "response_format": true, "stream": true, "store": true, "background": true, "previous_interaction_id": true, "agent": true, "agent_config": true, "session": true, "session_id": true}
	for k := range raw {
		if !allowed[k] {
			return nil, fmt.Errorf("unsupported interactions field %q", k)
		}
	}
	for _, k := range []string{"previous_interaction_id", "agent", "agent_config", "session", "session_id"} {
		if v, ok := raw[k]; ok && string(v) != "null" {
			return nil, fmt.Errorf("%s is unsupported: explicit stateless model history is required", k)
		}
	}
	var w wireRequest
	if e := json.Unmarshal(h.Body, &w); e != nil {
		return nil, e
	}
	if w.Model == "" {
		return nil, fmt.Errorf("model is required")
	}
	r := &llm.Request{Model: w.Model, Stream: w.Stream, APIFormat: llm.APIFormatGeminiInteractions, RequestType: llm.RequestTypeChat}
	r.TransformerMetadata = map[string]any{formatKey: w.Format, generationKey: w.Generation}
	if len(w.Input) == 0 || string(w.Input) == "null" {
		return nil, fmt.Errorf("input is required")
	}
	var ss []step
	var text string
	if json.Unmarshal(w.Input, &text) == nil {
		ss = []step{{Type: "user_input", Content: []content{{Type: "text", Text: text}}}}
	} else {
		var items []json.RawMessage
		if e := json.Unmarshal(w.Input, &items); e != nil {
			return nil, fmt.Errorf("input must be a string or array: %w", e)
		}
		for _, item := range items {
			var s step
			if e := json.Unmarshal(item, &s); e != nil {
				return nil, e
			}
			switch s.Type {
			case "user_input", "model_output", "function_call", "function_result", "thought":
				ss = append(ss, s)
			default:
				var c content
				if e := json.Unmarshal(item, &c); e != nil {
					return nil, e
				}
				if c.Type == "" {
					return nil, fmt.Errorf("input item requires type")
				}
				if len(ss) == 0 || ss[len(ss)-1].Type != "user_input" {
					ss = append(ss, step{Type: "user_input"})
				}
				ss[len(ss)-1].Content = append(ss[len(ss)-1].Content, c)
			}
		}
	}
	if len(ss) == 0 {
		return nil, fmt.Errorf("input cannot be empty")
	}
	ms, e := fromSteps(ss)
	if e != nil {
		return nil, e
	}
	if w.System != "" {
		r.Messages = append(r.Messages, llm.Message{Role: "system", Content: llm.MessageContent{Content: lo.ToPtr(w.System)}})
	}
	r.Messages = append(r.Messages, ms...)
	for _, b := range w.Tools {
		var f struct {
			Type        string          `json:"type"`
			Name        string          `json:"name"`
			Description string          `json:"description"`
			Parameters  json.RawMessage `json:"parameters"`
		}
		if e := json.Unmarshal(b, &f); e != nil {
			return nil, e
		}
		if f.Type != "function" {
			return nil, fmt.Errorf("unsupported tool %q", f.Type)
		}
		r.Tools = append(r.Tools, llm.Tool{Type: "function", Function: llm.Function{Name: f.Name, Description: f.Description, Parameters: f.Parameters}})
	}
	if v, ok := w.Generation["temperature"].(float64); ok {
		r.Temperature = &v
	}
	if v, ok := w.Generation["top_p"].(float64); ok {
		r.TopP = &v
	}
	if v, ok := w.Generation["max_output_tokens"].(float64); ok {
		r.MaxCompletionTokens = lo.ToPtr(int64(v))
	}
	if v, ok := w.Generation["thinking_level"].(string); ok {
		r.ReasoningEffort = v
	}
	var formats []map[string]any
	if len(w.Format) > 0 {
		var f map[string]any
		if json.Unmarshal(w.Format, &f) == nil {
			formats = []map[string]any{f}
		} else if e := json.Unmarshal(w.Format, &formats); e != nil {
			return nil, e
		}
	}
	for _, f := range formats {
		k, _ := f["type"].(string)
		switch k {
		case "image":
			r.Image = &llm.ImageRequest{}
			if mime, ok := f["mime_type"].(string); ok {
				r.Image.OutputFormat = strings.TrimPrefix(mime, "image/")
			}
			r.Image.Size, _ = f["image_size"].(string)
			r.Image.AspectRatio, _ = f["aspect_ratio"].(string)
			// Other image protocols expect dimensions. Preserve the native
			// preset separately for a round trip through Interactions.
			if r.Image.Size == "1K" {
				switch r.Image.AspectRatio {
				case "", "1:1":
					r.Image.Size = "1024x1024"
				case "3:2":
					r.Image.Size = "1536x1024"
				case "2:3":
					r.Image.Size = "1024x1536"
				}
			}
			for _, m := range ms {
				cs, _ := contents(m.Content)
				for _, c := range cs {
					if c.Type == "text" {
						r.Image.Prompt += c.Text
					}
					if c.Type == "image" {
						u := c.URI
						if u == "" {
							u = "data:" + c.MIMEType + ";base64," + c.Data
						}
						r.Image.ImageReferences = append(r.Image.ImageReferences, llm.ImageReference{ImageURL: u})
					}
				}
			}
		case "video":
			r.Video = &llm.VideoRequest{Model: r.Model}
			r.Video.Ratio, _ = f["aspect_ratio"].(string)
			r.Video.Resolution, _ = f["resolution"].(string)
			if r.Video.Resolution == "720p" {
				switch r.Video.Ratio {
				case "16:9":
					r.Video.Size = "1280x720"
				case "9:16":
					r.Video.Size = "720x1280"
				}
			}
			if d, ok := f["duration"].(string); ok {
				r.Video.Duration = lo.ToPtr(strings.TrimSuffix(d, "s"))
			}
			for _, m := range ms {
				cs, _ := contents(m.Content)
				for _, c := range cs {
					switch c.Type {
					case "text":
						r.Video.Content = append(r.Video.Content, llm.VideoContent{Type: "text", Text: c.Text})
					case "image":
						u := c.URI
						if u == "" {
							u = "data:" + c.MIMEType + ";base64," + c.Data
						}
						r.Video.Content = append(r.Video.Content, llm.VideoContent{Type: "image_url", ImageURL: &llm.VideoImageURL{URL: u}})
					default:
						return nil, fmt.Errorf("unsupported video reference %q", c.Type)
					}
				}
			}
		case "json":
			r.ResponseFormat = &llm.ResponseFormat{Type: "json_object"}
			if schema := f["schema"]; schema != nil {
				r.ResponseFormat.Type = "json_schema"
				r.ResponseFormat.JSONSchema = encoded(map[string]any{"name": "response", "schema": schema})
			}
		case "text":
		default:
			return nil, fmt.Errorf("unsupported response format %q", k)
		}
	}
	if r.Image != nil && r.Video != nil {
		return nil, fmt.Errorf("mixed image/video response formats unsupported")
	}
	if r.Image != nil {
		r.RequestType = llm.RequestTypeImage
	}
	if r.Video != nil {
		if v, ok := raw["store"]; ok && string(v) == "false" {
			return nil, fmt.Errorf("video tasks require storage; store=false is unsupported for video")
		}
		r.RequestType = llm.RequestTypeVideo
	}
	if r.Video == nil {
		if w.Background {
			return nil, fmt.Errorf("background is supported for video only")
		}
		if v, ok := raw["store"]; ok && string(v) == "true" {
			return nil, fmt.Errorf("stored interactions are supported for video only")
		}
	}
	if (r.Image != nil || r.Video != nil) && r.Stream != nil && *r.Stream {
		return nil, fmt.Errorf("streaming image/video interactions unsupported")
	}
	return r, nil
}
func (t *InboundTransformer) TransformResponse(ctx context.Context, r *llm.Response) (*httpclient.Response, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil response", transformer.ErrInvalidResponse)
	}
	i, e := responseWire(r)
	if e != nil {
		return nil, e
	}
	body, err := json.Marshal(i)
	if err != nil {
		return nil, fmt.Errorf("encode interactions response: %w", err)
	}
	return &httpclient.Response{StatusCode: http.StatusOK, Headers: http.Header{"Content-Type": []string{"application/json"}}, Body: body}, nil
}
func (t *InboundTransformer) TransformError(ctx context.Context, e error) *httpclient.Error {
	var upstream *httpclient.Error
	if errors.As(e, &upstream) {
		return upstream
	}
	status := 500
	var re *llm.ResponseError
	if errors.As(e, &re) && re.StatusCode > 0 {
		status = re.StatusCode
	} else if errors.Is(e, transformer.ErrInvalidRequest) {
		status = 400
	}
	message := http.StatusText(status)
	if e != nil {
		message = e.Error()
	}
	return &httpclient.Error{StatusCode: status, Status: http.StatusText(status), Body: encoded(map[string]any{"error": map[string]any{"message": message, "code": status}})}
}
