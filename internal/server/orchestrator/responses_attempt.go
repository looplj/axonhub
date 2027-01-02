package orchestrator

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"

	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

type responsesContinuation struct {
	store          *responsesSessionStore
	original       []byte
	effective      []byte
	snapshotBody   []byte
	previous       string
	input          []json.RawMessage
	complete       bool
	retain         bool
	retentionBytes int
	lane           *shared.ResponsesLane
	firstOrigin    *shared.ResponsesOrigin
	owner          *shared.ResponsesRecord
	capture        *responsesCompletion
}

func newResponsesContinuation(store *responsesSessionStore, body []byte) *responsesContinuation {
	return &responsesContinuation{store: store, original: body, previous: gjson.GetBytes(body, "previous_response_id").String(), capture: &responsesCompletion{}}
}

type responsesWarmupAcceptedKey struct{}

// WithResponsesWarmupAccepted releases the adapter's cached warmup after local
// channel admission, before reserving space for its replacement transcript.
func WithResponsesWarmupAccepted(ctx context.Context, accept func()) context.Context {
	return context.WithValue(ctx, responsesWarmupAcceptedKey{}, accept)
}

type responsesAttemptTarget struct {
	origin     shared.ResponsesOrigin
	forwardsID bool
}

func prepareResponsesAttemptBody(ctx context.Context, p *PersistentOutboundTransformer, target responsesAttemptTarget) ([]byte, error) {
	return prepareResponsesAttemptBodyWithRequest(ctx, p, nil, target)
}

func prepareResponsesAttemptBodyWithRequest(ctx context.Context, p *PersistentOutboundTransformer, request *llm.Request, target responsesAttemptTarget) ([]byte, error) {
	c := p.state.ResponsesContinuation
	c.releaseCapture()
	c.capture = &responsesCompletion{}
	c.releaseRetention()
	c.snapshotBody = nil
	body := c.original
	var payload map[string]json.RawMessage
	if err := json.Unmarshal(body, &payload); err != nil {
		return nil, fmt.Errorf("parse Responses continuation: %w", err)
	}
	c.complete = c.previous == ""
	if c.previous != "" {
		if _, ok := shared.GetSessionScope(ctx); !ok {
			return nil, shared.ResponsesRecoveryError()
		}
		if err := c.loadOwner(ctx); err != nil {
			return nil, err
		}
		if c.owner != nil && c.owner.Snapshot != nil {
			size := rawResponseSessionValuesSize(c.owner.Snapshot.Input) + rawResponseSessionValuesSize(c.owner.Snapshot.Output) + len(payload["input"])
			if size > 128<<20 {
				return nil, shared.ResponsesRecoveryError()
			}
			items := make([]json.RawMessage, 0, len(c.owner.Snapshot.Input)+len(c.owner.Snapshot.Output)+1)
			items = append(items, c.owner.Snapshot.Input...)
			items = append(items, c.owner.Snapshot.Output...)
			items = append(items, responseSessionInputItems(payload["input"])...)
			encoded, err := json.Marshal(items)
			if err != nil {
				return nil, fmt.Errorf("encode complete Responses input: %w", err)
			}
			payload["input"] = encoded
			delete(payload, "previous_response_id")
			c.complete = true
			body, err = json.Marshal(payload)
			if err != nil {
				return nil, err
			}
		} else {
			switch {
			case c.owner != nil:
				if !originMatches(c.owner.Origin, target.origin) || !target.forwardsID {
					return nil, shared.ResponsesRecoveryError()
				}
			case shared.IsResponsesWebSocket(ctx), target.origin.Format != string(llm.APIFormatOpenAIResponse), !target.forwardsID:
				return nil, shared.ResponsesRecoveryError()
			default:
				if c.store != nil && c.store.known != nil {
					known, err := c.store.known(ctx, c.previous)
					if err != nil || known {
						return nil, shared.ResponsesRecoveryError()
					}
				}
				if c.firstOrigin != nil && !originMatches(*c.firstOrigin, target.origin) {
					return nil, shared.ResponsesRecoveryError()
				}
			}
		}
	}
	c.effective = body
	native := shared.IsResponsesWebSocket(ctx) && target.origin.Format == string(llm.APIFormatOpenAIResponseWebSocket)
	if c.complete && !native {
		encoded, err := json.Marshal(payload)
		if err != nil {
			return nil, err
		}
		c.snapshotBody = encoded
	}
	c.input = nil
	c.retain = c.complete && !native && len(payload["input"]) <= 64<<20
	return body, nil
}

func (c *responsesContinuation) loadOwner(ctx context.Context) error {
	if c.owner != nil {
		return nil
	}
	if lane := shared.GetResponsesLane(ctx); lane != nil {
		record := lane.Record()
		if record.ID == c.previous {
			c.owner = &record
		}
		return nil
	}
	if c.store == nil {
		return nil
	}
	record, err := c.store.lookupOrLoad(ctx, c.previous)
	if err != nil || record == nil {
		return err
	}
	c.owner = &shared.ResponsesRecord{ID: c.previous, Origin: record.origin}
	if record.complete {
		c.owner.Snapshot = &shared.ResponsesSnapshot{Input: record.input, Output: record.output}
	}
	return nil
}

