package anthropic

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"

	"github.com/kaptinlin/jsonrepair"
	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

//nolint:maintidx // TODO: fix this.
func AggregateStreamChunks(ctx context.Context, chunks []*httpclient.StreamEvent, platformType PlatformType) ([]byte, llm.ResponseMeta, error) {
	if len(chunks) == 0 {
		return nil, llm.ResponseMeta{}, errors.New("empty stream chunks")
	}

	var (
		messageStart      *StreamEvent
		contentBlocks     []MessageContentBlock
		usage             *Usage
		stopReason        *string
		messageDeltaUsage bool
		streamError       bool
		usageEvidence     = llm.AccountingEvidenceUnavailable
	)

	for _, chunk := range chunks {
		var event StreamEvent

		err := json.Unmarshal(chunk.Data, &event)
		if err != nil {
			continue // Skip invalid chunks
		}

		// log.Debug(ctx, "chat stream event", log.Any("event", event))

		switch event.Type {
		case "message_start":
			if event.Message != nil {
				messageStart = &event
				if event.Message.Usage != nil {
					usage = event.Message.Usage
				}
			}
		case "content_block_start":
			if event.ContentBlock != nil {
				block := *event.ContentBlock
				// For tool-use-like blocks, reset Input to nil so it is built
				// from subsequent input_json_delta events.
				if isAnthropicToolUseLike(block.Type) {
					block.Input = nil
				}
				// redacted_thinking blocks come complete in content_block_start
				// with their Data field already populated.
				// *_tool_result blocks also arrive complete (content + caller);
				// we preserve them as-is.

				contentBlocks = append(contentBlocks, block)
			}
		case "content_block_delta":
			if event.Index != nil {
				index := int(*event.Index)
				// Ensure we have enough content blocks
				for len(contentBlocks) <= index {
					contentBlocks = append(contentBlocks, MessageContentBlock{Type: "text", Text: lo.ToPtr("")})
				}

				if event.Delta != nil {
					if event.Delta.Text != nil {
						if contentBlocks[index].Type == "text" {
							if contentBlocks[index].Text == nil {
								contentBlocks[index].Text = lo.ToPtr("")
							}

							*contentBlocks[index].Text += *event.Delta.Text
						}
					}

					if event.Delta.Citation != nil {
						if contentBlocks[index].Type == "text" {
							contentBlocks[index].Citations = append(contentBlocks[index].Citations, *event.Delta.Citation)
						}
					}

					if event.Delta.Thinking != nil {
						if contentBlocks[index].Type == "thinking" {
							if contentBlocks[index].Thinking == nil {
								contentBlocks[index].Thinking = lo.ToPtr("")
							}

							*contentBlocks[index].Thinking += *event.Delta.Thinking
						} else {
							// Convert to thinking block if it's not already
							contentBlocks[index].Type = "thinking"
							contentBlocks[index].Thinking = event.Delta.Thinking
						}
					}

					if event.Delta.Signature != nil {
						// Handle signature delta - append to thinking block signature
						if contentBlocks[index].Type == "thinking" {
							if event.Delta.Signature != nil {
								if contentBlocks[index].Signature == nil {
									contentBlocks[index].Signature = event.Delta.Signature
								} else {
									contentBlocks[index].Signature = lo.ToPtr(*contentBlocks[index].Signature + *event.Delta.Signature)
								}
							}
						} else {
							// Convert to thinking block if it's not already
							contentBlocks[index].Type = "thinking"
							contentBlocks[index].Signature = event.Delta.Signature
						}
					}

					if event.Delta.PartialJSON != nil {
						switch {
						case isAnthropicToolUseLike(contentBlocks[index].Type):
							if contentBlocks[index].Input == nil {
								contentBlocks[index].Input = []byte(*event.Delta.PartialJSON)
							} else {
								contentBlocks[index].Input = append(contentBlocks[index].Input, []byte(*event.Delta.PartialJSON)...)
							}
						case contentBlocks[index].Type == "text":
							if contentBlocks[index].Text == nil {
								contentBlocks[index].Text = lo.ToPtr("")
							}

							*contentBlocks[index].Text += *event.Delta.PartialJSON
						}
					}
				}
			}
		case "message_delta":
			if event.Delta != nil {
				if event.Delta.StopReason != nil {
					stopReason = event.Delta.StopReason
				}
			}

			if event.Usage != nil {
				messageDeltaUsage = true
				if usage == nil {
					usage = event.Usage
				} else {
					// Merge usage information from message_delta with message_start
					// Keep input tokens from message_start, update output tokens from message_delta
					usage.OutputTokens = event.Usage.OutputTokens
					if event.Usage.InputTokens > 0 {
						usage.InputTokens = event.Usage.InputTokens
					}

					if event.Usage.CachedTokens > 0 {
						usage.CachedTokens = event.Usage.CachedTokens
						usage.InputTokens -= event.Usage.CacheReadInputTokens
					}

					if event.Usage.CacheCreationInputTokens > 0 {
						usage.CacheCreationInputTokens = event.Usage.CacheCreationInputTokens
					}

					if event.Usage.CacheReadInputTokens > 0 {
						usage.CacheReadInputTokens = event.Usage.CacheReadInputTokens
					}

					if event.Usage.ServiceTier != "" {
						usage.ServiceTier = event.Usage.ServiceTier
					}

					if event.Usage.ServerToolUse != nil {
						usage.ServerToolUse = event.Usage.ServerToolUse
					}

					if event.Usage.OutputTokensDetails != nil {
						usage.OutputTokensDetails = event.Usage.OutputTokensDetails
					}

					if event.Usage.InferenceGeo != "" {
						usage.InferenceGeo = event.Usage.InferenceGeo
					}

					if event.Usage.Speed != "" {
						usage.Speed = event.Usage.Speed
					}
				}
			}
		case "content_block_stop":
			if event.Index != nil && int(*event.Index) < len(contentBlocks) {
				index := int(*event.Index)

				block := &contentBlocks[index]
				if isAnthropicToolUseLike(block.Type) {
					if len(bytes.TrimSpace(block.Input)) == 0 {
						block.Input = json.RawMessage("{}")
					} else if !json.Valid(block.Input) {
						slog.WarnContext(ctx, "invalid tool use input", slog.String("input", string(block.Input)))

						repaired, err := jsonrepair.Repair(string(block.Input))
						if err == nil {
							if len(bytes.TrimSpace([]byte(repaired))) == 0 {
								block.Input = json.RawMessage("{}")
							} else {
								block.Input = []byte(repaired)
							}
						}
					}
				}
			}
		case "message_stop":
			if messageStart != nil && messageDeltaUsage && !streamError {
				usageEvidence = llm.AccountingEvidenceExplicitFinal
			}
		case "error":
			streamError = true
			// An error before message_stop means the message never completed, so
			// its usage may be partial. An error after message_stop cannot retract
			// usage the provider already delivered with a completed message.
			if usageEvidence != llm.AccountingEvidenceExplicitFinal {
				usageEvidence = llm.AccountingEvidenceUnavailable
			}
		}
	}

	// If no message_start event, create a default message
	var message *Message

	if messageStart != nil {
		// Ensure we have at least one content block
		if len(contentBlocks) == 0 {
			contentBlocks = []MessageContentBlock{
				{Type: "text", Text: lo.ToPtr("")},
			}
		}

		message = &Message{
			ID:         messageStart.Message.ID,
			Type:       messageStart.Message.Type,
			Role:       messageStart.Message.Role,
			Content:    contentBlocks,
			Model:      messageStart.Message.Model,
			StopReason: stopReason,
			Usage:      usage,
		}
	} else {
		// Ensure we have at least one content block
		if len(contentBlocks) == 0 {
			contentBlocks = []MessageContentBlock{
				{Type: "text", Text: lo.ToPtr("")},
			}
		}

		// Create a default message when no message_start event is received
		message = &Message{
			ID:         "msg_unknown",
			Type:       "message",
			Role:       "assistant",
			Content:    contentBlocks,
			Model:      "claude-3-sonnet-20240229",
			StopReason: stopReason,
			Usage:      usage,
		}
	}

	data, err := json.Marshal(message)
	if err != nil {
		return nil, llm.ResponseMeta{}, err
	}

	// Convert and return usage if available
	if usage != nil {
		return data, llm.ResponseMeta{
			ID:                 message.ID,
			Usage:              convertToLlmUsage(usage, platformType),
			Completed:          messageStart != nil && stopReason != nil && *stopReason != "",
			AccountingEvidence: usageEvidence,
		}, nil
	}

	return data, llm.ResponseMeta{
		ID:                 message.ID,
		Completed:          messageStart != nil && stopReason != nil && *stopReason != "",
		AccountingEvidence: llm.AccountingEvidenceUnavailable,
	}, nil
}
