// 职责: 在统一消息与 Interactions 步骤之间双向转换。
// 关联文件:
//
//	llm/model.go
//	llm/transformer/interactions/model.go
package interactions

import (
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func media(kind, u, mime string) content {
	c := content{Type: kind, MIMEType: mime}
	if strings.HasPrefix(u, "data:") {
		p := strings.SplitN(u, ",", 2)
		if len(p) == 2 {
			c.MIMEType = strings.TrimSuffix(strings.TrimPrefix(p[0], "data:"), ";base64")
			c.Data = p[1]
		}
	} else {
		c.URI = u
	}
	return c
}
func contents(m llm.MessageContent) ([]content, error) {
	var out []content
	if m.Content != nil {
		out = append(out, content{Type: "text", Text: *m.Content})
	}
	for _, p := range m.MultipleContent {
		switch p.Type {
		case "text":
			if p.Text != nil {
				out = append(out, content{Type: "text", Text: *p.Text})
			}
		case "image_url":
			if p.ImageURL != nil {
				out = append(out, media("image", p.ImageURL.URL, p.ImageURL.MIMEType))
			}
		case "video_url":
			if p.VideoURL != nil {
				out = append(out, media("video", p.VideoURL.URL, p.VideoURL.MIMEType))
			}
		case "document":
			if p.Document != nil {
				out = append(out, media("document", p.Document.URL, p.Document.MIMEType))
			}
		case "input_audio":
			if p.InputAudio != nil {
				out = append(out, content{Type: "audio", Data: p.InputAudio.Data, MIMEType: "audio/" + p.InputAudio.Format})
			}
		default:
			return nil, fmt.Errorf("unsupported interactions content %q", p.Type)
		}
	}
	return out, nil
}
func messageContent(cs []content) (llm.MessageContent, error) {
	var out llm.MessageContent
	for _, c := range cs {
		u := c.URI
		if u == "" && c.Data != "" {
			u = "data:" + c.MIMEType + ";base64," + c.Data
		}
		p := llm.MessageContentPart{}
		switch c.Type {
		case "text":
			p.Type = "text"
			p.Text = lo.ToPtr(c.Text)
		case "image":
			p.Type = "image_url"
			p.ImageURL = &llm.ImageURL{URL: u, MIMEType: c.MIMEType}
		case "video":
			p.Type = "video_url"
			p.VideoURL = &llm.VideoURL{URL: u, MIMEType: c.MIMEType}
		case "document":
			p.Type = "document"
			p.Document = &llm.DocumentURL{URL: u, MIMEType: c.MIMEType}
		case "audio":
			p.Type = "input_audio"
			p.InputAudio = &llm.InputAudio{Data: c.Data, Format: strings.TrimPrefix(c.MIMEType, "audio/")}
		default:
			return out, fmt.Errorf("unsupported interactions content %q", c.Type)
		}
		out.MultipleContent = append(out.MultipleContent, p)
	}
	if len(cs) == 1 && cs[0].Type == "text" {
		out = llm.MessageContent{Content: lo.ToPtr(cs[0].Text)}
	}
	return out, nil
}

func toolSignature(call llm.ToolCall) string {
	signature, _ := call.TransformerMetadata[shared.TransformerMetadataKeyGoogleThoughtSignature].(string)
	return signature
}

func functionCall(s step, index int) llm.ToolCall {
	call := llm.ToolCall{ID: s.ID, Type: llm.ToolTypeFunction, Index: index, Function: llm.FunctionCall{Name: s.Name, Arguments: string(s.Arguments)}}
	if s.Signature != "" {
		call.TransformerMetadata = map[string]any{shared.TransformerMetadataKeyGoogleThoughtSignature: s.Signature}
	}
	return call
}

func toSteps(ms []llm.Message) ([]step, string, error) {
	var out []step
	var systems []string
	callNames := make(map[string]string)
	for _, m := range ms {
		cs, e := contents(m.Content)
		if e != nil {
			return nil, "", e
		}
		switch m.Role {
		case "system", "developer":
			for _, c := range cs {
				if c.Type != "text" {
					return nil, "", fmt.Errorf("system instruction must be text")
				}
				systems = append(systems, c.Text)
			}
			continue
		case "tool":
			if m.ToolCallID == nil {
				return nil, "", fmt.Errorf("function result requires call ID")
			}
			s := step{Type: "function_result", CallID: *m.ToolCallID, Name: callNames[*m.ToolCallID], IsError: m.ToolCallIsError}
			if m.ToolCallName != nil && *m.ToolCallName != "" {
				s.Name = *m.ToolCallName
			}
			if m.Content.Content != nil {
				result := strings.TrimSpace(*m.Content.Content)
				if strings.HasPrefix(result, "{") && json.Valid([]byte(result)) {
					s.Result = json.RawMessage(result)
				} else {
					s.Result = encoded(*m.Content.Content)
				}
			} else {
				s.Result = encoded(cs)
			}
			out = append(out, s)
			continue
		case "user", "assistant":
		default:
			return nil, "", fmt.Errorf("unsupported message role %q", m.Role)
		}
		// OpenAI also mirrors the first signed call onto the assistant message.
		signature := lo.FromPtr(m.ReasoningSignature)
		if signature != "" && slices.ContainsFunc(m.ToolCalls, func(tc llm.ToolCall) bool { return toolSignature(tc) == signature }) {
			signature = ""
		}
		if m.ReasoningContent != nil || signature != "" {
			s := step{Type: "thought"}
			if m.ReasoningContent != nil {
				s.Summary = []content{{Type: "text", Text: *m.ReasoningContent}}
			}
			s.Signature = signature
			out = append(out, s)
		}
		// OpenAI serializes a tool-only assistant turn with empty content.
		if len(m.ToolCalls) != 0 && len(cs) == 1 && cs[0].Type == "text" && cs[0].Text == "" {
			cs = nil
		}
		if len(cs) > 0 {
			k := "user_input"
			if m.Role == "assistant" {
				k = "model_output"
			}
			out = append(out, step{Type: k, Content: cs})
		}
		for _, tc := range m.ToolCalls {
			callNames[tc.ID] = tc.Function.Name
			if !json.Valid([]byte(tc.Function.Arguments)) {
				return nil, "", fmt.Errorf("invalid function arguments")
			}
			s := step{Type: "function_call", ID: tc.ID, Name: tc.Function.Name, Arguments: json.RawMessage(tc.Function.Arguments)}
			s.Signature = toolSignature(tc)
			out = append(out, s)
		}
	}
	return out, strings.Join(systems, "\n"), nil
}
func fromSteps(ss []step) ([]llm.Message, error) {
	var out []llm.Message
	for _, s := range ss {
		m := llm.Message{Role: "assistant"}
		switch s.Type {
		case "user_input", "model_output":
			if s.Type == "user_input" {
				m.Role = "user"
			}
			var e error
			m.Content, e = messageContent(s.Content)
			if e != nil {
				return nil, e
			}
		case "thought":
			if len(s.Summary) > 0 {
				var summary strings.Builder
				for _, part := range s.Summary {
					summary.WriteString(part.Text)
				}
				m.ReasoningContent = lo.ToPtr(summary.String())
			}
			if s.Signature != "" {
				m.ReasoningSignature = lo.ToPtr(s.Signature)
			}
		case "function_call":
			m.ToolCalls = []llm.ToolCall{functionCall(s, 0)}
		case "function_result":
			m.Role = "tool"
			m.ToolCallID = lo.ToPtr(s.CallID)
			m.ToolCallName = lo.ToPtr(s.Name)
			m.ToolCallIsError = s.IsError
			var text string
			if json.Unmarshal(s.Result, &text) == nil {
				m.Content.Content = &text
			} else {
				var cs []content
				if e := json.Unmarshal(s.Result, &cs); e != nil {
					if !json.Valid(s.Result) {
						return nil, e
					}
					m.Content.Content = lo.ToPtr(string(s.Result))
					out = append(out, m)
					continue
				}
				var e error
				m.Content, e = messageContent(cs)
				if e != nil {
					return nil, e
				}
			}
		default:
			return nil, fmt.Errorf("unsupported interactions step %q", s.Type)
		}
		out = append(out, m)
	}
	return out, nil
}

// A stateless input spells one model turn as separate thought, model_output and
// function_call steps. OpenAI-compatible upstreams require an assistant message
// carrying tool_calls to be followed directly by every matching tool result, so
// adjacent model steps are folded back into a single assistant message.
func mergeModelTurns(ms []llm.Message) []llm.Message {
	out := make([]llm.Message, 0, len(ms))
	for _, m := range ms {
		if n := len(out); n > 0 && m.Role == "assistant" && out[n-1].Role == "assistant" {
			out[n-1] = mergeAssistant(out[n-1], m)
			continue
		}
		out = append(out, m)
	}
	return out
}

func mergeAssistant(a, b llm.Message) llm.Message {
	var parts []llm.MessageContentPart
	for _, c := range []llm.MessageContent{a.Content, b.Content} {
		if c.Content != nil {
			parts = append(parts, llm.MessageContentPart{Type: "text", Text: c.Content})
		}
		parts = append(parts, c.MultipleContent...)
	}
	switch {
	case len(parts) == 1 && parts[0].Type == "text":
		a.Content = llm.MessageContent{Content: parts[0].Text}
	case len(parts) > 0:
		a.Content = llm.MessageContent{MultipleContent: parts}
	}
	if b.ReasoningContent != nil {
		a.ReasoningContent = lo.ToPtr(lo.FromPtr(a.ReasoningContent) + *b.ReasoningContent)
	}
	if b.ReasoningSignature != nil {
		a.ReasoningSignature = b.ReasoningSignature
	}
	for _, call := range b.ToolCalls {
		call.Index = len(a.ToolCalls)
		a.ToolCalls = append(a.ToolCalls, call)
	}
	return a
}

func toWire(r *llm.Request) (wireRequest, error) {
	w := wireRequest{Model: r.Model, Stream: r.Stream, Generation: map[string]any{}}
	if strings.TrimSpace(r.Model) == "" {
		return w, fmt.Errorf("model is required")
	}
	switch r.RequestType {
	case "", llm.RequestTypeChat, llm.RequestTypeVideo, llm.RequestTypeImage:
	default:
		return w, fmt.Errorf("unsupported interactions request type %q", r.RequestType)
	}
	if (r.Image != nil || r.Video != nil) && r.Stream != nil && *r.Stream {
		return w, fmt.Errorf("streaming image/video interactions unsupported")
	}
	if r.FrequencyPenalty != nil || r.PresencePenalty != nil || r.Logprobs != nil || r.TopLogprobs != nil || len(r.LogitBias) > 0 || r.ParallelToolCalls != nil || r.ReasoningBudget != nil {
		return w, fmt.Errorf("unsupported interactions generation option")
	}
	if r.Stop != nil {
		if r.Stop.Stop != nil {
			w.Generation["stop_sequences"] = []string{*r.Stop.Stop}
		} else {
			w.Generation["stop_sequences"] = r.Stop.MultipleStop
		}
	}
	choice, err := wireToolChoice(r)
	if err != nil {
		return w, err
	}
	if choice != nil {
		w.Generation["tool_choice"] = choice
	}
	if r.ResponseFormat != nil && len(r.ResponseFormat.JSONSchema) > 0 && !json.Valid(r.ResponseFormat.JSONSchema) {
		return w, fmt.Errorf("invalid response JSON schema")
	}
	// Keep native options out of ExtraBody, which other protocols may forward.
	nativeFormat, _ := r.TransformerMetadata[formatKey].(json.RawMessage)
	nativeGeneration, _ := r.TransformerMetadata[generationKey].(map[string]any)
	for k, v := range nativeGeneration {
		w.Generation[k] = v
	}
	if r.PreviousResponseID != nil {
		return w, fmt.Errorf("interactions requires explicit stateless history")
	}
	ss, sys, e := toSteps(r.Messages)
	if e != nil {
		return w, e
	}
	w.Input = encoded(ss)
	w.System = sys
	if r.Temperature != nil {
		w.Generation["temperature"] = r.Temperature
	}
	if r.TopP != nil {
		w.Generation["top_p"] = r.TopP
	}
	if r.Seed != nil {
		w.Generation["seed"] = r.Seed
	}
	if r.MaxCompletionTokens != nil {
		w.Generation["max_output_tokens"] = r.MaxCompletionTokens
	} else if r.MaxTokens != nil {
		w.Generation["max_output_tokens"] = r.MaxTokens
	}
	if r.ReasoningEffort != "" {
		w.Generation["thinking_level"] = r.ReasoningEffort
	}
	if r.ReasoningSummary != nil {
		switch *r.ReasoningSummary {
		case "auto", "none":
			w.Generation["thinking_summaries"] = *r.ReasoningSummary
		case "concise", "detailed":
			w.Generation["thinking_summaries"] = "auto"
		default:
			return w, fmt.Errorf("unsupported thinking_summaries value %q", *r.ReasoningSummary)
		}
	}
	for _, t := range r.Tools {
		if t.Type != "function" {
			return w, fmt.Errorf("unsupported interactions tool %q", t.Type)
		}
		params := t.Function.Parameters
		if len(t.Function.ParametersJsonSchema) > 0 {
			params = t.Function.ParametersJsonSchema
		}
		if len(params) > 0 && !json.Valid(params) {
			return w, fmt.Errorf("invalid function parameter schema")
		}
		w.Tools = append(w.Tools, encoded(map[string]any{"type": "function", "name": t.Function.Name, "description": t.Function.Description, "parameters": params}))
	}
	if r.ResponseFormat != nil {
		switch r.ResponseFormat.Type {
		case "text":
			w.Format = encoded(map[string]string{"type": "text"})
		case "json_object":
			w.Format = encoded(map[string]string{"type": "text", "mime_type": "application/json"})
		case "json_schema":
			schema := r.ResponseFormat.JSONSchema
			var wrapper struct {
				Schema json.RawMessage `json:"schema"`
			}
			if json.Unmarshal(schema, &wrapper) == nil && len(wrapper.Schema) != 0 {
				schema = wrapper.Schema
			}
			w.Format = encoded(map[string]any{"type": "text", "mime_type": "application/json", "schema": schema})
		default:
			return w, fmt.Errorf("unsupported response format %q", r.ResponseFormat.Type)
		}
	}
	if r.Image == nil && slices.Contains(r.Modalities, "image") {
		format := map[string]string{"type": "image"}
		if cfg, ok := r.TransformerMetadata[gemini.TransformerMetadataKeyImageConfig].(*gemini.ImageConfig); ok && cfg != nil {
			if cfg.AspectRatio != "" {
				format["aspect_ratio"] = cfg.AspectRatio
			}
			if cfg.ImageSize != "" {
				format["image_size"] = cfg.ImageSize
			}
		}
		w.Format = encoded(format)
	}
	if r.Image != nil {
		i := r.Image
		if len(i.Mask) != 0 || i.MaskReference != nil {
			return w, fmt.Errorf("Interactions does not support masked image edits")
		}
		// Native input carries the full sequence of user and model turns. Only
		// synthesize a flat prompt for protocols without conversation history.
		if r.APIFormat != llm.APIFormatGeminiInteractions || len(ss) == 0 {
			cs := []content{{Type: "text", Text: i.Prompt}}
			// The OpenAI reader retains the ordered references as well as a
			// decoded copy of the inline uploads. Send each occurrence once.
			inline := make(map[string]int)
			for _, im := range i.ImageReferences {
				if im.FileID != "" || im.ImageURL == "" {
					return w, fmt.Errorf("Interactions requires an image URL or inline data")
				}
				part := media("image", im.ImageURL, "")
				if part.Data != "" {
					inline[part.Data]++
				}
				cs = append(cs, part)
			}
			for _, im := range i.Images {
				data := base64.StdEncoding.EncodeToString(im)
				if inline[data] > 0 {
					inline[data]--
					continue
				}
				cs = append(cs, content{Type: "image", Data: data, MIMEType: http.DetectContentType(im)})
			}
			w.Input = encoded(cs)
		}
		format := map[string]any{"type": "image"}
		size := i.Size
		if strings.Contains(size, "x") {
			switch size {
			case "1024x1024", "1024x1536", "1536x1024":
				size = "1K"
			case "2048x2048":
				size = "2K"
			case "4096x4096":
				size = "4K"
			default:
				return w, fmt.Errorf("unsupported interactions image size %q", size)
			}
		}
		if size != "" && size != "auto" {
			format["image_size"] = size
		}
		if i.AspectRatio != "" {
			format["aspect_ratio"] = i.AspectRatio
		} else if i.Size == "1024x1536" {
			format["aspect_ratio"] = "2:3"
		} else if i.Size == "1536x1024" {
			format["aspect_ratio"] = "3:2"
		}
		if i.OutputFormat != "" {
			format["mime_type"] = "image/" + i.OutputFormat
		}
		w.Format = encoded(format)
	}
	if r.Video != nil {
		v := r.Video
		w.Background = true
		w.Store = true
		var cs []content
		for _, c := range v.Content {
			switch c.Type {
			case "text":
				cs = append(cs, content{Type: "text", Text: c.Text})
			case "image_url":
				if c.ImageURL != nil {
					cs = append(cs, media("image", c.ImageURL.URL, ""))
				}
			case "video_url":
				if c.VideoURL != nil {
					cs = append(cs, media("video", c.VideoURL.URL, ""))
				}
			case "audio_url":
				if c.AudioURL != nil {
					cs = append(cs, media("audio", c.AudioURL.URL, ""))
				}
			default:
				return w, fmt.Errorf("unsupported video input %q", c.Type)
			}
		}
		w.Input = encoded(cs)
		f := map[string]any{"type": "video", "delivery": "inline"}
		switch v.Size {
		case "1280x720":
			f["aspect_ratio"], f["resolution"] = "16:9", "720p"
		case "720x1280":
			f["aspect_ratio"], f["resolution"] = "9:16", "720p"
		}
		if v.Ratio != "" {
			f["aspect_ratio"] = v.Ratio
		}
		if v.Resolution != "" {
			f["resolution"] = v.Resolution
		}
		if v.Duration != nil {
			f["duration"] = strings.TrimSuffix(*v.Duration, "s") + "s"
		}
		w.Format = encoded([]any{f})
	}
	if len(nativeFormat) > 0 {
		var formats []map[string]any
		var f map[string]any
		if json.Unmarshal(nativeFormat, &f) == nil {
			formats = []map[string]any{f}
		} else if e := json.Unmarshal(nativeFormat, &formats); e != nil {
			return w, e
		}
		for _, format := range formats {
			if format["type"] == "video" && format["delivery"] == "uri" {
				if gcs, ok := format["gcs_uri"].(string); !ok || gcs == "" {
					return w, fmt.Errorf("video URI delivery requires gcs_uri")
				}
			}
		}
		w.Format = nativeFormat
	}
	return w, nil
}

func decodeResponse(b []byte, req *httpclient.Request) (*llm.Response, error) {
	var i interaction
	if e := json.Unmarshal(b, &i); e != nil {
		return nil, e
	}
	return unified(i, req)
}
func unified(i interaction, req *httpclient.Request) (*llm.Response, error) {
	if req == nil || req.RequestType != string(llm.RequestTypeVideo) {
		switch i.Status {
		case "completed", "requires_action", "incomplete":
		case "failed", "cancelled", "canceled":
			return nil, fmt.Errorf("interaction %s: %s", i.ID, i.Status)
		default:
			return nil, fmt.Errorf("unexpected synchronous interaction status %q", i.Status)
		}
	}
	r := &llm.Response{ID: i.ID, Model: i.Model, Object: "chat.completion", APIFormat: llm.APIFormatGeminiInteractions}
	if t, e := time.Parse(time.RFC3339, i.Created); e == nil {
		r.Created = t.Unix()
	}
	if i.Usage != nil {
		u := i.Usage
		r.Usage = &llm.Usage{PromptTokens: u.Input, CompletionTokens: u.Output + u.Thought, TotalTokens: u.Total, PromptTokensDetails: &llm.PromptTokensDetails{CachedTokens: u.Cached}, CompletionTokensDetails: &llm.CompletionTokensDetails{ReasoningTokens: u.Thought}}
	}
	if req != nil && req.RequestType == string(llm.RequestTypeVideo) {
		r.Video = &llm.VideoResponse{ID: i.ID, Model: i.Model, CreatedAt: r.Created}
		switch i.Status {
		case "queued":
			r.Video.Status = "queued"
		case "in_progress":
			r.Video.Status = "running"
		case "completed":
			r.Video.Status = "succeeded"
		case "failed", "cancelled", "incomplete":
			r.Video.Status = "failed"
		default:
			return nil, fmt.Errorf("unsupported video status %q", i.Status)
		}
		for _, s := range i.Steps {
			if s.Type != "model_output" {
				continue
			}
			for _, c := range s.Content {
				if c.Type == "video" {
					r.Video.VideoURL = c.URI
					if c.Data != "" {
						r.Video.VideoURL = "data:" + c.MIMEType + ";base64," + c.Data
					}
				}
			}
		}
		if len(i.Errors) > 0 {
			r.Video.Error = &llm.VideoError{Code: i.Errors[0].Code, Message: i.Errors[0].Message}
		}
		if r.Video.Status == "succeeded" && r.Video.VideoURL == "" {
			return nil, fmt.Errorf("completed video interaction contains no video output")
		}
		r.RequestType = llm.RequestTypeVideo
		return r, nil
	}
	if req != nil && req.RequestType == string(llm.RequestTypeImage) {
		r.Image = &llm.ImageResponse{Created: r.Created}
		for _, s := range i.Steps {
			for _, c := range s.Content {
				if c.Type == "image" {
					r.Image.Data = append(r.Image.Data, llm.ImageData{B64JSON: c.Data, URL: c.URI})
				}
			}
		}
		if len(r.Image.Data) == 0 {
			return nil, fmt.Errorf("image interaction contains no image output")
		}
		r.RequestType = llm.RequestTypeImage
		return r, nil
	}
	ms, e := fromSteps(i.Steps)
	if e != nil {
		return nil, e
	}
	m := llm.Message{Role: "assistant"}
	for _, x := range ms {
		if x.Content.Content != nil {
			m.Content.MultipleContent = append(m.Content.MultipleContent, llm.MessageContentPart{Type: "text", Text: x.Content.Content})
		}
		m.Content.MultipleContent = append(m.Content.MultipleContent, x.Content.MultipleContent...)
		for _, call := range x.ToolCalls {
			call.Index = len(m.ToolCalls)
			m.ToolCalls = append(m.ToolCalls, call)
		}
		if x.ReasoningContent != nil {
			if m.ReasoningContent == nil {
				m.ReasoningContent = lo.ToPtr("")
			}
			*m.ReasoningContent += *x.ReasoningContent
		}
		if x.ReasoningSignature != nil {
			m.ReasoningSignature = x.ReasoningSignature
		}
	}
	if len(m.Content.MultipleContent) == 1 && m.Content.MultipleContent[0].Type == "text" {
		m.Content.Content = m.Content.MultipleContent[0].Text
		m.Content.MultipleContent = nil
	}
	finish := "stop"
	if len(m.ToolCalls) > 0 {
		finish = "tool_calls"
	}
	if i.Status == "incomplete" {
		finish = "length"
	}
	r.Choices = []llm.Choice{{Message: &m, FinishReason: &finish}}
	return r, nil
}

func wireUsage(u *llm.Usage) *usage {
	if u == nil {
		return nil
	}
	result := &usage{Input: u.PromptTokens, Output: u.CompletionTokens, Total: u.TotalTokens}
	if u.PromptTokensDetails != nil {
		result.Cached = u.PromptTokensDetails.CachedTokens
	}
	if u.CompletionTokensDetails != nil {
		result.Thought = u.CompletionTokensDetails.ReasoningTokens
		result.Output = max(0, result.Output-result.Thought)
	}
	return result
}

func finishStatus(reason string) string {
	switch reason {
	case "tool_calls":
		return "requires_action"
	case "length", "content_filter":
		return "incomplete"
	case "error", "failed":
		return "failed"
	case "cancelled", "canceled":
		return "cancelled"
	default:
		return ""
	}
}

func responseWire(r *llm.Response) (interaction, error) {
	i := interaction{ID: r.ID, Object: "interaction", Model: r.Model, Status: "completed"}
	if r.Created != 0 {
		i.Created = time.Unix(r.Created, 0).UTC().Format(time.RFC3339)
	}
	i.Usage = wireUsage(r.Usage)
	if r.Video != nil {
		v := r.Video
		i.ID = v.ID
		switch v.Status {
		case "queued", "running":
			i.Status = "in_progress"
		case "succeeded":
			i.Status = "completed"
		default:
			i.Status = "failed"
		}
		if v.VideoURL != "" {
			i.Steps = []step{{Type: "model_output", Content: []content{media("video", v.VideoURL, "video/mp4")}}}
		}
		return i, nil
	}
	if r.Image != nil {
		for _, im := range r.Image.Data {
			mime := "image/png"
			if b, e := base64.StdEncoding.DecodeString(im.B64JSON); e == nil && len(b) > 0 {
				mime = http.DetectContentType(b)
			}
			if r.Image.OutputFormat != "" {
				mime = "image/" + r.Image.OutputFormat
			}
			i.Steps = append(i.Steps, step{Type: "model_output", Content: []content{{Type: "image", Data: im.B64JSON, URI: im.URL, MIMEType: mime}}})
		}
		return i, nil
	}
	for _, c := range r.Choices {
		m := c.Message
		if m == nil {
			m = c.Delta
		}
		if m != nil {
			ss, _, e := toSteps([]llm.Message{*m})
			if e != nil {
				return i, e
			}
			i.Steps = append(i.Steps, ss...)
		}
		if status := finishStatus(lo.FromPtr(c.FinishReason)); status != "" {
			i.Status = status
		}
	}
	return i, nil
}
