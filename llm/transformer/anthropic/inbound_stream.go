package anthropic

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/google/uuid"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

func (t *InboundTransformer) TransformStream(
	ctx context.Context,
	stream streams.Stream[*llm.Response],
) (streams.Stream[*httpclient.StreamEvent], error) {
	// Create a custom stream that handles the stateful transformation
	return &anthropicInboundStream{
		source:                     stream,
		ctx:                        ctx,
		toolCalls:                  make(map[int]*llm.ToolCall),
		pendingTextCitations:       nil,
		pendingReasoningContent:    make(map[string][]string),
		pendingReasoningSignatures: make(map[string]*string),
	}, nil
}

// anthropicInboundStream implements the stateful stream transformation.
//
//nolint:containedctx // Checked.
type anthropicInboundStream struct {
	source                    streams.Stream[*llm.Response]
	ctx                       context.Context
	hasStarted                bool
	hasTextContentStarted     bool
	hasThinkingContentStarted bool
	hasToolContentStarted     bool
	hasFinished               bool
	messageStoped             bool
	messageID                 string
	model                     string
	contentIndex              int64
	eventQueue                []*httpclient.StreamEvent
	queueIndex                int
	err                       error
	stopReason                *string
	stopSequence              *string
	pendingUsage              *Usage
	// Tool call tracking
	toolCalls            map[int]*llm.ToolCall // Track tool calls by index
	currentToolCallIndex int
	hasCurrentToolCall   bool

	lastEventType string

	// Buffered signature: when signature arrives before thinking starts,
	// we hold it until thinking finishes.
	pendingSignature       *string
	pendingReasoningItemID string
	// Responses may interleave summary deltas from different reasoning items.
	// Keep those item-scoped buffers separate until their final signature arrives.
	pendingReasoningContent    map[string][]string
	pendingReasoningSignatures map[string]*string
	pendingReasoningItemOrder  []string
	flushingReasoningItems     bool

	// Buffered citations for the currently open text block. These are emitted as
	// citations_delta events immediately before the text block is closed.
	pendingTextCitations     []TextCitation
	responsesSearches        map[string]responsesSearchState
	responsesSearchCitations []responsesSearchSource
}

// generateSignature generates a random signature using base64(uuid).
func generateSignature() string {
	return base64.StdEncoding.EncodeToString([]byte(uuid.New().String()))
}

func citationKey(citation TextCitation) string {
	return citation.Type + "\x00" + citation.URL + "\x00" + citation.Title
}

func (s *anthropicInboundStream) appendPendingTextCitations(annotations []llm.Annotation, metadata map[string]any) {
	for _, annotation := range annotations {
		citation, ok := citationFromLLMAnnotation(annotation, metadata)
		if !ok {
			continue
		}

		key := citationKey(citation)
		exists := lo.ContainsBy(s.pendingTextCitations, func(existing TextCitation) bool {
			return citationKey(existing) == key
		})
		if exists {
			continue
		}

		s.pendingTextCitations = append(s.pendingTextCitations, citation)
	}
}

func (s *anthropicInboundStream) flushPendingTextCitations() error {
	if !s.hasTextContentStarted || len(s.pendingTextCitations) == 0 {
		return nil
	}

	for i := range s.pendingTextCitations {
		citation := s.pendingTextCitations[i]
		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_delta",
			Index: &s.contentIndex,
			Delta: &StreamDelta{
				Type:     lo.ToPtr("citations_delta"),
				Citation: &citation,
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue citations_delta event: %w", err)
		}
	}

	s.pendingTextCitations = nil

	return nil
}

func (s *anthropicInboundStream) emitBufferedReadToolArguments(toolCallIndex int) error {
	toolCall := s.toolCalls[toolCallIndex]
	if toolCall == nil || !isReadToolName(toolCall.Function.Name) {
		return nil
	}

	arguments := toolCall.Function.Arguments
	if arguments == "" {
		return nil
	}

	sanitized, complete := normalizeReadToolArguments(arguments)
	if !complete {
		sanitized = arguments
	}

	streamEvent := StreamEvent{
		Type:  "content_block_delta",
		Index: &s.contentIndex,
		Delta: &StreamDelta{
			Type:        lo.ToPtr("input_json_delta"),
			PartialJSON: &sanitized,
		},
	}
	if err := s.enqueEvent(&streamEvent); err != nil {
		return fmt.Errorf("failed to enqueue buffered Read input_json_delta event: %w", err)
	}

	return nil
}

