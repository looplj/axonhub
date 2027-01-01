// 职责: 转发 Gemini Developer API 的非流式 Decisions 请求并提取用量。
// 关联文件:
//
//	llm/decisions.go
//	llm/transformer/gemini/inbound.go
//	llm/transformer/gemini/outbound.go
//	internal/server/biz/channel_llm.go
//
// 注意事项: questions 和 answers 以问题 ID 为键，不兼容 OpenAI Decisions 的数组格式。
package gemini

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"strings"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer"
)

type DecisionsInbound struct{}

var decisionQuestionID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func validDecisionContent(value gjson.Result, textOnly bool) bool {
	if value.Type == gjson.String {
		return value.String() != ""
	}
	blocks := value.Array()
	for _, block := range blocks {
		switch block.Get("type").String() {
		case "text":
			if text := block.Get("text"); text.Type != gjson.String || text.String() == "" {
				return false
			}
		case "image", "audio", "video", "document":
			if textOnly || (block.Get("data").String() == "" && block.Get("uri").String() == "") {
				return false
			}
		default:
			return false
		}
	}
	return len(blocks) > 0
}

func (DecisionsInbound) TransformRequest(_ context.Context, req *httpclient.Request) (*llm.Request, error) {
	if req == nil || !json.Valid(req.Body) {
		return nil, fmt.Errorf("%w: expected a JSON Decisions request", transformer.ErrInvalidRequest)
	}
	if ct := req.Headers.Get("Content-Type"); ct != "" && !strings.Contains(strings.ToLower(ct), "application/json") {
		return nil, fmt.Errorf("%w: expected application/json", transformer.ErrInvalidRequest)
	}
	// Routing and raw model replacement must agree on a single value.
	fields := make(map[string]gjson.Result)
	duplicate := false
	gjson.ParseBytes(req.Body).ForEach(func(key, value gjson.Result) bool {
		if _, duplicate = fields[key.String()]; duplicate {
			return false
		}
		fields[key.String()] = value
		return true
	})
	if duplicate {
		return nil, fmt.Errorf("%w: duplicate Decisions request field", transformer.ErrInvalidRequest)
	}
	model, input, questions := fields["model"], fields["input"], fields["questions"]
	if model.Type != gjson.String || strings.TrimSpace(model.String()) == "" {
		return nil, fmt.Errorf("%w: model is required", transformer.ErrInvalidRequest)
	}
	if stream := fields["stream"]; stream.Exists() && stream.Type != gjson.False {
		return nil, errDecisionsStream
	}
	if !validDecisionContent(input, false) {
		return nil, fmt.Errorf("%w: expected text or content blocks in input", transformer.ErrInvalidRequest)
	}
	byID := questions.Map()
	if !questions.IsObject() || len(byID) == 0 {
		return nil, fmt.Errorf("%w: questions must be a non-empty object", transformer.ErrInvalidRequest)
	}
	for id, question := range byID {
		kind := question.Get("type")
		if !decisionQuestionID.MatchString(id) || kind.Type != gjson.String || kind.String() == "" || !validDecisionContent(question.Get("instructions"), true) {
			return nil, fmt.Errorf("%w: expected named questions with type and instructions", transformer.ErrInvalidRequest)
		}
	}
	return &llm.Request{
		Model:       model.String(),
		RawRequest:  req,
		APIFormat:   llm.APIFormatGeminiDecisions,
		RequestType: llm.RequestTypeGeminiDecisions,
		Decisions:   &llm.DecisionsRequest{Body: req.Body, Model: model.String(), Input: json.RawMessage(input.Raw)},
	}, nil
}

func (DecisionsInbound) TransformResponse(_ context.Context, resp *llm.Response) (*httpclient.Response, error) {
	if resp == nil || resp.Decisions == nil || len(resp.Decisions.Body) == 0 {
		return nil, fmt.Errorf("%w: empty Decisions response", transformer.ErrInvalidResponse)
	}
	return &httpclient.Response{
		StatusCode: http.StatusOK,
		Headers:    http.Header{"Content-Type": {"application/json"}},
		Body:       resp.Decisions.Body,
	}, nil
}

func (DecisionsInbound) TransformError(ctx context.Context, err error) *httpclient.Error {
	return NewInboundTransformer().TransformError(ctx, err)
}

type DecisionsOutbound struct {
	url  string
	keys auth.APIKeyProvider
}

func NewDecisionsOutbound(baseURL, path string, keys auth.APIKeyProvider) *DecisionsOutbound {
	if baseURL == "" {
		baseURL = DefaultBaseURL
	}
	baseURL, raw := strings.CutSuffix(baseURL, "##")
	version := DefaultAPIVersion
	if path != "" {
		version = ""
	}
	return &DecisionsOutbound{url: transformer.BuildRequestURL(baseURL, version, "/decisions", path, raw), keys: keys}
}

