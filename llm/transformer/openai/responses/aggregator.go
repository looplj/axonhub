package responses

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

// maxAggregatedContentParts bounds provider-controlled content indexes before
// the aggregator expands its dense content-part storage.
const maxAggregatedContentParts = 1024

// streamAggregator holds the state for aggregating stream chunks.
type streamAggregator struct {
	// Response metadata
	responseID         string
	model              string
	createdAt          int64
	status             string
	previousResponseID *string

	// Output items - keyed by output_index.
	// Some streams may (unexpectedly) reuse output_index for multiple items, so we store a slice.
	outputItems map[int][]*aggregatedItem
	// Fast lookup by item.id (and a fallback for cases where an upstream sends call_id as item_id).
	outputItemsByID map[string]*aggregatedItem

	// Usage
	usage         *Usage
	terminalUsage *Usage

	// Terminal response details
	responseError     *Error
	incompleteDetails *ResponseIncompleteDetails
	terminalSeen      bool
}

// aggregatedItem holds the accumulated state for an output item.
type aggregatedItem struct {
	ID               string
	Type             string
	Status           string
	Role             string
	CallID           string
	Name             string
	Namespace        string
	Arguments        *strings.Builder
	EncryptedContent *string
	Action           *ItemAction

	// For custom_tool_call type
	Input *string

	// For image_generation_call type
	Result *string

	// For message type
	Content []*aggregatedContentPart

	// For reasoning type
	SummaryParts map[int]*aggregatedSummaryPart
}

type aggregatedSummaryPart struct {
	Type  string
	Text  *strings.Builder
	Final bool
}

// aggregatedContentPart holds the accumulated state for a content part.
type aggregatedContentPart struct {
	Type        string
	Text        *strings.Builder
	Annotations []Annotation
}

func newAggregatedItem() *aggregatedItem {
	return &aggregatedItem{
		Arguments:    &strings.Builder{},
		SummaryParts: make(map[int]*aggregatedSummaryPart),
	}
}

func newAggregatedContentPart() *aggregatedContentPart {
	return &aggregatedContentPart{
		Text: &strings.Builder{},
	}
}

// validAggregatedContentIndex reports whether an upstream content index is safe
// to store in the aggregator's bounded dense representation.
func validAggregatedContentIndex(contentIndex int) bool {
	return contentIndex >= 0 && contentIndex < maxAggregatedContentParts
}

// ensureContentPart returns the content part at a validated bounded index.
func ensureContentPart(item *aggregatedItem, contentIndex int) *aggregatedContentPart {
	if item == nil || !validAggregatedContentIndex(contentIndex) {
		return nil
	}

	for len(item.Content) <= contentIndex {
		item.Content = append(item.Content, newAggregatedContentPart())
	}

	if item.Content[contentIndex] == nil {
		item.Content[contentIndex] = newAggregatedContentPart()
	}

	return item.Content[contentIndex]
}

func ensureSummaryPart(item *aggregatedItem, summaryIndex int) *aggregatedSummaryPart {
	if item == nil {
		return nil
	}

	if item.SummaryParts == nil {
		item.SummaryParts = make(map[int]*aggregatedSummaryPart)
	}

	if part, ok := item.SummaryParts[summaryIndex]; ok && part != nil {
		if part.Text == nil {
			part.Text = &strings.Builder{}
		}

		if part.Type == "" {
			part.Type = "summary_text"
		}

		return part
	}

	part := &aggregatedSummaryPart{
		Type: "summary_text",
		Text: &strings.Builder{},
	}
	item.SummaryParts[summaryIndex] = part

	return part
}

func newStreamAggregator() *streamAggregator {
	return &streamAggregator{
		outputItems:     make(map[int][]*aggregatedItem),
		outputItemsByID: make(map[string]*aggregatedItem),
		status:          "in_progress",
	}
}

// lastMatchingItemByOutputIndex returns the most recently added item in an
// output slot that satisfies match. Scanning backwards lets fallback lookups
// skip items of another type, such as a late web_search_call sharing a slot.
func (a *streamAggregator) lastMatchingItemByOutputIndex(outputIndex int, match func(*aggregatedItem) bool) *aggregatedItem {
	items := a.outputItems[outputIndex]
	for i := len(items) - 1; i >= 0; i-- {
		if items[i] != nil && match(items[i]) {
			return items[i]
		}
	}

	return nil
}

