package biz

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/aptible/supercronic/cronexpr"
	"github.com/samber/lo"
	"go.uber.org/fx"
	"golang.org/x/sync/singleflight"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/watcher"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xcache/live"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/biz/provider_quota"
	"github.com/looplj/axonhub/internal/server/events"
	"github.com/looplj/axonhub/internal/server/scheduler"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	xaisubscription "github.com/looplj/axonhub/llm/transformer/xai/subscription"
)

// ChannelModelEntry represents a model that the channel can handle.
type ChannelModelEntry struct {
	// RequestModel is the model name that can be used in requests
	RequestModel string

	// ActualModel is the model that will be sent to the provider
	ActualModel string

	// Source indicates how this model is supported
	Source string // "direct", "prefix", "auto_trim", "mapping"
}

type Channel struct {
	*ent.Channel

	// Outbound is the primary outbound transformer for the channel.
	// The primary outbound corresponds to the channel's primary default endpoint.
	// DEPRECATED: Use Outbounds[key] for multi-endpoint channels.
	// For backward compatibility, this holds the first resolved default endpoint's outbound.
	Outbound transformer.Outbound

	// Outbounds maps default endpoint API formats to their corresponding outbound transformers.
	// Populated from the channel's resolved default endpoints. Keyed by api_format string value.
	Outbounds map[string]transformer.Outbound

	// HTTPClient is the custom HTTP client for this channel with proxy support
	HTTPClient *httpclient.HttpClient

	startTokenProvider func()
	stopTokenProvider  func()

	// cachedOverrideOps stores the parsed override operations to avoid repeated JSON parsing
	cachedOverrideOps []objects.OverrideOperation

	// cachedOverrideHeaders stores the parsed override headers to avoid repeated JSON parsing
	cachedOverrideHeaders []objects.OverrideOperation

	// cachedModelEntries caches GetModelEntries results
	// RequestModel -> Entry
	cachedModelEntries map[string]ChannelModelEntry

	// cachedModelPrices caches model prices per request model id
	// RequestModel -> ChannelModelPrice entity (contains Price and ReferenceID)
	cachedModelPrices map[string]*ent.ChannelModelPrice

	// cachedEnabledAPIKeys caches enabled API keys (computed once when channel is loaded)
	cachedEnabledAPIKeys []string

	// cachedDisabledKeySet caches disabled key lookup set for O(1) check
	cachedDisabledKeySet map[string]struct{}

	// apiKeyOverride, if non-empty, forces all outbound transformers to use this key
	// instead of the channel's normal key selection. Used by the channel key test flow.
	apiKeyOverride string

	// apiKeyState holds the selection state shared with ChannelService for the
	// strategies that remember which key is in use (fixed, round_robin_success).
	// Nil for every other strategy.
	apiKeyState *apiKeySelectionState
}

type ChannelServiceParams struct {
	fx.In

	Lifecycle  fx.Lifecycle
	ModelCache *ModelCacheService

	CacheConfig     xcache.Config
	Ent             *ent.Client
	SystemService   *SystemService
	WebhookNotifier *WebhookNotifier
	// EventBus publishes plugin events. Nil skips publication; the business
	// operation still runs. Tests construct the service without a bus.
	EventBus   *events.Bus `optional:"true"`
	HttpClient *httpclient.HttpClient
}

func NewChannelService(params ChannelServiceParams) *ChannelService {
	svc := &ChannelService{
		modelCache: params.ModelCache,
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		SystemService:             params.SystemService,
		WebhookNotifier:           params.WebhookNotifier,
		EventBus:                  params.EventBus,
		httpClient:                params.HttpClient,
		channelPerfMetrics:        make(map[int]*channelMetrics),
		apiKeyErrorCounts:         make(map[int]map[string]map[int]int),
		apiKeyRuleActionsInFlight: make(map[int]map[string]bool),
		perfCh:                    make(chan *PerformanceRecord, 1024),
	}
	watcherMode := params.CacheConfig.Mode
	if watcherMode == "" {
		watcherMode = xcache.ModeMemory
	}

	if watcherMode == xcache.ModeTwoLevel {
		watcherMode = watcher.ModeRedis
	}

	notifier, err := watcher.NewWatcherFromConfig[live.CacheEvent[struct{}]](watcher.Config{
		Mode:  watcherMode,
		Redis: params.CacheConfig.Redis,
	}, watcher.WatcherFromConfigOptions{
		RedisChannel: "axonhub:cache:channels",
		Buffer:       32,
	})
	if err != nil {
		panic(fmt.Errorf("channel watcher init failed: %w", err))
	}

	svc.channelNotifier = notifier

	// The plugin manager subscribes during construction, after this cache loads.
	// Wait for Fx startup so an immediate OAuth rejection reaches installed plugins.
	if params.Lifecycle != nil {
		svc.deferTokenRefresh = true
		params.Lifecycle.Append(fx.StartHook(svc.startPendingTokenProviders))
	}

	svc.enabledChannelsCache = live.NewCache(live.Options[[]*Channel]{
		Name:            "axonhub:enabled_channels",
		InitialValue:    []*Channel{},
		RefreshInterval: time.Minute,
		RefreshFunc:     svc.onCacheRefreshed,
		OnSwap:          svc.onEnabledChannelsSwap,
		Watcher:         svc.channelNotifier,
	})
	xerrors.NoErr(svc.enabledChannelsCache.Load(context.Background(), true))

	// Start performance metrics background flush
	go svc.startPerformanceProcess()

	return svc
}

func (svc *ChannelService) Stop() {
	svc.enabledChannelsCache.Stop()
}

type ChannelService struct {
	*AbstractService

	modelCache *ModelCacheService

	SystemService   *SystemService
	WebhookNotifier *WebhookNotifier
	// EventBus publishes plugin events. Nil skips publication and does not
	// skip the business operation.
	EventBus *events.Bus

	httpClient *httpclient.HttpClient

	enabledChannelsCache *live.Cache[[]*Channel]
	channelNotifier      watcher.Notifier[live.CacheEvent[struct{}]]

	// Cache swaps can race startup. Only the latest pre-start snapshot should run.
	tokenRefreshMu        sync.Mutex
	deferTokenRefresh     bool
	pendingTokenProviders []*Channel

	// limiterForgetter is invoked after channel mutations so the orchestrator's
	// ChannelLimiterManager can drop the limiter entry for the affected channel.
	// Optional: when nil, mutations skip the call (used in tests / before wiring).
	limiterForgetter ChannelLimiterForgetter

	// providerQuotaInvalidator discards stale quota state after a channel changes
	// its provider identity. Optional for direct service construction in tests.
	providerQuotaInvalidator ChannelProviderQuotaInvalidator

	// perfWindowSeconds is the configurable sliding window size for performance metrics (in seconds)
	// If not set (0), uses defaultPerformanceWindowSize (600 seconds = 10 minutes)
	perfWindowSeconds int64

	// channelPerfMetricsLock protects map lookups and publication only.
	// Each channelMetrics protects its own mutable state with its mu.
	channelPerfMetrics     map[int]*channelMetrics
	channelPerfMetricsLock sync.RWMutex

	// apiKeyErrorCounts stores consecutive auto-disable counters.
	// channelID -> counterKey -> dummy status (always 0) -> count
	apiKeyErrorCounts         map[int]map[string]map[int]int
	apiKeyRuleActionsInFlight map[int]map[string]bool
	apiKeyErrorCountsLock     sync.Mutex
	apiKeyOpsLock             sync.Mutex

	// apiKeyStates holds the per-channel key-selection state of the strategies
	// that must remember their selection across channel snapshots (fixed,
	// round_robin_success). Guarded by apiKeyStatesLock.
	apiKeyStates     map[int]*apiKeySelectionState
	apiKeyStatesLock sync.Mutex

	modelSyncMu            sync.Mutex
	codexVersions          codexVersionCache
	codexCatalogSF         singleflight.Group
	codexCatalogProviderSF singleflight.Group
	codexCatalogOutbounds  sync.Map

	lastModelSyncExecutionTime time.Time

	// cacheVersion is incremented each time the enabled channels cache data is swapped.
	// Used by external caches (e.g., association cache) to detect cache refreshes.
	cacheVersion atomic.Int64

	// perfCh is the channel for performance records for async processing.
	perfCh chan *PerformanceRecord
}

