package gql

import (
	"bytes"
	"context"
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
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

func TestChannelRoutingPauseSurvivesStaleSettingsEdit(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:channel-routing-pause?mode=memory&_fk=1")
	defer client.Close()

	ctx := ent.NewContext(t.Context(), client)
	seedCtx := authz.WithTestBypass(ctx)
	writerCtx := contexts.WithUser(authz.NewUserContext(ctx, 1), &ent.User{
		ID:     1,
		Scopes: []string{string(scopes.ScopeWriteChannels)},
	})
	service := biz.NewChannelServiceForTest(client)
	defer service.Stop()
	resolver := &mutationResolver{&Resolver{channelService: service}}
	ch := client.Channel.Create().
		SetType(channel.TypeOpenai).
		SetName("Pause while editing").
		SetStatus(channel.StatusEnabled).
		SetCredentials(objects.ChannelCredentials{APIKey: "test-key"}).
		SetSupportedModels([]string{"test-model"}).
		SetDefaultTestModel("test-model").
		SetSettings(&objects.ChannelSettings{QuotaRoutingMode: objects.QuotaRoutingModeBackpressure}).
		SaveX(seedCtx)
	id := objects.GUID{Type: "Channel", ID: ch.ID}
	require.False(t, ch.RoutingPaused)

	staleSettings := *ch.Settings
	staleSettings.ExtraModelPrefix = "edited-"

	paused, err := resolver.SetChannelManuallyRemoved(writerCtx, id, true)
	require.NoError(t, err)
	require.True(t, paused.RoutingPaused)
	require.Equal(t, channel.StatusEnabled, paused.Status)

	edited, err := resolver.UpdateChannel(writerCtx, id, ent.UpdateChannelInput{Settings: &staleSettings})
	require.NoError(t, err)
	require.True(t, edited.RoutingPaused, "saving stale settings must not resume routing")
	require.Equal(t, "edited-", edited.Settings.ExtraModelPrefix)

	resumed, err := resolver.SetChannelManuallyRemoved(writerCtx, id, false)
	require.NoError(t, err)
	require.False(t, resumed.RoutingPaused)
	require.Equal(t, channel.StatusEnabled, resumed.Status)
	require.Equal(t, "edited-", resumed.Settings.ExtraModelPrefix)
	require.Equal(t, objects.QuotaRoutingModeBackpressure, resumed.Settings.QuotaRoutingMode)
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