// nextOutputIndexAfterPublished returns an index after every occupied output
// slot so inserting a newly discovered item cannot shift published positions.
func (a *streamAggregator) nextOutputIndexAfterPublished() int {
	next := 0
	for idx, items := range a.outputItems {
		if len(items) > 0 && idx >= next {
			next = idx + 1
		}
	}

	return next
}

// appendNewItemInSlot stores a newly discovered item without moving items that
// were already published. The preferred index is only used when it is free and
// no occupied slot follows it; otherwise the item takes a new trailing slot.
func (a *streamAggregator) appendNewItemInSlot(preferredIndex int, item *aggregatedItem) {
	if preferredIndex >= 0 && len(a.outputItems[preferredIndex]) == 0 && preferredIndex >= a.nextOutputIndexAfterPublished() {
		a.outputItems[preferredIndex] = append(a.outputItems[preferredIndex], item)

		return
	}

	idx := a.nextOutputIndexAfterPublished()
	a.outputItems[idx] = append(a.outputItems[idx], item)
}

func (a *streamAggregator) getItemForEvent(outputIndex int, itemID *string) *aggregatedItem {
	if itemID != nil && *itemID != "" {
		if item, ok := a.outputItemsByID[*itemID]; ok {
			return item
		}

		// Some upstream implementations might use call_id as item_id in delta events.
		for _, items := range a.outputItems {
			for _, it := range items {
				if it.CallID == *itemID {
					return it
				}
			}
		}
	}

	// These events never target web_search_call items, so the fallback must not
	// attach them to a search that was inserted into the same output slot.
	return a.lastMatchingItemByOutputIndex(outputIndex, func(item *aggregatedItem) bool {
		return item.Type != "web_search_call"
	})
}

// matchItemForOutputItemDone returns the pending item for a done event whose
// ID lookup missed. Non-search items keep the historical output-index fallback
// but never attach to a web_search_call. web_search_call only reuses an item
// of the same type that does not carry a different item ID.
func (a *streamAggregator) matchItemForOutputItemDone(ev *StreamEvent) *aggregatedItem {
	if ev.Item == nil {
		return nil
	}

	if ev.Item.Type == "web_search_call" {
		return a.lastMatchingItemByOutputIndex(ev.OutputIndex, func(item *aggregatedItem) bool {
			if item.Type != ev.Item.Type {
				return false
			}

			return ev.Item.ID == "" || item.ID == "" || ev.Item.ID == item.ID
		})
	}

	return a.lastMatchingItemByOutputIndex(ev.OutputIndex, func(item *aggregatedItem) bool {
		return item.Type != "web_search_call"
	})
}

func (a *streamAggregator) matchSnapshotWebSearchItem(outputIndex int, final Item) *aggregatedItem {
	return a.lastMatchingItemByOutputIndex(outputIndex, func(item *aggregatedItem) bool {
		if item.Type != final.Type {
			return false
		}

		return final.ID == "" || item.ID == "" || final.ID == item.ID
	})
}

func applyDoneText(dst *strings.Builder, doneText string) {
	if doneText == "" {
		return
	}

	existing := dst.String()
	if existing == "" || len(doneText) >= len(existing) {
		dst.Reset()
		dst.WriteString(doneText)
	}
}

