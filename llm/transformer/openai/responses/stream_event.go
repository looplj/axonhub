package responses

import (
	"bytes"
	"encoding/json"

	"github.com/looplj/axonhub/llm/transformer/shared"
)

const responseMetadataTransformerMetadataKey = "openai_responses_raw_metadata_event"
const responseHeadersTransformerMetadataKey = "openai_responses_transport_headers"

// StreamEventType defines the type of streaming events for the OpenAI Responses API.
type StreamEventType string

const (
	StreamEventTypeError StreamEventType = "error"

	// Response lifecycle events.

	StreamEventTypeResponseCreated    StreamEventType = "response.created"
	StreamEventTypeResponseInProgress StreamEventType = "response.in_progress"
	StreamEventTypeResponseMetadata   StreamEventType = "response.metadata"
	StreamEventTypeResponseCompleted  StreamEventType = "response.completed"
	StreamEventTypeResponseQueued     StreamEventType = "response.queued"
	StreamEventTypeResponseFailed     StreamEventType = "response.failed"
	StreamEventTypeResponseCancelled  StreamEventType = "response.cancelled"
	StreamEventTypeResponseIncomplete StreamEventType = "response.incomplete"

	// Output item events.

	StreamEventTypeOutputItemAdded StreamEventType = "response.output_item.added"
	StreamEventTypeOutputItemDone  StreamEventType = "response.output_item.done"

	// Content part events.

	StreamEventTypeContentPartAdded StreamEventType = "response.content_part.added"
	StreamEventTypeContentPartDone  StreamEventType = "response.content_part.done"

	// Output text events.

	StreamEventTypeOutputTextDelta StreamEventType = "response.output_text.delta"
	StreamEventTypeOutputTextDone  StreamEventType = "response.output_text.done"

	// Function call events.

	StreamEventTypeFunctionCallArgumentsDelta StreamEventType = "response.function_call_arguments.delta"
	StreamEventTypeFunctionCallArgumentsDone  StreamEventType = "response.function_call_arguments.done"

	// Custom tool call events.

	StreamEventTypeCustomToolCallInputDelta StreamEventType = "response.custom_tool_call_input.delta"
	StreamEventTypeCustomToolCallInputDone  StreamEventType = "response.custom_tool_call_input.done"

	// Reasoning events.

	StreamEventTypeReasoningSummaryPartAdded StreamEventType = "response.reasoning_summary_part.added"
	StreamEventTypeReasoningSummaryPartDone  StreamEventType = "response.reasoning_summary_part.done"
	StreamEventTypeReasoningSummaryTextDelta StreamEventType = "response.reasoning_summary_text.delta"
	StreamEventTypeReasoningSummaryTextDone  StreamEventType = "response.reasoning_summary_text.done"
	StreamEventTypeReasoningDelta            StreamEventType = "response.reasoning.delta"
	StreamEventTypeReasoningDone             StreamEventType = "response.reasoning.done"
	StreamEventTypeReasoningTextDelta        StreamEventType = "response.reasoning_text.delta"
	StreamEventTypeReasoningTextDone         StreamEventType = "response.reasoning_text.done"

	// Image generation events.

	StreamEventTypeImageGenerationGenerating   StreamEventType = "response.image_generation_call.generating"
	StreamEventTypeImageGenerationInProgress   StreamEventType = "response.image_generation_call.in_progress"
	StreamEventTypeImageGenerationPartialImage StreamEventType = "response.image_generation_call.partial_image"
	StreamEventTypeImageGenerationCompleted    StreamEventType = "response.image_generation_call.completed"
)

// StreamEvent represents a streaming event from the OpenAI Responses API.
// Reference: https://platform.openai.com/docs/api-reference/responses-streaming
type StreamEvent struct {
	// Common fields
	Type           StreamEventType `json:"type"`
	SequenceNumber int             `json:"sequence_number"`
	Status         int             `json:"status,omitempty"`
	Error          *Error          `json:"error,omitempty"`

	// For response.* events
	Response *Response `json:"response,omitempty"`

	// For output_item.* events
	OutputIndex int   `json:"output_index"`
	Item        *Item `json:"item,omitempty"`

	// For content_part.*, output_text.*, reasoning_summary_text.*, reasoning_text.*,
	// and function_call_arguments.* events.
	ItemID       *string `json:"item_id,omitempty"`
	ContentIndex *int    `json:"content_index,omitempty"`

	// For content_part.added/done events
	Part *StreamEventContentPart `json:"part,omitempty"`

	// For output_text.delta, reasoning_summary_text.delta, reasoning_text.delta,
	// and function_call_arguments.delta events.
	Delta string `json:"delta,omitempty"`

	// For output_text.done, reasoning_summary_text.done, and reasoning_text.done events.
	Text string `json:"text,omitempty"`

	// For function_call_arguments.done events
	Name      string `json:"name,omitempty"`
	Namespace string `json:"namespace,omitempty"`
	CallID    string `json:"call_id,omitempty"`
	Arguments string `json:"arguments,omitempty"`

	// For custom_tool_call_input.done events
	Input string `json:"input,omitempty"`

	// For reasoning_summary_* events
	SummaryIndex *int `json:"summary_index,omitempty"`

	// For image_generation_call.partial_image events
	PartialImageB64   string `json:"partial_image_b64,omitempty"`
	PartialImageIndex *int   `json:"partial_image_index,omitempty"`

	// For error events
	Code    string  `json:"code,omitempty"`
	Message string  `json:"message,omitempty"`
	Param   *string `json:"param,omitempty"`
}

func (e *StreamEvent) UnmarshalJSON(data []byte) error {
	type streamEvent StreamEvent

	wire := struct {
		*streamEvent
		Status json.RawMessage `json:"status"`
		Code   json.RawMessage `json:"code"`
		Param  json.RawMessage `json:"param"`
	}{streamEvent: (*streamEvent)(e)}
	if err := json.Unmarshal(data, &wire); err != nil {
		return err
	}
	e.Code = shared.StringifyErrorValue(wire.Code)
	if len(bytes.TrimSpace(wire.Param)) > 0 && !bytes.Equal(bytes.TrimSpace(wire.Param), []byte("null")) {
		param := shared.StringifyErrorValue(wire.Param)
		e.Param = &param
	} else {
		e.Param = nil
	}
	if len(wire.Status) == 0 || bytes.Equal(wire.Status, []byte("null")) {
		return nil
	}
	if err := json.Unmarshal(wire.Status, &e.Status); err == nil {
		return nil
	}

	var status string
	if err := json.Unmarshal(wire.Status, &status); err != nil {
		return err
	}
	e.Status = 0

	return nil
}

// StreamEventContentPart represents a content part in streaming events.
type StreamEventContentPart struct {
	// Any of "output_text", "reasoning", "refusal".
	Type string `json:"type"`
	// The text of the part, for output_text.
	Text string `json:"text"`
	// The annotations of the output text part.
	Annotations []Annotation `json:"annotations,omitzero"`
	// The refusal reason, for refusal.
	Refusal *string `json:"refusal,omitempty"`
}

// MarshalStreamEvent marshals a StreamEvent to JSON bytes suitable for SSE.
func MarshalStreamEvent(ev *StreamEvent) ([]byte, error) {
	return json.Marshal(ev)
}
