// 职责: 按原问题标识和顺序恢复二元决策响应，保留上游用量。
// 关联文件:
//
//	llm/transformer/decisionbridge/request.go
//	internal/server/orchestrator/outbound.go
//
// 注意事项: 缺失、拒答和非法概率不得转换成数值零。
package decisionbridge

import (
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"maps"
	"math"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer"
)

type predicateAnswer struct {
	Name        *string  `json:"name"`
	Type        string   `json:"type"`
	Probability *float64 `json:"probability"`
}

var invalidAnswers = fmt.Errorf("%w: expected one binary probability per decision question", transformer.ErrInvalidResponse)

func (b *Batch) answers(resp *llm.Response) (map[string]llm.SystemOneAnswer, error) {
	answers := make(map[string]llm.SystemOneAnswer, len(b.ids))
	switch {
	case resp.SystemOne != nil:
		maps.Copy(answers, resp.SystemOne.Answers)
	case resp.Decisions != nil && resp.APIFormat == gemini:
		for id, raw := range resp.Decisions.GeminiAnswers {
			var a llm.SystemOneAnswer
			if json.Unmarshal(raw, &a) != nil {
				return nil, invalidAnswers
			}
			answers[id] = a
		}
	case resp.Decisions != nil && resp.APIFormat == openAI:
		for _, raw := range resp.Decisions.Answers {
			var a predicateAnswer
			if json.Unmarshal(raw, &a) != nil || a.Type != "predicate" || a.Name == nil {
				return nil, invalidAnswers
			}
			if _, duplicate := answers[*a.Name]; duplicate {
				return nil, invalidAnswers
			}
			answers[*a.Name] = llm.SystemOneAnswer{Noul: a.Probability}
		}
	default:
		return nil, invalidAnswers
	}
	if len(answers) != len(b.ids) {
		return nil, invalidAnswers
	}
	for _, id := range b.ids {
		a := answers[id]
		if (a.Type != "" && a.Type != "noul") || a.Noul == nil || *a.Noul < 0 || *a.Noul > 1 || math.IsNaN(*a.Noul) {
			return nil, invalidAnswers
		}
		confidence := math.Max(*a.Noul, 1-*a.Noul)
		answers[id] = llm.SystemOneAnswer{Type: "noul", Noul: a.Noul, Confidence: &confidence}
	}
	return answers, nil
}

// Response runs after provider-specific parsing (including System One envelopes).
func (b *Batch) Response(resp *llm.Response, raw []byte) (*llm.Response, error) {
	if resp == nil || !jsontext.Value(raw).IsValid() {
		return nil, invalidAnswers
	}
	answers, err := b.answers(resp)
	if err != nil {
		return nil, err
	}
	out := *resp
	out.APIFormat, out.SystemOne, out.Decisions = b.source, nil, nil
	u := resp.Usage
	// Native OpenAI Decisions records input tokens only. A translated response
	// also needs the provider's output and total counts, if reported.
	if resp.APIFormat == openAI && u != nil {
		var wire struct {
			Usage struct {
				Output int64 `json:"output_tokens"`
				Total  int64 `json:"total_tokens"`
			} `json:"usage"`
		}
		if err := json.Unmarshal(raw, &wire); err != nil {
			return nil, invalidAnswers
		}
		usage := *u
		usage.CompletionTokens = wire.Usage.Output
		usage.TotalTokens = wire.Usage.Total
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
		}
		out.Usage = &usage
		u = &usage
	}
	if b.source == systemOne {
		out.RequestType = llm.RequestTypeSystemOne
		out.SystemOne = &llm.SystemOneResponse{Answers: answers}
		return &out, nil
	}
	d := &llm.DecisionsResponse{Model: resp.Model}
	out.Decisions = d
	wire := map[string]any{"model": resp.Model}
	if b.source == openAI {
		out.RequestType = llm.RequestTypeDecisions
		for i, id := range b.ids {
			var name *string
			if b.predicates[i].Name != "" {
				name = &b.predicates[i].Name
			}
			item, err := json.Marshal(predicateAnswer{Name: name, Type: "predicate", Probability: answers[id].Noul})
			if err != nil {
				return nil, err
			}
			d.Answers = append(d.Answers, item)
		}
		wire["answers"] = d.Answers
		if u != nil {
			d.Usage = &llm.DecisionsUsage{InputTokens: u.PromptTokens}
			wire["usage"] = map[string]int64{"input_tokens": u.PromptTokens, "output_tokens": u.CompletionTokens, "total_tokens": u.TotalTokens}
		}
	} else {
		out.RequestType = llm.RequestTypeGeminiDecisions
		d.GeminiAnswers = make(map[string]json.RawMessage, len(answers))
		for id, a := range answers {
			item, err := json.Marshal(a)
			if err != nil {
				return nil, err
			}
			d.GeminiAnswers[id] = item
		}
		wire["answers"] = d.GeminiAnswers
		if u != nil {
			total := u.TotalTokens
			if total == 0 {
				total = u.PromptTokens + u.CompletionTokens
			}
			wire["usage"] = map[string]int64{"total_input_tokens": u.PromptTokens, "total_output_tokens": u.CompletionTokens, "total_tokens": total}
		}
	}
	d.Body, err = json.Marshal(wire)
	if err != nil {
		return nil, err
	}
	return &out, nil
}