// AggregateStreamChunks aggregates OpenAI Responses API streaming chunks into a complete Response.
// This is a shared implementation used by both InboundTransformer and OutboundTransformer.
//
//nolint:maintidx,gocognit // Aggregation logic is inherently complex.
func AggregateStreamChunks(_ context.Context, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error) {
	if len(chunks) == 0 {
		return nil, llm.ResponseMeta{}, errors.New("empty stream chunks")
	}

	agg := newStreamAggregator()

	for _, chunk := range chunks {
		if chunk == nil || len(chunk.Data) == 0 {
			continue
		}

		// Skip [DONE] marker
		if string(chunk.Data) == "[DONE]" {
			continue
		}

		var ev StreamEvent
		if err := json.Unmarshal(chunk.Data, &ev); err != nil {
			continue
		}
		if ev.Type == "" && (chunk.Type == string(StreamEventTypeError) || ev.Error != nil) {
			ev.Type = StreamEventTypeError
		}

		agg.processEvent(&ev)
	}

	resp := agg.buildResponse()

	body, err := json.Marshal(resp)
	if err != nil {
		return nil, llm.ResponseMeta{}, err
	}

	meta := llm.ResponseMeta{
		ID:                 agg.responseID,
		Completed:          agg.status == "completed",
		AccountingEvidence: llm.AccountingEvidenceUnavailable,
	}

	if agg.usage != nil {
		meta.Usage = agg.usage.ToUsage()
	}
	if agg.terminalSeen && agg.terminalUsage != nil {
		meta.Usage = agg.terminalUsage.ToUsage()
		meta.AccountingEvidence = llm.AccountingEvidenceExplicitFinal
	}

	return body, meta, nil
}

