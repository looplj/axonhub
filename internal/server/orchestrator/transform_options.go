package orchestrator

import (
	"maps"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
)

// applyTransformOptions applies channel transform options to create a new llm.Request.
// It creates a new request instead of modifying the original one.
func applyTransformOptions(req *llm.Request, channelSettings *objects.ChannelSettings) *llm.Request {
	result, _ := applyTransformOptionsWithStatus(req, channelSettings)
	return result
}

// applyTransformOptionsWithStatus applies channel transform options and reports
// whether historical images were actually pruned from the message list.
func applyTransformOptionsWithStatus(req *llm.Request, channelSettings *objects.ChannelSettings) (*llm.Request, bool) {
	if channelSettings == nil {
		return req, false
	}

	transformOptions := channelSettings.TransformOptions
	hasMaxImages := transformOptions.MaxImages != nil && *transformOptions.MaxImages > 0

	if !transformOptions.ForceArrayInstructions &&
		!transformOptions.ForceArrayInputs &&
		!transformOptions.ForceArrayStop &&
		!transformOptions.ReplaceDeveloperRoleWithSystem &&
		!hasMaxImages {
		return req, false
	}

	var (
		prunedMessages []llm.Message
		prunedImages   bool
	)
	if hasMaxImages {
		maxImages := *transformOptions.MaxImages
		batchSize := defaultImagePruneBatchSize(maxImages)
		if transformOptions.ImagePruneBatchSize != nil && *transformOptions.ImagePruneBatchSize >= 1 {
			batchSize = *transformOptions.ImagePruneBatchSize
		}
		prunedMessages, prunedImages = pruneHistoricalImages(req.Messages, maxImages, batchSize)
	}

	if !transformOptions.ForceArrayInstructions &&
		!transformOptions.ForceArrayInputs &&
		!transformOptions.ForceArrayStop &&
		!transformOptions.ReplaceDeveloperRoleWithSystem &&
		!prunedImages {
		return req, false
	}

	newReq := *req
	if prunedImages {
		newReq.Messages = prunedMessages
	}

	if transformOptions.ForceArrayInstructions {
		newReq.TransformOptions.ArrayInstructions = lo.ToPtr(true)
	}

	if transformOptions.ForceArrayInputs {
		newReq.TransformOptions.ArrayInputs = lo.ToPtr(true)
	}

	if transformOptions.ForceArrayStop {
		newReq.Stop = forceArrayStop(newReq.Stop)

		// Legacy /v1/completions requests keep their stop value in Completion.Stop,
		// which the outbound completion transformer reads instead of req.Stop.
		if newReq.Completion != nil {
			completion := *newReq.Completion
			completion.Stop = forceArrayStop(completion.Stop)
			newReq.Completion = &completion
		}
	}

	if transformOptions.ReplaceDeveloperRoleWithSystem {
		newReq.Messages = replaceDeveloperRoleWithSystem(newReq.Messages)
	}

	return &newReq, prunedImages
}

// applyModelDefaultMaxTokens copies the catalog model output limit onto the
// request so Anthropic outbound conversion can use it as max_tokens when the
// client omitted an output cap. Other outbound formats leave max_tokens unset.
func applyModelDefaultMaxTokens(req *llm.Request, candidate *ChannelModelsCandidate, outboundFormat llm.APIFormat) *llm.Request {
	if req == nil || candidate == nil || candidate.DefaultMaxTokens <= 0 {
		return req
	}

	if outboundFormat != llm.APIFormatAnthropicMessage {
		return req
	}

	if req.MaxTokens != nil || req.MaxCompletionTokens != nil {
		return req
	}

	if req.TransformOptions.DefaultMaxTokens != nil {
		return req
	}

	newReq := *req
	newReq.TransformOptions.DefaultMaxTokens = lo.ToPtr(candidate.DefaultMaxTokens)

	return &newReq
}