func (s *anthropicInboundStream) emitCurrentReadToolArguments() error {
	if !s.hasCurrentToolCall {
		return nil
	}

	return s.emitBufferedReadToolArguments(s.currentToolCallIndex)
}

func (s *anthropicInboundStream) closeToolBlock() error {
	if !s.hasToolContentStarted {
		return nil
	}

	if err := s.emitCurrentReadToolArguments(); err != nil {
		return err
	}

	s.hasToolContentStarted = false
	s.hasCurrentToolCall = false

	streamEvent := StreamEvent{
		Type:  "content_block_stop",
		Index: &s.contentIndex,
	}
	if err := s.enqueEvent(&streamEvent); err != nil {
		return fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
	}

	s.contentIndex += 1

	return nil
}

func (s *anthropicInboundStream) validateToolArguments() error {
	for index, toolCall := range s.toolCalls {
		if toolCall == nil || toolCall.Function.Arguments == "" {
			continue
		}

		var input map[string]json.RawMessage
		if err := json.Unmarshal([]byte(toolCall.Function.Arguments), &input); err != nil || input == nil {
			return fmt.Errorf("invalid tool call arguments for tool call index %d", index)
		}
	}

	return nil
}

// closeThinkingBlock ensures any open or implied thinking block is properly
// closed. It handles three scenarios:
//  1. pendingSignature exists but no thinking block was started — creates a
//     synthetic empty thinking block (start + signature_delta + stop).
//  2. A thinking block is open — flushes any pending signature as
//     signature_delta, then emits content_block_stop.
//  3. Neither — no-op.
//
// If no signature is available when closing a thinking block, a random
// base64-encoded UUID is generated as a placeholder signature.
func (s *anthropicInboundStream) closeThinkingBlock() error {
	if !s.flushingReasoningItems && len(s.pendingReasoningItemOrder) > 0 {
		s.flushingReasoningItems = true
		err := s.flushBufferedReasoningItems()
		s.flushingReasoningItems = false
		if err != nil {
			return err
		}
	}

	if s.pendingSignature != nil && !s.hasThinkingContentStarted {
		sig := s.pendingSignature
		s.pendingSignature = nil
		s.pendingReasoningItemID = ""

		// Close any previously open content block before creating the synthetic thinking block.
		if s.hasTextContentStarted {
			if err := s.flushPendingTextCitations(); err != nil {
				return fmt.Errorf("failed to flush text citations before pending signature: %w", err)
			}

			s.hasTextContentStarted = false

			if err := s.enqueEvent(&StreamEvent{
				Type:  "content_block_stop",
				Index: &s.contentIndex,
			}); err != nil {
				return fmt.Errorf("failed to enqueue content_block_stop for text before pending signature: %w", err)
			}

			s.contentIndex += 1
		}

		if s.hasToolContentStarted {
			if err := s.closeToolBlock(); err != nil {
				return fmt.Errorf("failed to close tool before pending signature: %w", err)
			}
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_start",
			Index: &s.contentIndex,
			ContentBlock: &MessageContentBlock{
				Type:     "thinking",
				Thinking: lo.ToPtr(""),
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue thinking content_block_start for pending signature: %w", err)
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_delta",
			Index: &s.contentIndex,
			Delta: &StreamDelta{
				Type:      lo.ToPtr("signature_delta"),
				Signature: sig,
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue signature_delta for pending signature: %w", err)
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_stop",
			Index: &s.contentIndex,
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_stop for pending signature: %w", err)
		}

		s.contentIndex += 1

		return nil
	}

	if s.hasThinkingContentStarted {
		s.hasThinkingContentStarted = false

		// Use pending signature if available, otherwise generate a random one.
		sig := s.pendingSignature
		s.pendingSignature = nil

		if sig == nil {
			rs := generateSignature()
			sig = &rs
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_delta",
			Index: &s.contentIndex,
			Delta: &StreamDelta{
				Type:      lo.ToPtr("signature_delta"),
				Signature: sig,
			},
		}); err != nil {
			return fmt.Errorf("failed to enqueue signature_delta event: %w", err)
		}

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_stop",
			Index: &s.contentIndex,
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
		}

		s.contentIndex += 1
		s.pendingReasoningItemID = ""
	}

	return nil
}