//nolint:gocognit,maintidx // Event processing is inherently complex.
func (a *streamAggregator) processEvent(ev *StreamEvent) {
	//nolint:exhaustive //Only process events we care about.
	switch ev.Type {
	case StreamEventTypeResponseCreated, StreamEventTypeResponseInProgress:
		if ev.Response != nil {
			a.responseID = ev.Response.ID
			a.model = ev.Response.Model
			a.createdAt = ev.Response.CreatedAt
			a.previousResponseID = ev.Response.PreviousResponseID

			if ev.Response.Usage != nil {
				a.usage = ev.Response.Usage
			}
		}

	case StreamEventTypeOutputItemAdded:
		// Initialize a new output item, or merge into an existing placeholder if present.
		var item *aggregatedItem
		if ev.Item != nil && ev.Item.ID != "" {
			item = a.outputItemsByID[ev.Item.ID]
		}

		if item == nil {
			item = newAggregatedItem()
			item.Status = "in_progress"
			a.outputItems[ev.OutputIndex] = append(a.outputItems[ev.OutputIndex], item)
		}

		if ev.Item != nil {
			item.ID = ev.Item.ID
			item.Type = ev.Item.Type
			item.Role = ev.Item.Role
			item.CallID = ev.Item.CallID
			item.Name = ev.Item.Name
			item.Namespace = ev.Item.Namespace
			item.Arguments.WriteString(ev.Item.Arguments)
			item.EncryptedContent = ev.Item.EncryptedContent
			item.Input = ev.Item.Input
			item.Action = ev.Item.Action

			if len(ev.Item.Summary) > 0 {
				for idx, s := range ev.Item.Summary {
					part := ensureSummaryPart(item, idx)
					part.Type = s.Type
					applyDoneText(part.Text, s.Text)
					part.Final = true
				}
			}
		}

		if item.ID != "" {
			a.outputItemsByID[item.ID] = item
		}

	case StreamEventTypeContentPartAdded:
		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item != nil {
			contentPart := newAggregatedContentPart()

			if ev.Part != nil {
				contentPart.Type = ev.Part.Type
				if ev.Part.Text != "" {
					contentPart.Text.WriteString(ev.Part.Text)
				}
				contentPart.Annotations = append([]Annotation(nil), ev.Part.Annotations...)
			}

			item.Content = append(item.Content, contentPart)
		}

	case StreamEventTypeOutputTextDelta:
		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item != nil {
			if ev.ContentIndex != nil && *ev.ContentIndex < len(item.Content) {
				item.Content[*ev.ContentIndex].Text.WriteString(ev.Delta)
			}
		}

	case StreamEventTypeOutputTextDone:
		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item != nil {
			if ev.ContentIndex != nil && *ev.ContentIndex < len(item.Content) && ev.Text != "" {
				applyDoneText(item.Content[*ev.ContentIndex].Text, ev.Text)
			}
		}

	case StreamEventTypeFunctionCallArgumentsDelta:
		// Find item by item_id
		if ev.ItemID != nil {
			if item := a.getItemForEvent(ev.OutputIndex, ev.ItemID); item != nil {
				item.Arguments.WriteString(ev.Delta)
			}
		}

	case StreamEventTypeFunctionCallArgumentsDone:
		// Find item and finalize arguments
		if ev.ItemID != nil {
			if item := a.getItemForEvent(ev.OutputIndex, ev.ItemID); item != nil {
				if ev.Name != "" {
					item.Name = ev.Name
				}

				if ev.Namespace != "" {
					item.Namespace = ev.Namespace
				}

				if ev.Arguments != "" {
					// Replace accumulated arguments with final version
					item.Arguments.Reset()
					item.Arguments.WriteString(ev.Arguments)
				}
			}
		}

	case StreamEventTypeCustomToolCallInputDelta:
		// Accumulate custom tool call input delta
		if ev.ItemID != nil {
			if item := a.getItemForEvent(ev.OutputIndex, ev.ItemID); item != nil {
				current := lo.FromPtr(item.Input)
				item.Input = lo.ToPtr(current + ev.Delta)
			}
		}

	case StreamEventTypeCustomToolCallInputDone:
		// Finalize custom tool call input
		if ev.ItemID != nil {
			if item := a.getItemForEvent(ev.OutputIndex, ev.ItemID); item != nil {
				if ev.Input != "" {
					item.Input = lo.ToPtr(ev.Input)
				}
			}
		}

	case StreamEventTypeReasoningSummaryPartAdded:
		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item == nil {
			item = newAggregatedItem()
			item.Type = "reasoning"

			item.Status = "in_progress"
			if ev.ItemID != nil && *ev.ItemID != "" {
				item.ID = *ev.ItemID
				a.outputItemsByID[item.ID] = item
			}

			a.outputItems[ev.OutputIndex] = append(a.outputItems[ev.OutputIndex], item)
		}

		summaryIndex := lo.FromPtr(ev.SummaryIndex)
		part := ensureSummaryPart(item, summaryIndex)

		if ev.Part != nil {
			if ev.Part.Type != "" {
				part.Type = ev.Part.Type
			}

			if ev.Part.Text != "" {
				part.Text.WriteString(ev.Part.Text)
			}
		}

	case StreamEventTypeReasoningSummaryPartDone:
		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item == nil {
			item = newAggregatedItem()
			item.Type = "reasoning"

			item.Status = "in_progress"
			if ev.ItemID != nil && *ev.ItemID != "" {
				item.ID = *ev.ItemID
				a.outputItemsByID[item.ID] = item
			}

			a.outputItems[ev.OutputIndex] = append(a.outputItems[ev.OutputIndex], item)
		}

		summaryIndex := lo.FromPtr(ev.SummaryIndex)
		part := ensureSummaryPart(item, summaryIndex)

		if ev.Part != nil {
			if ev.Part.Type != "" {
				part.Type = ev.Part.Type
			}

			if ev.Part.Text != "" {
				applyDoneText(part.Text, ev.Part.Text)
			}
		}

		part.Final = true

	case StreamEventTypeReasoningSummaryTextDelta:
		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item == nil {
			item = newAggregatedItem()
			item.Type = "reasoning"

			item.Status = "in_progress"
			if ev.ItemID != nil && *ev.ItemID != "" {
				item.ID = *ev.ItemID
				a.outputItemsByID[item.ID] = item
			}

			a.outputItems[ev.OutputIndex] = append(a.outputItems[ev.OutputIndex], item)
		}

		summaryIndex := lo.FromPtr(ev.SummaryIndex)
		part := ensureSummaryPart(item, summaryIndex)
		part.Text.WriteString(ev.Delta)

	case StreamEventTypeReasoningSummaryTextDone:
		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item == nil {
			item = newAggregatedItem()
			item.Type = "reasoning"

			item.Status = "in_progress"
			if ev.ItemID != nil && *ev.ItemID != "" {
				item.ID = *ev.ItemID
				a.outputItemsByID[item.ID] = item
			}

			a.outputItems[ev.OutputIndex] = append(a.outputItems[ev.OutputIndex], item)
		}

		summaryIndex := lo.FromPtr(ev.SummaryIndex)
		part := ensureSummaryPart(item, summaryIndex)
		applyDoneText(part.Text, ev.Text)
		part.Final = true

	case StreamEventTypeReasoningTextDelta:
		contentIndex := lo.FromPtr(ev.ContentIndex)
		if !validAggregatedContentIndex(contentIndex) {
			return
		}

		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item == nil {
			item = newAggregatedItem()
			item.Type = "reasoning"
			item.Status = "in_progress"
			if ev.ItemID != nil && *ev.ItemID != "" {
				item.ID = *ev.ItemID
				a.outputItemsByID[item.ID] = item
			}
			a.outputItems[ev.OutputIndex] = append(a.outputItems[ev.OutputIndex], item)
		}

		part := ensureContentPart(item, contentIndex)
		if part == nil {
			return
		}
		part.Type = "reasoning_text"
		part.Text.WriteString(ev.Delta)

	case StreamEventTypeReasoningTextDone:
		contentIndex := lo.FromPtr(ev.ContentIndex)
		if !validAggregatedContentIndex(contentIndex) {
			return
		}

		item := a.getItemForEvent(ev.OutputIndex, ev.ItemID)
		if item == nil {
			item = newAggregatedItem()
			item.Type = "reasoning"
			item.Status = "in_progress"
			if ev.ItemID != nil && *ev.ItemID != "" {
				item.ID = *ev.ItemID
				a.outputItemsByID[item.ID] = item
			}
			a.outputItems[ev.OutputIndex] = append(a.outputItems[ev.OutputIndex], item)
		}

		part := ensureContentPart(item, contentIndex)
		if part == nil {
			return
		}
		part.Type = "reasoning_text"
		applyDoneText(part.Text, ev.Text)

	case StreamEventTypeOutputItemDone:
		// Mark item as completed and update with final data
		if ev.Item != nil {
			item := a.outputItemsByID[ev.Item.ID]
			if item == nil {
				item = a.matchItemForOutputItemDone(ev)
			}
			if item == nil && ev.Item.Type == "web_search_call" {
				item = newAggregatedItem()
				item.ID = ev.Item.ID
				item.Type = ev.Item.Type
				a.appendNewItemInSlot(ev.OutputIndex, item)
				if item.ID != "" {
					a.outputItemsByID[item.ID] = item
				}
			}

			if item != nil {
				if item.ID == "" && ev.Item.ID != "" {
					item.ID = ev.Item.ID
					a.outputItemsByID[item.ID] = item
				}
				if item.Type == "" {
					item.Type = ev.Item.Type
				}
				if ev.Item.Action != nil {
					item.Action = ev.Item.Action
				}
				if ev.Item.Status != nil {
					item.Status = *ev.Item.Status
				}

				if item.Status == "" {
					item.Status = "completed"
				}

				// Update with final data if provided
				if ev.Item.Arguments != "" {
					item.Arguments.Reset()
					item.Arguments.WriteString(ev.Item.Arguments)
				}

				if ev.Item.Content != nil {
					for idx, contentItem := range ev.Item.Content.Items {
						part := ensureContentPart(item, idx)
						if part == nil {
							continue
						}
						if contentItem.Type != "" {
							part.Type = contentItem.Type
						}
						if contentItem.Text != nil {
							applyDoneText(part.Text, *contentItem.Text)
						}
						if contentItem.Annotations != nil {
							part.Annotations = append([]Annotation(nil), contentItem.Annotations...)
						}
					}
				}

				if len(ev.Item.Summary) > 0 {
					for idx, s := range ev.Item.Summary {
						part := ensureSummaryPart(item, idx)
						part.Type = s.Type
						applyDoneText(part.Text, s.Text)
						part.Final = true
					}
				}

				if ev.Item.EncryptedContent != nil {
					item.EncryptedContent = ev.Item.EncryptedContent
				}

				if ev.Item.Result != nil {
					item.Result = ev.Item.Result
				}
			}
		}

	case StreamEventTypeResponseCompleted:
		a.terminalSeen = true
		a.terminalUsage = nil
		if ev.Response != nil && ev.Response.Usage != nil {
			a.terminalUsage = ev.Response.Usage
		}
		a.applyResponseSnapshot(ev.Response)
		// The terminal event wins over a missing or stale in-progress status,
		// while explicit failed, incomplete, and canceled outcomes are preserved.
		if ev.Response == nil || ev.Response.Status == nil || a.status == "" || a.status == "in_progress" {
			a.status = "completed"
		}

	case StreamEventTypeResponseFailed:
		a.terminalSeen = true
		a.terminalUsage = nil
		if ev.Response != nil && ev.Response.Usage != nil {
			a.terminalUsage = ev.Response.Usage
		}
		a.applyResponseSnapshot(ev.Response)
		if ev.Response == nil || ev.Response.Status == nil {
			a.status = "failed"
		}

	case StreamEventTypeResponseCancelled:
		a.terminalSeen = true
		a.terminalUsage = nil
		if ev.Response != nil && ev.Response.Usage != nil {
			a.terminalUsage = ev.Response.Usage
		}
		a.applyResponseSnapshot(ev.Response)
		if ev.Response == nil || ev.Response.Status == nil {
			a.status = "canceled"
		}

	case StreamEventTypeResponseIncomplete:
		a.terminalSeen = true
		a.terminalUsage = nil
		if ev.Response != nil && ev.Response.Usage != nil {
			a.terminalUsage = ev.Response.Usage
		}
		a.applyResponseSnapshot(ev.Response)
		if ev.Response == nil || ev.Response.Status == nil {
			a.status = "incomplete"
		}

	case StreamEventTypeError:
		a.status = "failed"
		if ev.Error != nil {
			a.responseError = ev.Error
		} else {
			detail := &Error{
				Code:    ev.Code,
				Message: ev.Message,
				Param:   lo.FromPtr(ev.Param),
			}
			if detail.Code == "" && detail.Message == "" && detail.Param == "" {
				detail.Message = "stream error"
			}
			a.responseError = detail
		}
	}
}