// Responses native continuation without a replay snapshot is a hard routing
// constraint. Select the owner among already authorized, compatible channels
// before quota preferences and load balancing can discard it.
type responsesContinuationSelector struct {
	wrapped      CandidateSelector
	continuation *responsesContinuation
}

func (s *responsesContinuationSelector) Select(ctx context.Context, request *llm.Request) ([]*ChannelModelsCandidate, error) {
	candidates, err := s.wrapped.Select(ctx, request)
	if err != nil {
		return nil, err
	}
	c := s.continuation
	if c == nil || c.previous == "" {
		return candidates, nil
	}
	if err := c.loadOwner(ctx); err != nil {
		return err
	}
	if c.owner == nil || c.owner.Snapshot != nil {
		return candidates, nil
	}

	var selected *ChannelModelsCandidate
	for _, candidate := range candidates {
		if candidate == nil || candidate.Channel == nil || candidate.Channel.ID != c.owner.Origin.ChannelID {
			continue
		}
		for modelIndex, model := range candidate.Models {
			if model.ActualModel != c.owner.Origin.Model {
				continue
			}
			format := candidateAPIFormatForModel(ctx, candidate, modelIndex, request, request.Model)
			origin := shared.ResponsesOrigin{
				ChannelID: candidate.Channel.ID,
				Format:    format,
				Model:     model.ActualModel,
			}
			if !originMatches(c.owner.Origin, origin) {
				continue
			}
			if selected == nil || candidate.Priority < selected.Priority {
				copy := *candidate
				copy.Models = []biz.ChannelModelEntry{model}
				copy.APIFormat = format
				copy.modelAPIFormats = []string{format}
				selected = &copy
			}
			break
		}
	}
	if selected == nil {
		return nil, shared.ResponsesRecoveryError()
	}
	return []*ChannelModelsCandidate{selected}, nil
}

func (c *responsesContinuation) releaseRetention() {
	if c.lane != nil && c.retentionBytes > 0 {
		c.lane.Budget().Replace(c.retentionBytes, 0)
	}
	c.retentionBytes = 0
}

func originMatches(owner, target shared.ResponsesOrigin) bool {
	return owner.ChannelID == target.ChannelID && owner.Format == target.Format && owner.Model == target.Model &&
		(target.Endpoint == "" || owner.Endpoint == target.Endpoint) && (target.Auth == "" || owner.Auth == target.Auth)
}

func forwardsResponsesID(outbound transformer.Outbound) bool {
	if finalizer, ok := outbound.(transformer.TransportRequestFinalizer); ok {
		probe := finalizer.FinalizeTransportRequest(&httpclient.Request{Body: []byte(`{"previous_response_id":"probe"}`)})
		return probe != nil && gjson.GetBytes(probe.Body, "previous_response_id").String() == "probe"
	}
	return outbound.APIFormat() == llm.APIFormatOpenAIResponseWebSocket
}

func prepareResponsesAttempt(ctx context.Context, p *PersistentOutboundTransformer, request *llm.Request) (*llm.Request, error) {
	if p.state.ResponsesContinuation == nil {
		return request, nil
	}
	origin := shared.ResponsesOrigin{ChannelID: p.GetCurrentChannel().ID, Format: string(p.wrapped.APIFormat()), Model: request.Model}
	if p.state.CurrentCandidate.APIFormat != "" {
		origin.Format = p.state.CurrentCandidate.APIFormat
	}
	body, err := prepareResponsesAttemptBodyWithRequest(ctx, p, request, responsesAttemptTarget{origin: origin, forwardsID: forwardsResponsesID(p.wrapped)})
	if err != nil {
		return nil, err
	}
	if attempt := shared.GetResponsesAttempt(ctx); attempt != nil {
		attempt.SetOrigin(origin)
	}
	if !p.state.ResponsesContinuation.complete || p.state.ResponsesContinuation.previous == "" {
		return request, nil
	}
	parsed, err := responses.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Body: body})
	if err != nil {
		return nil, err
	}
	var expandedPayload map[string]json.RawMessage
	if err := json.Unmarshal(body, &expandedPayload); err != nil {
		return nil, err
	}
	var originalPayload map[string]json.RawMessage
	if err := json.Unmarshal(p.state.ResponsesContinuation.original, &originalPayload); err != nil {
		return nil, err
	}
	expandedItems := responseSessionInputItems(expandedPayload["input"])
	originalItems := responseSessionInputItems(originalPayload["input"])
	if len(expandedItems) < len(originalItems) {
		return nil, shared.ResponsesRecoveryError()
	}
	historyItems := expandedItems[:len(expandedItems)-len(originalItems)]
	var historyMessages []llm.Message
	if len(historyItems) > 0 {
		historyPayload := maps.Clone(expandedPayload)
		historyInput, err := json.Marshal(historyItems)
		if err != nil {
			return nil, err
		}
		historyPayload["input"] = historyInput
		delete(historyPayload, "instructions")
		historyBody, err := json.Marshal(historyPayload)
		if err != nil {
			return nil, err
		}
		historyRequest, err := responses.NewInboundTransformer().TransformRequest(ctx, &httpclient.Request{Body: historyBody})
		if err != nil {
			return nil, err
		}
		historyMessages = historyRequest.Messages
	}
	cloned := *request
	if llm.APIFormat(origin.Format) == llm.APIFormatOpenAIChatCompletion {
		cloned.Messages = chatContinuationMessages(historyMessages, request.Messages)
	} else {
		cloned.Messages = slices.Concat(historyMessages, request.Messages)
	}
	cloned.ProviderExtensions = parsed.ProviderExtensions
	return &cloned, nil
}

