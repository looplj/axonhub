package biz

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
)

func TestGeminiDecisionsChannelValidation(t *testing.T) {
	endpoints := []objects.ChannelEndpoint{{APIFormat: llm.APIFormatGeminiDecisions.String()}}
	require.NoError(t, validateEndpointsForChannelType(channel.TypeGemini, endpoints))
	for _, typ := range []channel.Type{channel.TypeGeminiVertex, channel.TypeZenmuxGemini, channel.TypeOpenai} {
		require.Error(t, validateEndpointsForChannelType(typ, endpoints))
	}
}

func TestValidateEndpoints_AllowsManualDecisionsEndpoint(t *testing.T) {
	// Given a manually configured Decisions endpoint
	endpoints := []objects.ChannelEndpoint{{APIFormat: llm.APIFormatOpenAIDecisions.String()}}

	// When endpoint configuration is validated
	err := ValidateEndpoints(endpoints)

	// Then the opt-in format is accepted without becoming a default
	require.NoError(t, err)
}
