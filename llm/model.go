package llm

import (
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strconv"
	"strings"

	"github.com/looplj/axonhub/llm/httpclient"
)

var (
	DoneStreamEvent = httpclient.StreamEvent{
		Data: []byte("[DONE]"),
	}

	DoneResponse = &Response{
		Object: "[DONE]",
	}

	// ErrStreamIncomplete means a streaming response ended without a protocol
	// terminal event. Pipelines may retry it only before meaningful output is
	// committed to the caller.
	ErrStreamIncomplete = errors.New("stream ended without terminal event")

	// ErrEmptyResponse means a streaming response completed without meaningful
	// content. Pipelines may retry it before content is committed.
	ErrEmptyResponse = errors.New("empty response detected")
)

// Request is the unified llm request model for AxonHub, to keep compatibility with major app and framework.
// It choose to base on the OpenAI chat completion request, but add some extra fields to support more features.
// All the fields except `Embedding`, `Rerank`, and other helper fields is for chat type request.
//
// Common fields used by all request types (chat, completion, embedding, etc.):
//   - Model: the model ID (required for all requests)
//   - Stream: whether to stream the response
//   - StreamOptions: options for streaming responses
//   - User: end-user identifier for abuse detection
//
// Request-type-specific fields are stored in dedicated sub-structs:
//   - Embedding: EmbeddingRequest for embedding requests
//   - Rerank: RerankRequest for rerank requests
//   - Image: ImageRequest for image generation requests
//   - Video: VideoRequest for video generation requests
//   - Compact: CompactRequest for compact requests
//   - Completion: CompletionRequest for legacy completion requests
type Request struct {
	// Messages is a list of messages to send to the llm model.
	Messages []Message `json:"messages" validator:"required,min=1"`

	// Model is the model ID used to generate the response.
	Model string `json:"model" validator:"required"`

	// Number between -2.0 and 2.0. Positive values penalize new tokens based on
	// their existing frequency in the text so far, decreasing the model's likelihood
	// to repeat the same line verbatim.
	//
	// See [OpenAI's
	// documentation](https://platform.openai.com/docs/api-reference/parameter-details)
	// for more information.
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`

	// Whether to return log probabilities of the output tokens or not. If true,
	// returns the log probabilities of each output token returned in the `content` of
	// `message`.
	Logprobs *bool `json:"logprobs,omitempty"`

	// An upper bound for the number of tokens that can be generated for a completion,
	// including visible output tokens and
	// [reasoning tokens](https://platform.openai.com/docs/guides/reasoning).
	MaxCompletionTokens *int64 `json:"max_completion_tokens,omitempty"`

	// The maximum number of [tokens](/tokenizer) that can be generated in the chat
	// completion. This value can be used to control
	// [costs](https://openai.com/api/pricing/) for text generated via API.
	//
	// This value is now deprecated in favor of `max_completion_tokens`, and is not
	// compatible with
	// [o-series models](https://platform.openai.com/docs/guides/reasoning).
	MaxTokens *int64 `json:"max_tokens,omitempty"`

	// How many chat completion choices to generate for each input message. Note that
	// you will be charged based on the number of generated tokens across all of the
	// choices. Keep `n` as `1` to minimize costs.
	// NOTE: Not supported, always 1.
	// N *int64 `json:"n,omitempty"`

	// Number between -2.0 and 2.0. Positive values penalize new tokens based on
	// whether they appear in the text so far, increasing the model's likelihood to
	// talk about new topics.
	PresencePenalty *float64 `json:"presence_penalty,omitempty"`

	// This feature is in Beta. If specified, our system will make a best effort to
	// sample deterministically, such that repeated requests with the same `seed` and
	// parameters should return the same result. Determinism is not guaranteed, and you
	// should refer to the `system_fingerprint` response parameter to monitor changes
	// in the backend.
	Seed *int64 `json:"seed,omitempty"`

	// Whether or not to store the output of this chat completion request for use in
	// our [model distillation](https://platform.openai.com/docs/guides/distillation)
	// or [evals](https://platform.openai.com/docs/guides/evals) products.
	//
	// Supports text and image inputs. Note: image inputs over 10MB will be dropped.
	Store *bool `json:"store,omitzero"`

	// What sampling temperature to use, between 0 and 2. Higher values like 0.8 will
	// make the output more random, while lower values like 0.2 will make it more
	// focused and deterministic. We generally recommend altering this or `top_p` but
	// not both.
	Temperature *float64 `json:"temperature,omitempty"`

	// An integer between 0 and 20 specifying the number of most likely tokens to
	// return at each token position, each with an associated log probability.
	// `logprobs` must be set to `true` if this parameter is used.
	TopLogprobs *int64 `json:"top_logprobs,omitzero"`

	// An alternative to sampling with temperature, called nucleus sampling, where the
	// model considers the results of the tokens with top_p probability mass. So 0.1
	// means only the tokens comprising the top 10% probability mass are considered.
	//
	// We generally recommend altering this or `temperature` but not both.
	TopP *float64 `json:"top_p,omitempty"`

	// Used by OpenAI to cache responses for similar requests to optimize your cache
	// hit rates. Replaces the `user` field.
	// [Learn more](https://platform.openai.com/docs/guides/prompt-caching).
	PromptCacheKey *string `json:"prompt_cache_key,omitzero"`

	// The unique ID of the previous response for multi-turn Responses API requests.
	PreviousResponseID *string `json:"previous_response_id,omitempty"`

	// A stable identifier used to help detect users of your application that may be
	// violating OpenAI's usage policies. The IDs should be a string that uniquely
	// identifies each user. We recommend hashing their username or email address, in
	// order to avoid sending us any identifying information.
	// [Learn more](https://platform.openai.com/docs/guides/safety-best-practices#safety-identifiers).
	SafetyIdentifier *string `json:"safety_identifier,omitzero"`

	// This field is being replaced by `safety_identifier` and `prompt_cache_key`. Use
	// `prompt_cache_key` instead to maintain caching optimizations. A stable
	// identifier for your end-users. Used to boost cache hit rates by better bucketing
	// similar requests and to help OpenAI detect and prevent abuse.
	// [Learn more](https://platform.openai.com/docs/guides/safety-best-practices#safety-identifiers).
	User *string `json:"user,omitempty"`

	// Parameters for audio output. Required when audio output is requested with
	// `modalities: ["audio"]`.
	// [Learn more](https://platform.openai.com/docs/guides/audio).
	// TODO
	// Audio ChatCompletionAudioParam `json:"audio,omitzero"`

	// Modify the likelihood of specified tokens appearing in the completion.
	//
	// Accepts a JSON object that maps tokens (specified by their token ID in the
	// tokenizer) to an associated bias value from -100 to 100. Mathematically, the
	// bias is added to the logits generated by the model prior to sampling. The exact
	// effect will vary per model, but values between -1 and 1 should decrease or
	// increase likelihood of selection; values like -100 or 100 should result in a ban
	// or exclusive selection of the relevant token.
	LogitBias map[string]int64 `json:"logit_bias,omitempty"`

	// Set of 16 key-value pairs that can be attached to an object. This can be useful
	// for storing additional information about the object in a structured format, and
	// querying for objects via API or the dashboard.
	//
	// Keys are strings with a maximum length of 64 characters. Values are strings with
	// a maximum length of 512 characters.
	Metadata map[string]string `json:"metadata,omitempty"`

	// Output types that you would like the model to generate. Most models are capable
	// of generating text, which is the default:
	//
	// `["text"]`
	// To generate audio, you can use:
	// `["text", "audio"]`
	// To generate image, you can use:
	// `["text", "image"]`
	// Please note that not all models support audio and image generation.
	// Any of "text", "audio", "image".
	Modalities []string `json:"modalities,omitempty"`

	// Controls effort on reasoning for reasoning models. Unified levels: "none",
	// "minimal", "low", "medium", "high", "xhigh", "max" (see llm/reasoning.go).
	// Outbound transformers map these to their native representation; unknown
	// values pass through verbatim so unsupported levels surface upstream errors.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`

	// Reasoning budget for reasoning models.
	// Help fields， will not be sent to the llm service.
	ReasoningBudget *int64 `json:"reasoning_budget,omitempty"`

	// Summary type for reasoning models ("auto", "concise", "detailed").
	// Help fields, will not be sent to the llm service.
	ReasoningSummary *string `json:"reasoning_summary,omitempty"`

	// Specifies the processing type used for serving the request.
	ServiceTier *string `json:"service_tier,omitempty"`

	// Not supported with latest reasoning models `o3` and `o4-mini`.
	//
	// Up to 4 sequences where the API will stop generating further tokens. The
	// returned text will not contain the stop sequence.
	Stop *Stop `json:"stop,omitempty"` // string or []string

	// Stream indicates whether to stream the response.
	// This is a common field used by all request types (chat, completion, etc.).
	Stream *bool `json:"stream,omitempty"`

	// StreamOptions specifies options for streaming responses.
	// This is a common field used by all request types (chat, completion, etc.).
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`

	// Static predicted output content, such as the content of a text file that is
	// being regenerated.
	// TODO
	// Prediction ChatCompletionPredictionContentParam `json:"prediction,omitempty"`

	// Whether to enable
	// [parallel function calling](https://platform.openai.com/docs/guides/function-calling#configuring-parallel-function-calling)
	// during tool use.
	ParallelToolCalls *bool       `json:"parallel_tool_calls,omitempty"`
	Tools             []Tool      `json:"tools,omitempty"`
	ToolChoice        *ToolChoice `json:"tool_choice,omitempty"`

	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`

	// Constrains the verbosity of the model's response. Lower values will result in
	// more concise responses, while higher values will result in more verbose
	// responses. Currently supported values are `low`, `medium`, and `high`.
	//
	// Any of "low", "medium", "high".
	Verbosity *string `json:"verbosity,omitempty"`

	// Help fields， will not be sent to the llm service.

	// ExtraBody is helpful to extend the request for different providers.
	// It will not be sent to the OpenAI server.
	ExtraBody json.RawMessage `json:"extra_body,omitempty"`

	// Embedding is the embedding request, will be set if the request is embedding request.
	Embedding *EmbeddingRequest `json:"embedding,omitempty"`

	// Rerank is the rerank request, will be set if the request is rerank request.
	Rerank *RerankRequest `json:"rerank,omitempty"`

	// SystemOne is the System One request, will be set if the request is System One request.
	SystemOne *SystemOneRequest `json:"systemone,omitempty"`

	// Image is the image request, will be set if the request is image request.
	Image *ImageRequest `json:"image,omitempty"`

	// Video is the video request, will be set if the request is video request.
	Video *VideoRequest `json:"video,omitempty"`

	// Compact is the compact request, will be set if the request is compact request.
	Compact *CompactRequest `json:"compact,omitempty"`

	// Completion is the completion request, will be set if the request is completion request.
	Completion *CompletionRequest `json:"completion,omitempty"`

	// Speech is the text-to-speech (TTS) request, will be set if the request is a speech request.
	Speech *SpeechRequest `json:"speech,omitempty"`

	// Transcription is the speech-to-text (STT) transcription request, will be set if the request is a transcription request.
	Transcription *TranscriptionRequest `json:"transcription,omitempty"`

	// Translation is the speech-to-text (STT) translation request, will be set if the request is a translation request.
	Translation *TranslationRequest `json:"translation,omitempty"`

	// Moderation is the standalone /v1/moderations request payload.
	Moderation *ModerationRequest `json:"moderation_request,omitempty"`

	// AlphaSearch is the raw Codex/CPA /v1/alpha/search request payload.
	AlphaSearch *AlphaSearchRequest `json:"alpha_search_request,omitempty"`

	// Decisions is the raw OpenAI /v1/decisions request payload.
	Decisions *DecisionsRequest `json:"decisions_request,omitempty"`

	// RawRequest is the raw request from the client.
	RawRequest *httpclient.Request `json:"raw_request,omitempty"`

	// RequestType is the original inbound request type from the client.
	// e.g. the request from the chat/completions endpoint is in the chat type.
	// if it is embedding request, it will be embedding.
	// Treat as chat request if it is empty.
	RequestType RequestType `json:"request_type,omitempty"`

	// APIFormat is the original inbound API format of the request.
	// e.g. the request from the chat/completions endpoint is in the openai/chat_completion format.
	APIFormat APIFormat `json:"api_format,omitempty"`

	// TransformOptions specifies the common transform options for the request.
	TransformOptions TransformOptions `json:"transform_options,omitzero"`

	// TransformerMetadata stores transformer-specific metadata for preserving format during transformations.
	// This is a help field and will not be sent to the llm service.
	// Keys used:
	// - "include": []string - additional output data to include in the model response
	// - "max_tool_calls": *int64 - maximum number of total calls to built-in tools
	// - "prompt_cache_key": *string - string key used by OpenAI to cache responses
	// - "prompt_cache_retention": *string - retention policy for the prompt cache ("in-memory", "24h")
	// - "truncation": *string - truncation strategy ("auto", "disabled")
	// - "include_obfuscation": *bool - whether to enable stream obfuscation (Responses API specific)
	TransformerMetadata map[string]any `json:"transformer_metadata,omitempty"`

	// ProviderExtensions stores provider/API-format private sidecar data.
	// It is intentionally excluded from normal JSON output to avoid leaking raw prompts or tool outputs.
	ProviderExtensions *ProviderExtensions `json:"-"`
}

