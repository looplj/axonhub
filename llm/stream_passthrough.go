package llm

import "context"

// inboundAPIFormatKey carries the client's API format through a pipeline run,
// so a later stage can compare it with the provider's format once the outbound
// transformer is selected.
type inboundAPIFormatKey struct{}

// WithInboundAPIFormat records the client's API format on ctx.
func WithInboundAPIFormat(ctx context.Context, format APIFormat) context.Context {
	if format == "" {
		return ctx
	}

	return context.WithValue(ctx, inboundAPIFormatKey{}, format)
}

// InboundAPIFormat returns the client's API format recorded on ctx.
func InboundAPIFormat(ctx context.Context) APIFormat {
	format, _ := ctx.Value(inboundAPIFormatKey{}).(APIFormat)

	return format
}

// passthroughStreamKey marks a stream whose inbound and outbound formats are
// the same, so the client reads the upstream's own wire shape.
type passthroughStreamKey struct{}

// WithPassthroughStream marks ctx as carrying a same-format stream.
// A transformer may reshape such a stream only where the unified model forces
// it; details the upstream already delivers in the client's own format must
// reach the client as they arrive.
func WithPassthroughStream(ctx context.Context) context.Context {
	return context.WithValue(ctx, passthroughStreamKey{}, true)
}

// IsPassthroughStream reports whether ctx carries a same-format stream.
func IsPassthroughStream(ctx context.Context) bool {
	passthrough, _ := ctx.Value(passthroughStreamKey{}).(bool)

	return passthrough
}