func (svc *ChannelService) RegisterScheduledTasks(ctx context.Context, s *scheduler.Scheduler) error {
	if err := s.Register(ctx, scheduler.TaskSpec{
		Name:        "channel-model-sync",
		Description: "Sync channel models every hour",
		CronExpr:    "11 * * * *",
		Timezone:    "UTC",
	}, svc.runSyncChannelModelsPeriodically); err != nil {
		return err
	}

	// Ticks every minute rather than every five so that a disable_until_cron rule
	// recovers within a minute of the instant it scheduled, matching the finest
	// granularity a crontab expression can express.
	if err := s.Register(ctx, scheduler.TaskSpec{
		Name:        "channel-disabled-api-key-cleanup",
		Description: "Recover temporarily disabled channel credentials and the channels they gated",
		CronExpr:    "* * * * *",
		Timezone:    "UTC",
	}, svc.cleanupExpiredDisabledAPIKeys); err != nil {
		return err
	}

	return s.Register(ctx, scheduler.TaskSpec{
		Name:        "channel-scheduled-disable",
		Description: "Disable and re-enable channels on their configured wall-clock schedules",
		CronExpr:    "* * * * *",
		Timezone:    "UTC",
	}, svc.runScheduledDisableSweep)
}

func (svc *ChannelService) reloadEnabledChannels(ctx context.Context, current []*Channel, lastUpdate time.Time) ([]*Channel, time.Time, bool, error) {
	// Query latest updated channel including soft-deleted ones to detect deletions
	latestUpdatedChannel, err := svc.entFromContext(ctx).Channel.Query().
		Order(ent.Desc(channel.FieldUpdatedAt)).
		First(schematype.SkipSoftDelete(ctx))
	if err != nil && !ent.IsNotFound(err) {
		return current, lastUpdate, false, err
	}

	if latestUpdatedChannel == nil {
		if lastUpdate.IsZero() && len(current) == 0 {
			return current, time.Time{}, false, nil
		}
	} else if !latestUpdatedChannel.UpdatedAt.After(lastUpdate) {
		log.Debug(ctx, "no new channels updated")
		return current, lastUpdate, false, nil
	}

	entities, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.StatusEQ(channel.StatusEnabled)).
		Order(ent.Desc(channel.FieldOrderingWeight)).
		All(ctx)
	if err != nil {
		return current, lastUpdate, false, err
	}

	var channels []*Channel

	for _, c := range entities {
		channel, err := svc.buildChannelWithOutbounds(c)
		if err != nil {
			log.Warn(ctx, "failed to build channel",
				log.String("channel", c.Name),
				log.String("type", c.Type.String()),
				log.Cause(err),
			)

			continue
		}

		// Preload override parameters
		overrideParams := channel.GetBodyOverrideOperations()
		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "created outbound transformer",
				log.String("channel", c.Name),
				log.String("type", c.Type.String()),
				log.Any("override_params", overrideParams),
			)
		}

		// Preload model prices
		svc.preloadModelPrices(ctx, channel)

		// This build feeds the serving set, so let the success report read its
		// key array from now on.
		svc.publishAPIKeySelectionSnapshot(channel)

		channels = append(channels, channel)
	}

	log.Info(ctx, "loaded channels", log.Int("count", len(channels)))

	updateTime := time.Time{}
	if latestUpdatedChannel != nil {
		updateTime = latestUpdatedChannel.UpdatedAt
	}

	return channels, updateTime, true, nil
}

func startTokenProviders(channels []*Channel) {
	for _, ch := range channels {
		if ch != nil && ch.startTokenProvider != nil {
			ch.startTokenProvider()
		}
	}
}

func (svc *ChannelService) startPendingTokenProviders() {
	svc.tokenRefreshMu.Lock()
	defer svc.tokenRefreshMu.Unlock()

	svc.deferTokenRefresh = false
	startTokenProviders(svc.pendingTokenProviders)
	svc.pendingTokenProviders = nil
}

func (svc *ChannelService) onEnabledChannelsSwap(old, new []*Channel) {
	svc.cacheVersion.Add(1)

	svc.tokenRefreshMu.Lock()
	defer svc.tokenRefreshMu.Unlock()
	if svc.deferTokenRefresh {
		svc.pendingTokenProviders = new
	} else {
		startTokenProviders(new)
	}

	if len(old) == 0 {
		return
	}

	oldChannels := append([]*Channel(nil), old...)
	go svc.cleanupSwappedChannels(oldChannels)
}

func (svc *ChannelService) cleanupSwappedChannels(channels []*Channel) {
	defer func() {
		if r := recover(); r != nil {
			log.Error(context.Background(), "channel cache cleanup panicked", log.Any("panic", r))
		}
	}()

	for _, ch := range channels {
		if ch != nil && ch.stopTokenProvider != nil {
			ch.stopTokenProvider()
		}
		stopChannelOutbounds(ch)
		if ch != nil && ch.HTTPClient != nil && ch.HTTPClient != svc.httpClient {
			ch.HTTPClient.CloseIdleConnections()
		}
	}
}

type stoppableOutbound interface {
	Stop()
}

func stopChannelOutbounds(ch *Channel) {
	if ch == nil {
		return
	}

	seen := map[stoppableOutbound]struct{}{}
	stopOutbound := func(out transformer.Outbound) {
		stoppable, ok := out.(stoppableOutbound)
		if !ok || stoppable == nil {
			return
		}
		if _, ok := seen[stoppable]; ok {
			return
		}
		seen[stoppable] = struct{}{}
		stoppable.Stop()
	}

	stopOutbound(ch.Outbound)
	for _, out := range ch.Outbounds {
		stopOutbound(out)
	}
}

// GetCacheVersion returns the current cache version counter.
// This is incremented on every enabled channels cache swap and can be used
// by external caches to detect when the underlying channel data has changed.
func (svc *ChannelService) GetCacheVersion() int64 {
	return svc.cacheVersion.Load()
}

// GetEnabledChannels returns all enabled channels.
// This method hides the internal field and provides a stable interface.
//
// WARNING: The returned slice and its elements are internal cached state.
// DO NOT modify the returned slice or any of its Channel elements.
// Modifications will not persist and may cause data inconsistency.
func (svc *ChannelService) GetEnabledChannels() []*Channel {
	return svc.enabledChannelsCache.GetData()
}

// GetEnabledChannel returns the enabled channel by id, or nil if not found.
func (svc *ChannelService) GetEnabledChannel(id int) *Channel {
	for _, ch := range svc.GetEnabledChannels() {
		if ch.ID == id {
			return ch
		}
	}

	return nil
}

func (svc *ChannelService) SetEnabledChannelsForTest(channels []*Channel) {
	svc.enabledChannelsCache.Stop()

	svc.enabledChannelsCache = live.NewCache(live.Options[[]*Channel]{
		Name:            "enabled_channels_test",
		InitialValue:    channels,
		RefreshInterval: 24 * time.Hour,
		RefreshFunc: func(ctx context.Context, current []*Channel, lastUpdate time.Time) ([]*Channel, time.Time, bool, error) {
			return current, lastUpdate, false, nil
		},
	})
}

// GetChannel retrieves a specific channel by ID for testing purposes,
// including disabled channels. This bypasses the normal enabled-only filtering.
func (svc *ChannelService) GetChannel(ctx context.Context, channelID int) (*Channel, error) {
	// Get the channel entity from database (including disabled ones)
	entity, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return nil, fmt.Errorf("channel not found: %w", err)
	}

	return svc.buildChannelWithOutbounds(entity)
}