type StreamOptions struct {
	// If set, an additional chunk will be streamed before the data: [DONE] message.
	// The usage field on this chunk shows the token usage statistics for the entire request,
	// and the choices field will always be an empty array.
	// All other chunks will also include a usage field, but with a null value.
	IncludeUsage bool `json:"include_usage,omitempty"`
}

type Stop struct {
	// Stop and MultipleStop are mutually exclusive representations of the same field.
	// If both are populated, Stop takes precedence during marshaling.
	Stop         *string
	MultipleStop []string
}

func (s Stop) MarshalJSON() ([]byte, error) {
	if s.Stop != nil {
		return json.Marshal(s.Stop)
	}

	if len(s.MultipleStop) > 0 {
		return json.Marshal(s.MultipleStop)
	}

	return []byte("[]"), nil
}

func (s *Stop) UnmarshalJSON(data []byte) error {
	var str string

	err := json.Unmarshal(data, &str)
	if err == nil {
		s.Stop = &str
		s.MultipleStop = nil

		return nil
	}

	var strs []string

	err = json.Unmarshal(data, &strs)
	if err == nil {
		s.Stop = nil
		s.MultipleStop = strs

		return nil
	}

	return errors.New("invalid stop type")
}

// Message represents a message in the conversation.
type Message struct {
	// ID is the upstream message/item identifier when the provider exposes one.
	ID string `json:"id,omitempty"`

	// user, assistant, system, tool, developer
	Role string `json:"role,omitempty"`

	// ResponsesPhase preserves the phase of an OpenAI Responses assistant input item.
	ResponsesPhase *string `json:"-"`

	// ResponsesOrder is set only on messages reordered for Chat tool adjacency.
	ResponsesOrder *ResponsesMessageOrder `json:"-"`

	// Content of the message.
	// string or []ContentPart, be careful about the omitzero tag, it required.
	// Some framework may depended on the behavior, we should not response the field if not present.
	Content MessageContent `json:"content,omitzero"`
	Name    *string        `json:"name,omitempty"`

	// The refusal message generated by the model.
	Refusal string `json:"refusal,omitempty"`

	// For tool call response.

	// The index of the message that the tool call is associated with.
	// Is is a help field, will not be sent to the llm service.
	MessageIndex *int    `json:"message_index,omitempty"`
	ToolCallID   *string `json:"tool_call_id,omitempty"`
	// The name of the tool call.
	// Is is a help field, will not be sent to the llm service.
	ToolCallName *string `json:"tool_call_name,omitempty"`
	// This field is a help field, will not be sent to the llm service.
	ToolCallIsError *bool      `json:"tool_call_is_error,omitempty"`
	ToolCalls       []ToolCall `json:"tool_calls,omitempty"`

	// This property is used for the "reasoning" feature supported by deepseek-reasoner
	// the doc from deepseek:
	// - https://api-docs.deepseek.com/api/create-chat-completion#responses
	ReasoningContent *string `json:"reasoning_content,omitempty"`

	// Reasoning is an alternative field used by some providers (e.g., Synthetic)
	Reasoning *string `json:"reasoning,omitempty"`

	// Help field, will not be sent to the llm service, to adapt the
	// 1. Anthropic think signature： https://platform.claude.com/docs/en/build-with-claude/extended-thinking
	// 2. Gemini thought signature：  https://ai.google.dev/gemini-api/docs/thought-signatures#model-behavior
	// 3. OpenAI Responses encrypted content： https://platform.openai.com/docs/api-reference/responses/object#responses-object-output-reasoning-encrypted_content
	// 4. Copilot reasoning_opaque: preserved verbatim.
	ReasoningSignature *string `json:"reasoning_signature,omitempty"`

	// ReasoningItems preserves item-scoped reasoning data when an upstream
	// protocol exposes multiple reasoning items in one message.
	ReasoningItems []ReasoningItem `json:"reasoning_items,omitempty"`

	// Help field, will not be sent to the llm service, to adapt the anthropic think signature.
	// https://platform.claude.com/docs/en/build-with-claude/extended-thinking
	// This field will be ignore when convert anthropic to other API format.
	RedactedReasoningContent *string `json:"redacted_reasoning_content,omitempty"`

	// CacheControl is used for provider-specific cache control (e.g., Anthropic).
	// This field is not serialized in JSON.
	CacheControl *CacheControl `json:"cache_control,omitempty"`

	// Annotations contains citation information for the message.
	// This is used by providers like Perplexity to provide source URLs.
	Annotations []Annotation `json:"annotations,omitempty"`

	// Audio contains model-generated audio metadata for assistant messages.
	Audio *OutputAudio `json:"audio,omitempty"`

	// Copilot-only: X-Initiator quota tracking. Ignored by other providers.
	Attribution string `json:"attribution,omitempty"`

	// InlineToolResults carries assistant-inlined tool results (e.g. Anthropic
	// *_tool_result blocks produced during a server-side tool turn). Downstream
	// inbound transformers that can represent inline tool outputs (OpenAI
	// Responses function_call_output, Anthropic *_tool_result content block)
	// should emit them in place; others (OpenAI Chat Completions, plain text
	// UIs) can safely drop the field.
	InlineToolResults []InlineToolResult `json:"inline_tool_results,omitempty"`
}

