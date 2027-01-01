package openai

import (
	"bytes"
	"encoding/json"
	"errors"

	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/llm"
)

// TransformerMetadataKeyCitations is the key used to store citations in TransformerMetadata.
const TransformerMetadataKeyCitations = "citations"

// TransformerMetadataKeyMistralDropIndex marks a tool call whose index must be omitted on the wire.
const TransformerMetadataKeyMistralDropIndex = "mistral_drop_index"

// Request represents an OpenAI chat completion request.
// This is a clean OpenAI-specific model without helper fields.
type Request struct {
	// Messages is a list of messages to send to the model.
	Messages []Message `json:"messages" validator:"required,min=1"`

	// Model is the model ID used to generate the response.
	Model string `json:"model" validator:"required"`

	// FrequencyPenalty penalizes new tokens based on their existing frequency.
	FrequencyPenalty *float64 `json:"frequency_penalty,omitempty"`

	// Logprobs returns log probabilities of output tokens if true.
	Logprobs *bool `json:"logprobs,omitempty"`

	// MaxCompletionTokens is an upper bound for generated tokens.
	MaxCompletionTokens *int64 `json:"max_completion_tokens,omitempty"`

	// MaxTokens is deprecated in favor of max_completion_tokens.
	MaxTokens *int64 `json:"max_tokens,omitempty"`

	// PresencePenalty penalizes new tokens based on whether they appear in the text.
	PresencePenalty *float64 `json:"presence_penalty,omitempty"`

	// Seed for deterministic sampling.
	Seed *int64 `json:"seed,omitempty"`

	// Store whether to store the output for model distillation or evals.
	Store *bool `json:"store,omitzero"`

	// Temperature controls randomness (0-2).
	Temperature *float64 `json:"temperature,omitempty"`

	// TopLogprobs specifies number of most likely tokens to return.
	TopLogprobs *int64 `json:"top_logprobs,omitzero"`

	// TopP for nucleus sampling.
	TopP *float64 `json:"top_p,omitempty"`

	// PromptCacheKey is used by OpenAI to cache responses.
	PromptCacheKey *string `json:"prompt_cache_key,omitzero"`

	// SafetyIdentifier identifies users for abuse detection.
	SafetyIdentifier *string `json:"safety_identifier,omitzero"`

	// User is being replaced by safety_identifier and prompt_cache_key.
	User *string `json:"user,omitempty"`

	// LogitBias modifies likelihood of specified tokens.
	LogitBias map[string]int64 `json:"logit_bias,omitempty"`

	// Metadata is key-value pairs attached to the object.
	Metadata map[string]string `json:"metadata,omitempty"`

	// Modalities specifies output types (text, audio, image).
	Modalities []string `json:"modalities,omitempty"`

	// ReasoningEffort controls effort on reasoning models.
	ReasoningEffort string `json:"reasoning_effort,omitempty"`

	// ReasoningBudget is the budget for reasoning tokens.
	ReasoningBudget *int64 `json:"reasoning_budget,omitempty"`

	// ReasoningSummary is the summary type for reasoning models ("auto", "concise", "detailed").
	// Extension field, not part of official OpenAI Chat Completions API.
	ReasoningSummary *string `json:"reasoning_summary,omitempty"`

	// ServiceTier specifies the processing type.
	ServiceTier *string `json:"service_tier,omitempty"`

	// Stop sequences where API will stop generating.
	Stop *Stop `json:"stop,omitempty"`

	Stream        *bool          `json:"stream,omitempty"`
	StreamOptions *StreamOptions `json:"stream_options,omitempty"`

	// ParallelToolCalls enables parallel function calling.
	ParallelToolCalls *bool       `json:"parallel_tool_calls,omitempty"`
	Tools             []Tool      `json:"tools,omitempty"`
	ToolChoice        *ToolChoice `json:"tool_choice,omitempty"`

	ResponseFormat *ResponseFormat `json:"response_format,omitempty"`

	// Verbosity constrains response verbosity.
	Verbosity *string `json:"verbosity,omitempty"`

	// Thinking controls reasoning/thinking behavior (used by DeepSeek and compatible providers).
	Thinking *Thinking `json:"thinking,omitempty"`
}

// Thinking represents the thinking configuration for reasoning models.
type Thinking struct {
	// Type is "enabled" or "disabled".
	Type string `json:"type"`
}

// StreamOptions for streaming responses.
type StreamOptions struct {
	IncludeUsage bool `json:"include_usage,omitempty"`
}