// GetChannelWithKey returns a channel with the outbound transformer's API key
// forced to the given key. This is used by the channel key test flow to test
// a specific key. Each call creates a fresh channel instance, so the override
// does not affect other requests.
func (svc *ChannelService) GetChannelWithKey(ctx context.Context, channelID int, apiKey string) (*Channel, error) {
	entity, err := svc.entFromContext(ctx).Channel.Get(ctx, channelID)
	if err != nil {
		return nil, fmt.Errorf("channel not found: %w", err)
	}

	return svc.buildChannelWithOutbounds(entity, apiKey)
}

// ListModelsInput represents the input for listing models with filters.
type ListModelsInput struct {
	StatusIn                []channel.Status
	IncludeAllChannelModels bool
	IncludeMapping          bool
	IncludePrefix           bool
}

// ModelIdentityWithStatus represents a model with its status.
type ModelIdentityWithStatus struct {
	ID     string
	Status channel.Status
}

// SaveChannelEndpointsInput represents input for saving channel endpoints.
type SaveChannelEndpointsInput struct {
	ChannelID objects.GUID `json:"channelID"`
	// Endpoints are user-configured endpoint overrides.
	// Default endpoints are resolved dynamically from the channel type and are read-only.
	Endpoints []objects.ChannelEndpoint `json:"endpoints"`
}

var statusPriority = map[channel.Status]int{
	channel.StatusEnabled:  3,
	channel.StatusDisabled: 2,
	channel.StatusArchived: 1,
}

// setModelStatus updates the model status in the map with priority logic
// Priority: enabled > disabled > archived.
func setModelStatus(models map[string]channel.Status, modelID string, newStatus channel.Status) {
	if existingStatus, exists := models[modelID]; !exists || statusPriority[newStatus] > statusPriority[existingStatus] {
		models[modelID] = newStatus
	}
}

// ListModels returns all unique models across channels matching the filter criteria.
// It supports filtering by status and optionally including model mappings and prefixes.
func (svc *ChannelService) ListModels(ctx context.Context, input ListModelsInput) ([]*ModelIdentityWithStatus, error) {
	// Build query for channels
	query := svc.entFromContext(ctx).Channel.Query()

	// Apply status filter if provided, otherwise default to enabled
	if len(input.StatusIn) > 0 {
		query = query.Where(channel.StatusIn(input.StatusIn...))
	} else {
		query = query.Where(channel.StatusEQ(channel.StatusEnabled))
	}

	// Get all channels matching the filter
	channels, err := query.All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query channels: %w", err)
	}

	// Collect all unique models from channels with their status
	modelMap := make(map[string]channel.Status)

	for _, ch := range channels {
		if input.IncludeAllChannelModels {
			// Use GetModelEntries to get all model entries (including mapping, prefix, auto_trim)
			bizCh := &Channel{Channel: ch}

			entries := bizCh.GetModelEntries()
			for requestModel := range entries {
				setModelStatus(modelMap, requestModel, ch.Status)
			}
		} else {
			// Add all supported models
			for _, modelID := range ch.SupportedModels {
				setModelStatus(modelMap, modelID, ch.Status)
			}

			// Add model mappings if requested
			if input.IncludeMapping && ch.Settings != nil {
				for _, mapping := range ch.Settings.ModelMappings {
					// Only add the mapping if the target model is supported
					if slices.Contains(ch.SupportedModels, mapping.To) {
						setModelStatus(modelMap, mapping.From, ch.Status)
					}
				}
			}

			// Add models with extra prefix if requested
			if input.IncludePrefix && ch.Settings != nil && ch.Settings.ExtraModelPrefix != "" {
				for _, modelID := range ch.SupportedModels {
					prefixedModel := ch.Settings.ExtraModelPrefix + "/" + modelID
					setModelStatus(modelMap, prefixedModel, ch.Status)
				}
			}
		}
	}

	// Convert map to slice
	models := make([]*ModelIdentityWithStatus, 0, len(modelMap))
	for modelID, status := range modelMap {
		models = append(models, &ModelIdentityWithStatus{
			ID:     modelID,
			Status: status,
		})
	}

	return models, nil
}

func channelSupportsAPIKeyNames(typ channel.Type, credentials objects.ChannelCredentials) bool {
	return typ != channel.TypeAntigravity && typ != channel.TypeGeminiVertex && !credentials.IsOAuth()
}

// NormalizeChannelAPIKeys normalizes ordinary API keys for storage on the given channel type.
func NormalizeChannelAPIKeys(typ channel.Type, credentials *objects.ChannelCredentials) error {
	vertexKeys := slices.Clone(credentials.VertexAPIKeys)
	boundVertexKeys := make(map[string]struct{}, len(vertexKeys))
	for i := range vertexKeys {
		vertexKeys[i].APIKey = strings.TrimSpace(vertexKeys[i].APIKey)
		boundVertexKeys[vertexKeys[i].APIKey] = struct{}{}
	}
	legacyKey := strings.TrimSpace(credentials.APIKey)
	foldLegacyKey := typ != channel.TypeAntigravity && !credentials.IsOAuth() && legacyKey != ""
	_, legacyKeyIsBound := boundVertexKeys[legacyKey]
	if len(credentials.APIKeys) == 0 {
		if foldLegacyKey && legacyKeyIsBound {
			credentials.APIKey = ""
		}
		credentials.VertexAPIKeys = vertexKeys
		return nil
	}

	supportsNames := channelSupportsAPIKeyNames(typ, *credentials)
	entries := make(objects.ChannelAPIKeys, 0, len(credentials.APIKeys)+1)
	seen := make(map[string]struct{}, len(credentials.APIKeys)+1)
	prependLegacyKey := foldLegacyKey && !legacyKeyIsBound
	if prependLegacyKey {
		entries = append(entries, objects.ChannelAPIKey{Key: legacyKey})
		seen[legacyKey] = struct{}{}
	}

	legacyKeyMatchedInList := false
	for _, entry := range credentials.APIKeys {
		entry.Key = strings.TrimSpace(entry.Key)
		if entry.Key == "" {
			continue
		}
		if _, isBound := boundVertexKeys[entry.Key]; isBound {
			continue
		}
		_, exists := seen[entry.Key]
		// Keep the scalar's routing position and take its name from the first list match.
		inheritName := prependLegacyKey && entry.Key == legacyKey && !legacyKeyMatchedInList
		legacyKeyMatchedInList = legacyKeyMatchedInList || inheritName
		if exists && !inheritName {
			continue
		}
		if supportsNames {
			entry.Name = strings.TrimSpace(entry.Name)
			if utf8.RuneCountInString(entry.Name) > objects.MaxChannelAPIKeyNameRunes {
				return xerrors.ValidationError("API key name must be at most 64 characters")
			}
		} else {
			entry.Name = ""
		}
		if inheritName {
			entries[0].Name = entry.Name
		} else {
			entries = append(entries, entry)
			seen[entry.Key] = struct{}{}
		}
	}
	if foldLegacyKey {
		credentials.APIKey = ""
	}
	credentials.APIKeys = entries
	credentials.VertexAPIKeys = vertexKeys
	return nil
}

// CanonicalizeDisabledAPIKeys keeps disable records attached to normalized credentials.
func CanonicalizeDisabledAPIKeys(disabled []objects.DisabledAPIKey, canonicalRefs []string) ([]objects.DisabledAPIKey, bool) {
	if len(disabled) == 0 || len(canonicalRefs) == 0 {
		return disabled, false
	}

	refs := make(map[string]struct{}, len(canonicalRefs))
	for _, ref := range canonicalRefs {
		refs[ref] = struct{}{}
	}
	positions := make(map[string]int, len(refs))
	var result []objects.DisabledAPIKey
	for i, entry := range disabled {
		key := entry.Key
		if _, exact := refs[key]; !exact {
			key = strings.TrimSpace(key)
		}
		if _, matches := refs[key]; matches {
			previous, duplicate := positions[key]
			if result == nil && (entry.Key != key || duplicate) {
				result = make([]objects.DisabledAPIKey, i, len(disabled))
				copy(result, disabled[:i])
			}
			entry.Key = key
			if duplicate {
				result[previous] = mergeDisabledAPIKeyEntries(result[previous], entry)
				continue
			}
			positions[key] = i
			if result != nil {
				positions[key] = len(result)
			}
		}
		if result != nil {
			result = append(result, entry)
		}
	}
	if result == nil {
		return disabled, false
	}
	return result, true
}