func getResponsesReasoningItemID(metadata map[string]any) string {
	raw, ok := metadata["openai_responses_reasoning_item"]
	if !ok || raw == nil {
		return ""
	}

	if item, ok := raw.(map[string]any); ok {
		if id, ok := item["id"].(string); ok {
			return id
		}
	}

	return ""
}

func responsesReasoningItemDone(metadata map[string]any) bool {
	raw, ok := metadata["openai_responses_reasoning_item"].(map[string]any)
	if !ok {
		return false
	}

	done, _ := raw["done"].(bool)
	return done
}

func (s *anthropicInboundStream) rememberReasoningItem(itemID string) {
	if _, exists := s.pendingReasoningContent[itemID]; exists {
		return
	}
	if _, exists := s.pendingReasoningSignatures[itemID]; exists {
		return
	}

	s.pendingReasoningItemOrder = append(s.pendingReasoningItemOrder, itemID)
}

func (s *anthropicInboundStream) emitBufferedReasoningItem(itemID string) error {
	content, hasContent := s.pendingReasoningContent[itemID]
	signature, hasSignature := s.pendingReasoningSignatures[itemID]
	if !hasContent && !hasSignature {
		return nil
	}

	wasFlushing := s.flushingReasoningItems
	s.flushingReasoningItems = true
	err := s.closeThinkingBlock()
	s.flushingReasoningItems = wasFlushing
	if err != nil {
		return err
	}
	if s.hasTextContentStarted {
		if err := s.flushPendingTextCitations(); err != nil {
			return err
		}
		s.hasTextContentStarted = false
		if err := s.enqueEvent(&StreamEvent{Type: "content_block_stop", Index: &s.contentIndex}); err != nil {
			return err
		}
		s.contentIndex++
	}
	if s.hasToolContentStarted {
		if err := s.closeToolBlock(); err != nil {
			return err
		}
	}

	if err := s.enqueEvent(&StreamEvent{
		Type:         "content_block_start",
		Index:        &s.contentIndex,
		ContentBlock: &MessageContentBlock{Type: "thinking", Thinking: lo.ToPtr("")},
	}); err != nil {
		return err
	}
	for _, delta := range content {
		delta := delta
		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_delta",
			Index: &s.contentIndex,
			Delta: &StreamDelta{Type: lo.ToPtr("thinking_delta"), Thinking: &delta},
		}); err != nil {
			return err
		}
	}
	if signature == nil {
		generated := generateSignature()
		signature = &generated
	}
	if err := s.enqueEvent(&StreamEvent{
		Type:  "content_block_delta",
		Index: &s.contentIndex,
		Delta: &StreamDelta{Type: lo.ToPtr("signature_delta"), Signature: signature},
	}); err != nil {
		return err
	}
	if err := s.enqueEvent(&StreamEvent{Type: "content_block_stop", Index: &s.contentIndex}); err != nil {
		return err
	}
	s.contentIndex++
	delete(s.pendingReasoningContent, itemID)
	delete(s.pendingReasoningSignatures, itemID)
	return nil
}

func (s *anthropicInboundStream) flushBufferedReasoningItems() error {
	for _, itemID := range s.pendingReasoningItemOrder {
		if err := s.emitBufferedReasoningItem(itemID); err != nil {
			return err
		}
	}
	s.pendingReasoningItemOrder = nil
	return nil
}

func (s *anthropicInboundStream) closeOpenContentBlocks() error {
	if err := s.closeThinkingBlock(); err != nil {
		return fmt.Errorf("failed to close thinking block: %w", err)
	}

	if s.hasTextContentStarted {
		if err := s.flushPendingTextCitations(); err != nil {
			return fmt.Errorf("failed to flush text citations: %w", err)
		}

		s.hasTextContentStarted = false

		if err := s.enqueEvent(&StreamEvent{
			Type:  "content_block_stop",
			Index: &s.contentIndex,
		}); err != nil {
			return fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
		}

		s.contentIndex += 1
	}

	if s.hasToolContentStarted {
		if err := s.closeToolBlock(); err != nil {
			return fmt.Errorf("failed to close tool block: %w", err)
		}
	}

	return nil
}