func (*DecisionsOutbound) APIFormat() llm.APIFormat { return llm.APIFormatGeminiDecisions }

// The native body already contains prompt edits. Never replay the original over it.
func (*DecisionsOutbound) AllowPassThroughBody(context.Context, *llm.Request, *httpclient.Request) bool {
	return false
}

func (t *DecisionsOutbound) TransformRequest(ctx context.Context, req *llm.Request) (*httpclient.Request, error) {
	if req == nil || req.RequestType != llm.RequestTypeGeminiDecisions || req.Decisions == nil || len(req.Decisions.Body) == 0 || strings.TrimSpace(req.Model) == "" {
		return nil, fmt.Errorf("%w: expected a Gemini Decisions request", transformer.ErrInvalidRequest)
	}
	body, err := sjson.SetBytes(req.Decisions.Body, "model", req.Model)
	if err != nil {
		return nil, fmt.Errorf("patch Decisions model: %w", err)
	}
	return &httpclient.Request{
		Method:      http.MethodPost,
		URL:         t.url,
		Headers:     http.Header{"Content-Type": {"application/json"}, "Accept": {"application/json"}},
		Body:        body,
		Auth:        &httpclient.AuthConfig{Type: httpclient.AuthTypeAPIKey, HeaderKey: "x-goog-api-key", APIKey: t.keys.Get(ctx)},
		APIFormat:   llm.APIFormatGeminiDecisions.String(),
		RequestType: llm.RequestTypeGeminiDecisions.String(),
	}, nil
}

func (t *DecisionsOutbound) TransformResponse(ctx context.Context, resp *httpclient.Response) (*llm.Response, error) {
	if resp == nil {
		return nil, fmt.Errorf("%w: missing Decisions response", transformer.ErrInvalidResponse)
	}
	if resp.StatusCode >= http.StatusMultipleChoices {
		return nil, t.TransformError(ctx, &httpclient.Error{StatusCode: resp.StatusCode, Headers: resp.Headers, Body: resp.Body})
	}
	var wire struct {
		Model          string                     `json:"model"`
		Answers        map[string]json.RawMessage `json:"answers"`
		PromptFeedback struct {
			BlockReason string `json:"block_reason"`
		} `json:"prompt_feedback"`
		Usage *struct {
			Input  int64 `json:"total_input_tokens"`
			Output int64 `json:"total_output_tokens"`
			Total  int64 `json:"total_tokens"`
			Cached int64 `json:"total_cached_tokens"`
		} `json:"usage"`
	}
	if err := json.Unmarshal(resp.Body, &wire); err != nil || (wire.Answers == nil && wire.PromptFeedback.BlockReason == "") {
		return nil, fmt.Errorf("%w: expected a Gemini Decisions answers object", transformer.ErrInvalidResponse)
	}
	result := &llm.Response{
		Model:       wire.Model,
		APIFormat:   llm.APIFormatGeminiDecisions,
		RequestType: llm.RequestTypeGeminiDecisions,
		Decisions:   &llm.DecisionsResponse{Body: resp.Body, Model: wire.Model, GeminiAnswers: wire.Answers},
	}
	if wire.PromptFeedback.BlockReason != "" {
		reason := "content_filter"
		result.Choices = []llm.Choice{{FinishReason: &reason}}
	}
	if u := wire.Usage; u != nil {
		result.Usage = &llm.Usage{PromptTokens: u.Input, CompletionTokens: u.Output, TotalTokens: u.Total}
		if u.Total == 0 {
			result.Usage.TotalTokens = u.Input + u.Output
		}
		if u.Cached > 0 {
			result.Usage.PromptTokensDetails = &llm.PromptTokensDetails{CachedTokens: u.Cached}
		}
	}
	return result, nil
}

func (*DecisionsOutbound) TransformError(ctx context.Context, err *httpclient.Error) *llm.ResponseError {
	return (&OutboundTransformer{}).TransformError(ctx, err)
}

var errDecisionsStream = fmt.Errorf("%w: Decisions does not support streaming", transformer.ErrInvalidRequest)

func (DecisionsInbound) TransformStream(context.Context, streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	return nil, errDecisionsStream
}

func (DecisionsInbound) AggregateStreamChunks(context.Context, []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return nil, llm.ResponseMeta{}, errDecisionsStream
}

func (*DecisionsOutbound) TransformStream(context.Context, *httpclient.Request, streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return nil, errDecisionsStream
}

func (*DecisionsOutbound) AggregateStreamChunks(context.Context, *httpclient.Request, []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return nil, llm.ResponseMeta{}, errDecisionsStream
}