func mergeDisabledAPIKeyEntries(a, b objects.DisabledAPIKey) objects.DisabledAPIKey {
	aActive, bActive := !a.IsExpired(), !b.IsExpired()
	if aActive && !bActive {
		return a
	}
	if bActive && !aActive {
		return b
	}
	merged := a
	if a.ExpiresAt != nil && (b.ExpiresAt == nil || b.ExpiresAt.After(*a.ExpiresAt)) {
		merged = b
	}
	if aActive && bActive {
		merged.QuotaDisabled = a.QuotaDisabled && b.QuotaDisabled
	}
	return merged
}

// createChannel creates a new channel without triggering a reload.
// This is useful for batch operations where reload should happen once at the end.
func (svc *ChannelService) createChannel(ctx context.Context, input ent.CreateChannelInput) (*ent.Channel, error) {
	// The xAI Subscription provider owns its URL and ignores custom endpoints.
	// Reject channel-only Realtime input before that provider normalization so a
	// direct biz caller cannot have an unsupported protocol silently discarded.
	if input.Type == channel.TypeXaiSubscription {
		for _, endpoint := range input.Endpoints {
			if objects.IsRealtimeAPIFormat(endpoint.APIFormat) {
				return nil, objects.RealtimeEndpointInputError()
			}
		}
	}
	sanitizedSettings, err := normalizeCommandCodeQuotaCookieSettings(input.Settings, input.Type)
	if err != nil {
		return nil, err
	}
	if sanitizedSettings != nil {
		input.Settings = sanitizedSettings
	}
	if input.Type == channel.TypeXaiSubscription {
		officialBaseURL := xaisubscription.DefaultBaseURL
		input.BaseURL = &officialBaseURL
		input.Endpoints = nil
	}
	if isCommandCodeChannelType(input.Type) {
		baseURL := ""
		if input.BaseURL != nil {
			baseURL = *input.BaseURL
		}
		if err := validateCommandCodeBaseURL(baseURL); err != nil {
			return nil, err
		}
	}

	if err := NormalizeAPIKeyAutoDisableRules(input.Policies); err != nil {
		return nil, err
	}
	if err := NormalizeScheduledDisable(input.Policies); err != nil {
		return nil, err
	}
	baseURL := lo.FromPtr(input.BaseURL)
	if err := validateEndpointsForChannelType(input.Type, input.Endpoints, baseURL); err != nil {
		return nil, fmt.Errorf("invalid endpoints: %w", err)
	}
	if input.Settings != nil {
		if err := ValidateChannelRealtime(input.Type, input.Settings.Realtime); err != nil {
			return nil, err
		}
	}
	input.Settings = normalizeModelProtocols(input.Settings, &ent.Channel{Type: input.Type, BaseURL: baseURL, Endpoints: input.Endpoints})
	input.Settings = applyDefaultTransformOptions(input.Type, input.Settings)
	input.Endpoints = NormalizeEndpoints(input.Endpoints, baseURL)
	if err := validateVertexCredentialEndpoints(input.Type, input.Credentials, input.Endpoints); err != nil {
		return nil, err
	}

	if input.Settings != nil {
		// A new channel may intentionally be created before its model list is
		// populated (for example by a bulk configuration flow). An empty list is
		// therefore not evidence that every submitted override is stale. Keep the
		// overrides until the channel has an actual model list; updates retain the
		// existing cleanup behavior below.
		if len(input.SupportedModels) > 0 {
			RemoveRemovedModelProtocolOverrides(input.Settings, input.SupportedModels)
		}

		if input.Settings.BodyOverrideOperations != nil {
			if err := ValidateBodyOverrideOperations(input.Settings.BodyOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid body override operations: %w", err)
			}
		}

		if input.Settings.HeaderOverrideOperations != nil {
			if err := ValidateOverrideHeaders(input.Settings.HeaderOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid header override operations: %w", err)
			}
		}

		if err := ValidateRateLimit(input.Settings.RateLimit); err != nil {
			return nil, fmt.Errorf("invalid rate limit: %w", err)
		}

		if err := NormalizeResponseTimeout(input.Settings); err != nil {
			return nil, fmt.Errorf("invalid response timeout: %w", err)
		}

		if err := NormalizeRetryableStatusCodes(input.Settings); err != nil {
			return nil, err
		}

		if err := NormalizeRetryableErrorPatterns(input.Settings); err != nil {
			return nil, err
		}

		if err := ValidateMaxSingleChannelRetries(input.Settings); err != nil {
			return nil, err
		}

		if err := ValidateTransformOptions(input.Settings); err != nil {
			return nil, err
		}

		if err := validateModelProtocols(input.Settings, &ent.Channel{Type: input.Type, BaseURL: baseURL, Endpoints: input.Endpoints}); err != nil {
			return nil, fmt.Errorf("invalid model protocols: %w", err)
		}
	}

	if err := ValidateVertexAPIKeys(input.Type, input.Credentials); err != nil {
		return nil, err
	}
	if err := NormalizeChannelAPIKeys(input.Type, &input.Credentials); err != nil {
		return nil, err
	}

	createBuilder := svc.entFromContext(ctx).Channel.Create().
		SetType(input.Type).
		SetNillableBaseURL(input.BaseURL).
		SetNillableRemark(input.Remark).
		SetName(input.Name).
		SetCredentials(input.Credentials).
		SetSupportedModels(input.SupportedModels).
		SetManualModels(input.ManualModels).
		SetDefaultTestModel(input.DefaultTestModel).
		SetNillableAutoSyncSupportedModels(input.AutoSyncSupportedModels).
		SetNillableAutoSyncModelPattern(input.AutoSyncModelPattern).
		SetSettings(input.Settings)

	if input.Endpoints != nil {
		createBuilder.SetEndpoints(input.Endpoints)
	}

	if input.Tags != nil {
		createBuilder.SetTags(input.Tags)
	}

	if input.Policies != nil {
		createBuilder.SetPolicies(*input.Policies)
	}

	channel, err := createBuilder.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create channel: %w", err)
	}

	return channel, nil
}

// CreateChannel creates a new channel with the provided input.
func (svc *ChannelService) CreateChannel(ctx context.Context, input ent.CreateChannelInput) (*ent.Channel, error) {
	// Check if a channel with the same name already exists
	existing, err := svc.entFromContext(ctx).Channel.Query().
		Where(channel.Name(input.Name)).
		First(ctx)
	if err != nil && !ent.IsNotFound(err) {
		return nil, fmt.Errorf("failed to check channel name: %w", err)
	}

	if existing != nil {
		return nil, xerrors.DuplicateNameError("channel", input.Name)
	}

	var created *ent.Channel
	err = svc.RunInTransaction(ctx, func(ctx context.Context) error {
		channel, err := svc.createChannel(ctx, input)
		if err != nil {
			return err
		}

		if _, err := svc.ensureChannelModelPrices(ctx, channel.ID, input.SupportedModels); err != nil {
			return err
		}

		created = channel

		return nil
	})
	if err != nil {
		return nil, err
	}
	if ent.TxFromContext(ctx) == nil {
		created.Unwrap()
	}

	svc.reloadChannelsAfterCommit(ctx)

	return created, nil
}

// ValidateMaxSingleChannelRetries rejects a per-channel same-channel retry
// override outside the supported range, so a value written through the API can
// neither break channel reads nor exceed the editor's bounds.
func ValidateMaxSingleChannelRetries(settings *objects.ChannelSettings) error {
	if settings == nil || settings.MaxSingleChannelRetries == nil {
		return nil
	}

	value := *settings.MaxSingleChannelRetries
	if value < 0 || value > 65535 {
		return fmt.Errorf("invalid max single channel retries %d: must be between 0 and 65535", value)
	}

	return nil
}

