package gql

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestChannelQuotaRoutingModeGraphQLRoundTrip(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	service := biz.NewChannelServiceForTest(client)
	resolver := &mutationResolver{&Resolver{channelService: service}}

	created, err := resolver.CreateChannel(ctx, ent.CreateChannelInput{
		Type:             channel.TypeOpenai,
		Name:             "Quota routing source",
		Credentials:      objects.ChannelCredentials{APIKey: "source-key"},
		SupportedModels:  []string{"test-model"},
		DefaultTestModel: "test-model",
		Settings: &objects.ChannelSettings{
			QuotaRoutingMode: objects.QuotaRoutingModeRemoveOnExhausted,
		},
	})
	require.NoError(t, err)
	require.Equal(t, objects.QuotaRoutingModeRemoveOnExhausted, created.Settings.QuotaRoutingMode)

	read, err := client.Channel.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, objects.QuotaRoutingModeRemoveOnExhausted, read.Settings.QuotaRoutingMode)

	updated, err := resolver.UpdateChannel(ctx, objects.GUID{Type: "Channel", ID: created.ID}, ent.UpdateChannelInput{
		Settings: &objects.ChannelSettings{QuotaRoutingMode: objects.QuotaRoutingModeBackpressure},
	})
	require.NoError(t, err)
	require.Equal(t, objects.QuotaRoutingModeBackpressure, updated.Settings.QuotaRoutingMode)

	read, err = client.Channel.Get(ctx, created.ID)
	require.NoError(t, err)
	require.Equal(t, objects.QuotaRoutingModeBackpressure, read.Settings.QuotaRoutingMode)

	duplicated, err := resolver.DuplicateChannel(ctx, objects.GUID{Type: "Channel", ID: created.ID}, ent.CreateChannelInput{
		Type:             channel.TypeOpenai,
		Name:             "Quota routing duplicate",
		Credentials:      objects.ChannelCredentials{APIKey: "duplicate-key"},
		SupportedModels:  []string{"test-model"},
		DefaultTestModel: "test-model",
		Settings: &objects.ChannelSettings{
			QuotaRoutingMode: objects.QuotaRoutingModeBackpressure,
		},
	})
	require.NoError(t, err)
	require.Equal(t, objects.QuotaRoutingModeBackpressure, duplicated.Settings.QuotaRoutingMode)

	var encoded bytes.Buffer
	objects.QuotaRoutingMode("").MarshalGQL(&encoded)
	require.Equal(t, `"INHERIT"`, encoded.String())
	encoded.Reset()
	objects.QuotaRoutingMode("invalid").MarshalGQL(&encoded)
	require.Equal(t, `"REMOVE_ON_EXHAUSTED"`, encoded.String())

	stored, err := json.Marshal(&objects.ChannelSettings{QuotaRoutingMode: ""})
	require.NoError(t, err)
	var storedFields map[string]any
	require.NoError(t, json.Unmarshal(stored, &storedFields))
	_, present := storedFields["quotaRoutingMode"]
	require.False(t, present)
}

func TestChannelQuotaRoutingModeGraphQLRejectsBogusValue(t *testing.T) {
	input, err := (&executionContext{}).unmarshalInputChannelSettingsInput(t.Context(), map[string]any{
		"quotaRoutingMode": "BOGUS",
	})
	require.Error(t, err)
	require.Equal(t, objects.ChannelSettings{}, input)

	var mode objects.QuotaRoutingMode
	err = mode.UnmarshalGQL("BOGUS")
	require.Error(t, err)
	require.ErrorContains(t, err, "invalid QuotaRoutingMode")
}

func TestCodexCreditPolicyGraphQL(t *testing.T) {
	ec := &executionContext{}
	base := &objects.ChannelSettings{
		QuotaRoutingMode:  objects.QuotaRoutingModeBackpressure,
		CodexCreditPolicy: objects.CodexCreditAlways,
	}
	unchanged, err := ec.unmarshalInputUpdateChannelSettingsInput(t.Context(), map[string]any{"hideMappedModels": true})
	require.NoError(t, err)
	require.Equal(t, objects.CodexCreditAlways, unchanged.Apply(base).CodexCreditPolicy)

	for value, policy := range map[string]objects.CodexCreditPolicy{
		"DISABLED":          objects.CodexCreditDisabled,
		"FALLBACK_ONLY":     objects.CodexCreditFallbackOnly,
		"CONTINUATION_ONLY": objects.CodexCreditContinuationOnly,
		"ALWAYS":            objects.CodexCreditAlways,
	} {
		t.Run(value, func(t *testing.T) {
			values := map[string]any{"codexCreditPolicy": value}
			settings, err := ec.unmarshalInputChannelSettingsInput(t.Context(), values)
			require.NoError(t, err)
			require.Equal(t, policy, settings.CodexCreditPolicy)
			patch, err := ec.unmarshalInputUpdateChannelSettingsInput(t.Context(), values)
			require.NoError(t, err)
			applied := patch.Apply(base)
			require.Equal(t, policy, applied.CodexCreditPolicy)
			require.Equal(t, base.QuotaRoutingMode, applied.QuotaRoutingMode)
			raw, err := json.Marshal(applied)
			require.NoError(t, err)
			var restored objects.ChannelSettings
			require.NoError(t, json.Unmarshal(raw, &restored))
			var out bytes.Buffer
			restored.CodexCreditPolicy.MarshalGQL(&out)
			require.Equal(t, `"`+value+`"`, out.String())
		})
	}

	for _, value := range []string{"", "always", "BOGUS"} {
		_, err := ec.unmarshalInputChannelSettingsInput(t.Context(), map[string]any{"codexCreditPolicy": value})
		coded, ok := xerrors.IsCodedError(err)
		require.True(t, ok)
		require.Equal(t, xerrors.ErrCodeValidationFailed, coded.Code)
	}
	var out bytes.Buffer
	objects.CodexCreditPolicy("invalid").MarshalGQL(&out)
	require.Equal(t, `"DISABLED"`, out.String())
}