// ResponsesMessageOrder records positions, never the original message contents.
type ResponsesMessageOrder struct {
	Group        *ResponsesMessageGroup
	GroupedIndex int
}

// ResponsesMessageGroup describes one contiguous run affected by result
// hoisting. InputOrder indexes the Chat messages in original Responses order.
type ResponsesMessageGroup struct {
	InputOrder []int
}

// ReasoningItem is an ordered, provider-neutral reasoning item.
// Signature is opaque provider data and must not be concatenated or modified.
type ReasoningItem struct {
	ID        string `json:"id,omitempty"`
	Content   string `json:"content,omitempty"`
	Signature string `json:"signature,omitempty"`
}

// InlineToolResult represents a tool result that is emitted inline within the
// assistant turn, rather than as a separate tool-role message. Used to carry
// Anthropic server-side tool results (web_search_tool_result,
// code_execution_tool_result, mcp_tool_result, ...) without losing the
// information that is otherwise not representable in OpenAI Chat Completions
// format. OpenAI Responses inbound transformers may render these as
// `function_call_output` output items.
type InlineToolResult struct {
	// ToolCallID is the originating *_tool_use id this result corresponds to.
	ToolCallID string `json:"tool_call_id,omitempty"`

	// Output is a best-effort text serialization of the tool result content,
	// suitable for OpenAI Responses `function_call_output.output`.
	Output string `json:"output,omitempty"`

	// IsError indicates that the tool result represents an error.
	IsError bool `json:"is_error,omitempty"`

	// TransformerMetadata carries provider-specific fields. Anthropic uses:
	//   anthropic_type                 — original block type (e.g.
	//                                    "web_search_tool_result")
	//   anthropic_caller               — raw JSON caller object (optional)
	//   anthropic_tool_result_content  — raw JSON of the original content
	TransformerMetadata map[string]any `json:"transformer_metadata,omitempty"`
}