const mistralDefaultMaxImages = 20

// applyDefaultTransformOptions pre-populates an explicit default image cap
// for newly created Mistral channels when neither image pruning field was
// supplied by the caller (ImagePruneBatchSize stays nil so the orchestrator
// automatically derives max(1, MaxImages/4)). Updates never re-apply this
// default, so clearing MaxImages disables pruning cleanly.
func applyDefaultTransformOptions(channelType channel.Type, settings *objects.ChannelSettings) *objects.ChannelSettings {
	if channelType != channel.TypeMistralStudio && channelType != channel.TypeMistralVibe {
		return settings
	}
	if settings != nil && (settings.TransformOptions.MaxImages != nil || settings.TransformOptions.ImagePruneBatchSize != nil) {
		return settings
	}

	out := objects.ChannelSettings{
		ModelMappings: []objects.ModelMapping{},
	}
	if settings != nil {
		out = *settings
	}
	out.TransformOptions.MaxImages = lo.ToPtr(mistralDefaultMaxImages)

	return &out
}

// ValidateTransformOptions rejects invalid image pruning settings on channel transform options.
func ValidateTransformOptions(settings *objects.ChannelSettings) error {
	if settings == nil {
		return nil
	}

	opts := settings.TransformOptions
	if opts.MaxImages != nil && *opts.MaxImages <= 0 {
		return fmt.Errorf("invalid max images %d: must be greater than 0", *opts.MaxImages)
	}

	if opts.ImagePruneBatchSize != nil {
		if *opts.ImagePruneBatchSize <= 0 {
			return fmt.Errorf("invalid image prune batch size %d: must be greater than 0", *opts.ImagePruneBatchSize)
		}
		if opts.MaxImages == nil {
			return fmt.Errorf("invalid image prune batch size %d: requires max images to be set", *opts.ImagePruneBatchSize)
		}
		if *opts.ImagePruneBatchSize > *opts.MaxImages {
			return fmt.Errorf("invalid image prune batch size %d: must not exceed max images %d", *opts.ImagePruneBatchSize, *opts.MaxImages)
		}
	}

	return nil
}

// NormalizeRetryableStatusCodes validates, deduplicates, and sorts additional
// retryable HTTP status codes configured on a channel.
func NormalizeRetryableStatusCodes(settings *objects.ChannelSettings) error {
	if settings == nil || len(settings.RetryableStatusCodes) == 0 {
		return nil
	}

	codes := slices.Clone(settings.RetryableStatusCodes)
	for _, code := range codes {
		if code < 400 || code > 599 {
			return fmt.Errorf("invalid retryable status code %d: must be between 400 and 599", code)
		}
	}

	slices.Sort(codes)
	settings.RetryableStatusCodes = slices.Compact(codes)

	return nil
}

// NormalizeRetryableErrorPatterns validates, deduplicates, and trims additional
// retryable error text matchers configured on a channel.
func NormalizeRetryableErrorPatterns(settings *objects.ChannelSettings) error {
	if settings == nil || len(settings.RetryableErrorPatterns) == 0 {
		return nil
	}

	patterns := make([]objects.RetryableErrorPattern, 0, len(settings.RetryableErrorPatterns))
	seen := make(map[string]struct{}, len(settings.RetryableErrorPatterns))

	for _, pattern := range settings.RetryableErrorPatterns {
		pattern.Pattern = strings.TrimSpace(pattern.Pattern)
		if pattern.Pattern == "" {
			continue
		}

		if pattern.Regex {
			if _, err := regexp.Compile(pattern.Pattern); err != nil {
				return fmt.Errorf("invalid retryable error regex %q: %w", pattern.Pattern, err)
			}
		}

		key := fmt.Sprintf("%t\x00%s", pattern.Regex, pattern.Pattern)
		if _, ok := seen[key]; ok {
			continue
		}

		seen[key] = struct{}{}
		patterns = append(patterns, pattern)
	}

	settings.RetryableErrorPatterns = patterns

	return nil
}

// NormalizeAPIKeyAutoDisableRules validates and canonicalizes channel-scoped
// API key rules before they are persisted.
func NormalizeAPIKeyAutoDisableRules(policies *objects.ChannelPolicies) error {
	if policies == nil {
		return nil
	}

	switch policies.APIKeyAutoDisableMode {
	case objects.APIKeyAutoDisableModeInherit:
		policies.APIKeyAutoDisableRules = nil
		return nil
	case objects.APIKeyAutoDisableModeCustom:
		if len(policies.APIKeyAutoDisableRules) == 0 {
			policies.APIKeyAutoDisableMode = objects.APIKeyAutoDisableModeInherit
			return nil
		}
	}

	if len(policies.APIKeyAutoDisableRules) == 0 {
		return nil
	}

	rules, err := normalizeAutoDisableRules(policies.APIKeyAutoDisableRules, true)
	if err != nil {
		return err
	}
	policies.APIKeyAutoDisableRules = rules
	return nil
}

// normalizeAutoDisableRules validates a rule list. Global retry policy uses
// allowDelete=false so permanent_disable_delete is rejected there.
func normalizeAutoDisableRules(rules []objects.APIKeyAutoDisableRule, allowDelete bool) ([]objects.APIKeyAutoDisableRule, error) {
	if len(rules) == 0 {
		return rules, nil
	}

	normalized := slices.Clone(rules)
	for i := range normalized {
		rule := &normalized[i]
		if rule.Times < 1 {
			return nil, fmt.Errorf("API key rule %d consecutive error count must be at least 1", i+1)
		}

		// Each action owns one schedule field; the others are cleared so a rule
		// edited from one action to another cannot leave stale settings behind.
		switch rule.Action {
		case objects.APIKeyAutoDisableActionTemporary:
			if rule.DisableDurationMinutes == nil {
				return nil, fmt.Errorf("API key rule %d requires a disable duration for temporary disable", i+1)
			}
			if *rule.DisableDurationMinutes < 1 {
				return nil, fmt.Errorf("API key rule %d disable duration must be at least 1 minute", i+1)
			}

			rule.DisableUntilCron = ""
			rule.DisableUntilTimezone = ""
		case objects.APIKeyAutoDisableActionUntilCron:
			rule.DisableUntilCron = strings.TrimSpace(rule.DisableUntilCron)
			rule.DisableUntilTimezone = strings.TrimSpace(rule.DisableUntilTimezone)

			if rule.DisableUntilCron == "" {
				return nil, fmt.Errorf("API key rule %d requires a cron expression for scheduled recovery", i+1)
			}

			if _, err := cronexpr.Parse(rule.DisableUntilCron); err != nil {
				return nil, fmt.Errorf("API key rule %d has invalid cron expression %q: %w", i+1, rule.DisableUntilCron, err)
			}

			if rule.DisableUntilTimezone != "" {
				if _, err := time.LoadLocation(rule.DisableUntilTimezone); err != nil {
					return nil, fmt.Errorf("API key rule %d has invalid timezone %q: %w", i+1, rule.DisableUntilTimezone, err)
				}
			}

			rule.DisableDurationMinutes = nil
		case objects.APIKeyAutoDisableActionPermanent:
			rule.DisableDurationMinutes = nil
			rule.DisableUntilCron = ""
			rule.DisableUntilTimezone = ""
		case objects.APIKeyAutoDisableActionPermanentDelete:
			if !allowDelete {
				return nil, fmt.Errorf("API key rule %d cannot use permanent_disable_delete in global auto-disable settings", i+1)
			}
			rule.DisableDurationMinutes = nil
			rule.DisableUntilCron = ""
			rule.DisableUntilTimezone = ""
		default:
			return nil, fmt.Errorf("API key rule %d has unsupported action %q", i+1, rule.Action)
		}

		codes := slices.Clone(rule.StatusCodes)
		for _, code := range codes {
			if code < 100 || code > 599 {
				return nil, fmt.Errorf("API key rule %d has invalid HTTP status code %d", i+1, code)
			}
		}
		slices.Sort(codes)
		rule.StatusCodes = slices.Compact(codes)

		patterns := make([]string, 0, len(rule.KeywordPatterns))
		seen := make(map[string]struct{}, len(rule.KeywordPatterns))
		for _, pattern := range rule.KeywordPatterns {
			pattern = strings.TrimSpace(pattern)
			if pattern == "" {
				continue
			}
			if _, ok := seen[pattern]; ok {
				continue
			}
			seen[pattern] = struct{}{}
			patterns = append(patterns, pattern)
		}
		rule.KeywordPatterns = patterns
	}

	return normalized, nil
}

