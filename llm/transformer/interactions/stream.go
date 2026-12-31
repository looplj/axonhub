// 职责: 转换 Interactions SSE 事件及聚合流中的步骤。
// 关联文件:
//
//	llm/transformer/interactions/model.go
//	llm/transformer/interactions/inbound.go
package interactions

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

type event struct {
	Type        string          `json:"event_type"`
	Index       int             `json:"index"`
	Step        *step           `json:"step,omitempty"`
	Delta       json.RawMessage `json:"delta,omitempty"`
	Interaction *interaction    `json:"interaction,omitempty"`
	Error       json.RawMessage `json:"error,omitempty"`
}
type accumulator struct {
	i           interaction
	steps       map[int]*step
	toolIndices map[int]int
	done        bool
}

func (a *accumulator) apply(h *httpclient.StreamEvent) (*llm.Response, error) {
	if string(h.Data) == "[DONE]" {
		if !a.done {
			return nil, llm.ErrStreamIncomplete
		}
		return llm.DoneResponse, nil
	}
	var ev event
	if e := json.Unmarshal(h.Data, &ev); e != nil {
		return nil, e
	}
	if ev.Type == "" {
		ev.Type = h.Type
	}
	if a.steps == nil {
		a.steps = map[int]*step{}
	}
	switch ev.Type {
	case "error":
		return nil, fmt.Errorf("interactions stream error: %s", h.Data)
	case "interaction.created":
		if ev.Interaction != nil {
			a.i = *ev.Interaction
		}
		return &llm.Response{ID: a.i.ID, Model: a.i.Model, Object: "chat.completion.chunk", Choices: []llm.Choice{{Delta: &llm.Message{Role: "assistant"}}}}, nil
	case "step.start":
		if ev.Step == nil {
			return nil, fmt.Errorf("step.start missing step")
		}
		s := *ev.Step
		a.steps[ev.Index] = &s
		if s.Type == "function_call" {
			if string(s.Arguments) == "null" {
				s.Arguments = nil
			}
			if a.toolIndices == nil {
				a.toolIndices = make(map[int]int)
			}
			a.toolIndices[ev.Index] = len(a.toolIndices)
			return chunk(a.i, llm.Message{ToolCalls: []llm.ToolCall{functionCall(s, a.toolIndices[ev.Index])}}), nil
		}
	case "step.delta":
		s := a.steps[ev.Index]
		if s == nil {
			return nil, fmt.Errorf("delta for unknown step %d", ev.Index)
		}
		var d struct {
			Type             string   `json:"type"`
			Text             string   `json:"text"`
			Arguments        string   `json:"arguments"`
			PartialArguments string   `json:"partial_arguments"`
			Signature        string   `json:"signature"`
			Content          *content `json:"content"`
		}
		if e := json.Unmarshal(ev.Delta, &d); e != nil {
			return nil, e
		}
		switch d.Type {
		case "text":
			s.Content = append(s.Content, content{Type: "text", Text: d.Text})
			return chunk(a.i, llm.Message{Content: llm.MessageContent{Content: lo.ToPtr(d.Text)}}), nil
		case "arguments_delta":
			if s.Type != "function_call" {
				return nil, fmt.Errorf("argument fragment for non-function step %d", ev.Index)
			}
			if d.Arguments == "" {
				d.Arguments = d.PartialArguments
			}
			s.Arguments = append(s.Arguments, []byte(d.Arguments)...)
			return chunk(a.i, llm.Message{ToolCalls: []llm.ToolCall{{Index: a.toolIndices[ev.Index], Function: llm.FunctionCall{Arguments: d.Arguments}}}}), nil
		case "thought_summary":
			if d.Content != nil {
				s.Summary = append(s.Summary, *d.Content)
				return chunk(a.i, llm.Message{ReasoningContent: lo.ToPtr(d.Content.Text)}), nil
			}
		case "thought_signature", "signature":
			s.Signature += d.Signature
			if s.Type == "function_call" {
				return chunk(a.i, llm.Message{ToolCalls: []llm.ToolCall{functionCall(step{Signature: d.Signature}, a.toolIndices[ev.Index])}}), nil
			}
			return chunk(a.i, llm.Message{ReasoningSignature: lo.ToPtr(d.Signature)}), nil
		case "image", "video", "audio":
			var c content
			if e := json.Unmarshal(ev.Delta, &c); e != nil {
				return nil, e
			}
			s.Content = append(s.Content, c)
			mc, e := messageContent([]content{c})
			if e != nil {
				return nil, e
			}
			return chunk(a.i, llm.Message{Content: mc}), nil
		default:
			return nil, fmt.Errorf("unsupported interactions delta %q", d.Type)
		}
	case "interaction.completed":
		if ev.Interaction == nil {
			return nil, fmt.Errorf("interaction.completed missing interaction")
		}
		if ev.Interaction.ID != "" {
			a.i.ID = ev.Interaction.ID
		}
		a.i.Usage = ev.Interaction.Usage
		a.i.Status = ev.Interaction.Status
		if len(ev.Interaction.Steps) > 0 {
			a.i.Steps = ev.Interaction.Steps
		}
		r, e := unified(a.i, nil)
		if e != nil {
			return nil, e
		}
		a.done = true
		r.Object = "chat.completion.chunk"
		finish := *r.Choices[0].FinishReason
		for _, s := range a.steps {
			if s.Type == "function_call" {
				finish = "tool_calls"
			}
		}
		r.Choices = []llm.Choice{{Delta: &llm.Message{}, FinishReason: &finish}}
		return r, nil
	case "step.stop", "interaction.status_update":
	default:
		return nil, fmt.Errorf("unsupported interactions event %q", ev.Type)
	}
	return nil, nil
}
func chunk(i interaction, m llm.Message) *llm.Response {
	return &llm.Response{ID: i.ID, Model: i.Model, Object: "chat.completion.chunk", Choices: []llm.Choice{{Delta: &m}}}
}
func (a *accumulator) complete() interaction {
	if len(a.i.Steps) == 0 {
		for _, n := range slices.Sorted(maps.Keys(a.steps)) {
			a.i.Steps = append(a.i.Steps, *a.steps[n])
		}
	}
	return a.i
}