func (s *anthropicInboundStream) enqueueTerminalEvents() error {
	usage := s.pendingUsage
	if usage == nil {
		usage = &Usage{}
	}

	streamEvent := StreamEvent{
		Type:  "message_delta",
		Usage: usage,
	}

	if s.stopReason != nil {
		streamEvent.Delta = &StreamDelta{
			StopReason:   s.stopReason,
			StopSequence: s.stopSequence,
		}
	}

	if err := s.enqueEvent(&streamEvent); err != nil {
		return fmt.Errorf("failed to enqueue message_delta event: %w", err)
	}

	if err := s.enqueEvent(&StreamEvent{Type: "message_stop"}); err != nil {
		return fmt.Errorf("failed to enqueue message_stop event: %w", err)
	}

	s.messageStoped = true

	return nil
}

func (s *anthropicInboundStream) enqueEvent(ev *StreamEvent) error {
	// Some providers have a bug that generates duplicate "content_block_stop" events. This check ignores the duplicate to ensure compatibility.
	if s.lastEventType == "content_block_stop" && ev.Type == "content_block_stop" {
		return nil
	}

	s.lastEventType = ev.Type

	eventData, err := json.Marshal(ev)
	if err != nil {
		return err
	}

	s.eventQueue = append(s.eventQueue, &httpclient.StreamEvent{
		Type: ev.Type,
		Data: eventData,
	})

	return nil
}