// UpdateChannel updates a channel with the provided input. Callers that
// merge patches onto a previously read snapshot (see UpdateChannelSettings)
// can carry the snapshot's version in the context via withChannelExpectedVersion;
// the update is then optimistic-locked against that version and fails with
// ErrChannelUpdatedConcurrently when the channel was updated concurrently.
func (svc *ChannelService) UpdateChannel(ctx context.Context, id int, input *ent.UpdateChannelInput) (*ent.Channel, error) {
	// Reject Realtime before provider normalization can discard submitted endpoints.
	if slices.ContainsFunc(input.Endpoints, func(endpoint objects.ChannelEndpoint) bool {
		return objects.IsRealtimeAPIFormat(endpoint.APIFormat)
	}) {
		return nil, objects.RealtimeEndpointInputError()
	}
	// Explicitly validate append payloads as well: SetInput must never silently
	// swallow a forbidden realtime protocol at an endpoint boundary.
	if err := ValidateEndpoints(input.AppendEndpoints); err != nil {
		return nil, err
	}
	log.Debug(ctx, "UpdateChannel", log.Int("id", id))
	expectedUpdatedAt, _ := ctx.Value(channelExpectedVersionKey{}).(*time.Time)
	// Snapshot the provider identity before normalizing Command Code settings.
	// Settings-only updates need this snapshot to reject a concurrent type
	// change that could otherwise leave a quota cookie on the wrong channel.
	existingIdentity, err := authz.RunWithScopeDecision(ctx, scopes.ScopeWriteChannels, func(queryCtx context.Context) (*ent.Channel, error) {
		return svc.entFromContext(queryCtx).Channel.Query().
			Where(channel.IDEQ(id)).
			Select(channel.FieldType, channel.FieldBaseURL, channel.FieldUpdatedAt).
			Only(queryCtx)
	})
	if err != nil {
		return nil, fmt.Errorf("failed to load channel provider identity: %w", err)
	}

	effectiveType := existingIdentity.Type
	if input.Type != nil {
		effectiveType = *input.Type
	}

	commandCodeQuotaSettings := input.Settings != nil &&
		(isCommandCodeChannelType(effectiveType) ||
			(input.Settings.ProviderQuota != nil && input.Settings.ProviderQuota.CommandCode != nil))
	guardProviderIdentity := input.Type != nil || input.BaseURL != nil || input.Endpoints != nil || commandCodeQuotaSettings ||
		expectedUpdatedAt != nil

	// A cleared Command Code quota cookie must invalidate the old persisted
	// status, regardless of whether the client sent null or an empty object.
	quotaCookieCleared := false

	if input.Settings != nil {
		if isCommandCodeChannelType(effectiveType) && (input.Settings.ProviderQuota == nil || commandCodeQuotaCookieIsBlank(input.Settings)) {
			input.Settings = clearCommandCodeQuotaSettings(input.Settings)
			quotaCookieCleared = true
		}

		sanitizedSettings, err := normalizeCommandCodeQuotaCookieSettings(input.Settings, effectiveType)
		if err != nil {
			return nil, err
		}
		if sanitizedSettings != nil {
			input.Settings = sanitizedSettings
		}

		if err := ValidateMaxSingleChannelRetries(input.Settings); err != nil {
			return nil, err
		}

		if err := ValidateTransformOptions(input.Settings); err != nil {
			return nil, err
		}
	}

	if err := NormalizeAPIKeyAutoDisableRules(input.Policies); err != nil {
		return nil, err
	}
	if err := NormalizeScheduledDisable(input.Policies); err != nil {
		return nil, err
	}
	officialBaseURL := xaisubscription.DefaultBaseURL
	if input.Type != nil && *input.Type == channel.TypeXaiSubscription {
		input.BaseURL = &officialBaseURL
		input.Endpoints = []objects.ChannelEndpoint{}
	} else if input.Type == nil && (input.BaseURL != nil || input.Endpoints != nil) {
		existing, err := svc.entFromContext(ctx).Channel.Query().Where(channel.IDEQ(id), channel.TypeEQ(channel.TypeXaiSubscription)).Exist(ctx)
		if err != nil {
			return nil, fmt.Errorf("failed to check xAI subscription channel: %w", err)
		}
		if existing {
			input.BaseURL = &officialBaseURL
			input.Endpoints = []objects.ChannelEndpoint{}
		}
	}
	effectiveBaseURL := existingIdentity.BaseURL
	if input.BaseURL != nil {
		effectiveBaseURL = *input.BaseURL
	}
	if isCommandCodeChannelType(effectiveType) {
		if err := validateCommandCodeBaseURL(effectiveBaseURL); err != nil {
			return nil, err
		}
	}

	// Check if name is being updated and if it conflicts with existing channels
	if input.Name != nil {
		existing, err := svc.entFromContext(ctx).Channel.Query().
			Where(
				channel.Name(*input.Name),
				channel.IDNEQ(id),
			).
			First(ctx)
		if err != nil && !ent.IsNotFound(err) {
			return nil, fmt.Errorf("failed to check channel name: %w", err)
		}

		if existing != nil {
			return nil, xerrors.DuplicateNameError("channel", *input.Name)
		}
	}

	// Synchronize overrides even for callers that have write_channels without
	// read_channels. The scoped decision permits only this internal read required
	// to preserve the write invariant; it does not expose channel data to callers.
	if input.SupportedModels != nil {
		settings := input.Settings
		if settings == nil {
			existing, err := authz.RunWithScopeDecision(ctx, scopes.ScopeWriteChannels, func(queryCtx context.Context) (*ent.Channel, error) {
				return svc.entFromContext(queryCtx).Channel.Query().
					Where(channel.IDEQ(id)).
					Select(channel.FieldSettings).
					Only(queryCtx)
			})
			if err != nil {
				return nil, fmt.Errorf("failed to load channel settings for model protocol sync: %w", err)
			}
			settings = existing.Settings
		}

		if settings != nil && RemoveRemovedModelProtocolOverrides(settings, input.SupportedModels) && input.Settings == nil {
			input.Settings = settings
		}
	}

	if input.Settings != nil {
		// Always normalize and validate override settings.
		if input.Settings.BodyOverrideOperations != nil {
			if err := ValidateBodyOverrideOperations(input.Settings.BodyOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid body override operations: %w", err)
			}
		}

		if input.Settings.HeaderOverrideOperations != nil {
			if err := ValidateOverrideHeaders(input.Settings.HeaderOverrideOperations); err != nil {
				return nil, fmt.Errorf("invalid header override operations: %w", err)
			}
		}

		if err := ValidateRateLimit(input.Settings.RateLimit); err != nil {
			return nil, fmt.Errorf("invalid rate limit: %w", err)
		}

		if err := NormalizeResponseTimeout(input.Settings); err != nil {
			return nil, fmt.Errorf("invalid response timeout: %w", err)
		}

		if err := NormalizeRetryableStatusCodes(input.Settings); err != nil {
			return nil, err
		}

		if err := NormalizeRetryableErrorPatterns(input.Settings); err != nil {
			return nil, err
		}
	}

	if input.Settings != nil || input.Endpoints != nil || input.Type != nil || input.BaseURL != nil || input.Credentials != nil {
		existing, err := authz.RunWithScopeDecision(ctx, scopes.ScopeWriteChannels, func(queryCtx context.Context) (*ent.Channel, error) {
			return svc.entFromContext(queryCtx).Channel.Query().
				Where(channel.IDEQ(id)).
				Select(channel.FieldType, channel.FieldBaseURL, channel.FieldEndpoints, channel.FieldSettings, channel.FieldCredentials).
				Only(queryCtx)
		})
		if err != nil {
			return nil, fmt.Errorf("failed to load channel for endpoint validation: %w", err)
		}
		channelType := existing.Type
		if input.Type != nil {
			channelType = *input.Type
		}
		realtimeSettings := input.Settings
		if realtimeSettings == nil {
			realtimeSettings = existing.Settings
		}
		if realtimeSettings != nil {
			if err := ValidateChannelRealtime(channelType, realtimeSettings.Realtime); err != nil {
				return nil, err
			}
		}
		baseURL := existing.BaseURL
		if input.BaseURL != nil {
			baseURL = *input.BaseURL
		}
		endpoints := existing.Endpoints
		if input.Endpoints != nil {
			endpoints = input.Endpoints
		}
		if err := validateEndpointsForChannelType(channelType, endpoints, baseURL); err != nil {
			return nil, fmt.Errorf("invalid endpoints: %w", err)
		}
		credentials := existing.Credentials
		if input.Credentials != nil {
			credentials = *input.Credentials
		}
		if err := validateVertexCredentialEndpoints(channelType, credentials, NormalizeEndpoints(endpoints, baseURL)); err != nil {
			return nil, err
		}
		protocolSettings := input.Settings
		protocolSource := &ent.Channel{Type: channelType, BaseURL: baseURL, Endpoints: endpoints}
		if protocolSettings == nil {
			protocolSettings = existing.Settings
			protocolSource = existing
		}
		normalizedSettings := normalizeModelProtocols(protocolSettings, protocolSource)
		if err := validateModelProtocols(normalizedSettings, &ent.Channel{Type: channelType, BaseURL: baseURL, Endpoints: endpoints}); err != nil {
			return nil, fmt.Errorf("invalid model protocols: %w", err)
		}
		if input.Settings != nil || normalizedSettings != protocolSettings {
			input.Settings = normalizedSettings
		}
		if input.Endpoints != nil {
			input.Endpoints = NormalizeEndpoints(input.Endpoints, baseURL)
		}
	}

	lockAPIKeyOps := input.Credentials != nil || input.Type != nil
	if lockAPIKeyOps {
		svc.apiKeyOpsLock.Lock()
	}

	var updated *ent.Channel
	providerIdentityChanged := false
	clearStaleQuotaSettings := input.Settings == nil && input.Type != nil &&
		!isCommandCodeChannelType(*input.Type)
	err = svc.RunInTransaction(ctx, func(ctx context.Context) error {
		db := svc.entFromContext(ctx)

		// Guard against changes since the initial provider or caller snapshot.
		mut := db.Channel.UpdateOneID(id).
			SetNillableType(input.Type).
			SetNillableBaseURL(input.BaseURL).
			SetNillableName(input.Name).
			SetNillableDefaultTestModel(input.DefaultTestModel).
			SetNillableOrderingWeight(input.OrderingWeight).
			SetNillableAutoSyncSupportedModels(input.AutoSyncSupportedModels)
		if guardProviderIdentity {
			guardUpdatedAt := existingIdentity.UpdatedAt
			if expectedUpdatedAt != nil {
				guardUpdatedAt = *expectedUpdatedAt
			}
			mut.Where(channel.UpdatedAtEQ(guardUpdatedAt))
		}

		if input.SupportedModels != nil {
			mut.SetSupportedModels(input.SupportedModels)
		}

		if input.ManualModels != nil {
			mut.SetManualModels(input.ManualModels)
		}

		if input.Tags != nil {
			mut.SetTags(input.Tags)
		}

		if input.Settings != nil {
			mut.SetSettings(input.Settings)
		} else if clearStaleQuotaSettings {
			// Type change away from the Command Code variants with no settings
			// block: read the stored settings inside the same transaction and
			// drop any orphaned quota cookie.
			existingSettings, err := db.Channel.Query().
				Where(channel.IDEQ(id)).
				Select(channel.FieldSettings).
				Only(ctx)
			if err != nil {
				return fmt.Errorf("failed to load channel settings: %w", err)
			}
			mut.SetSettings(clearCommandCodeQuotaSettings(existingSettings.Settings))
		}

		if input.Policies != nil {
			mut.SetPolicies(*input.Policies)
		}

		if input.Credentials != nil || input.Type != nil {
			existing, err := db.Channel.Query().
				Where(channel.IDEQ(id)).
				Select(channel.FieldType, channel.FieldCredentials, channel.FieldDisabledAPIKeys, channel.FieldUpdatedAt,
					channel.FieldStatus, channel.FieldErrorMessage, channel.FieldAutoDisabledAt, channel.FieldName).
				Only(ctx)
			if err != nil {
				return fmt.Errorf("failed to load existing channel credentials: %w", err)
			}
			if !guardProviderIdentity {
				mut.Where(channel.UpdatedAtEQ(existing.UpdatedAt))
			}
			effectiveType := existing.Type
			if input.Type != nil {
				effectiveType = *input.Type
			}
			credentials := existing.Credentials
			if input.Credentials != nil {
				credentials = *input.Credentials
			}
			if credentials.ManagementAPIKey == "" && isZenmuxChannelType(effectiveType) {
				credentials.ManagementAPIKey = existing.Credentials.ManagementAPIKey
			}
			if err := ValidateVertexAPIKeys(effectiveType, credentials); err != nil {
				return err
			}
			if err := NormalizeChannelAPIKeys(effectiveType, &credentials); err != nil {
				return err
			}
			if input.Credentials != nil || credentials.APIKey != existing.Credentials.APIKey ||
				!slices.Equal(credentials.APIKeys, existing.Credentials.APIKeys) ||
				!slices.Equal(credentials.VertexAPIKeys, existing.Credentials.VertexAPIKeys) {
				mut.SetCredentials(credentials)
			}
			refs := credentials.GetAllCredentialRefs()
			disabledKeys, changed := CanonicalizeDisabledAPIKeys(existing.DisabledAPIKeys, refs)
			if input.Credentials != nil && (len(existing.Credentials.VertexServiceAccounts) > 0 || len(credentials.VertexServiceAccounts) > 0) {
				disabledKeys = lo.Filter(disabledKeys, func(disabled objects.DisabledAPIKey, _ int) bool {
					return slices.Contains(refs, disabled.Key)
				})
				changed = true
				mut = applyRecoveredChannelStatus(ctx, mut, existing, credentials, disabledKeys)
			}
			if changed {
				mut.SetDisabledAPIKeys(disabledKeys)
			}
		}

		if input.Remark != nil {
			mut.SetRemark(*input.Remark)
		}

		if input.ClearRemark {
			mut.ClearRemark()
		}

		if input.ClearAutoSyncModelPattern {
			mut.ClearAutoSyncModelPattern()
		} else if input.AutoSyncModelPattern != nil {
			mut.SetAutoSyncModelPattern(*input.AutoSyncModelPattern)
		}

		if input.Endpoints != nil {
			mut.SetEndpoints(input.Endpoints)
		}

		if input.ClearErrorMessage {
			mut.ClearErrorMessage()
		}

		channel, err := mut.Save(ctx)
		if err != nil {
			if ent.IsNotFound(err) {
				return ErrChannelUpdatedConcurrently
			}
			return fmt.Errorf("failed to update channel: %w", err)
		}
		if guardProviderIdentity {
			providerIdentityChanged = channel.Type != existingIdentity.Type ||
				channel.BaseURL != existingIdentity.BaseURL
		}

		if input.SupportedModels != nil {
			if _, err := svc.ensureChannelModelPrices(ctx, id, input.SupportedModels); err != nil {
				return err
			}
		}

		updated = channel

		return nil
	})
	if lockAPIKeyOps {
		svc.apiKeyOpsLock.Unlock()
	}
	if err != nil {
		return nil, err
	}
	if ent.TxFromContext(ctx) == nil {
		updated.Unwrap()
	}
	if providerIdentityChanged || quotaCookieCleared {
		runAfterCommit(ctx, func(ctx context.Context) {
			svc.invalidateProviderQuota(ctx, id)
		})
	}

	// Intentionally NO forgetLimiter call: ChannelLimiterManager.GetOrCreate
	// already detects rate-limit changes via cfg equality and rebuilds on the
	// next request. Calling Forget on every update (including unrelated
	// settings) would orphan in-flight slots and let the next batch of
	// requests transiently exceed MaxConcurrent.
	svc.reloadChannelsAfterCommit(ctx)

	return updated, nil
}