type outboundStream struct {
	source   streams.Stream[*httpclient.StreamEvent]
	a        accumulator
	current  *llm.Response
	err      error
	sentDone bool
}

func (s *outboundStream) Next() bool {
	for s.err == nil && s.source.Next() {
		s.current, s.err = s.a.apply(s.source.Current())
		if s.err != nil {
			return false
		}
		if s.current != nil {
			s.sentDone = s.current == llm.DoneResponse
			return true
		}
	}
	if s.err == nil {
		s.err = s.source.Err()
		if s.err == nil && !s.a.done {
			s.err = llm.ErrStreamIncomplete
		}
		if s.err == nil && s.a.done && !s.sentDone {
			s.sentDone = true
			s.current = llm.DoneResponse
			return true
		}
	}
	return false
}
func (s *outboundStream) Current() *llm.Response { return s.current }
func (s *outboundStream) Err() error             { return s.err }
func (s *outboundStream) Close() error           { return s.source.Close() }
func (t *OutboundTransformer) TransformStream(ctx context.Context, req *httpclient.Request, s streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	return &outboundStream{source: s}, nil
}
func (t *OutboundTransformer) AggregateStreamChunks(ctx context.Context, req *httpclient.Request, cs []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	var a accumulator
	for _, c := range cs {
		if _, e := a.apply(c); e != nil {
			return nil, llm.ResponseMeta{}, e
		}
	}
	if !a.done {
		return nil, llm.ResponseMeta{}, llm.ErrStreamIncomplete
	}
	i := a.complete()
	r, e := unified(i, req)
	if e != nil {
		return nil, llm.ResponseMeta{}, e
	}
	body, err := json.Marshal(i)
	return body, llm.ResponseMeta{ID: i.ID, Usage: r.Usage, Completed: err == nil}, err
}

type inboundStream struct {
	source      streams.Stream[*llm.Response]
	queue       []*httpclient.StreamEvent
	current     *httpclient.StreamEvent
	err         error
	started     bool
	index       int
	id          string
	model       string
	usage       *usage
	finished    bool
	terminal    bool
	toolSteps   map[int]int
	textStep    *int
	thoughtStep *int
	toolCall    bool
	status      string
}

