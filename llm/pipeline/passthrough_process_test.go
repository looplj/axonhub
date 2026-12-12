package pipeline

import (
	"context"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

// passthroughInbound reports the inbound API format on the request and records
// the context its stream transform receives.
type passthroughInbound struct {
	testInbound

	format      llm.APIFormat
	streamCtx   context.Context
	streamCalls int
}

func (p *passthroughInbound) TransformRequest(context.Context, *httpclient.Request) (*llm.Request, error) {
	return &llm.Request{APIFormat: p.format, Stream: lo.ToPtr(true)}, nil
}

func (p *passthroughInbound) TransformStream(ctx context.Context, _ streams.Stream[*llm.Response]) (streams.Stream[*httpclient.StreamEvent], error) {
	p.streamCtx = ctx
	p.streamCalls++

	return streams.SliceStream([]*httpclient.StreamEvent{}), nil
}

// lateOutbound answers APIFormat only after its stream transform ran, as the
// server's outbound wrapper does: its transformer is selected on the first
// transform, so an earlier APIFormat call would dereference nil.
type lateOutbound struct {
	testOutbound

	format      llm.APIFormat
	transformed bool
}

func (o *lateOutbound) TransformRequest(context.Context, *llm.Request) (*httpclient.Request, error) {
	o.transformed = true

	return &httpclient.Request{}, nil
}

func (o *lateOutbound) TransformStream(context.Context, *httpclient.Request, streams.Stream[*httpclient.StreamEvent]) (streams.Stream[*llm.Response], error) {
	o.transformed = true

	return streams.SliceStream([]*llm.Response{}), nil
}

func (o *lateOutbound) APIFormat() llm.APIFormat {
	if !o.transformed {
		panic("APIFormat called before the outbound transformer was selected")
	}

	return o.format
}

// TestPipeline_Process_MarksSameFormatStream covers the server path: the client
// format is compared with the provider format only once the outbound
// transformer exists, and a wrapped inbound transformer still marks the stream.
func TestPipeline_Process_MarksSameFormatStream(t *testing.T) {
	const responses = llm.APIFormat("openai/responses")

	for _, tc := range []struct {
		name       string
		inbound    llm.APIFormat
		provider   llm.APIFormat
		wantMarked bool
	}{
		{name: "same format", inbound: responses, provider: responses, wantMarked: true},
		{name: "different format", inbound: responses, provider: "claude/messages", wantMarked: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inbound := &passthroughInbound{format: tc.inbound}
			outbound := &lateOutbound{format: tc.provider}

			require.NotPanics(t, func() {
				_, err := NewFactory(&testExecutor{}).Pipeline(inbound, outbound).Process(context.Background(), &httpclient.Request{})
				require.NoError(t, err)
			})
			require.Equal(t, 1, inbound.streamCalls)
			require.Equal(t, tc.wantMarked, llm.IsPassthroughStream(inbound.streamCtx))
		})
	}
}