//nolint:maintidx // It is complex, and hard to split.
func (s *anthropicInboundStream) Next() bool {
	// If we have events in the queue, return them first
	if s.queueIndex < len(s.eventQueue) {
		return true
	}

	// Clear the queue and reset index for new events
	s.eventQueue = nil
	s.queueIndex = 0

	// Try to get the next chunk from source
	if !s.source.Next() {
		if s.source.Err() != nil || !s.hasStarted || s.messageStoped {
			return false
		}
		if !s.hasFinished {
			if err := s.validateToolArguments(); err != nil {
				s.err = fmt.Errorf("failed to validate tool arguments at stream end: %w", err)
				return false
			}
		}

		if err := s.emitResponsesSearchBlocks(nil, true); err != nil {
			s.err = fmt.Errorf("failed to finalize search blocks: %w", err)
			return false
		}

		if err := s.closeOpenContentBlocks(); err != nil {
			s.err = fmt.Errorf("failed to close content blocks at stream end: %w", err)
			return false
		}

		if s.stopReason == nil {
			stopReason := "end_turn"
			for _, toolCall := range s.toolCalls {
				anthropicType := getAnthropicType(toolCall.TransformerMetadata)
				if anthropicType == "" || anthropicType == "tool_use" {
					stopReason = "tool_use"
					break
				}
			}
			s.stopReason = &stopReason
		}

		if err := s.enqueueTerminalEvents(); err != nil {
			s.err = fmt.Errorf("failed to finalize message at stream end: %w", err)
			return false
		}

		return s.Next()
	}

	chunk := s.source.Current()
	if chunk != nil && chunk.Usage != nil {
		s.pendingUsage = convertToAnthropicUsage(chunk.Usage)
	}

	if chunk == nil {
		return s.Next() // Try next chunk
	}

	// Handle [DONE] marker
	if chunk.Object == "[DONE]" {
		return s.Next() // Try next chunk
	}

	// Initialize message ID and model from first chunk
	if s.messageID == "" && chunk.ID != "" {
		s.messageID = chunk.ID
	}

	if s.model == "" && chunk.Model != "" {
		s.model = chunk.Model
	}

	// Generate message_start event if this is the first chunk
	if !s.hasStarted {
		s.hasStarted = true

		// Usage is unknown until the provider reports it. The API layer can add
		// a client-only input estimate without contaminating persisted usage.
		usage := &Usage{}
		if chunk.Usage != nil {
			usage = convertToAnthropicUsage(chunk.Usage)
		}

		streamEvent := StreamEvent{
			Type: "message_start",
			Message: &StreamMessage{
				ID:      s.messageID,
				Type:    "message",
				Role:    "assistant",
				Model:   s.model,
				Content: []MessageContentBlock{},
				Usage:   usage,
			},
		}

		err := s.enqueEvent(&streamEvent)
		if err != nil {
			s.err = fmt.Errorf("failed to enqueue message_start event: %w", err)
			return false
		}
	}

	if len(chunk.Choices) > 0 {
		choice := chunk.Choices[0]
		if choice.Message != nil {
			s.responsesSearchCitations = appendResponsesSearchCitations(s.responsesSearchCitations, choice.Message.Annotations)
		}
		if choice.Delta != nil {
			s.responsesSearchCitations = appendResponsesSearchCitations(s.responsesSearchCitations, choice.Delta.Annotations)
		}
	}
	finalSearchSnapshot := len(chunk.Choices) > 0 && chunk.Choices[0].FinishReason != nil
	if err := s.emitResponsesSearchBlocks(chunk.TransformerMetadata, finalSearchSnapshot); err != nil {
		s.err = fmt.Errorf("failed to emit search blocks: %w", err)
		return false
	}

	// Process the current chunk
	if len(chunk.Choices) > 0 {
		choice := chunk.Choices[0]

		if choice.Message != nil && len(choice.Message.Annotations) > 0 {
			s.appendPendingTextCitations(choice.Message.Annotations, chunk.TransformerMetadata)
		}
		if choice.Delta != nil && len(choice.Delta.Annotations) > 0 {
			s.appendPendingTextCitations(choice.Delta.Annotations, chunk.TransformerMetadata)
		}

		// Handle reasoning content (thinking) delta
		if choice.Delta != nil && choice.Delta.ReasoningContent != nil && *choice.Delta.ReasoningContent != "" {
			itemID := getResponsesReasoningItemID(chunk.TransformerMetadata)
			if itemID != "" {
				s.rememberReasoningItem(itemID)
				s.pendingReasoningContent[itemID] = append(s.pendingReasoningContent[itemID], *choice.Delta.ReasoningContent)
			} else {

				// If the text content has started before the thinking content, we need to stop it
				if s.hasTextContentStarted {
					if err := s.flushPendingTextCitations(); err != nil {
						s.err = fmt.Errorf("failed to flush text citations before thinking: %w", err)
						return false
					}

					s.hasTextContentStarted = false

					if err := s.enqueEvent(&StreamEvent{
						Type:  "content_block_stop",
						Index: &s.contentIndex,
					}); err != nil {
						s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
						return false
					}

					s.contentIndex += 1
				}

				// If the tool content has started before the thinking content, we need to stop it
				if s.hasToolContentStarted {
					if err := s.closeToolBlock(); err != nil {
						s.err = fmt.Errorf("failed to close tool block before thinking: %w", err)
						return false
					}
				}

				// Generate content_block_start if this is the first thinking content
				if !s.hasThinkingContentStarted {
					s.hasThinkingContentStarted = true

					streamEvent := StreamEvent{
						Type:  "content_block_start",
						Index: &s.contentIndex,
						ContentBlock: &MessageContentBlock{
							Type:     "thinking",
							Thinking: lo.ToPtr(""),
						},
					}

					err := s.enqueEvent(&streamEvent)
					if err != nil {
						s.err = fmt.Errorf("failed to enqueue content_block_start event: %w", err)
						return false
					}
				}

				// Generate content_block_delta for thinking
				streamEvent := StreamEvent{
					Type:  "content_block_delta",
					Index: &s.contentIndex,
					Delta: &StreamDelta{
						Type:     lo.ToPtr("thinking_delta"),
						Thinking: choice.Delta.ReasoningContent,
					},
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_delta event: %w", err)
					return false
				}
			}
		}

		// Buffer signature: defer emission to closeThinkingBlock so that each
		// thinking block gets exactly one signature_delta. Responses encrypted
		// content is item-scoped and opaque: when the upstream supplies an item
		// ID, a new ID closes the previous block and a repeated ID replaces the
		// provisional value with the latest value instead of concatenating blobs.
		if choice.Delta != nil && choice.Delta.ReasoningSignature != nil && *choice.Delta.ReasoningSignature != "" {
			itemID := getResponsesReasoningItemID(chunk.TransformerMetadata)
			if itemID != "" {
				s.rememberReasoningItem(itemID)
				s.pendingReasoningSignatures[itemID] = choice.Delta.ReasoningSignature
				if responsesReasoningItemDone(chunk.TransformerMetadata) {
					if err := s.emitBufferedReasoningItem(itemID); err != nil {
						s.err = fmt.Errorf("failed to emit completed reasoning item: %w", err)
						return false
					}
				}
			} else {
				if s.pendingSignature == nil {
					s.pendingSignature = choice.Delta.ReasoningSignature
				} else {
					combined := *s.pendingSignature + *choice.Delta.ReasoningSignature
					s.pendingSignature = &combined
				}
			}
		}

		// Handle redacted reasoning content (redacted_thinking)
		if choice.Delta != nil && choice.Delta.RedactedReasoningContent != nil && *choice.Delta.RedactedReasoningContent != "" {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// If the tool content has started before the redacted thinking content, we need to stop it
			if s.hasToolContentStarted {
				if err := s.closeToolBlock(); err != nil {
					s.err = fmt.Errorf("failed to close tool block before redacted thinking: %w", err)
					return false
				}
			}

			// If the text content has started before the redacted thinking content, we need to stop it
			if s.hasTextContentStarted {
				if err := s.flushPendingTextCitations(); err != nil {
					s.err = fmt.Errorf("failed to flush text citations: %w", err)
					return false
				}

				s.hasTextContentStarted = false

				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
			}

			// Generate content_block_start for redacted_thinking
			// Redacted thinking blocks come complete in content_block_start with their Data field already populated
			err := s.enqueEvent(&StreamEvent{
				Type:  "content_block_start",
				Index: &s.contentIndex,
				ContentBlock: &MessageContentBlock{
					Type: "redacted_thinking",
					Data: *choice.Delta.RedactedReasoningContent,
				},
			})
			if err != nil {
				s.err = fmt.Errorf("failed to enqueue redacted_thinking content_block_start event: %w", err)
				return false
			}

			// Generate content_block_stop for redacted_thinking immediately
			err = s.enqueEvent(&StreamEvent{
				Type:  "content_block_stop",
				Index: &s.contentIndex,
			})
			if err != nil {
				s.err = fmt.Errorf("failed to enqueue redacted_thinking content_block_stop event: %w", err)
				return false
			}

			s.contentIndex += 1
		}

		// Handle content delta
		if choice.Delta != nil && choice.Delta.Content.Content != nil && *choice.Delta.Content.Content != "" {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// If the tool content has started before the content block, we need to stop it
			if s.hasToolContentStarted {
				if err := s.closeToolBlock(); err != nil {
					s.err = fmt.Errorf("failed to close tool block before text: %w", err)
					return false
				}
			}

			// Generate content_block_start if this is the first content
			if !s.hasTextContentStarted {
				s.hasTextContentStarted = true

				streamEvent := StreamEvent{
					Type:  "content_block_start",
					Index: &s.contentIndex,
					ContentBlock: &MessageContentBlock{
						Type: "text",
						Text: lo.ToPtr(""),
					},
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_start event: %w", err)
					return false
				}
			}

			// Generate content_block_delta
			streamEvent := StreamEvent{
				Type:  "content_block_delta",
				Index: &s.contentIndex,
				Delta: &StreamDelta{
					Type: lo.ToPtr("text_delta"),
					Text: choice.Delta.Content.Content,
				},
			}

			err := s.enqueEvent(&streamEvent)
			if err != nil {
				s.err = fmt.Errorf("failed to enqueue content_block_delta event: %w", err)
				return false
			}
		}

		// Handle tool calls
		if choice.Delta != nil && len(choice.Delta.ToolCalls) > 0 {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// If the text content has started before the tool content, we need to stop it
			if s.hasTextContentStarted {
				if err := s.flushPendingTextCitations(); err != nil {
					s.err = fmt.Errorf("failed to flush text citations: %w", err)
					return false
				}

				s.hasTextContentStarted = false

				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
			}

			for _, deltaToolCall := range choice.Delta.ToolCalls {
				toolCallIndex := deltaToolCall.Index

				// Initialize tool call if it doesn't exist
				if _, ok := s.toolCalls[toolCallIndex]; !ok {
					// Start a new tool use block, we should stop the previous tool use block
					if toolCallIndex > 0 {
						if s.hasToolContentStarted {
							if err := s.closeToolBlock(); err != nil {
								s.err = fmt.Errorf("failed to close previous tool block: %w", err)
								return false
							}
						}
					}

					s.hasToolContentStarted = true
					s.currentToolCallIndex = toolCallIndex
					s.hasCurrentToolCall = true
					s.toolCalls[toolCallIndex] = &llm.ToolCall{
						Index: toolCallIndex,
						ID:    deltaToolCall.ID,
						Type:  deltaToolCall.Type,
						Function: llm.FunctionCall{
							Name:      deltaToolCall.Function.Name,
							Arguments: "",
						},
						TransformerMetadata: deltaToolCall.TransformerMetadata,
					}

					// Restore the original Anthropic block type (tool_use /
					// server_tool_use / mcp_tool_use / ...) and caller when the
					// upstream tagged it via TransformerMetadata.
					blockType := "tool_use"
					if at := getAnthropicType(deltaToolCall.TransformerMetadata); at != "" {
						blockType = at
					}

					streamEvent := StreamEvent{
						Type:  "content_block_start",
						Index: &s.contentIndex,
						ContentBlock: &MessageContentBlock{
							Type:   blockType,
							ID:     anthropicToolBlockID(blockType, deltaToolCall.ID),
							Name:   &deltaToolCall.Function.Name,
							Input:  json.RawMessage("{}"),
							Caller: getAnthropicCaller(deltaToolCall.TransformerMetadata),
						},
					}

					err := s.enqueEvent(&streamEvent)
					if err != nil {
						s.err = fmt.Errorf("failed to enqueue content_block_start event: %w", err)
						return false
					}

					// If the tool call has arguments, we need to generate a content_block_delta.
					if deltaToolCall.Function.Arguments != "" {
						s.toolCalls[toolCallIndex].Function.Arguments += deltaToolCall.Function.Arguments
						if isReadToolName(deltaToolCall.Function.Name) {
							continue
						}

						streamEvent := StreamEvent{
							Type:  "content_block_delta",
							Index: &s.contentIndex,
							Delta: &StreamDelta{
								Type:        lo.ToPtr("input_json_delta"),
								PartialJSON: &deltaToolCall.Function.Arguments,
							},
						}

						err := s.enqueEvent(&streamEvent)
						if err != nil {
							s.err = fmt.Errorf("failed to enqueue content_block_delta event: %w", err)
							return false
						}
					}
				} else {
					s.toolCalls[toolCallIndex].Function.Arguments += deltaToolCall.Function.Arguments
					if isReadToolName(s.toolCalls[toolCallIndex].Function.Name) {
						continue
					}

					// Generate content_block_delta for input_json_delta
					// contentBlockIndex := int64(toolCallIndex)
					// if s.hasTextContentStarted || s.hasThinkingContentStarted {
					// 	contentBlockIndex = s.contentIndex + 1 + int64(toolCallIndex)
					// }

					streamEvent := StreamEvent{
						Type:  "content_block_delta",
						Index: &s.contentIndex,
						Delta: &StreamDelta{
							Type:        lo.ToPtr("input_json_delta"),
							PartialJSON: &deltaToolCall.Function.Arguments,
						},
					}

					err := s.enqueEvent(&streamEvent)
					if err != nil {
						s.err = fmt.Errorf("failed to enqueue content_block_delta event: %w", err)
						return false
					}
				}
			}
		}

		// Handle assistant-inlined tool results (Anthropic *_tool_result
		// blocks carried via llm.Message.InlineToolResults). Each one is
		// emitted as a complete content_block_start + content_block_stop
		// pair, since Anthropic delivers tool result blocks whole.
		if choice.Delta != nil && len(choice.Delta.InlineToolResults) > 0 {
			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}

			// Close any open tool_use block before starting a tool_result.
			if s.hasToolContentStarted {
				if err := s.closeToolBlock(); err != nil {
					s.err = fmt.Errorf("failed to close tool block before tool_result: %w", err)
					return false
				}
			}

			// Close any open text block before starting a tool_result.
			if s.hasTextContentStarted {
				s.hasTextContentStarted = false

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}
				if err := s.enqueEvent(&stopEvent); err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
			}

			for _, ir := range choice.Delta.InlineToolResults {
				block, ok := toolResultBlockFromInline(ir)
				if !ok {
					continue
				}

				startEvent := StreamEvent{
					Type:         "content_block_start",
					Index:        &s.contentIndex,
					ContentBlock: &block,
				}
				if err := s.enqueEvent(&startEvent); err != nil {
					s.err = fmt.Errorf("failed to enqueue *_tool_result content_block_start: %w", err)
					return false
				}

				stopEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}
				if err := s.enqueEvent(&stopEvent); err != nil {
					s.err = fmt.Errorf("failed to enqueue *_tool_result content_block_stop: %w", err)
					return false
				}

				s.contentIndex += 1
			}
		}

		// Handle finish reason
		if choice.FinishReason != nil && !s.hasFinished {
			s.hasFinished = true

			contentClosed := s.lastEventType == "content_block_stop"

			if err := s.closeThinkingBlock(); err != nil {
				s.err = fmt.Errorf("failed to close thinking block: %w", err)
				return false
			}
			if s.lastEventType == "content_block_stop" {
				contentClosed = true
			}

			if s.hasTextContentStarted {
				if err := s.flushPendingTextCitations(); err != nil {
					s.err = fmt.Errorf("failed to flush text citations: %w", err)
					return false
				}

				s.hasTextContentStarted = false

				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}

				s.contentIndex += 1
				contentClosed = true
			}

			if s.hasToolContentStarted {
				if err := s.closeToolBlock(); err != nil {
					s.err = fmt.Errorf("failed to close tool block at finish: %w", err)
					return false
				}
				contentClosed = true
			}

			// A content_filter terminal may carry no content block at all. Closing
			// index 0 here would emit an orphan content_block_stop to the client.
			if !contentClosed && !s.hasTextContentStarted && !s.hasToolContentStarted && !s.hasThinkingContentStarted &&
				*choice.FinishReason != "content_filter" {
				streamEvent := StreamEvent{
					Type:  "content_block_stop",
					Index: &s.contentIndex,
				}

				err := s.enqueEvent(&streamEvent)
				if err != nil {
					s.err = fmt.Errorf("failed to enqueue content_block_stop event: %w", err)
					return false
				}
			}

			// Convert finish reason to Anthropic format. Prefer the
			// provider-native stop_reason carried in TransformerMetadata so
			// same-protocol round-trips restore the exact stop reason and any
			// matched stop_sequence; cross-protocol chunks have no metadata and
			// keep the standard mapping.
			if nativeStopSequence, ok := getAnthropicStopSequenceFromMetadata(chunk.TransformerMetadata); ok {
				s.stopSequence = &nativeStopSequence
			}

			if nativeStopReason, ok := getAnthropicStopReasonFromMetadata(chunk.TransformerMetadata); ok {
				s.stopReason = &nativeStopReason
			} else {
				var stopReason string

				switch *choice.FinishReason {
				case "stop":
					stopReason = "end_turn"
				case "length":
					stopReason = "max_tokens"
				case "tool_calls":
					stopReason = "tool_use"
				case "content_filter":
					stopReason = "refusal"
				default:
					stopReason = "end_turn"
				}

				s.stopReason = &stopReason
			}

			// Store the stop reason, but don't generate message_delta yet
			// We'll wait for the usage chunk to combine them
		}
	}

	// The terminal event must carry the real counts, so it is emitted as soon as a
	// post-finish chunk supplies them. The discriminator is the content of `usage`,
	// not the shape of `choices`: providers that pad every chunk with a zeroed usage
	// object (ModelScope, see #2615) keep waiting, while providers that put the real
	// counts on the finish_reason chunk itself (agent2api and many
	// OpenAI-compatible relays) finalize right here instead of at stream end.
	if chunk.Usage.HasRealCounts() && s.hasFinished && !s.messageStoped {
		// Usage-only chunk after finish_reason - generate message_delta with both stop reason and usage.
		if err := s.enqueueTerminalEvents(); err != nil {
			s.err = err
			return false
		}
	}

	// Continue to the next event.
	return s.Next()
}

func (s *anthropicInboundStream) Current() *httpclient.StreamEvent {
	if s.queueIndex < len(s.eventQueue) {
		event := s.eventQueue[s.queueIndex]
		s.queueIndex++

		return event
	}

	return nil
}

func (s *anthropicInboundStream) Err() error {
	if s.err != nil {
		return s.err
	}

	return s.source.Err()
}

func (s *anthropicInboundStream) Close() error {
	return s.source.Close()
}
