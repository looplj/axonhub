package pipeline

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer"
)

// formatOutbound reports a fixed API format.
type formatOutbound struct {
	testOutbound
	format llm.APIFormat
}

func (f *formatOutbound) APIFormat() llm.APIFormat { return f.format }

func TestMarkPassthroughStream(t *testing.T) {
	const responses = llm.APIFormat("openai/responses")

	tests := []struct {
		name     string
		inbound  llm.APIFormat
		outbound transformer.Outbound
		want     bool
	}{
		{
			name:     "same format marks passthrough",
			inbound:  responses,
			outbound: &formatOutbound{format: responses},
			want:     true,
		},
		{
			name:     "different formats leave the stream alone",
			inbound:  responses,
			outbound: &formatOutbound{format: "claude/messages"},
			want:     false,
		},
		{
			// An empty format keeps the previous behaviour, so nothing is
			// marked by guesswork.
			name:     "unknown inbound format leaves the stream alone",
			inbound:  "",
			outbound: &formatOutbound{format: responses},
			want:     false,
		},
		{
			name:     "missing outbound leaves the stream alone",
			inbound:  responses,
			outbound: nil,
			want:     false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := markPassthroughStream(llm.WithInboundAPIFormat(context.Background(), tt.inbound), tt.outbound)
			require.Equal(t, tt.want, llm.IsPassthroughStream(ctx))
		})
	}
}