func (a *streamAggregator) applyResponseSnapshot(response *Response) {
	if response == nil {
		return
	}
	// A terminal snapshot may add search sources after output_item.done, or
	// contain a web_search_call that was never emitted as a stream item.
	// Match by ID to keep the output slots already published in the stream.
	for idx, final := range response.Output {
		if final.Type != "web_search_call" {
			continue
		}

		item := a.outputItemsByID[final.ID]
		if item == nil {
			item = a.matchSnapshotWebSearchItem(idx, final)
		}
		if item == nil {
			item = newAggregatedItem()
			item.ID = final.ID
			item.Type = final.Type
			item.Status = lo.FromPtr(final.Status)
			if item.Status == "" {
				item.Status = "completed"
			}
			item.Action = mergeWebSearchAction(nil, final.Action)
			a.appendNewItemInSlot(idx, item)
			if item.ID != "" {
				a.outputItemsByID[item.ID] = item
			}
			continue
		}

		if item.ID == "" && final.ID != "" {
			item.ID = final.ID
			a.outputItemsByID[item.ID] = item
		}
		if item.Type == final.Type && final.Action != nil {
			item.Action = mergeWebSearchAction(item.Action, final.Action)
		}
	}

	if response.ID != "" {
		a.responseID = response.ID
	}
	if response.Model != "" {
		a.model = response.Model
	}
	if response.CreatedAt != 0 {
		a.createdAt = response.CreatedAt
	}
	if response.PreviousResponseID != nil {
		a.previousResponseID = response.PreviousResponseID
	}
	if response.Status != nil {
		a.status = *response.Status
	}
	if response.Usage != nil {
		a.usage = response.Usage
	}
	if response.Error != nil {
		a.responseError = response.Error
	}
	if response.IncompleteDetails != nil {
		a.incompleteDetails = response.IncompleteDetails
	}
}