func isZenmuxChannelType(channelType channel.Type) bool {
	switch channelType {
	case channel.TypeZenmux, channel.TypeZenmuxResponses, channel.TypeZenmuxAnthropic, channel.TypeZenmuxGemini, channel.TypeZenmuxVideo:
		return true
	default:
		return false
	}
}

// UpdateChannelStatus updates the status of a channel.
func (svc *ChannelService) UpdateChannelStatus(ctx context.Context, id int, status channel.Status) (*ent.Channel, error) {
	// A manual status change takes the channel out of the auto-disable lifecycle,
	// so the auto-enable schedule no longer applies to it.
	channel, err := svc.entFromContext(ctx).Channel.UpdateOneID(id).
		SetStatus(status).
		ClearAutoDisabledAt().
		ClearAutoDisableExpiresAt().
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update channel status: %w", err)
	}

	svc.reloadChannelsAfterCommit(ctx)

	return channel, nil
}

// For test, disable async reload.
var asyncReloadDisabled = false

func (svc *ChannelService) asyncReloadChannels() {
	if asyncReloadDisabled {
		return
	}

	if err := svc.channelNotifier.Notify(context.Background(), live.NewForceRefreshEvent[struct{}]()); err != nil {
		log.Warn(context.Background(), "channel cache watcher notify failed", log.Cause(err))
	}
}

