// 职责: 在 Gemini、System One 和 OpenAI 之间转换可无损表示的文本二元问题。
// 关联文件:
//
//	llm/transformer/decisionbridge/response.go
//	internal/server/orchestrator/select_endpoints.go
//	internal/server/orchestrator/outbound.go
//
// 注意事项: 仅跨协议时严格校验；原生请求保留提供商扩展，重试不能修改原始请求。
package decisionbridge

import (
	"encoding/json/v2"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer"
)

const (
	gemini    = llm.APIFormatGeminiDecisions
	systemOne = llm.APIFormatTypeSafeSystemOne
	openAI    = llm.APIFormatOpenAIDecisions
)

type predicate struct {
	Name         string `json:"name"`
	Type         string `json:"type"`
	Instructions string `json:"instructions"`
}

type noul struct {
	Type         string            `json:"type"`
	Instructions string            `json:"instructions"`
	Criteria     map[string]string `json:"criteria,omitempty"`
}

// Batch is scoped to one outbound attempt. Keep the original array order and
// names separately: OpenAI clients may send unnamed questions.
type Batch struct {
	source     llm.APIFormat
	input      string
	ids        []string
	predicates []predicate
	questions  map[string]noul
}

var questionID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func decisionFormat(f llm.APIFormat) bool {
	return f == gemini || f == systemOne || f == openAI
}

func CanConvert(req *llm.Request, target llm.APIFormat) bool {
	return parse(req, target) != nil
}

func parse(req *llm.Request, target llm.APIFormat) *Batch {
	if !decisionFormat(target) || req.APIFormat == target || !decisionFormat(req.APIFormat) || (req.Stream != nil && *req.Stream) {
		return nil
	}

	// Only cross protocols if every request field is understood. In particular
	// do not discard provider options, structured input or a mixed question.
	b := &Batch{source: req.APIFormat}
	strict := json.RejectUnknownMembers(true)
	switch req.APIFormat {
	case openAI:
		var wire struct {
			Model     string      `json:"model"`
			Stream    bool        `json:"stream"`
			Input     string      `json:"input"`
			Questions []predicate `json:"questions"`
		}
		if req.Decisions == nil || json.Unmarshal(req.Decisions.Body, &wire, strict) != nil || wire.Stream {
			return nil
		}
		b.input, b.predicates = wire.Input, wire.Questions
		b.questions = make(map[string]noul, len(wire.Questions))
		for i, q := range wire.Questions {
			id := q.Name
			if id == "" {
				id = "q" + strconv.Itoa(i)
			}
			if _, exists := b.questions[id]; exists || q.Type != "predicate" {
				return nil
			}
			b.ids = append(b.ids, id)
			b.questions[id] = noul{Type: "noul", Instructions: q.Instructions}
		}
	case gemini:
		var wire struct {
			Model     string          `json:"model"`
			Stream    bool            `json:"stream"`
			Input     string          `json:"input"`
			Questions map[string]noul `json:"questions"`
		}
		if req.Decisions == nil || json.Unmarshal(req.Decisions.Body, &wire, strict) != nil || wire.Stream {
			return nil
		}
		b.input, b.questions = wire.Input, wire.Questions
	case systemOne:
		// The native decoder ignores unknown fields. Check the original shape,
		// but send the current values so middleware edits survive translation.
		var wire struct {
			Model     string          `json:"model"`
			Stream    bool            `json:"stream"`
			State     string          `json:"state"`
			Questions map[string]noul `json:"questions"`
		}
		if req.SystemOne == nil || req.RawRequest == nil || json.Unmarshal(req.RawRequest.Body, &wire, strict) != nil || wire.Stream {
			return nil
		}
		b.input, _ = req.SystemOne.State.(string)
		current, err := json.Marshal(req.SystemOne.Questions)
		if err != nil || json.Unmarshal(current, &b.questions, strict) != nil {
			return nil
		}
	}

	if b.input == "" || len(b.questions) == 0 || len(b.questions) > 1000 ||
		((target == openAI || b.source == openAI) && len(b.questions) > 400) {
		return nil
	}
	if b.source != openAI {
		b.ids = slices.Sorted(maps.Keys(b.questions))
	}
	for _, id := range b.ids {
		q := b.questions[id]
		if !questionID.MatchString(id) || q.Type != "noul" || q.Instructions == "" {
			return nil
		}
		if q.Criteria != nil {
			if target == openAI || len(q.Criteria) != 2 {
				return nil
			}
			from, to := "", "_description"
			if b.source == gemini {
				from, to = to, from
			}
			yes, no := q.Criteria["true"+from], q.Criteria["false"+from]
			if yes == "" || no == "" {
				return nil
			}
			q.Criteria = map[string]string{"true" + to: yes, "false" + to: no}
			b.questions[id] = q
		}
	}
	return b
}

// Convert returns the native request unchanged when no bridge is involved.
func Convert(req *llm.Request, target llm.APIFormat) (*llm.Request, *Batch, error) {
	if req.APIFormat == target || !decisionFormat(req.APIFormat) {
		return req, nil, nil
	}
	b := parse(req, target)
	if b == nil {
		return nil, nil, fmt.Errorf("%w: cannot translate %s to %s", transformer.ErrUnsupportedConversion, req.APIFormat, target)
	}
	out := *req
	out.APIFormat, out.SystemOne, out.Decisions = target, nil, nil
	if target == systemOne {
		out.RequestType = llm.RequestTypeSystemOne
		questions := make(map[string]llm.SystemOneQuestion, len(b.ids))
		for id, q := range b.questions {
			item := llm.SystemOneQuestion{Type: q.Type, Instructions: q.Instructions}
			if q.Criteria != nil {
				item.Criteria = q.Criteria
			}
			questions[id] = item
		}
		out.SystemOne = &llm.SystemOneRequest{State: b.input, Questions: questions}
	} else {
		out.RequestType = llm.RequestTypeGeminiDecisions
		var questions any = b.questions
		if target == openAI {
			out.RequestType = llm.RequestTypeDecisions
			items := make([]predicate, 0, len(b.ids))
			for _, id := range b.ids {
				items = append(items, predicate{Name: id, Type: "predicate", Instructions: b.questions[id].Instructions})
			}
			questions = items
		}
		body, err := json.Marshal(map[string]any{"model": req.Model, "input": b.input, "questions": questions})
		if err != nil {
			return nil, nil, err
		}
		out.Decisions = &llm.DecisionsRequest{Body: body, Model: req.Model}
	}
	return &out, b, nil
}