// The history and current input were decoded separately. A tool result in
// the current turn can therefore belong to an earlier assistant message.
// Move the processed message itself so prompt protection and other edits survive.
func chatContinuationMessages(history, current []llm.Message) []llm.Message {
	// Parallel calls share an insertion point after any already paired results.
	type callGroup struct{ last int }
	pending := make(map[string]*callGroup)
	for i := range history {
		msg := &history[i]
		if len(msg.ToolCalls) > 0 {
			group := &callGroup{last: i}
			for _, call := range msg.ToolCalls {
				if call.ID != "" {
					pending[call.ID] = group
				}
			}
		}
		if msg.Role == "tool" && msg.ToolCallID != nil {
			if group := pending[*msg.ToolCallID]; group != nil {
				group.last = i
				delete(pending, *msg.ToolCallID)
			}
		}
	}
	if len(pending) == 0 {
		return slices.Concat(history, current)
	}

	after := make(map[int][]int)
	moved := make([]bool, len(current))
	for i := range current {
		msg := &current[i]
		for _, call := range msg.ToolCalls {
			// A call in the current turn owns its own result even if an ID is reused.
			delete(pending, call.ID)
		}
		if msg.Role == "tool" && msg.ToolCallID != nil {
			if group := pending[*msg.ToolCallID]; group != nil {
				after[group.last] = append(after[group.last], i)
				moved[i] = true
				delete(pending, *msg.ToolCallID)
			}
		}
	}

	joined := make([]llm.Message, 0, len(history)+len(current))
	for i := range history {
		joined = append(joined, history[i])
		for _, j := range after[i] {
			joined = append(joined, current[j])
		}
	}
	for i := range current {
		if !moved[i] {
			joined = append(joined, current[i])
		}
	}
	return joined
}

func effectiveResponsesRequestBody(state *PersistenceState) []byte {
	if state.ResponsesContinuation != nil && state.ResponsesContinuation.effective != nil {
		return state.ResponsesContinuation.effective
	}
	if state.LlmRequest.RawRequest != nil && len(state.LlmRequest.RawRequest.Body) > 0 {
		return state.LlmRequest.RawRequest.Body
	}
	if state.RawRequest != nil && len(state.RawRequest.JSONBody) > 0 {
		return state.RawRequest.JSONBody
	}
	if state.RawRequest != nil {
		return state.RawRequest.Body
	}
	return nil
}

func verifyResponsesAttempt(p *PersistentOutboundTransformer) pipeline.Middleware {
	return pipeline.OnRawRequest("verify_responses_continuation", func(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
		c := p.state.ResponsesContinuation
		if c == nil {
			return request, nil
		}
		origin := shared.ResponsesOrigin{ChannelID: p.GetCurrentChannel().ID, Endpoint: request.URL, Format: request.APIFormat, Model: p.GetCurrentModelID(), Auth: responses.ContinuationAuthIdentity(request)}
		if model := gjson.GetBytes(request.Body, "model").String(); model != "" {
			origin.Model = model
		}
		if c.previous != "" && !c.complete {
			if gjson.GetBytes(request.Body, "previous_response_id").String() != c.previous || !forwardsResponsesID(p.wrapped) || (c.owner != nil && !originMatches(c.owner.Origin, origin)) || (c.firstOrigin != nil && !originMatches(*c.firstOrigin, origin)) {
				return nil, shared.ResponsesRecoveryError()
			}
		}
		if c.firstOrigin == nil {
			c.firstOrigin = &origin
		}
		if c.complete && !gjson.GetBytes(request.Body, "previous_response_id").Exists() && responses.IsResponsesFormat(llm.APIFormat(request.APIFormat)) {
			c.snapshotBody = request.Body
		}
		if attempt := shared.GetResponsesAttempt(ctx); attempt != nil {
			if c.owner != nil && originMatches(c.owner.Origin, origin) && gjson.GetBytes(request.Body, "previous_response_id").Exists() {
				origin.Generation = c.owner.Origin.Generation
			}
			attempt.SetOrigin(origin)
		}
		return request, nil
	})
}