// Annotation represents a citation or reference annotation in a message.
type Annotation struct {
	// Type is the type of annotation, e.g., "url_citation"
	Type string `json:"type,omitempty"`
	// StartIndex is the start Unicode code-point (rune) offset of the annotated span in the message content.
	StartIndex *int64 `json:"start_index,omitempty"`
	// EndIndex is the end Unicode code-point (rune) offset of the annotated span in the message content.
	EndIndex *int64 `json:"end_index,omitempty"`
	// URLCitation contains URL citation details when Type is "url_citation"
	URLCitation *URLCitation `json:"url_citation,omitempty"`
}

// URLCitation represents a URL-based citation.
type URLCitation struct {
	// URL is the citation URL
	URL string `json:"url,omitempty"`
	// Title is the title of the cited source
	Title string `json:"title,omitempty"`
}

type MessageContent struct {
	// Content and MultipleContent are mutually exclusive representations of the same payload.
	// If both are populated, MultipleContent takes precedence during marshaling.
	Content         *string              `json:"content,omitempty"`
	MultipleContent []MessageContentPart `json:"multiple_content,omitempty"`
}

func (c MessageContent) MarshalJSON() ([]byte, error) {
	if len(c.MultipleContent) > 0 {
		if len(c.MultipleContent) == 1 && c.MultipleContent[0].Type == "text" {
			return json.Marshal(c.MultipleContent[0].Text)
		}

		return json.Marshal(c.MultipleContent)
	}

	return json.Marshal(c.Content)
}

func (c *MessageContent) UnmarshalJSON(data []byte) error {
	var str string

	err := json.Unmarshal(data, &str)
	if err == nil {
		c.Content = &str
		c.MultipleContent = nil

		return nil
	}

	var parts []MessageContentPart

	err = json.Unmarshal(data, &parts)
	if err == nil {
		c.Content = nil
		c.MultipleContent = parts

		return nil
	}

	return errors.New("invalid content type")
}