// buildResponse builds the final Response object from aggregated state.
// This is used by responsesInboundStream to build the response.completed event.
func (a *streamAggregator) buildResponse() *Response {
	// Build output items
	output := make([]Item, 0, len(a.outputItems))

	// Sort by output index
	maxIndex := 0
	for idx := range a.outputItems {
		if idx > maxIndex {
			maxIndex = idx
		}
	}

	for i := 0; i <= maxIndex; i++ {
		items, ok := a.outputItems[i]
		if !ok || len(items) == 0 {
			continue
		}

		for _, item := range items {
			switch item.Type {
			case "message":
				// Convert aggregated content parts to []Item for Content.Items
				contentItems := make([]Item, 0, len(item.Content))
				for _, cp := range item.Content {
					text := cp.Text.String()
					contentItems = append(contentItems, Item{
						Type:        cp.Type,
						Text:        &text,
						Annotations: append([]Annotation(nil), cp.Annotations...),
					})
				}

				output = append(output, Item{
					ID:     item.ID,
					Type:   item.Type,
					Role:   item.Role,
					Status: lo.ToPtr(item.Status),
					Content: &Input{
						Items: contentItems,
					},
				})

			case "function_call":
				output = append(output, Item{
					ID:        item.ID,
					Type:      item.Type,
					Status:    lo.ToPtr(item.Status),
					CallID:    item.CallID,
					Name:      item.Name,
					Namespace: item.Namespace,
					Arguments: item.Arguments.String(),
				})

			case "custom_tool_call":
				output = append(output, Item{
					ID:     item.ID,
					Type:   item.Type,
					Status: lo.ToPtr(item.Status),
					CallID: item.CallID,
					Name:   item.Name,
					Input:  item.Input,
				})

			case "reasoning":
				{
					var summary []ReasoningSummary
					var content *Input

					if len(item.SummaryParts) > 0 {
						maxSummaryIndex := -1
						for idx := range item.SummaryParts {
							if idx > maxSummaryIndex {
								maxSummaryIndex = idx
							}
						}

						summary = make([]ReasoningSummary, 0, maxSummaryIndex+1)
						for idx := 0; idx <= maxSummaryIndex; idx++ {
							sp, ok := item.SummaryParts[idx]
							if !ok || sp == nil {
								summary = append(summary, ReasoningSummary{Type: "summary_text", Text: ""})
								continue
							}

							summaryType := sp.Type
							if summaryType == "" {
								summaryType = "summary_text"
							}

							var text string
							if sp.Text != nil {
								text = sp.Text.String()
							}

							summary = append(summary, ReasoningSummary{Type: summaryType, Text: text})
						}
					}

					if len(item.Content) > 0 {
						contentItems := make([]Item, 0, len(item.Content))
						for _, part := range item.Content {
							text := part.Text.String()
							contentType := part.Type
							if contentType == "" {
								contentType = "reasoning_text"
							}
							contentItems = append(contentItems, Item{Type: contentType, Text: &text})
						}
						content = &Input{Items: contentItems}
					}

					output = append(output, Item{
						ID:               item.ID,
						Type:             item.Type,
						Status:           lo.ToPtr(item.Status),
						Summary:          summary,
						Content:          content,
						EncryptedContent: item.EncryptedContent,
					})
				}

			case "image_generation_call":
				output = append(output, Item{
					ID:     item.ID,
					Type:   item.Type,
					Status: lo.ToPtr(item.Status),
					CallID: item.CallID,
					Result: item.Result,
				})

			case "compaction", "compaction_summary":
				output = append(output, Item{
					ID:               item.ID,
					Type:             item.Type,
					EncryptedContent: item.EncryptedContent,
				})

			default:
				// Generic item
				output = append(output, Item{
					ID:     item.ID,
					Type:   item.Type,
					Status: lo.ToPtr(item.Status),
					Role:   item.Role,
					Action: item.Action,
				})
			}
		}
	}

	return &Response{
		Object:             "response",
		ID:                 a.responseID,
		Model:              a.model,
		CreatedAt:          a.createdAt,
		Status:             lo.ToPtr(a.status),
		Output:             output,
		Usage:              a.usage,
		PreviousResponseID: a.previousResponseID,
		Error:              a.responseError,
		IncompleteDetails:  a.incompleteDetails,
	}
}