// reloadChannelsAfterCommit waits for a caller-owned Ent transaction, including
// the GraphQL Transactioner, before publishing the channel cache refresh.
func (svc *ChannelService) reloadChannelsAfterCommit(ctx context.Context) {
	runAfterCommit(ctx, func(context.Context) {
		svc.asyncReloadChannels()
	})
}

// SaveChannelEndpoints updates the endpoints field for a channel.
// Validates user-configured endpoint overrides before storing them. Runtime
// endpoint resolution merges matching api_format entries with defaults.
func (svc *ChannelService) SaveChannelEndpoints(ctx context.Context, input SaveChannelEndpointsInput) (*ent.Channel, error) {
	ch, err := svc.entFromContext(ctx).Channel.Get(ctx, input.ChannelID.ID)
	if err != nil {
		return nil, fmt.Errorf("failed to get channel: %w", err)
	}
	if err := validateEndpointsForChannelType(ch.Type, input.Endpoints, ch.BaseURL); err != nil {
		return nil, fmt.Errorf("invalid endpoints: %w", err)
	}
	if ch.Type == channel.TypeXaiSubscription {
		return nil, errors.New("xAI subscription channels do not support custom endpoints")
	}

	// Endpoint changes can invalidate per-model protocol overrides that reference
	// removed api formats.
	settings := normalizeModelProtocols(ch.Settings, ch)
	if err := validateModelProtocols(settings, &ent.Channel{Type: ch.Type, BaseURL: ch.BaseURL, Endpoints: input.Endpoints}); err != nil {
		return nil, fmt.Errorf("invalid endpoints for configured model protocols: %w", err)
	}

	ch, err = svc.entFromContext(ctx).Channel.UpdateOneID(ch.ID).
		Where(channel.UpdatedAtEQ(ch.UpdatedAt)).
		SetEndpoints(NormalizeEndpoints(input.Endpoints, ch.BaseURL)).
		SetSettings(settings).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, ErrChannelUpdatedConcurrently
		}
		return nil, fmt.Errorf("failed to update channel endpoints: %w", err)
	}

	svc.reloadChannelsAfterCommit(ctx)

	return ch, nil
}

// DeleteChannel deletes a channel by ID.
func (svc *ChannelService) DeleteChannel(ctx context.Context, id int) error {
	if err := svc.entFromContext(ctx).Channel.DeleteOneID(id).Exec(ctx); err != nil {
		return fmt.Errorf("failed to delete channel: %w", err)
	}

	svc.forgetLimiter(id)
	svc.forgetAPIKeySelectionState(id)
	svc.reloadChannelsAfterCommit(ctx)

	return nil
}

// GetEnabledAPIKeys returns cached enabled API keys.
func (c *Channel) GetEnabledAPIKeys() []string {
	return c.cachedEnabledAPIKeys
}

// IsAPIKeyDisabled checks if a key is disabled (O(1) lookup).
func (c *Channel) IsAPIKeyDisabled(key string) bool {
	_, ok := c.cachedDisabledKeySet[key]
	return ok
}

// normalizeCommandCodeQuotaCookieSettings is the biz-local gateway to the
// shared Command Code cookie normalizer (provider_quota package). It keeps
// channel persistence decoupled from the quota checker while guaranteeing the
// exact same allowlist is applied before anything is stored. On the two
// Command Code channel types the raw paste is canonicalized to the allowlisted
// cookie; on every other type a supplied Command Code quota block is cleared
// so the browser cookie never persists outside Command Code channels. A nil
// result means no Command Code quota block was present; callers keep their
// settings.
func normalizeCommandCodeQuotaCookieSettings(settings *objects.ChannelSettings, typ channel.Type) (*objects.ChannelSettings, error) {
	if settings == nil || settings.ProviderQuota == nil || settings.ProviderQuota.CommandCode == nil {
		return nil, nil
	}

	if !isCommandCodeChannelType(typ) {
		// The quota cookie only belongs on the two Command Code channel types.
		// A type switch away (or a create/update that supplies a quota block on
		// an unrelated type) must not persist the raw cookie.
		return clearCommandCodeQuotaSettings(settings), nil
	}

	cookie, err := provider_quota.NormalizeCommandCodeCookie(settings.ProviderQuota.CommandCode.AuthCookie)
	if err != nil {
		return nil, fmt.Errorf("invalid Command Code quota auth cookie: %w", err)
	}

	providerQuota := *settings.ProviderQuota
	commandCode := *providerQuota.CommandCode
	commandCode.AuthCookie = cookie
	providerQuota.CommandCode = &commandCode

	sanitized := *settings
	sanitized.ProviderQuota = &providerQuota
	return &sanitized, nil
}

// clearCommandCodeQuotaSettings removes the Command Code quota-only settings
// block. It is applied when a type change leaves a cookie orphaned on a
// non-Command Code channel, or when a Command Code settings update explicitly
// blanks the quota auth cookie: the cookie must not survive outside the two
// Command Code types. settings == nil stays nil (nothing to clear).
func clearCommandCodeQuotaSettings(settings *objects.ChannelSettings) *objects.ChannelSettings {
	if settings == nil {
		return settings
	}
	sanitized := *settings
	if sanitized.ProviderQuota != nil {
		providerQuota := *sanitized.ProviderQuota
		providerQuota.CommandCode = nil
		if providerQuota == (objects.ChannelProviderQuotaSettings{}) {
			sanitized.ProviderQuota = nil
		} else {
			sanitized.ProviderQuota = &providerQuota
		}
	}
	return &sanitized
}

// commandCodeQuotaCookieIsBlank reports whether a settings update carries a
// Command Code quota block whose auth cookie is empty or whitespace-only: the
// explicit "clear the stored quota cookie" signal from the UI.
func commandCodeQuotaCookieIsBlank(settings *objects.ChannelSettings) bool {
	return settings != nil &&
		settings.ProviderQuota != nil &&
		settings.ProviderQuota.CommandCode != nil &&
		strings.TrimSpace(settings.ProviderQuota.CommandCode.AuthCookie) == ""
}