// MessageContentPart represents different types of content (text, image, video, etc.)
type MessageContentPart struct {
	// ID is the upstream content/item identifier when the provider exposes one.
	ID string `json:"id,omitempty"`

	// Type is the type of the content part.
	// e.g. "text", "image_url", "video_url", "document", "input_audio", "compaction", "compaction_summary"
	Type string `json:"type"`
	// Text is the text content, required when type is "text"
	Text *string `json:"text,omitempty"`

	// ImageURL is the image URL content, required when type is "image_url"
	ImageURL *ImageURL `json:"image_url,omitempty"`

	// VideoURL is the video URL content, required when type is "video_url"
	VideoURL *VideoURL `json:"video_url,omitempty"`

	// Document is the document content, required when type is "document"
	// Supports PDF and other document formats
	Document *DocumentURL `json:"document,omitempty"`

	// InputAudio is the input audio content, required when type is "input_audio"
	InputAudio *InputAudio `json:"input_audio,omitempty"`

	// Compact is the compact content, required when type is "compaction" or "compaction_summary"
	// This is used for OpenAI Responses API compaction-related items.
	Compact *CompactContent `json:"compact,omitempty"`

	// CacheControl is used for provider-specific cache control (e.g., Anthropic).
	// This field is not serialized in JSON.
	CacheControl *CacheControl `json:"cache_control,omitempty"`

	// TransformerMetadata stores transformer-specific metadata for preserving format during transformations.
	// This is a help field and will not be sent to the llm service.
	TransformerMetadata map[string]any `json:"transformer_metadata,omitempty"`
}

// ImageURL represents an image URL with optional detail level.
type ImageURL struct {
	// URL is the URL of the image.
	URL string `json:"url"`

	// MIMEType is the MIME type of the image when provided by the source protocol.
	MIMEType string `json:"mime_type,omitempty"`

	// Specifies the detail level of the image. Learn more in the
	// [Vision guide](https://platform.openai.com/docs/guides/vision#low-or-high-fidelity-image-understanding).
	//
	// Any of "auto", "low", "high".
	Detail *string `json:"detail,omitempty"`
}

// VideoURL represents a video URL.
type VideoURL struct {
	// URL is the URL of the video.
	URL string `json:"url"`

	// MIMEType is the MIME type of the video when provided by the source protocol.
	MIMEType string `json:"mime_type,omitempty"`
}

// DocumentURL represents a document URL (PDF, Word, etc.)
type DocumentURL struct {
	// URL is the URL of the document (data URL or regular URL).
	URL string `json:"url"`
	// FileID is the provider file identifier when the document was uploaded separately.
	FileID string `json:"file_id,omitempty"`
	// Filename is the document name used for inline file data.
	Filename string `json:"filename,omitempty"`

	// MIMEType is the MIME type of the document.
	// e.g. "application/pdf", "application/msword"
	MIMEType string `json:"mime_type,omitempty"`
}

type InputAudio struct {
	// The format of the encoded audio data. Currently supports "wav" and "mp3".
	//
	// Any of "wav", "mp3".
	Format string `json:"format"`

	// Base64 encoded audio data.
	Data string `json:"data"`

	// URL is the URL of remote audio data.
	URL string `json:"url,omitempty"`

	// MIMEType is the MIME type of the audio when provided by the source protocol.
	MIMEType string `json:"mime_type,omitempty"`
}

// CompactContent represents compact content from OpenAI Responses API compaction.
type CompactContent struct {
	// ID is the unique ID of the compaction item.
	ID string `json:"id,omitempty"`
	// EncryptedContent is the encrypted content produced by compaction.
	EncryptedContent string `json:"encrypted_content,omitempty"`
	// CreatedBy is the identifier of the actor that created the item.
	CreatedBy *string `json:"created_by,omitempty"`
}

type OutputAudio struct {
	// Unique identifier for this audio response.
	ID string `json:"id,omitempty"`

	// Base64 encoded audio bytes generated by the model.
	Data string `json:"data,omitempty"`

	// The Unix timestamp when this audio response expires on the server.
	ExpiresAt int64 `json:"expires_at,omitempty"`

	// Transcript of the generated audio.
	Transcript string `json:"transcript,omitempty"`
}

// ResponseFormat specifies the format of the response.
type ResponseFormat struct {
	// Any of "json_schema", "json_object", "text".
	Type       string          `json:"type"`
	JSONSchema json.RawMessage `json:"json_schema,omitempty"`
}

// Response is the unified response model.
// To reduce the work of converting the response, we use the OpenAI response format.
// And other llm provider should convert the response to this format.
// NOTE: the OpenAI stream and non-stream response reuse same struct.
// All the fields except `Embedding`, `Rerank`, and other helper fields is for chat type request.
//
// Common fields used by all response types (chat, completion, embedding, etc.):
//   - ID: the response identifier
//   - Model: the model used to generate the response
//   - Usage: token usage statistics (for all request types)
//   - Object: the object type
//   - Created: timestamp when the response was created
//
// Response-type-specific fields are stored in dedicated sub-structs:
//   - Embedding: EmbeddingResponse for embedding responses
//   - Rerank: RerankResponse for rerank responses
//   - Image: ImageResponse for image generation responses
//   - Video: VideoResponse for video generation responses
//   - Compact: CompactResponse for compact responses
//   - Completion: CompletionResponse for legacy completion responses
type StreamCompletionEvidence string

