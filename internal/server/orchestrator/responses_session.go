package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/requestmedia"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

const (
	responsesSessionTTL         = 2 * time.Hour
	responsesSessionMaxRecords  = 2048
	responsesSessionMaxBytes    = 64 << 20
	responsesSessionMaxResponse = 16 << 20
)

type responsesSessionStore struct {
	mu         sync.Mutex
	byResponse map[responsesSessionKey]*responsesSessionRecord
	totalBytes int
	load       responsesSessionLoadFunc
	known      func(context.Context, string) (bool, error)
}

type responsesSessionLoadFunc func(ctx context.Context, responseID string) (requestBody, responseBody []byte, found bool, err error)

type responsesSessionKey struct {
	scope      string
	responseID string
}

type responsesSessionRecord struct {
	input     []json.RawMessage
	output    []json.RawMessage
	sessionID string
	// promptCacheSessionID is the prompt_cache_key identity sent upstream on
	// this turn, restored for continuations that omit the key.
	promptCacheSessionID string
	updatedAt            time.Time
	size                 int
	complete             bool
	origin               shared.ResponsesOrigin
}

func newResponsesSessionStore(loaders ...responsesSessionLoadFunc) *responsesSessionStore {
	store := new(responsesSessionStore)
	store.byResponse = make(map[responsesSessionKey]*responsesSessionRecord)
	if len(loaders) > 0 {
		store.load = loaders[0]
	}
	return store
}

func (s *responsesSessionStore) prepare(ctx context.Context, body []byte) ([]byte, string) {
	sessionID, _ := shared.GetSessionID(ctx)
	var current map[string]json.RawMessage
	if json.Unmarshal(body, &current) != nil || current == nil {
		return body, responseSessionID(sessionID)
	}

	normalizedInput, inputChanged := normalizeResponseSessionInput(current["input"])
	if inputChanged {
		current["input"] = normalizedInput
	}

	previousID := responseSessionString(current["previous_response_id"])
	if previousID == "" {
		return encodePreparedResponsesBody(body, current, inputChanged), responseSessionID(sessionID)
	}

	record, err := s.lookupOrLoad(ctx, previousID)
	if err != nil {
		return nil, responseSessionID(sessionID)
	}
	if record == nil || !record.complete {
		return encodePreparedResponsesBody(body, current, inputChanged), responseSessionID(sessionID)
	}
	if record.sessionID != "" {
		sessionID = record.sessionID
	}
	sessionID = responseSessionID(sessionID)

	merged := cloneResponseSessionPayload(current)

	baseItems, _ := normalizeResponseSessionItems(record.input)
	normalizedOutput, _ := normalizeResponseSessionItems(record.output)
	baseItems = append(baseItems, normalizedOutput...)
	baseItems = append(baseItems, responseSessionInputItems(current["input"])...)
	if len(baseItems) > 0 {
		encoded, err := json.Marshal(baseItems)
		if err != nil {
			return body, sessionID
		}
		merged["input"] = encoded
	} else {
		delete(merged, "input")
	}
	delete(merged, "previous_response_id")

	encoded, err := json.Marshal(merged)
	if err != nil {
		return body, sessionID
	}

	return encoded, sessionID
}

func (s *responsesSessionStore) lookupOrLoad(ctx context.Context, responseID string) (*responsesSessionRecord, error) {
	if scope, ok := shared.GetSessionScope(ctx); !ok || strings.TrimSpace(scope) == "" {
		return nil, nil
	}
	if record := s.lookup(ctx, responseID); record != nil || s.load == nil {
		return record, nil
	}

	requestBody, responseBody, found, err := s.load(ctx, responseID)
	if err != nil {
		log.Warn(ctx, "Failed to restore persisted Responses session", log.Cause(err))
		return nil, nil
	}
	if !found {
		return nil, nil
	}
	if requestmedia.HasDiscarded(requestBody) {
		return nil, shared.ResponsesRecoveryError()
	}

	s.record(ctx, requestBody, responseBody)
	return s.lookup(ctx, responseID), nil
}

func encodePreparedResponsesBody(original []byte, payload map[string]json.RawMessage, changed bool) []byte {
	if !changed {
		return original
	}

	encoded, err := json.Marshal(payload)
	if err != nil {
		return original
	}
	return encoded
}

