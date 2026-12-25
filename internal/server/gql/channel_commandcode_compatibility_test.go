// Purpose: Verify that GraphQL accepts Command Code compatibility settings when creating and updating channels.
// Related files:
//   internal/server/gql/axonhub.graphql
//   internal/objects/channel.go
// Applicable rules:
//   .agents/rules/ent-graphql.md

package gql

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/objects"
)

func TestUnmarshalChannelCommandCodeCompatibilitySettings(t *testing.T) {
	t.Parallel()

	compatibilityInput := map[string]any{
		"enabled": false,
		"models":  []any{"provider/model-a", "provider/model-b"},
	}
	want := &objects.CommandCodeCompatibilitySettings{
		Enabled: false,
		Models:  []string{"provider/model-a", "provider/model-b"},
	}
	ec := &executionContext{}

	createSettings, err := ec.unmarshalInputChannelSettingsInput(t.Context(), map[string]any{
		"commandCodeCompatibility": compatibilityInput,
	})
	require.NoError(t, err)
	require.Equal(t, want, createSettings.CommandCodeCompatibility)

	updateSettings, err := ec.unmarshalInputUpdateChannelSettingsInput(t.Context(), map[string]any{
		"commandCodeCompatibility": compatibilityInput,
	})
	require.NoError(t, err)
	require.Equal(t, want, updateSettings.CommandCodeCompatibility)

	unchangedSettings, err := ec.unmarshalInputUpdateChannelSettingsInput(t.Context(), map[string]any{})
	require.NoError(t, err)
	require.Nil(t, unchangedSettings.CommandCodeCompatibility)
}