const (
	StreamCompletionEvidenceNone          StreamCompletionEvidence = ""
	StreamCompletionEvidenceOpenAIChatEOF StreamCompletionEvidence = "openai_chat_clean_eof"
)

type Response struct {
	ID string `json:"id"`

	// A list of chat completion choices. Can be more than one if `n` is greater
	// than 1.
	Choices []Choice `json:"choices"`

	// Object is the type of the response.
	// e.g. "chat.completion", "chat.completion.chunk"
	Object string `json:"object"`

	// Created is the timestamp of when the response was created.
	Created int64 `json:"created"`

	// Model is the model used to generate the response.
	Model string `json:"model"`

	// The unique ID of the previous response for multi-turn Responses API responses.
	PreviousResponseID *string `json:"previous_response_id,omitempty"`

	// Usage is the unified token usage field for all request types (chat, embedding, rerank, image, video, compact, completion).
	// This is a common field used by all response types.
	// For streaming chat requests, it will only be present in the last chunk when stream_options: {"include_usage": true} is set.
	Usage *Usage `json:"usage,omitempty"`

	// This fingerprint represents the backend configuration that the model runs with.
	//
	// Can be used in conjunction with the `seed` request parameter to understand when
	// backend changes have been made that might impact determinism.
	SystemFingerprint string `json:"system_fingerprint,omitempty"`

	// ServiceTier is the service tier of the response.
	// e.g. "free", "standard", "premium"
	ServiceTier string `json:"service_tier,omitempty"`

	// Error is the error information, will present if request to llm service failed with status >= 400.
	Error *ResponseError `json:"error,omitempty"`

	// Embedding is the embedding response, will present if the request is embedding request.
	Embedding *EmbeddingResponse `json:"embedding,omitempty"`

	// Rerank is the rerank response, will present if the request is rerank request.
	Rerank *RerankResponse `json:"rerank,omitempty"`

	// SystemOne is the System One response, will present if the request is System One request.
	SystemOne *SystemOneResponse `json:"systemone,omitempty"`

	// Image is the image response, will present if the request is image request.
	Image *ImageResponse `json:"image,omitempty"`

	// Video is the video response, will present if the request is video request.
	Video *VideoResponse `json:"video,omitempty"`

	// Compact is the compact response, will present if the request is compact request.
	Compact *CompactResponse `json:"compact,omitempty"`

	// Completion is the completion response, will present if the request is completion request.
	Completion *CompletionResponse `json:"completion,omitempty"`

	// Speech is the text-to-speech (TTS) response, will present if the request is a speech request.
	Speech *SpeechResponse `json:"speech,omitempty"`

	// Transcription is the speech-to-text (STT) response, will present if the request is a transcription or translation request.
	Transcription *TranscriptionResponse `json:"transcription,omitempty"`

	// SpeechStreamEvent carries one SSE event of a streaming TTS response (stream_format="sse").
	SpeechStreamEvent *SpeechStreamEvent `json:"speech_stream_event,omitempty"`

	// SpeechAudioChunk carries one raw binary chunk of a streaming TTS response
	// when the provider returns chunked audio instead of SSE.
	SpeechAudioChunk *SpeechAudioChunk `json:"-"`

	// TranscriptionStreamEvent carries one SSE event of a streaming STT response (stream=true).
	TranscriptionStreamEvent *TranscriptionStreamEvent `json:"transcription_stream_event,omitempty"`

	// Moderation is the standalone /v1/moderations response payload.
	Moderation *ModerationResponse `json:"moderation,omitempty"`

	// AlphaSearch is the raw Codex/CPA /v1/alpha/search response payload.
	AlphaSearch *AlphaSearchResponse `json:"alpha_search_response,omitempty"`

	// Decisions is the raw OpenAI /v1/decisions response payload.
	Decisions *DecisionsResponse `json:"decisions_response,omitempty"`

	// RequestType is the outbound request type from the llm service.
	// e.g. the request from the chat/completions endpoint is in the chat type.
	// if it is embedding request, it will be embedding.
	// Treat as chat request if it is empty.
	RequestType RequestType `json:"request_type,omitempty"`

	// APIFormat is the outbound API format of the response.
	// e.g. the response from the chat/completions endpoint is in the openai/chat_completion format.
	APIFormat APIFormat `json:"api_format,omitempty"`

	// TransformerMetadata stores metadata from transformers that process the response.
	// This field is ignored when serializing to JSON and is only used internally by transformers.
	TransformerMetadata      map[string]any           `json:"transformer_metadata,omitempty"`
	StreamCompletionEvidence StreamCompletionEvidence `json:"-"`
}

// Choice represents a choice in the response.
// Choice represents a choice in the response.
type Choice struct {
	// Index is the index of the choice in the list of choices.
	Index int `json:"index"`

	// Message is the message content, will present if stream is false
	Message *Message `json:"message,omitempty"`

	// Delta is the stream event content, will present if stream is true
	Delta *Message `json:"delta,omitempty"`

	// FinishReason is the reason the model stopped generating tokens.
	// e.g. "stop", "length", "content_filter", "function_call", "tool_calls"
	FinishReason *string `json:"finish_reason,omitempty"`

	Logprobs *LogprobsContent `json:"logprobs,omitempty"`

	// TransformerMetadata stores metadata from transformers that process the response.
	// This field is ignored when serializing to JSON and is only used internally by transformers.
	TransformerMetadata map[string]any `json:"transformer_metadata,omitempty"`
}

// LogprobsContent represents logprobs information.
type LogprobsContent struct {
	Content []TokenLogprob `json:"content"`
}