func (s *responsesSessionStore) record(ctx context.Context, requestBody, responseBody []byte) {
	if len(responseBody) == 0 || !json.Valid(responseBody) || gjson.GetBytes(responseBody, "status").String() != "completed" {
		return
	}

	var requestPayload map[string]json.RawMessage
	if json.Unmarshal(requestBody, &requestPayload) != nil || requestPayload == nil {
		return
	}

	var response struct {
		ID     string            `json:"id"`
		Status string            `json:"status"`
		Output []json.RawMessage `json:"output"`
	}
	response.ID = gjson.GetBytes(responseBody, "id").String()
	if response.ID == "" {
		return
	}
	// Both spellings have appeared in Responses-compatible implementations.
	//nolint:misspell
	if response.Status == "failed" || response.Status == "cancelled" || response.Status == "canceled" {
		return
	}

	complete := responseSessionString(requestPayload["previous_response_id"]) == "" && len(responseBody) <= responsesSessionMaxResponse && len(requestPayload["input"]) <= responsesSessionMaxResponse+2
	var input, output []json.RawMessage
	size := 0
	if complete {
		if json.Unmarshal(responseBody, &response) != nil {
			return
		}
		input = responseSessionInputItems(requestPayload["input"])
		output = response.Output
		size = rawResponseSessionValuesSize(input) + rawResponseSessionValuesSize(output)
		if size > responsesSessionMaxResponse {
			input, output, size, complete = nil, nil, 0, false
		}
	}
	origin := shared.ResponsesOrigin{}
	if attempt := shared.GetResponsesAttempt(ctx); attempt != nil {
		origin = attempt.Origin()
	}

	now := time.Now()
	scope, ok := shared.GetSessionScope(ctx)
	if !ok || strings.TrimSpace(scope) == "" {
		return
	}
	sessionID, _ := shared.GetSessionID(ctx)
	promptCacheSessionID, _ := shared.GetPromptCacheSessionID(ctx)
	key := responsesSessionKey{scope: scope, responseID: response.ID}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked(now)
	if previous := s.byResponse[key]; previous != nil {
		s.totalBytes -= previous.size
	}
	s.byResponse[key] = &responsesSessionRecord{
		input:                cloneResponseSessionValues(input),
		output:               output,
		sessionID:            sessionID,
		promptCacheSessionID: promptCacheSessionID,
		updatedAt:            now,
		size:                 size,
		complete:             complete,
		origin:               origin,
	}
	s.totalBytes += size
	for s.totalBytes > responsesSessionMaxBytes {
		var oldest *responsesSessionRecord
		for _, record := range s.byResponse {
			if record.size > 0 && (oldest == nil || record.updatedAt.Before(oldest.updatedAt)) {
				oldest = record
			}
		}
		if oldest == nil {
			break
		}
		s.totalBytes -= oldest.size
		oldest.input, oldest.output, oldest.size, oldest.complete = nil, nil, 0, false
	}
	for len(s.byResponse) > responsesSessionMaxRecords {
		if !s.evictOldestLocked() {
			s.totalBytes = 0
			break
		}
	}
}

func (s *responsesSessionStore) lookup(ctx context.Context, responseID string) *responsesSessionRecord {
	now := time.Now()
	scope, ok := shared.GetSessionScope(ctx)
	if !ok || strings.TrimSpace(scope) == "" {
		return nil
	}
	key := responsesSessionKey{scope: scope, responseID: responseID}

	s.mu.Lock()
	defer s.mu.Unlock()
	s.evictExpiredLocked(now)
	record := s.byResponse[key]
	if record == nil {
		return nil
	}

	return &responsesSessionRecord{
		input:                cloneResponseSessionValues(record.input),
		output:               cloneResponseSessionValues(record.output),
		sessionID:            record.sessionID,
		promptCacheSessionID: record.promptCacheSessionID,
		updatedAt:            record.updatedAt,
		size:                 record.size,
		complete:             record.complete,
		origin:               record.origin,
	}
}

func (s *responsesSessionStore) evictExpiredLocked(now time.Time) {
	for key, record := range s.byResponse {
		if record == nil || now.Sub(record.updatedAt) > responsesSessionTTL {
			if record != nil {
				s.totalBytes -= record.size
			}
			delete(s.byResponse, key)
		}
	}
}

