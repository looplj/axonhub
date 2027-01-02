package transformer

import (
	"context"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

// Inbound represents a transformer accpet the request from client and respond to client with the transformed response.
// e.g: OpenAPI transformer accepts the request from client with OpenAPI format and respond with OpenAI format.
type Inbound interface {
	// TransformRequest transforms HTTP request to the unified request format.
	TransformRequest(ctx context.Context, request *httpclient.Request) (*llm.Request, error)

	// TransformResponse transforms the unified response format to HTTP response.
	TransformResponse(ctx context.Context, response *llm.Response) (*httpclient.Response, error)

	// TransformStream transforms the unified stream response format to HTTP response.
	TransformStream(ctx context.Context, stream streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error)

	// TransformError transforms the unified error response to HTTP error response.
	TransformError(ctx context.Context, err error) *httpclient.Error

	// AggregateStreamChunks aggregates streaming chunks into a complete response body.
	// This method handles unified-specific streaming formats and converts the chunks to a the client request format complete response.
	// e.g: the client request with OpenAI chat completion format, and the provider is Anthropic Claude, the chunks is the unified stream event format,
	// the AggregateStreamChunks will convert the chunks to the OpenAI chat completion format.
	AggregateStreamChunks(ctx context.Context, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error)
}

// Outbound represents a transformer that convert the unified Request to the undering provider format.
// And transform the response from the undering provider format to unified Response format.
type Outbound interface {
	// APIFormat returns the API format of the transformer.
	// e.g: openai/chat_completions, claude/messages.
	APIFormat() llm.APIFormat

	// TransformRequest transforms the unified request to HTTP request.
	// The returned httpclient.Request must have RequestType and APIFormat fields set,
	// as they are used for routing in composite transformers (e.g., DeepSeek uses
	// RequestType to route between chat-completion and completion sub-transformers).
	TransformRequest(ctx context.Context, request *llm.Request) (*httpclient.Request, error)

	// TransformResponse transforms the HTTP response to the unified response format.
	TransformResponse(ctx context.Context, response *httpclient.Response) (*llm.Response, error)

	// TransformStream transforms the HTTP stream response to the unified response format.
	TransformStream(ctx context.Context, req *httpclient.Request, stream streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error)

	// TransformError transforms the HTTP error response to the unified error response.
	TransformError(ctx context.Context, err *httpclient.Error) *llm.ResponseError

	// AggregateStreamChunks aggregates streaming response chunks into a complete response.
	// This method handles provider-specific streaming formats and converts the chunks to a original provider format complete response.
	// e.g: the user request with OpenAI format, but the provider response with Claude format, the chunks is the Claude response format, the AggregateStreamChunks will convert
	// the chunks to the OpenAI chat completion response format.
	// The req parameter is the original HTTP request, used for routing in composite transformers (e.g., DeepSeek uses
	// RequestType to route between chat-completion and completion sub-transformers).
	AggregateStreamChunks(ctx context.Context, req *httpclient.Request, chunks []*httpclient.StreamEvent) ([]byte, llm.ResponseMeta, error)
}

// InboundRequestMetadata holds minimal routing metadata extracted from a raw
// inbound HTTP request without full conversion into llm.Request.
type InboundRequestMetadata struct {
	APIFormat       llm.APIFormat
	RequestType     llm.RequestType
	Model           string
	Stream          *bool
	ReasoningEffort string
}

// PassThroughInbound is an optional interface for inbound transformers that can
// extract routing metadata directly from a raw HTTP request without converting
// the full body into llm.Request.
type PassThroughInbound interface {
	ExtractRequestMetadata(ctx context.Context, request *httpclient.Request) (*InboundRequestMetadata, error)
}

// PassThroughOutbound is an optional interface for outbound transformers that
// can build a same-protocol provider HTTP request directly from the raw inbound
// request without converting through llm.Request.
//
// Returning (nil, nil) signals that this request cannot use direct pass-through
// and should fall back to standard llm.Request transformation.
type PassThroughOutbound interface {
	TransformPassThroughRequest(ctx context.Context, rawReq *httpclient.Request, model string, stream *bool) (*httpclient.Request, error)
}

// PassThroughBodyPolicy lets outbound transformers veto raw body pass-through.
type PassThroughBodyPolicy interface {
	AllowPassThroughBody(ctx context.Context, llmReq *llm.Request, providerReq *httpclient.Request) bool
}

// PassThroughResponsePolicy lets outbound transformers veto raw response pass-through.
// Transformers whose raw provider payload is not the client-facing payload (a provider
// that wraps its payload in an envelope, for example) implement this to keep pass-through
// from restoring the wrapped body.
type PassThroughResponsePolicy interface {
	AllowPassThroughResponse(ctx context.Context, llmReq *llm.Request, providerReq *httpclient.Request) bool
}

// TransportRequestFinalizer applies transport-specific cleanup after raw request
// pass-through and overrides have finished, but before persistence and execution.
type TransportRequestFinalizer interface {
	FinalizeTransportRequest(request *httpclient.Request) *httpclient.Request
}

// VideoTaskOutbound is an optional extension interface for outbound transformers that support
// video task query/delete operations (async task model).
type VideoTaskOutbound interface {
	BuildGetVideoTaskRequest(ctx context.Context, providerTaskID string) (*httpclient.Request, error)
	ParseGetVideoTaskResponse(ctx context.Context, httpResp *httpclient.Response) (*llm.Response, error)

	BuildDeleteVideoTaskRequest(ctx context.Context, providerTaskID string) (*httpclient.Request, error)
}

// VideoContentOutbound is an optional extension interface for outbound transformers that support
// downloading generated video content via a dedicated content endpoint
// (e.g. OpenAI GET /v1/videos/{id}/content).
type VideoContentOutbound interface {
	BuildGetVideoContentRequest(ctx context.Context, providerTaskID string, variant string) (*httpclient.Request, error)
}