// applyReasoningEffortMapping applies the channel's reasoning effort mapping to the
// unified request before the outbound transformer runs, so the mapping affects every
// outbound protocol (chat completions, responses, messages) uniformly, regardless of
// which client the request came from.
func applyReasoningEffortMapping(req *llm.Request, channelSettings *objects.ChannelSettings) *llm.Request {
	if req == nil || channelSettings == nil {
		return req
	}

	// With thinking.type=between_tools the Anthropic inbound keeps the unified effort at
	// "none" (thinking is off for other protocols) and records the native effort only in
	// TransformerMetadata, so map that value instead and leave ReasoningEffort as is.
	source := req.ReasoningEffort
	nativeOnly := false
	if source == llm.ReasoningEffortNone && req.TransformerMetadata != nil {
		thinkingType, _ := req.TransformerMetadata[anthropic.TransformerMetadataKeyThinkingType].(string)
		if effort, ok := req.TransformerMetadata[anthropic.TransformerMetadataKeyOutputConfigEffort].(string); ok && thinkingType == "between_tools" && effort != "" {
			source = effort
			nativeOnly = true
		}
	}

	mapped := llm.ApplyReasoningEffortMapping(source, channelSettings.TransformOptions.ReasoningEffortMapping)
	if mapped == source {
		return req
	}

	newReq := *req

	// The Anthropic inbound records the client's native output_config.effort in
	// TransformerMetadata and the outbound transformer rebuilds the upstream request
	// from that marker, so it must follow the mapped value or the mapping would never
	// reach messages-protocol channels. Clone the map first: the shallow request copy
	// still shares it with the original request.
	if _, ok := newReq.TransformerMetadata[anthropic.TransformerMetadataKeyOutputConfigEffort]; ok {
		metadata := make(map[string]any, len(newReq.TransformerMetadata))
		maps.Copy(metadata, newReq.TransformerMetadata)

		metadata[anthropic.TransformerMetadataKeyOutputConfigEffort] = mapped
		newReq.TransformerMetadata = metadata
	}

	if !nativeOnly {
		newReq.ReasoningEffort = mapped
	}

	return &newReq
}

// forceArrayStop rewrites a single stop sequence into the array form.
// OpenAI accepts both forms, but strict OpenAI-compatible upstreams reject the
// string form with HTTP 400, so such channels can opt into the array form.
func forceArrayStop(stop *llm.Stop) *llm.Stop {
	if stop == nil || stop.Stop == nil {
		return stop
	}

	return &llm.Stop{MultipleStop: []string{*stop.Stop}}
}

// replaceDeveloperRoleWithSystem replaces developer role with system in messages.
func replaceDeveloperRoleWithSystem(messages []llm.Message) []llm.Message {
	if len(messages) == 0 {
		return messages
	}

	replaced := false

	result := make([]llm.Message, len(messages))
	for i, msg := range messages {
		if strings.EqualFold(msg.Role, "developer") {
			msg.Role = "system"
			replaced = true
		}

		result[i] = msg
	}

	if !replaced {
		return messages
	}

	return result
}

const prunedImagePlaceholderText = "[Image removed: earlier image omitted]"

func defaultImagePruneBatchSize(maxImages int) int {
	return max(1, maxImages/4)
}

type messageImagePartLoc struct {
	msgIdx  int
	partIdx int
}

// pruneHistoricalImages replaces earlier historical image_url parts with a
// constant text placeholder when total images exceed maxImages.
//
// Only images in messages at or before the last assistant turn are eligible
// for removal, so a single-turn request whose latest turn already exceeds
// maxImages is never silently truncated. When batchSize > 1, drops advance in
// fixed multiples of batchSize (clamped to available historical images) so
// consecutive image-bearing turns keep an identical prompt prefix for caching.
func pruneHistoricalImages(messages []llm.Message, maxImages, batchSize int) ([]llm.Message, bool) {
	if maxImages <= 0 || len(messages) == 0 {
		return messages, false
	}
	if batchSize <= 1 {
		batchSize = 1
	}
	if batchSize > maxImages {
		batchSize = maxImages
	}

	lastAssistantIdx := -1
	var locs []messageImagePartLoc
	for i, msg := range messages {
		if strings.EqualFold(msg.Role, "assistant") {
			lastAssistantIdx = i
		}
		for j, part := range msg.Content.MultipleContent {
			if part.Type == "image_url" {
				locs = append(locs, messageImagePartLoc{msgIdx: i, partIdx: j})
			}
		}
	}

	total := len(locs)
	if total <= maxImages {
		return messages, false
	}

	historicalCount := 0
	for _, loc := range locs {
		if loc.msgIdx <= lastAssistantIdx {
			historicalCount++
		}
	}
	currentTurnCount := total - historicalCount
	if currentTurnCount > maxImages {
		return messages, false
	}

	excess := total - maxImages
	drop := ((excess + batchSize - 1) / batchSize) * batchSize
	if drop > historicalCount {
		drop = historicalCount
	}
	if drop <= 0 {
		return messages, false
	}

	result := make([]llm.Message, len(messages))
	copy(result, messages)

	clonedMsg := make([]bool, len(messages))
	for i := range drop {
		loc := locs[i]
		if !clonedMsg[loc.msgIdx] {
			parts := make([]llm.MessageContentPart, len(result[loc.msgIdx].Content.MultipleContent))
			copy(parts, result[loc.msgIdx].Content.MultipleContent)
			result[loc.msgIdx].Content.MultipleContent = parts
			clonedMsg[loc.msgIdx] = true
		}
		original := result[loc.msgIdx].Content.MultipleContent[loc.partIdx]
		result[loc.msgIdx].Content.MultipleContent[loc.partIdx] = llm.MessageContentPart{
			Type:         "text",
			Text:         lo.ToPtr(prunedImagePlaceholderText),
			CacheControl: original.CacheControl,
		}
	}

	return result, true
}