func (s *responsesSessionStore) evictOldestLocked() bool {
	var oldestKey responsesSessionKey
	var oldest time.Time
	found := false
	for key, record := range s.byResponse {
		if record == nil {
			oldestKey = key
			found = true
			break
		}
		if !found || record.updatedAt.Before(oldest) {
			oldestKey = key
			oldest = record.updatedAt
			found = true
		}
	}
	if !found {
		return false
	}
	if record := s.byResponse[oldestKey]; record != nil {
		s.totalBytes -= record.size
	}
	delete(s.byResponse, oldestKey)
	return true
}

func (s *responsesSessionStore) wrapStream(
	ctx context.Context,
	requestBody []byte,
	stream streams.Stream[*httpclient.StreamEvent],
) streams.Stream[*httpclient.StreamEvent] {
	responseHeaders := httpclient.GetResponseHeaders(stream)
	wrapped := new(responsesSessionStream)
	wrapped.ctx = ctx
	wrapped.store = s
	wrapped.requestBody = append([]byte(nil), requestBody...)
	wrapped.inner = stream

	return httpclient.WithResponseHeaders(wrapped, responseHeaders)
}

type responsesSessionStream struct {
	ctx         context.Context
	store       *responsesSessionStore
	requestBody []byte
	inner       streams.Stream[*httpclient.StreamEvent]
	current     *httpclient.StreamEvent
	chunks      []*httpclient.StreamEvent
	chunksBytes int
	terminal    bool
	recorded    bool
	overflow    bool
}

func (s *responsesSessionStream) AcknowledgeDelivery() {
	if observer, ok := s.inner.(streams.DeliveryAcknowledger); ok {
		observer.AcknowledgeDelivery()
	}
}

func (s *responsesSessionStream) DeliveryAcknowledged() bool {
	observer, ok := s.inner.(streams.DeliveryAcknowledger)
	return ok && observer.DeliveryAcknowledged()
}

func (s *responsesSessionStream) WaitForFinalization() {
	if waiter, ok := s.inner.(streams.FinalizationWaiter); ok {
		waiter.WaitForFinalization()
	}
}

func (s *responsesSessionStream) Deliver(ctx context.Context, write func() (bool, error)) error {
	boundary, ok := s.inner.(streams.DeliveryBoundary)
	if ok {
		return boundary.Deliver(ctx, write)
	}
	terminal, err := write()
	if err == nil && terminal {
		s.AcknowledgeDelivery()
	}
	return err
}

func (s *responsesSessionStream) ExpectedStreamChoices() int {
	choices, ok := s.inner.(interface{ ExpectedStreamChoices() int })
	if !ok {
		return 0
	}
	return choices.ExpectedStreamChoices()
}

func (s *responsesSessionStream) Next() bool {
	if !s.inner.Next() {
		s.current = nil
		return false
	}

	s.current = s.inner.Current()
	if s.current != nil {
		if !s.overflow {
			s.chunksBytes += len(s.current.Type) + len(s.current.LastEventID) + len(s.current.Data)
			if s.chunksBytes > responsesSessionMaxResponse {
				s.chunks = nil
				s.overflow = true
			} else {
				s.chunks = append(s.chunks, &httpclient.StreamEvent{
					Type:        s.current.Type,
					LastEventID: s.current.LastEventID,
					Data:        append([]byte(nil), s.current.Data...),
					Size:        s.current.Size,
				})
			}
		}
		if IsTerminalStreamEvent(s.current) {
			s.terminal = true
			s.recordCompleted()
		}
	}

	return true
}

func (s *responsesSessionStream) Current() *httpclient.StreamEvent { return s.current }

func (s *responsesSessionStream) Err() error { return s.inner.Err() }

func (s *responsesSessionStream) Close() error {
	s.recordCompleted()

	return s.inner.Close()
}

func (s *responsesSessionStream) recordCompleted() {
	if s.recorded || s.overflow || !s.terminal {
		return
	}

	body, _, err := responses.AggregateStreamChunks(s.ctx, s.chunks)
	if err != nil {
		return
	}

	s.store.record(s.ctx, s.requestBody, body)
	s.recorded = true
}

func cloneResponseSessionPayload(payload map[string]json.RawMessage) map[string]json.RawMessage {
	cloned := make(map[string]json.RawMessage, len(payload))
	for key, value := range payload {
		cloned[key] = cloneResponseSessionValue(value)
	}
	return cloned
}

func cloneResponseSessionValue(value json.RawMessage) json.RawMessage {
	return append(json.RawMessage(nil), value...)
}

func cloneResponseSessionValues(values []json.RawMessage) []json.RawMessage {
	cloned := make([]json.RawMessage, 0, len(values))
	for _, value := range values {
		cloned = append(cloned, cloneResponseSessionValue(value))
	}
	return cloned
}