func sse(e event) *httpclient.StreamEvent {
	return &httpclient.StreamEvent{Type: e.Type, Data: encoded(e)}
}
func (s *inboundStream) Next() bool {
	for len(s.queue) == 0 && s.err == nil {
		if !s.source.Next() {
			s.err = s.source.Err()
			if s.err == nil && s.finished && !s.terminal {
				s.finish()
				break
			}
			if s.err == nil && !s.finished {
				s.err = llm.ErrStreamIncomplete
			}
			return false
		}
		r := s.source.Current()
		if r == nil {
			continue
		}
		if r.Error != nil {
			s.err = r.Error
			return false
		}
		if r.Object == "[DONE]" {
			if !s.terminal {
				s.finish()
			}
			s.queue = append(s.queue, &httpclient.StreamEvent{Type: "done", Data: []byte("[DONE]")})
			break
		}
		if r.ID != "" {
			s.id = r.ID
		}
		if r.Model != "" {
			s.model = r.Model
		}
		if r.Usage != nil {
			s.usage = wireUsage(r.Usage)
		}
		if !s.started {
			s.started = true
			s.queue = append(s.queue, sse(event{Type: "interaction.created", Interaction: &interaction{ID: r.ID, Model: r.Model, Object: "interaction", Status: "in_progress"}}))
		}
		for _, c := range r.Choices {
			m := c.Delta
			if m == nil {
				m = c.Message
			}
			if m != nil {
				if m.Content.Content != nil {
					if s.textStep == nil {
						s.textStep = lo.ToPtr(s.start(step{Type: "model_output"}))
					}
					s.delta(*s.textStep, map[string]any{"type": "text", "text": *m.Content.Content})
				}
				if m.ReasoningContent != nil || m.ReasoningSignature != nil {
					if s.thoughtStep == nil {
						s.thoughtStep = lo.ToPtr(s.start(step{Type: "thought"}))
					}
					if m.ReasoningContent != nil {
						s.delta(*s.thoughtStep, map[string]any{"type": "thought_summary", "content": content{Type: "text", Text: *m.ReasoningContent}})
					}
					if m.ReasoningSignature != nil {
						s.delta(*s.thoughtStep, map[string]any{"type": "thought_signature", "signature": *m.ReasoningSignature})
					}
				}
				for _, tc := range m.ToolCalls {
					if s.toolSteps == nil {
						s.toolSteps = map[int]int{}
					}
					idx, ok := s.toolSteps[tc.Index]
					if !ok {
						idx = s.start(step{Type: "function_call", ID: tc.ID, Name: tc.Function.Name, Signature: toolSignature(tc)})
						s.toolSteps[tc.Index] = idx
					} else if signature := toolSignature(tc); signature != "" {
						s.delta(idx, map[string]string{"type": "thought_signature", "signature": signature})
					}
					s.toolCall = true
					if tc.Function.Arguments != "" {
						s.delta(idx, map[string]any{"type": "arguments_delta", "arguments": tc.Function.Arguments})
					}
				}
				if len(m.Content.MultipleContent) > 0 {
					cs, e := contents(llm.MessageContent{MultipleContent: m.Content.MultipleContent})
					if e != nil {
						s.err = e
						return false
					}
					idx := s.start(step{Type: "model_output"})
					for _, c := range cs {
						s.delta(idx, c)
					}
				}
			}
			if c.FinishReason != nil {
				s.status = finishStatus(*c.FinishReason)
				// Usage may arrive in a following chunk; emit the terminal event at DONE or EOF.
				s.finished = true
			}
		}
	}
	if len(s.queue) == 0 {
		return false
	}
	s.current = s.queue[0]
	s.queue = s.queue[1:]
	return true
}
func (s *inboundStream) finish() {
	if s.terminal {
		return
	}
	s.terminal = true
	s.finished = true
	for n := 0; n < s.index; n++ {
		s.queue = append(s.queue, sse(event{Type: "step.stop", Index: n}))
	}
	status := "completed"
	if s.toolCall {
		status = "requires_action"
	}
	if s.status != "" {
		status = s.status
	}
	s.queue = append(s.queue, sse(event{Type: "interaction.completed", Interaction: &interaction{ID: s.id, Model: s.model, Object: "interaction", Status: status, Usage: s.usage}}))
}
func (s *inboundStream) start(st step) int {
	n := s.index
	s.index++
	s.queue = append(s.queue, sse(event{Type: "step.start", Index: n, Step: &st}))
	return n
}
func (s *inboundStream) delta(n int, d any) {
	s.queue = append(s.queue, sse(event{Type: "step.delta", Index: n, Delta: encoded(d)}))
}
func (s *inboundStream) Current() *httpclient.StreamEvent { return s.current }
func (s *inboundStream) Err() error                       { return s.err }
func (s *inboundStream) Close() error                     { return s.source.Close() }
func (t *InboundTransformer) TransformStream(ctx context.Context, s streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	return &inboundStream{source: s}, nil
}
func (t *InboundTransformer) AggregateStreamChunks(ctx context.Context, cs []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	return (&OutboundTransformer{}).AggregateStreamChunks(ctx, nil, cs)
}