// TokenLogprob represents logprob for a token.
type TokenLogprob struct {
	Token       string       `json:"token"`
	Logprob     float64      `json:"logprob"`
	Bytes       []int        `json:"bytes,omitempty"`
	TopLogprobs []TopLogprob `json:"top_logprobs,omitempty"`
}

// TopLogprob represents top alternative tokens.
type TopLogprob struct {
	Token   string  `json:"token"`
	Logprob float64 `json:"logprob"`
	Bytes   []int   `json:"bytes,omitempty"`
}

type AccountingEvidence string

const (
	AccountingEvidenceUnavailable       AccountingEvidence = "unavailable"
	AccountingEvidenceExplicitFinal     AccountingEvidence = "explicit-final"
	AccountingEvidenceCleanEndCandidate AccountingEvidence = "clean-end-candidate"
)

type SourceEndReason string

const (
	SourceEndUnknown  SourceEndReason = "unknown"
	SourceEndCleanEOF SourceEndReason = "clean-eof"
	SourceEndSemantic SourceEndReason = "semantic"
	SourceEndError    SourceEndReason = "error"
	SourceEndCanceled SourceEndReason = "canceled"
	SourceEndBudget   SourceEndReason = "budget"
)

func (m ResponseMeta) AccountingFinal(sourceEnd SourceEndReason) bool {
	switch m.AccountingEvidence {
	case AccountingEvidenceExplicitFinal:
		return true
	case AccountingEvidenceCleanEndCandidate:
		return sourceEnd == SourceEndCleanEOF || sourceEnd == SourceEndSemantic
	default:
		return false
	}
}

type ResponseMeta struct {
	ID                 string             `json:"id"`
	Usage              *Usage             `json:"usage"`
	Completed          bool               `json:"completed,omitempty"`
	AccountingEvidence AccountingEvidence `json:"-"`
}

// Usage Represents the total token usage per request to OpenAI.
// RealtimeUsageDetails preserves modality and cache intersections for independent billing.
// Input modality totals include their cached subsets.
type RealtimeUsageDetails struct {
	UnbilledOutputTextTokens int64 `json:"unbilled_output_text_tokens,omitempty"`
	InputTextTokens          int64 `json:"input_text_tokens"`
	InputAudioTokens         int64 `json:"input_audio_tokens"`
	InputImageTokens         int64 `json:"input_image_tokens"`
	CachedInputTextTokens    int64 `json:"cached_input_text_tokens"`
	CachedInputAudioTokens   int64 `json:"cached_input_audio_tokens"`
	CachedInputImageTokens   int64 `json:"cached_input_image_tokens"`
	OutputTextTokens         int64 `json:"output_text_tokens"`
	OutputAudioTokens        int64 `json:"output_audio_tokens"`
}

type Usage struct {
	Realtime *RealtimeUsageDetails `json:"realtime_details,omitempty"`

	// Number of tokens in the prompt, including cached tokens.
	PromptTokens int64 `json:"prompt_tokens"`

	// Number of tokens in the completion.
	CompletionTokens int64 `json:"completion_tokens"`

	// Total number of tokens used in the request (prompt + completion).
	TotalTokens int64 `json:"total_tokens"`

	// Output only. A detailed breakdown of the token count for each modality in the prompt.
	PromptTokensDetails *PromptTokensDetails `json:"prompt_tokens_details"`

	// Output only. A detailed breakdown of the token count for each modality in the completion.
	CompletionTokensDetails *CompletionTokensDetails `json:"completion_tokens_details"`

	// Output only. A detailed breakdown of the token count for each modality in the prompt.
	// For gemini models only.
	PromptModalityTokenDetails []ModalityTokenCount `json:"prompt_modality_token_details,omitempty"`

	// Output only. A detailed breakdown of the token count for each modality in the candidates.
	// For gemini models only.
	CompletionModalityTokenDetails []ModalityTokenCount `json:"completion_modality_token_details,omitempty"`

	// ServerToolUse reports provider-side tool invocation counts.
	// For Anthropic models only.
	ServerToolUse *ServerToolUseDetails `json:"server_tool_use,omitempty"`

	// OutputTokensDetails reports provider-specific output token counts.
	// For Anthropic models only (e.g. thinking_tokens).
	OutputTokensDetails *OutputTokensDetails `json:"output_tokens_details,omitempty"`

	// InferenceGeo reports the geographic region inferred for the request.
	// For Anthropic models only.
	InferenceGeo string `json:"inference_geo,omitempty"`

	// Speed reports the inference speed mode reported by the provider.
	// For Anthropic models only (e.g. "fast").
	Speed string `json:"speed,omitempty"`

	// Cost is the request cost calculated by AxonHub from channel model prices.
	// Omitted when no matching price is configured or usage-cost injection is disabled.
	Cost *float64 `json:"cost,omitempty"`
}

// ServerToolUseDetails reports provider-side tool invocation counts.
type ServerToolUseDetails struct {
	WebSearchRequests int64 `json:"web_search_requests,omitempty"`
	WebFetchRequests  int64 `json:"web_fetch_requests,omitempty"`
}

// OutputTokensDetails reports provider-specific output token counts.
type OutputTokensDetails struct {
	ThinkingTokens int64 `json:"thinking_tokens,omitempty"`
}