func rawResponseSessionValuesSize(values []json.RawMessage) int {
	total := 0
	for _, value := range values {
		total += len(value)
	}
	return total
}

// withRequestSession installs the session identities of a Responses request.
// The context session ID keys upstream connections and continuation records,
// so it keeps its existing rules: the continued response's session, then the
// client session, then a random ID per request. When the client sent no
// session, a stable identity derived from prompt_cache_key (or recorded by the
// continued turn) is installed separately for transformers that need a
// per-conversation session header.
func (s *responsesSessionStore) withRequestSession(ctx context.Context, previousID string, body []byte) context.Context {
	sessionID, _ := shared.GetSessionID(ctx)
	if sessionID == "" {
		if derived := promptCacheSessionID(ctx, body); derived != "" {
			ctx = shared.WithPromptCacheSessionID(ctx, derived)
		}
	}
	if record := s.lookup(ctx, previousID); record != nil {
		if record.sessionID != "" {
			sessionID = record.sessionID
		}
		// A continuation keeps the identity of the turn it continues, even
		// when it omits or changes prompt_cache_key, so it reaches the same
		// upstream connection.
		if record.promptCacheSessionID != "" {
			ctx = shared.WithPromptCacheSessionID(ctx, record.promptCacheSessionID)
		}
	}
	return shared.WithSessionID(ctx, responseSessionID(sessionID))
}

// promptCacheSessionID derives a stable session ID from prompt_cache_key. The
// trusted session scope is part of the hash, so two callers that send the same
// key never share a generated session.
func promptCacheSessionID(ctx context.Context, body []byte) string {
	scope, ok := shared.GetSessionScope(ctx)
	if !ok || strings.TrimSpace(scope) == "" {
		return ""
	}
	key := gjson.GetBytes(body, "prompt_cache_key")
	if key.Type != gjson.String || strings.TrimSpace(key.Str) == "" {
		return ""
	}
	return "responses-" + uuid.NewSHA1(uuid.NameSpaceOID, []byte("responses-session\x00"+scope+"\x00"+key.Str)).String()
}

func responseSessionID(sessionID string) string {
	if sessionID != "" {
		return sessionID
	}
	return "responses-" + uuid.NewString()
}

func responseSessionString(value json.RawMessage) string {
	var result string
	_ = json.Unmarshal(value, &result)
	return result
}

func responseSessionInputItems(value json.RawMessage) []json.RawMessage {
	if len(value) == 0 || bytes.Equal(bytes.TrimSpace(value), []byte("null")) {
		return nil
	}

	var items []json.RawMessage
	if json.Unmarshal(value, &items) == nil {
		return cloneResponseSessionValues(items)
	}

	var text string
	if json.Unmarshal(value, &text) != nil {
		return nil
	}
	item, err := json.Marshal(map[string]any{
		"type":    "message",
		"role":    "user",
		"content": text,
	})
	if err != nil {
		return nil
	}
	return []json.RawMessage{item}
}

func normalizeResponseSessionInput(value json.RawMessage) (json.RawMessage, bool) {
	var items []json.RawMessage
	if json.Unmarshal(value, &items) != nil {
		return value, false
	}

	normalized, changed := normalizeResponseSessionItems(items)
	if !changed {
		return value, false
	}

	encoded, err := json.Marshal(normalized)
	if err != nil {
		return value, false
	}
	return encoded, true
}

func normalizeResponseSessionItems(items []json.RawMessage) ([]json.RawMessage, bool) {
	normalized := make([]json.RawMessage, 0, len(items))
	changed := false
	for _, item := range items {
		var object map[string]json.RawMessage
		if json.Unmarshal(item, &object) != nil || object == nil {
			normalized = append(normalized, cloneResponseSessionValue(item))
			continue
		}
		if _, ok := object["status"]; !ok {
			normalized = append(normalized, cloneResponseSessionValue(item))
			continue
		}
		if responseSessionString(object["type"]) == "web_search_call" {
			normalized = append(normalized, cloneResponseSessionValue(item))
			continue
		}

		delete(object, "status")
		encoded, err := json.Marshal(object)
		if err != nil {
			normalized = append(normalized, cloneResponseSessionValue(item))
			continue
		}
		normalized = append(normalized, encoded)
		changed = true
	}
	return normalized, changed
}
