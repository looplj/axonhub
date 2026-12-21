package anthropic

import "github.com/looplj/axonhub/llm"

// Usage represents usage information in Anthropic format.
// Total input tokens in a request is the summation of input_tokens, cache_creation_input_tokens, and cache_read_input_tokens.
type Usage struct {
	// The number of input tokens which were used to bill.
	InputTokens int64 `json:"input_tokens"`

	// The number of output tokens which were used.
	OutputTokens int64 `json:"output_tokens"`

	// The number of input tokens used to create the cache entry.
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`

	// The number of input tokens read from the cache.
	CacheReadInputTokens int64 `json:"cache_read_input_tokens"`

	// CacheCreation is the breakdown of cached tokens by TTL
	CacheCreation CacheCreation `json:"cache_creation"`

	// Available options: standard, priority, batch
	ServiceTier string `json:"service_tier,omitempty"`

	// ServerToolUse reports server-side tool usage for the response.
	ServerToolUse *ServerToolUse `json:"server_tool_use,omitempty"`

	// OutputTokensDetails is the breakdown of output tokens.
	OutputTokensDetails *OutputTokensDetails `json:"output_tokens_details,omitempty"`

	// InferenceGeo is the geographic region inferred for the request.
	InferenceGeo string `json:"inference_geo,omitempty"`

	// Speed is the inference speed mode reported for the request.
	Speed string `json:"speed,omitempty"`

	// For moonshot anthropic endpoint, it uses cached tokens instead of cache read input tokens.
	CachedTokens int64 `json:"cached_tokens,omitempty"`

	// Cost is the request cost calculated by AxonHub from channel model prices.
	Cost *float64 `json:"cost,omitempty"`
}

type ServerToolUse struct {
	WebSearchRequests int64 `json:"web_search_requests"`
	WebFetchRequests  int64 `json:"web_fetch_requests"`
}

type OutputTokensDetails struct {
	ThinkingTokens int64 `json:"thinking_tokens"`
}

type CacheCreation struct {
	Ephemeral5mInputTokens int64 `json:"ephemeral_5m_input_tokens"`
	Ephemeral1hInputTokens int64 `json:"ephemeral_1h_input_tokens"`
}

// https://docs.claude.com/en/api/messages#response-usage
// convertToLlmUsage converts Anthropic Usage to unified Usage format.
// The platformType parameter determines how cache tokens are calculated:
// - For Anthropic official (direct, bedrock, vertex): input_tokens does NOT include cached tokens
// - For Moonshot: input_tokens INCLUDES cached tokens.
func convertToLlmUsage(usage *Usage, platformType PlatformType) *llm.Usage {
	if usage == nil {
		return nil
	}

	// Handle moonshot's cached_tokens field
	if usage.CachedTokens > 0 && usage.CacheCreationInputTokens == 0 {
		usage.CacheReadInputTokens = usage.CachedTokens
	}

	var promptTokens int64

	// Different calculation logic based on platform type
	//nolint:exhaustive
	switch platformType {
	case PlatformMoonshot:
		// Moonshot may return InputTokens as a net billed amount (can be negative with cache discounts),
		// or as the standard positive count. We handle both formats.
		if usage.InputTokens < 0 && usage.CacheReadInputTokens > 0 {
			promptTokens = usage.InputTokens + 2*usage.CacheReadInputTokens
		} else if usage.InputTokens >= 0 && usage.CacheReadInputTokens > 0 && usage.InputTokens < usage.CacheReadInputTokens {
			promptTokens = usage.InputTokens + usage.CacheReadInputTokens
		} else {
			promptTokens = usage.InputTokens
		}
	default:
		// For Anthropic official (direct, bedrock, vertex) or other platform: InputTokens does NOT include cached tokens
		// Total input tokens = input_tokens + cache_creation_input_tokens + cache_read_input_tokens
		promptTokens = usage.InputTokens + usage.CacheCreationInputTokens + usage.CacheReadInputTokens
	}

	u := llm.Usage{
		PromptTokens:            promptTokens,
		CompletionTokens:        usage.OutputTokens,
		CompletionTokensDetails: &llm.CompletionTokensDetails{},
		TotalTokens:             promptTokens + usage.OutputTokens,
	}

	if usage.CacheReadInputTokens > 0 || usage.CacheCreationInputTokens > 0 ||
		usage.CacheCreation.Ephemeral5mInputTokens > 0 || usage.CacheCreation.Ephemeral1hInputTokens > 0 {
		u.PromptTokensDetails = &llm.PromptTokensDetails{
			CachedTokens:           usage.CacheReadInputTokens,
			WriteCachedTokens:      usage.CacheCreationInputTokens,
			WriteCached5MinTokens:  usage.CacheCreation.Ephemeral5mInputTokens,
			WriteCached1HourTokens: usage.CacheCreation.Ephemeral1hInputTokens,
		}
	}

	if usage.ServerToolUse != nil {
		u.ServerToolUse = &llm.ServerToolUseDetails{
			WebSearchRequests: usage.ServerToolUse.WebSearchRequests,
			WebFetchRequests:  usage.ServerToolUse.WebFetchRequests,
		}
	}

	if usage.OutputTokensDetails != nil {
		u.OutputTokensDetails = &llm.OutputTokensDetails{
			ThinkingTokens: usage.OutputTokensDetails.ThinkingTokens,
		}
	}

	u.InferenceGeo = usage.InferenceGeo
	u.Speed = usage.Speed

	return &u
}

func convertToAnthropicUsage(llmUsage *llm.Usage) *Usage {
	usage := &Usage{
		InputTokens:  llmUsage.PromptTokens,
		OutputTokens: llmUsage.CompletionTokens,
		Cost:         llmUsage.Cost,
	}

	// Map detailed token information from unified model to Anthropic format
	if llmUsage.PromptTokensDetails != nil {
		usage.CacheReadInputTokens = llmUsage.PromptTokensDetails.CachedTokens
		usage.CacheCreationInputTokens = llmUsage.PromptTokensDetails.WriteCachedTokens
		usage.CacheCreation = CacheCreation{
			Ephemeral5mInputTokens: llmUsage.PromptTokensDetails.WriteCached5MinTokens,
			Ephemeral1hInputTokens: llmUsage.PromptTokensDetails.WriteCached1HourTokens,
		}
		usage.InputTokens -= (usage.CacheReadInputTokens + usage.CacheCreationInputTokens)
	}

	// Note: Anthropic doesn't have a direct equivalent for reasoning tokens in their current API
	// but we can store it in cache_creation_input_tokens as a workaround if needed
	if llmUsage.CompletionTokensDetails != nil {
		// For now, we don't map reasoning tokens as Anthropic doesn't have a direct field
		// This could be extended in the future if Anthropic adds support
	}

	if llmUsage.ServerToolUse != nil {
		usage.ServerToolUse = &ServerToolUse{
			WebSearchRequests: llmUsage.ServerToolUse.WebSearchRequests,
			WebFetchRequests:  llmUsage.ServerToolUse.WebFetchRequests,
		}
	}

	if llmUsage.OutputTokensDetails != nil {
		usage.OutputTokensDetails = &OutputTokensDetails{
			ThinkingTokens: llmUsage.OutputTokensDetails.ThinkingTokens,
		}
	}

	usage.InferenceGeo = llmUsage.InferenceGeo
	usage.Speed = llmUsage.Speed

	return usage
}