// UnmarshalJSON tolerates both numeric and structured (object) cost values.
// Some OpenAI-compatible providers (e.g. Mogick) return usage.cost as
// {"currency":"CNY","amount":"0.001"} while AxonHub's unified Usage.Cost is a
// plain number. Parse the amount when present and ignore unknown shapes.
func (u *Usage) UnmarshalJSON(data []byte) error {
	type usageAlias Usage
	aux := struct {
		*usageAlias
		Cost json.RawMessage `json:"cost"`
	}{usageAlias: (*usageAlias)(u)}

	if err := json.Unmarshal(data, &aux); err != nil {
		return err
	}

	u.Cost = nil
	if len(aux.Cost) == 0 || string(aux.Cost) == "null" {
		return nil
	}

	var raw any
	if err := json.Unmarshal(aux.Cost, &raw); err != nil {
		return nil
	}

	switch v := raw.(type) {
	case float64:
		u.Cost = &v
	case string:
		u.Cost = parseFiniteCost(v)
	case map[string]any:
		amount, ok := v["amount"]
		if !ok {
			return nil
		}
		switch a := amount.(type) {
		case string:
			u.Cost = parseFiniteCost(a)
		case float64:
			u.Cost = &a
		}
	}

	return nil
}

// parseFiniteCost parses a numeric cost string and rejects non-finite values
// such as "NaN" and "Infinity", which json.Marshal cannot encode.
func parseFiniteCost(value string) *float64 {
	f, err := strconv.ParseFloat(value, 64)
	if err != nil || math.IsNaN(f) || math.IsInf(f, 0) {
		return nil
	}

	return &f
}

func (u *Usage) GetCompletionTokens() *int64 {
	if u == nil {
		return nil
	}

	return &u.CompletionTokens
}

func (u *Usage) GetPromptTokens() *int64 {
	if u == nil {
		return nil
	}

	return &u.PromptTokens
}

// HasRealCounts reports whether the usage object carries actual token counts
// rather than being an all-zero placeholder.
//
// Some OpenAI-compatible providers stream a zeroed usage object on every chunk
// and report the real counts only in the trailing usage-only chunk. Others put
// the real counts on the finish_reason chunk and never send a usage-only chunk.
// Callers that decide "the stream is complete" from a usage object can use this
// to tell the two apart without keying on the shape of `choices`.
//
// The question answered here is "did upstream report anything?", not "are all
// fields final?". A response that was filtered or produced no output
// legitimately reports a zero completion total, so requiring a positive count
// on both fields would delay the terminal event until the stream drains — the
// very symptom this guard exists to prevent.
func (u *Usage) HasRealCounts() bool {
	if u == nil {
		return false
	}

	return u.PromptTokens > 0 || u.CompletionTokens > 0
}

// CompletionTokensDetails Breakdown of tokens used in a completion.
type CompletionTokensDetails struct {
	AudioTokens              int64 `json:"audio_tokens"`
	ReasoningTokens          int64 `json:"reasoning_tokens"`
	AcceptedPredictionTokens int64 `json:"accepted_prediction_tokens"`
	RejectedPredictionTokens int64 `json:"rejected_prediction_tokens"`
}

// PromptTokensDetails Breakdown of tokens used in the prompt.
type PromptTokensDetails struct {
	AudioTokens  int64 `json:"audio_tokens"`
	CachedTokens int64 `json:"cached_tokens"`

	// WriteCachedTokens is the number of total tokens cached write for the current request.
	// If WriteCached5MinTokens or WriteCached1HourTokens present, the WriteCachedTokens is the sum of WriteCached5MinTokens and WriteCached1HourTokens.
	WriteCachedTokens int64 `json:"write_cached_tokens,omitempty"`

	// WriteCached5MinTokens is the number of tokens cached write for 5 min ttl, for the anthropic.
	WriteCached5MinTokens int64 `json:"write_cached_5min_tokens,omitempty"`

	// WriteCached1HourTokens is the number of tokens cached write for 1 hour ttl, for the anthropic.
	WriteCached1HourTokens int64 `json:"write_cached_1hour_tokens,omitempty"`

	// ImageTokens is the number of image tokens in the input (for image generation).
	ImageTokens int64 `json:"image_tokens,omitempty"`

	// TextTokens is the number of text tokens in the input (for image generation).
	TextTokens int64 `json:"text_tokens,omitempty"`
}

// ResponseError represents an error response.
type ResponseError struct {
	StatusCode         int         `json:"-"`
	Detail             ErrorDetail `json:"error"`
	SuppressStatusText bool        `json:"-"`

	// Cause keeps the underlying error (for example a transport failure) so callers
	// can still match it with errors.Is / errors.As after classification.
	Cause error `json:"-"`
}

// Unwrap exposes the underlying cause, if any.
func (e *ResponseError) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Cause
}

func (e ResponseError) Error() string {
	sb := strings.Builder{}
	if e.StatusCode != 0 && !e.SuppressStatusText {
		fmt.Fprintf(&sb, "Request failed: %s, ", http.StatusText(e.StatusCode))
	}

	if e.Detail.Message != "" {
		sb.WriteString("error: ")
		sb.WriteString(e.Detail.Message)
	}

	if e.Detail.Code != "" {
		sb.WriteString(", code: ")
		sb.WriteString(e.Detail.Code)
	}

	if e.Detail.Type != "" {
		sb.WriteString(", type: ")
		sb.WriteString(e.Detail.Type)
	}

	if e.Detail.RequestID != "" {
		sb.WriteString(", request_id: ")
		sb.WriteString(e.Detail.RequestID)
	}

	return sb.String()
}

// ErrorDetail represents error details.
type ErrorDetail struct {
	Code      string `json:"code,omitempty"`
	Message   string `json:"message"`
	Type      string `json:"type"`
	Param     string `json:"param,omitempty"`
	RequestID string `json:"request_id,omitempty"`
}

// ModalityTokenCount Represents token counting info for a single modality.
type ModalityTokenCount struct {
	Modality string `json:"modality,omitempty"`
	// Number of tokens.
	TokenCount int64 `json:"token_count,omitempty"`
}