// Stop represents stop sequences.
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
	// user, assistant, system, tool, developer
	Role string `json:"role,omitempty"`
	// Content of the message.
	// string or []ContentPart, be careful about the omitzero tag, it required.
	// Some framework may depended on the behavior, we should not response the field if not present.
	Content MessageContent `json:"content,omitzero"`
	Name    *string        `json:"name,omitempty"`

	// Refusal message generated by the model.
	Refusal string `json:"refusal,omitempty"`

	// For tool call response.
	ToolCallID *string    `json:"tool_call_id,omitempty"`
	ToolCalls  []ToolCall `json:"tool_calls,omitempty"`

	// ReasoningContent for deepseek-reasoner support.
	ReasoningContent *string `json:"reasoning_content,omitempty"`

	// Reasoning is used by some providers (e.g., Synthetic) instead of reasoning_content.
	Reasoning *string `json:"reasoning,omitempty"`

	// ReasoningText is used by GitHub Copilot instead of reasoning_content.
	// It is only read from responses and normalized into the unified reasoning fields.
	ReasoningText *string `json:"reasoning_text,omitempty"`

	// ReasoningOpaque is GitHub Copilot's opaque reasoning state.
	// It is replayed as reasoning_opaque and is not a Gemini thoughtSignature.
	ReasoningOpaque *string `json:"reasoning_opaque,omitempty"`

	// Annotations contains citation information for the message.
	// This is used by providers like Perplexity to provide source URLs.
	Annotations []Annotation `json:"annotations,omitempty"`

	// Audio contains model-generated audio metadata for assistant messages.
	Audio *OutputAudio `json:"audio,omitempty"`
}

// Annotation represents a citation or reference annotation in a message.
type Annotation struct {
	// Type is the type of annotation, e.g., "url_citation"
	Type string `json:"type,omitempty"`
	// StartIndex is the start byte offset of the annotated span in the message content.
	StartIndex *int64 `json:"start_index,omitempty"`
	// EndIndex is the end byte offset of the annotated span in the message content.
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

// MessageContent represents message content (string or array of parts).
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
	if len(data) == 0 || string(data) == "null" {
		c.Content = nil
		c.MultipleContent = nil

		return nil
	}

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
	Type       string      `json:"type"`
	Text       *string     `json:"text,omitempty"`
	ImageURL   *ImageURL   `json:"image_url,omitempty"`
	VideoURL   *VideoURL   `json:"video_url,omitempty"`
	InputAudio *InputAudio `json:"input_audio,omitempty"`
	File       *File       `json:"file,omitempty"`
}

type File struct {
	FileData string `json:"file_data,omitempty"`
	FileID   string `json:"file_id,omitempty"`
	Filename string `json:"filename,omitempty"`
}

// ImageURL represents an image URL with optional detail level.
type ImageURL struct {
	URL    string  `json:"url"`
	Detail *string `json:"detail,omitempty"`
}

func (u *ImageURL) UnmarshalJSON(data []byte) error {
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) > 0 && trimmed[0] == '"' {
		var url string
		if err := json.Unmarshal(trimmed, &url); err != nil {
			return err
		}
		u.URL = url
		u.Detail = nil
		return nil
	}

	type imageURL ImageURL
	var decoded imageURL
	if err := json.Unmarshal(trimmed, &decoded); err != nil {
		return err
	}
	*u = ImageURL(decoded)
	return nil
}

// VideoURL represents a video URL.
type VideoURL struct {
	URL string `json:"url"`
}

// InputAudio represents audio content.
type InputAudio struct {
	// Format of the audio data, e.g., "wav" or "mp3".
	Format string `json:"format"`

	// Base64-encoded audio data.
	Data string `json:"data"`
}

// OutputAudio contains model-generated audio metadata for assistant messages.
type OutputAudio struct {
	ID         string `json:"id,omitempty"`
	Data       string `json:"data,omitempty"`
	ExpiresAt  int64  `json:"expires_at,omitempty"`
	Transcript string `json:"transcript,omitempty"`
}

// ResponseFormat specifies the format of the response.
type ResponseFormat struct {
	Type       string          `json:"type"`
	JSONSchema json.RawMessage `json:"json_schema,omitempty"`
}

// Response represents an OpenAI chat completion response.
type Response struct {
	ID      string   `json:"id"`
	Choices []Choice `json:"choices"`
	Object  string   `json:"object"`
	Created int64    `json:"created"`
	Model   string   `json:"model"`
	Usage   *Usage   `json:"usage"`

	SystemFingerprint string `json:"system_fingerprint,omitempty"`
	ServiceTier       string `json:"service_tier,omitempty"`

	// Citations is a list of sources for the completion, present in some models like Perplexity.
	Citations []string `json:"citations,omitempty"`

	Error *OpenAIError `json:"error,omitempty"`
}

// Choice represents a choice in the response.
type Choice struct {
	Index        int       `json:"index"`
	Message      *Message  `json:"message,omitempty"`
	Delta        *Message  `json:"delta,omitempty"`
	FinishReason *string   `json:"finish_reason"`
	Logprobs     *Logprobs `json:"logprobs"`
}

// Logprobs represents logprobs information.
type Logprobs struct {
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

// OpenAIError represents an error response.
type OpenAIError struct {
	StatusCode int             `json:"-"`
	Detail     llm.ErrorDetail `json:"error"`
}

// Tool represents a function tool.
type Tool struct {
	Type     string   `json:"type"`
	Function Function `json:"function"`
}

// ToLLMTool converts OpenAI Tool to unified llm.Tool.
func (t Tool) ToLLMTool() llm.Tool {
	return llm.Tool{
		Type: t.Type,
		Function: llm.Function{
			Name:        t.Function.Name,
			Description: t.Function.Description,
			Parameters:  t.Function.Parameters,
			Strict:      t.Function.Strict,
		},
	}
}

// Function represents a function definition.
type Function struct {
	Name        string          `json:"name"`
	Description string          `json:"description,omitempty"`
	Parameters  json.RawMessage `json:"parameters"`
	Strict      *bool           `json:"strict,omitempty"`
}

// FunctionCall represents a function call.
type FunctionCall struct {
	Name      string `json:"name,omitempty"`
	Arguments string `json:"arguments"`
}

// ToolCallExtraContent represents provider-specific extension fields for tool calls.
type ToolCallExtraContent struct {
	Google *ToolCallGoogleExtraContent `json:"google,omitempty"`
}

// ToolCallExtraFields represents wrapped extension fields used by some providers.
type ToolCallExtraFields struct {
	ExtraContent *ToolCallExtraContent `json:"extra_content,omitempty"`
}

// ToolCall represents a tool call in the response.
type ToolCall struct {
	ID       string       `json:"id,omitempty"`
	Type     string       `json:"type,omitempty"`
	Function FunctionCall `json:"function"`
	Index    int          `json:"index"`
	// DropIndex omits Index from the marshaled JSON without changing the index tag.
	DropIndex bool `json:"-"`
	// ExtraContent carries provider-specific extension fields, such as Gemini OpenAI thought signature.
	ExtraContent *ToolCallExtraContent `json:"extra_content,omitempty"`
	// ExtraFields is a compatibility wrapper for payloads that nest extra_content under extra_fields.
	ExtraFields *ToolCallExtraFields `json:"extra_fields,omitempty"`
}

func (tc ToolCall) MarshalJSON() ([]byte, error) {
	type toolCallAlias ToolCall

	encoded, err := json.Marshal(toolCallAlias(tc))
	if err != nil {
		return nil, err
	}
	if !tc.DropIndex {
		return encoded, nil
	}

	return sjson.DeleteBytes(encoded, "index")
}

// ToolFunction represents a tool function reference.
type ToolFunction struct {
	Name string `json:"name"`
}

// ToolChoice represents the tool choice parameter.
type ToolChoice struct {
	ToolChoice      *string          `json:"tool_choice,omitempty"`
	NamedToolChoice *NamedToolChoice `json:"named_tool_choice,omitempty"`
	// AllowedTools carries the mode and tool subset of an "allowed_tools"
	// choice, which the Chat Completions wire nests under "allowed_tools".
	AllowedTools *AllowedTools `json:"allowed_tools,omitempty"`
}

// NamedToolChoice represents a named tool choice.
type NamedToolChoice struct {
	Type     string       `json:"type"`
	Function ToolFunction `json:"function"`
}

// AllowedTools is the nested object of an "allowed_tools" tool choice.
// Each entry references a permitted tool with the same shape as a named choice.
type AllowedTools struct {
	Mode  *string           `json:"mode,omitempty"`
	Tools []NamedToolChoice `json:"tools,omitempty"`
}

// allowedToolsToolChoiceJSON is the Chat Completions wire shape of an
// "allowed_tools" choice; the mode and tool subset live in a nested object.
type allowedToolsToolChoiceJSON struct {
	Type         string        `json:"type"`
	AllowedTools *AllowedTools `json:"allowed_tools"`
}

func (t ToolChoice) MarshalJSON() ([]byte, error) {
	// An allowed_tools choice must keep the nested shape; marshaling it as a
	// plain named choice would emit an empty function name and drop the subset.
	if t.NamedToolChoice != nil && t.NamedToolChoice.Type == "allowed_tools" {
		allowed := t.AllowedTools
		if allowed == nil {
			allowed = &AllowedTools{}
		}

		return json.Marshal(allowedToolsToolChoiceJSON{Type: "allowed_tools", AllowedTools: allowed})
	}

	if t.ToolChoice != nil {
		return json.Marshal(t.ToolChoice)
	}

	return json.Marshal(t.NamedToolChoice)
}

func (t *ToolChoice) UnmarshalJSON(data []byte) error {
	var str string

	err := json.Unmarshal(data, &str)
	if err == nil {
		t.ToolChoice = &str
		return nil
	}

	// An allowed_tools choice nests its mode and tool subset; decode it before
	// the plain named shape, which would silently drop the nested object.
	var allowed allowedToolsToolChoiceJSON
	if err := json.Unmarshal(data, &allowed); err == nil && allowed.Type == "allowed_tools" && allowed.AllowedTools != nil {
		t.NamedToolChoice = &NamedToolChoice{Type: allowed.Type}
		t.AllowedTools = allowed.AllowedTools

		return nil
	}

	var named NamedToolChoice

	err = json.Unmarshal(data, &named)
	if err == nil {
		t.NamedToolChoice = &named
		return nil
	}

	return errors.New("invalid tool choice type")
}
