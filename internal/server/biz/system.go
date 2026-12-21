package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"entgo.io/ent/dialect/sql"
	"github.com/samber/lo"
	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/build"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/system"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/pkg/xregexp"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/internal/scopes"
	"github.com/looplj/axonhub/internal/server/safeguards"
	"github.com/looplj/axonhub/llm/httpclient"
)

const (
	legacyQuotaEnforcementSettingsKey = "quota_enforcement_settings"

	maxRetryResponseTimeoutSeconds  = 600
	maxChannelSettingUpdateAttempts = 5
)

const (
	// SystemKeyInitialized is the key used to store the initialized flag in the system table.
	SystemKeyInitialized = "system_initialized"

	// SystemKeyVersion is the key used to store the version in the system table.
	SystemKeyVersion = "system_version"

	// SystemKeySecretKey is the key used to store the secret key in the system table.
	//
	//nolint:gosec // Not a secret.
	SystemKeySecretKey = scopes.SystemJWTSecretKey

	// SystemKeyBrandName is the key for the brand name.
	SystemKeyBrandName = "system_brand_name"

	// SystemKeyBrandLogo is the key for the brand logo (base64 encoded).
	SystemKeyBrandLogo = "system_brand_logo"

	// SystemKeyTitle is the key for the browser page title.
	SystemKeyTitle = "system_title"

	// SystemKeyStoreChunks is the key used to store the store_chunks flag in the system table.
	// If set to true, the system will store chunks in the database.
	// Default value is false.
	SystemKeyStoreChunks = "requests_store_chunks"

	// SystemKeyStoragePolicy is the key used to store the storage policy configuration.
	// The value is JSON-encoded StoragePolicy struct.
	SystemKeyStoragePolicy = "storage_policy"

	// SystemKeyRetryPolicy is the key used to store the retry policy configuration.
	// The value is JSON-encoded RetryPolicy struct.
	SystemKeyRetryPolicy = "retry_policy"

	// SystemKeyWebhookNotifierConfig is the key used to store the webhook notifier configuration.
	// The value is JSON-encoded WebhookNotifierConfig struct.
	SystemKeyWebhookNotifierConfig = "webhook_notifier_config"

	// SystemKeyDefaultDataStorage is the key used to store the default data storage ID.
	// If not set, the primary data storage will be used.
	SystemKeyDefaultDataStorage = "default_data_storage_id"

	// SystemKeyOnboarded is the key used to store the onboarding status and version.
	// The value is JSON-encoded OnboardingInfo struct.
	SystemKeyOnboarded = "system_onboarded"

	// SystemKeyModelSettings is the key used to store model-related settings.
	// The value is JSON-encoded SystemModelSettings struct.
	SystemKeyModelSettings = "system_model_settings"

	// SystemKeyChannelSettings is the key used to store channel settings.
	// The value is JSON-encoded SystemChannelSettings struct.
	SystemKeyChannelSettings = "system_channel_settings"

	// SystemKeyGeneralSettings is the key used to store general settings.
	// The value is JSON-encoded SystemGeneralSettings struct.
	SystemKeyGeneralSettings = "system_general_settings"

	// SystemKeyAutoBackupSettings is the key used to store auto backup configuration.
	// The value is JSON-encoded AutoBackupSettings struct.
	SystemKeyAutoBackupSettings = "system_auto_backup_settings"

	// SystemKeyVideoStorageSettings is the key used to store video storage settings.
	// The value is JSON-encoded VideoStorageSettings struct.
	SystemKeyVideoStorageSettings = "system_video_storage_settings"

	// SystemKeyUserAgentPassThrough is the key used to store the user agent pass-through setting.
	// When set to true, the system will pass through the original User-Agent header to upstream AI providers.
	SystemKeyUserAgentPassThrough = "system_user_agent_pass_through"

	// SystemKeyPassThrough is the key used to store the global body/response pass-through setting.
	// When set to true, channels that do not explicitly disable pass-through will forward the original
	// request body and the raw provider response/stream to the client without re-serialization, as long as
	// the inbound and outbound API formats are identical.
	//
	//nolint:gosec // Not a secret.
	SystemKeyPassThrough = "system_pass_through"

	// SystemKeyInjectUsageCost is the key used to store whether AxonHub injects
	// calculated cost onto client-facing usage.cost. Default is false.
	SystemKeyInjectUsageCost = "system_inject_usage_cost"

	// SystemKeyQuotaEnforcementSettings is the key used to store the quota enforcement settings.
	// The value is JSON-encoded QuotaEnforcementSettings struct.
	SystemKeyQuotaEnforcementSettings = legacyQuotaEnforcementSettingsKey

	// SystemKeyQuotaRoutingSettings is the key used to store quota routing settings.
	SystemKeyQuotaRoutingSettings = "quota_routing_settings"

	// SystemKeyQuotaRoutingMigrationDone marks completion of quota routing migration.
	SystemKeyQuotaRoutingMigrationDone = "quota_routing_migration_done"

	// SystemKeySecuritySettings is the key used to store security settings.
	// The value is JSON-encoded SecuritySettings struct.
	SystemKeySecuritySettings = "security_settings"
)

// SystemGeneralSettings represents general system configuration settings.
type SystemGeneralSettings struct {
	// CurrencyCode is the code used for currency display (e.g., USD, CNY).
	CurrencyCode string `json:"currency_code"`
	Timezone     string `json:"timezone"`
}

// VideoStorageSettings represents system settings for persisting generated videos.
// It is designed to store video artifacts outside the database (fs/s3/gcs/webdav).
type VideoStorageSettings struct {
	// Enabled controls whether to persist generated videos to external storage.
	Enabled bool `json:"enabled"`
	// DataStorageID is the target data storage ID for saving video files.
	DataStorageID int `json:"data_storage_id"`
	// ScanIntervalMinutes defines how often to scan for completed video requests.
	ScanIntervalMinutes int `json:"scan_interval_minutes"`
	// ScanLimit is the max number of requests processed per scan.
	ScanLimit int `json:"scan_limit"`
}

// QuotaRoutingSettings represents the quota routing policy.
type QuotaRoutingSettings struct {
	DefaultMode objects.QuotaRoutingMode `json:"defaultMode"`
}

// QuotaRoutingSettingsProvider supplies the effective quota routing settings.
type QuotaRoutingSettingsProvider interface {
	QuotaRoutingSettingsOrDefault(ctx context.Context) QuotaRoutingSettings
}

type legacyQuotaEnforcementSettings struct {
	Enabled           bool   `json:"enabled"`
	ExhaustedOnly     bool   `json:"exhaustedOnly"`
	DePrioritize      bool   `json:"dePrioritize"`
	AllowedChannelIDs []int  `json:"allowedChannelIDs"`
	Mode              string `json:"mode"`
}

// SecuritySettings represents system-wide request access controls.
type SecuritySettings struct {
	// BlockedIPs contains IP addresses or CIDR ranges that cannot use external APIs.
	BlockedIPs []string `json:"blocked_ips"`
	// ShowRequestLogIPBanIcon controls whether the request log IP column shows the quick ban action.
	ShowRequestLogIPBanIcon bool `json:"show_request_log_ip_ban_icon"`
}

type securitySettingsJSON struct {
	BlockedIPs              []string `json:"blocked_ips"`
	ShowRequestLogIPBanIcon *bool    `json:"show_request_log_ip_ban_icon"`
}

// BackupFrequency represents how often automatic backups should run.
type BackupFrequency string

const (
	BackupFrequencyDaily   BackupFrequency = "daily"
	BackupFrequencyWeekly  BackupFrequency = "weekly"
	BackupFrequencyMonthly BackupFrequency = "monthly"
)

// AutoBackupSettings represents automatic backup configuration.
type AutoBackupSettings struct {
	// Enabled controls whether automatic backup is active
	Enabled bool `json:"enabled"`
	// Frequency defines how often backups are created
	Frequency BackupFrequency `json:"frequency"`
	// DataStorageID is the ID of the data storage to backup to
	DataStorageID int `json:"data_storage_id"`
	// BackupOptions defines what to include in the backup
	IncludeSystemConfigs bool `json:"include_system_configs"`
	IncludeChannels      bool `json:"include_channels"`
	IncludeModels        bool `json:"include_models"`
	IncludeAPIKeys       bool `json:"include_api_keys"`
	IncludeModelPrices   bool `json:"include_model_prices"`
	IncludeUsageStats    bool `json:"include_usage_stats"`
	IncludeRequestLogs   bool `json:"include_request_logs"`
	// RetentionDays defines how many days to keep backups (0 = keep all)
	RetentionDays int `json:"retention_days"`
	// LastBackupAt is the timestamp of the last successful backup
	LastBackupAt *time.Time `json:"last_backup_at,omitempty"`
	// LastBackupError is the error message from the last backup attempt (if any)
	LastBackupError string `json:"last_backup_error,omitempty"`
}

type autoBackupSettingsJSON struct {
	Enabled              bool            `json:"enabled"`
	Frequency            BackupFrequency `json:"frequency"`
	DataStorageID        int             `json:"data_storage_id"`
	IncludeSystemConfigs *bool           `json:"include_system_configs"`
	IncludeChannels      bool            `json:"include_channels"`
	IncludeModels        bool            `json:"include_models"`
	IncludeAPIKeys       bool            `json:"include_api_keys"`
	IncludeModelPrices   bool            `json:"include_model_prices"`
	IncludeUsageStats    *bool           `json:"include_usage_stats"`
	IncludeRequestLogs   *bool           `json:"include_request_logs"`
	RetentionDays        int             `json:"retention_days"`
	LastBackupAt         *time.Time      `json:"last_backup_at,omitempty"`
	LastBackupError      string          `json:"last_backup_error,omitempty"`
}

// StoragePolicy represents the storage policy configuration.
type StoragePolicy struct {
	StoreChunks        bool            `json:"store_chunks"`
	LivePreview        bool            `json:"live_preview"`
	StoreRequestBody   bool            `json:"store_request_body"`
	DiscardBase64Media bool            `json:"discard_base64_media"`
	RequestBodyZstd    *bool           `json:"request_body_zstd,omitempty"`
	StoreResponseBody  bool            `json:"store_response_body"`
	CleanupOptions     []CleanupOption `json:"cleanup_options"`
}

type UpdateStoragePolicyInput struct {
	StoreChunks        bool
	LivePreview        bool
	StoreRequestBody   bool
	DiscardBase64Media *bool
	RequestBodyZstd    *bool
	StoreResponseBody  bool
	CleanupOptions     []CleanupOption
}

// CleanupOption represents cleanup configuration for a specific resource type.
type CleanupOption struct {
	ResourceType string `json:"resource_type"`
	Enabled      bool   `json:"enabled"`
	CleanupDays  int    `json:"cleanup_days"`
}

const (
	// CleanupResourceRequests deletes request rows, executions, traces, and threads.
	CleanupResourceRequests = "requests"
	// CleanupResourceUsageLogs deletes usage log rows.
	CleanupResourceUsageLogs = "usage_logs"
	// CleanupResourceRequestBodies strips stored request bodies and headers only.
	CleanupResourceRequestBodies = "request_bodies"
	// CleanupResourceResponseBodies strips stored response bodies only.
	CleanupResourceResponseBodies = "response_bodies"
	// CleanupResourceResponseChunks strips stored stream chunks only.
	CleanupResourceResponseChunks = "response_chunks"
)

const (
	// LoadBalancerStrategyAdaptive is a dynamic load balancer strategy that adapts to the current load.
	LoadBalancerStrategyAdaptive = "adaptive"

	// LoadBalancerStrategyFailover is a deterministic load balancer strategy that fails over to the next available channel based on the weight of the channels.
	LoadBalancerStrategyFailover = "failover"

	// LoadBalancerStrategyCircuitBreaker is a dynamic load balancer strategy that monitors the health of channels and fails over to a backup channel when the primary channel is unhealthy.
	LoadBalancerStrategyCircuitBreaker = "circuit-breaker"

	// LoadBalancerStrategyRoundRobin is a simple load balancer strategy that rotates channels based on historical request counts.
	LoadBalancerStrategyRoundRobin = "round-robin"

	// LoadBalancerStrategyQuotaPressure is a dynamic load balancer strategy that prefers channels whose provider quota windows burn slower than the window clock.
	LoadBalancerStrategyQuotaPressure = "quota-pressure"

	// TraceStickyDisabled disables trace and thread sticky channel selection.
	TraceStickyDisabled TraceStickyMode = "disabled"

	// TraceStickyPreferPreviousChannel selects the most recently selected channel
	// from the current trace, then the current thread, before normal load balancing.
	TraceStickyPreferPreviousChannel TraceStickyMode = "prefer_previous_channel"

	// UpstreamErrorModePassthrough keeps provider errors unchanged.
	UpstreamErrorModePassthrough = "passthrough"

	// UpstreamErrorModeHidden replaces provider errors with a safe default message.
	UpstreamErrorModeHidden = "hidden"

	// UpstreamErrorModeCustom replaces provider errors with an admin-defined message.
	UpstreamErrorModeCustom = "custom"
)

const DefaultUpstreamErrorMessage = "Upstream provider request failed. Please try again later."

// RetryPolicy represents the retry policy configuration.
type RetryPolicy struct {
	// Enabled controls whether retry policy is active
	Enabled bool `json:"enabled"`
	// MaxChannelRetries defines the maximum number of different channels to retry
	MaxChannelRetries int `json:"max_channel_retries"`
	// MaxSingleChannelRetries defines the maximum number of retries for a single channel
	MaxSingleChannelRetries int `json:"max_single_channel_retries"`
	// RetryDelayMs defines the delay between retries in milliseconds
	RetryDelayMs int `json:"retry_delay_ms"`
	// StreamFirstEventTimeoutSeconds defines the timeout for the first streaming response event in seconds.
	// Set to 0 to disable. Values above 600 seconds are clamped.
	StreamFirstEventTimeoutSeconds int `json:"stream_first_event_timeout_seconds"`
	// NonStreamResponseTimeoutSeconds defines the timeout for non-streaming responses in seconds.
	// Set to 0 to disable. Values above 600 seconds are clamped.
	NonStreamResponseTimeoutSeconds int `json:"non_stream_response_timeout_seconds"`
	// LoadBalancerStrategy defines which channel load balancer strategy to use.
	// Supported values: "adaptive", "failover", "circuit-breaker", "round-robin".
	LoadBalancerStrategy string `json:"load_balancer_strategy"`
	// TraceStickyMode controls whether the most recently selected channel from
	// the current trace or thread is selected before normal load balancing.
	TraceStickyMode TraceStickyMode `json:"trace_sticky_mode"`

	// AutoDisableChannel controls whether to auto-disable a channel or API key when it exceeds the maximum number of retries.
	// For compatibility with legacy setting, the name is AutoDisableChannel.
	// If the channel has more than one key, the API key will be disabled instead of the channel.
	AutoDisableChannel AutoDisableChannel `json:"auto_disable_channel"`

	// EmptyResponseDetection controls whether to detect empty streaming responses.
	// When enabled, the pipeline pre-reads stream events to check if the response
	// contains meaningful content, and marks empty responses as failed attempts for retry handling.
	EmptyResponseDetection bool `json:"empty_response_detection"`

	// UpstreamErrorPolicy controls how provider errors are exposed to API users.
	UpstreamErrorPolicy UpstreamErrorPolicy `json:"upstream_error_policy"`
}

type TraceStickyMode string

func (m TraceStickyMode) MarshalGQL(w io.Writer) {
	var s string

	switch m {
	case TraceStickyDisabled:
		s = "DISABLED"
	case TraceStickyPreferPreviousChannel:
		s = "PREFER_PREVIOUS_CHANNEL"
	default:
		s = "PREFER_PREVIOUS_CHANNEL"
	}

	_, _ = io.WriteString(w, `"`+s+`"`)
}

func (m *TraceStickyMode) UnmarshalGQL(v any) error {
	str, ok := v.(string)
	if !ok {
		return fmt.Errorf("TraceStickyMode must be a string")
	}

	switch str {
	case "DISABLED":
		*m = TraceStickyDisabled
	case "PREFER_PREVIOUS_CHANNEL":
		*m = TraceStickyPreferPreviousChannel
	default:
		return fmt.Errorf("invalid TraceStickyMode: %s", str)
	}

	return nil
}

func (m *TraceStickyMode) UnmarshalJSON(data []byte) error {
	var raw string
	if err := json.Unmarshal(data, &raw); err != nil {
		return fmt.Errorf("invalid TraceStickyMode: %w", err)
	}

	switch raw {
	case "DISABLED", string(TraceStickyDisabled):
		*m = TraceStickyDisabled
	case "PREFER_PREVIOUS_CHANNEL", string(TraceStickyPreferPreviousChannel):
		*m = TraceStickyPreferPreviousChannel
	default:
		return fmt.Errorf("invalid TraceStickyMode: %q", raw)
	}

	return nil
}

type UpstreamErrorPolicy struct {
	// Mode controls whether provider errors are passed through, hidden, or replaced with a custom message.
	Mode string `json:"mode"`

	// CustomMessage is returned to API users when Mode is custom.
	CustomMessage string `json:"custom_message"`
}

type AutoDisableChannel struct {
	// Enabled controls whether auto-disable channel is active
	Enabled bool `json:"enabled"`

	// Rules are the global auto-disable rules, sharing the channel rule shape.
	Rules []objects.APIKeyAutoDisableRule `json:"rules"`

	// Statuses is read-only compatibility for legacy retry_policy JSON. It is
	// migrated into Rules by normalizeRetryPolicy and never written back.
	Statuses []AutoDisableChannelStatus `json:"statuses,omitempty"`
}

type AutoDisableChannelStatus struct {
	// Status is the HTTP status code to trigger auto-disable.
	Status int `json:"status"`

	// Times is the number of times the status code occurs before auto-disable the channel.
	Times int `json:"times"`
}

type WebhookNotifierConfig struct {
	Targets       []WebhookTarget       `json:"targets"`
	Subscriptions []WebhookSubscription `json:"subscriptions"`
}

type WebhookTarget struct {
	Name      string                  `json:"name"`
	Enabled   bool                    `json:"enabled"`
	URL       string                  `json:"url"`
	Proxy     *httpclient.ProxyConfig `json:"proxy,omitempty"`
	TimeoutMs int                     `json:"timeout_ms"`
	Headers   []objects.HeaderEntry   `json:"headers"`
	Body      string                  `json:"body"`
}

type WebhookSubscription struct {
	Event       string   `json:"event"`
	TargetNames []string `json:"target_names"`
}

// SystemModelSettings represents model-related configuration settings.
type SystemModelSettings struct {
	// FallbackToChannelsOnModelNotFound controls whether to fall back to legacy channel
	// selection when the requested model is not found in AxonHub Model associations.
	// When true, if a model has no associations or doesn't exist, the system will
	// attempt to find enabled channels that support the requested model directly.
	// When false, such requests will return an error instead of falling back.
	FallbackToChannelsOnModelNotFound bool `json:"fallback_to_channels_on_model_not_found"`

	// QueryAllChannelModels controls whether models API returns all models from channels
	// or only configured models (models with explicit Model entity configuration).
	// When true, the models API will return all models supported by enabled channels.
	// When false, only models that have explicit Model entity configuration will be returned.
	QueryAllChannelModels bool `json:"query_all_channel_models"`

	// DefaultModelAPIIncludeAll controls whether GET /v1/models returns extended model
	// metadata by default when the include query parameter is omitted.
	// When true, /v1/models behaves like /v1/models?include=all.
	// When false, /v1/models returns only the basic compatibility fields by default.
	DefaultModelAPIIncludeAll bool `json:"default_model_api_include_all"`

	// AutoReasoningEffort controls whether model names with reasoning effort suffixes
	// like "gpt-5.4-xhigh" are normalized to the base model and reasoning_effort.
	// When true, the suffix is stripped from model and applied to request.reasoning_effort,
	// overriding any reasoning_effort already set in the request.
	AutoReasoningEffort bool `json:"auto_reasoning_effort"`

	// ModelBlacklistRegex is a regex pattern. When QueryAllChannelModels is true,
	// channel-derived model IDs matching this pattern are excluded from the models
	// API output. Configured Model entities are not affected. An empty string
	// disables the filter. Only effective when QueryAllChannelModels is true.
	ModelBlacklistRegex string `json:"model_blacklist_regex"`

	// HideUnroutableModelsInList hides configured Model entities from public
	// model-list APIs when the current API key has no structurally routable
	// channel for that entity. It does not change request 422 semantics and
	// does not affect the admin GraphQL models table.
	HideUnroutableModelsInList bool `json:"hide_unroutable_models_in_list"`

	// DeveloperSettings stores reusable channel association rules keyed by model developer.
	// Models with the same developer inherit these associations before applying their
	// own model-level associations.
	DeveloperSettings []*DeveloperModelSettings `json:"developer_settings"`
}

// DeveloperModelSettings represents reusable model association rules for one model developer.
type DeveloperModelSettings struct {
	Developer    string                      `json:"developer"`
	Associations []*objects.ModelAssociation `json:"associations"`
}

type SystemChannelSettings struct {
	Probe            ChannelProbeSetting         `json:"probe"`
	AutoSync         ChannelModelAutoSyncSetting `json:"auto_sync"`
	TestSystemPrompt string                      `json:"test_system_prompt"`
	TestUserPrompt   string                      `json:"test_user_prompt"`
}

// UpdateSystemChannelSettings is a partial update for channel system settings.
// Omitted or null fields are left unchanged; empty or whitespace-only prompt values restore defaults.
type UpdateSystemChannelSettings struct {
	Probe            *ChannelProbeSetting         `json:"probe"`
	AutoSync         *ChannelModelAutoSyncSetting `json:"auto_sync"`
	TestSystemPrompt *string                      `json:"test_system_prompt"`
	TestUserPrompt   *string                      `json:"test_user_prompt"`
}

type ChannelModelAutoSyncSetting struct {
	Frequency AutoSyncFrequency `json:"frequency"`
}

type AutoSyncFrequency string

const (
	AutoSyncFrequencyOneHour  AutoSyncFrequency = "1h"
	AutoSyncFrequencySixHours AutoSyncFrequency = "6h"
	AutoSyncFrequencyOneDay   AutoSyncFrequency = "1d"
)

func (a AutoSyncFrequency) MarshalGQL(w io.Writer) {
	var s string

	switch a {
	case AutoSyncFrequencyOneHour:
		s = "ONE_HOUR"
	case AutoSyncFrequencySixHours:
		s = "SIX_HOURS"
	case AutoSyncFrequencyOneDay:
		s = "ONE_DAY"
	default:
		s = "ONE_HOUR"
	}

	_, _ = io.WriteString(w, `"`+s+`"`)
}

func (a *AutoSyncFrequency) UnmarshalGQL(v any) error {
	str, ok := v.(string)
	if !ok {
		return fmt.Errorf("AutoSyncFrequency must be a string")
	}

	switch str {
	case "ONE_HOUR":
		*a = AutoSyncFrequencyOneHour
	case "SIX_HOURS":
		*a = AutoSyncFrequencySixHours
	case "ONE_DAY":
		*a = AutoSyncFrequencyOneDay
	default:
		return fmt.Errorf("invalid AutoSyncFrequency: %s", str)
	}

	return nil
}

func (a *AutoSyncFrequency) UnmarshalJSON(data []byte) error {
	var raw string
	if json.Unmarshal(data, &raw) == nil {
		switch raw {
		case string(AutoSyncFrequencyOneHour), "ONE_HOUR":
			*a = AutoSyncFrequencyOneHour
		case string(AutoSyncFrequencySixHours), "SIX_HOURS":
			*a = AutoSyncFrequencySixHours
		case string(AutoSyncFrequencyOneDay), "ONE_DAY":
			*a = AutoSyncFrequencyOneDay
		case "1m", "5m", "30m":
			*a = AutoSyncFrequencyOneHour
		default:
			*a = AutoSyncFrequencyOneHour
		}

		return nil
	}

	*a = AutoSyncFrequencyOneHour
	return nil
}

// ProbeFrequency represents the frequency of channel probing.
type ProbeFrequency string

const (
	ProbeFrequency1Min  ProbeFrequency = "1m"
	ProbeFrequency5Min  ProbeFrequency = "5m"
	ProbeFrequency30Min ProbeFrequency = "30m"
	ProbeFrequency1Hour ProbeFrequency = "1h"
)

// ChannelProbeSetting represents the channel probe configuration.
type ChannelProbeSetting struct {
	// Enabled controls whether channel probing is active
	Enabled bool `json:"enabled"`
	// Frequency defines how often to probe channels
	Frequency ProbeFrequency `json:"frequency"`
}

// GetQueryRangeMinutes returns the query range in minutes based on the probe frequency.
// 1m -> 10min, 5m -> 60min, 30m -> 720min (12h), 1h -> 1440min (24h).
func (c *ChannelProbeSetting) GetQueryRangeMinutes() int {
	switch c.Frequency {
	case ProbeFrequency1Min:
		return 10
	case ProbeFrequency5Min:
		return 60
	case ProbeFrequency30Min:
		return 720
	case ProbeFrequency1Hour:
		return 1440
	default:
		return 10
	}
}

// GetIntervalMinutes returns the interval in minutes based on the probe frequency.
func (c *ChannelProbeSetting) GetIntervalMinutes() int {
	switch c.Frequency {
	case ProbeFrequency1Min:
		return 1
	case ProbeFrequency5Min:
		return 5
	case ProbeFrequency30Min:
		return 30
	case ProbeFrequency1Hour:
		return 60
	default:
		return 1
	}
}

// MarshalGQL implements the graphql.Marshaler interface for ProbeFrequency.
func (p ProbeFrequency) MarshalGQL(w io.Writer) {
	var s string

	switch p {
	case ProbeFrequency1Min:
		s = "ONE_MINUTE"
	case ProbeFrequency5Min:
		s = "FIVE_MINUTES"
	case ProbeFrequency30Min:
		s = "THIRTY_MINUTES"
	case ProbeFrequency1Hour:
		s = "ONE_HOUR"
	default:
		s = "ONE_MINUTE"
	}

	_, _ = io.WriteString(w, `"`+s+`"`)
}

// UnmarshalGQL implements the graphql.Unmarshaler interface for ProbeFrequency.
func (p *ProbeFrequency) UnmarshalGQL(v any) error {
	str, ok := v.(string)
	if !ok {
		return fmt.Errorf("ProbeFrequency must be a string")
	}

	switch str {
	case "ONE_MINUTE":
		*p = ProbeFrequency1Min
	case "FIVE_MINUTES":
		*p = ProbeFrequency5Min
	case "THIRTY_MINUTES":
		*p = ProbeFrequency30Min
	case "ONE_HOUR":
		*p = ProbeFrequency1Hour
	default:
		return fmt.Errorf("invalid ProbeFrequency: %s", str)
	}

	return nil
}

type SystemServiceParams struct {
	fx.In

	SafeguardsConfig safeguards.Config `optional:"true"`
	RequestBodyZstd  bool              `name:"request_body_zstd" optional:"true"`
	CacheConfig      xcache.Config
	Ent              *ent.Client
}

func NewSystemService(params SystemServiceParams) *SystemService {
	return &SystemService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		safeguardsDefaults: params.SafeguardsConfig,
		requestBodyZstd:    params.RequestBodyZstd,
		CacheConfig:        params.CacheConfig,
		Cache:              xcache.NewFromConfig[ent.System](params.CacheConfig),
	}
}

type SystemService struct {
	*AbstractService

	safeguardsDefaults safeguards.Config
	requestBodyZstd    bool

	CacheConfig xcache.Config
	Cache       xcache.Cache[ent.System]

	mu           sync.RWMutex
	timeLocation *time.Location

	missing missingSystemValues
}

func (s *SystemService) IsInitialized(ctx context.Context) (bool, error) {
	sys, err := s.querySystemRow(ctx, SystemKeyInitialized)
	if err != nil {
		if ent.IsNotFound(err) {
			return false, nil
		}

		return false, err
	}

	return strings.EqualFold(sys.Value, "true"), nil
}

type InitializeSystemParams struct {
	OwnerEmail     string
	OwnerPassword  string
	OwnerFirstName string
	OwnerLastName  string
	BrandName      string
	PreferLanguage string
}

// Initialize initializes the system with a secret key and sets the initialized flag.
func (s *SystemService) Initialize(ctx context.Context, params *InitializeSystemParams) (err error) {
	ctx = authz.WithSystemBypass(ctx, "system-initialize")
	// Check if system is already initialized
	isInitialized, err := s.IsInitialized(ctx)
	if err != nil {
		return fmt.Errorf("failed to check initialization status: %w", err)
	}

	if isInitialized {
		// System is already initialized, nothing to do
		return nil
	}

	secretKey, err := GenerateSecretKey()
	if err != nil {
		return fmt.Errorf("failed to generate secret key: %w", err)
	}

	db := s.entFromContext(ctx)

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("failed to start transaction: %w", err)
	}

	defer func() {
		if err != nil {
			_ = tx.Rollback()
		}
	}()

	// Expose the transaction itself, not only its client, so after-commit work such as cache
	// invalidation runs once setup commits.
	ctx = ent.NewContext(ent.NewTxContext(ctx, tx), tx.Client())

	hashedPassword, err := HashPassword(params.OwnerPassword)
	if err != nil {
		return fmt.Errorf("failed to hash password: %w", err)
	}

	// Create owner user.
	preferLanguage := params.PreferLanguage
	if preferLanguage == "" {
		preferLanguage = "en" // Default to English if not specified
	}
	user, err := tx.User.Create().
		SetEmail(params.OwnerEmail).
		SetPassword(hashedPassword).
		SetFirstName(params.OwnerFirstName).
		SetLastName(params.OwnerLastName).
		SetPreferLanguage(preferLanguage).
		SetIsOwner(true).
		SetScopes([]string{"*"}). // Give owner all scopes
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to create owner user: %w", err)
	}

	log.Info(ctx, "created owner user", zap.Int("user_id", user.ID))

	// Set user in context for project creation
	ctx = contexts.WithUser(ctx, user)
	// Create default project and assign owner
	projectService := NewProjectService(ProjectServiceParams{})
	projectInput := ent.CreateProjectInput{
		Name:        "Default",
		Description: lo.ToPtr("Default project"),
	}

	_, err = projectService.CreateProject(ctx, projectInput)
	if err != nil {
		return fmt.Errorf("failed to create default project: %w", err)
	}

	log.Info(ctx, "created default project", zap.String("slug", "default"))

	// Set secret key.
	err = s.setSystemValue(ctx, SystemKeySecretKey, secretKey)
	if err != nil {
		return fmt.Errorf("failed to set secret key: %w", err)
	}

	// Set brand name.
	err = s.setSystemValue(ctx, SystemKeyBrandName, params.BrandName)
	if err != nil {
		return fmt.Errorf("failed to set brand name: %w", err)
	}

	// Create primary data storage
	primaryDataStorage, err := tx.DataStorage.Create().
		SetName("Primary").
		SetDescription("Primary database storage").
		SetPrimary(true).
		SetType("database").
		SetSettings(&objects.DataStorageSettings{}).
		SetStatus("active").
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to create primary data storage: %w", err)
	}

	// Set default data storage ID.
	err = s.SetDefaultDataStorageID(ctx, primaryDataStorage.ID)
	if err != nil {
		return fmt.Errorf("failed to set default data storage ID: %w", err)
	}

	log.Info(ctx, "created primary data storage", zap.Int("data_storage_id", primaryDataStorage.ID))

	// Set initialized flag to true.
	err = s.setSystemValue(ctx, SystemKeyInitialized, "true")
	if err != nil {
		return fmt.Errorf("failed to set initialized flag: %w", err)
	}

	// Record current build version for initialized system.
	err = s.SetVersion(ctx, build.Version)
	if err != nil {
		return fmt.Errorf("failed to set system version: %w", err)
	}

	if err := tx.Commit(); err != nil {
		return fmt.Errorf("failed to commit transaction: %w", err)
	}

	return nil
}

// SecretKey retrieves the JWT signing key for a System principal only.
// Authorization runs before any cache read; ordinary settings scopes and privacy
// Allow decisions do not grant access to this internal credential.
func (s *SystemService) SecretKey(ctx context.Context) (string, error) {
	if err := authz.RequireSystemPrincipal(ctx); err != nil {
		return "", err
	}

	value, err := s.getSystemValue(ctx, SystemKeySecretKey)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", fmt.Errorf("%w: secret key not found", ErrSystemNotInitialized)
		}

		return "", fmt.Errorf("failed to get secret key: %w", err)
	}

	return value, nil
}

// SetSecretKey sets a new JWT secret key.
func (s *SystemService) SetSecretKey(ctx context.Context, secretKey string) error {
	return s.setSystemValue(ctx, SystemKeySecretKey, secretKey)
}

// StoreChunks retrieves the store_chunks flag.
func (s *SystemService) StoreChunks(ctx context.Context) (bool, error) {
	policy, err := s.StoragePolicy(ctx)
	if err != nil {
		return false, fmt.Errorf("failed to get storage policy: %w", err)
	}

	return policy.StoreChunks, nil
}

// BrandName retrieves the brand name.
func (s *SystemService) BrandName(ctx context.Context) (string, error) {
	sys, err := s.querySystemRow(ctx, SystemKeyBrandName)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", nil
		}

		return "", fmt.Errorf("failed to get brand name: %w", err)
	}

	return sys.Value, nil
}

// SetBrandName sets the brand name.
func (s *SystemService) SetBrandName(ctx context.Context, brandName string) error {
	return s.setSystemValue(ctx, SystemKeyBrandName, brandName)
}

// BrandLogo retrieves the brand logo (base64 encoded).
func (s *SystemService) BrandLogo(ctx context.Context) (string, error) {
	sys, err := s.querySystemRow(ctx, SystemKeyBrandLogo)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", nil
		}

		return "", fmt.Errorf("failed to get brand logo: %w", err)
	}

	return sys.Value, nil
}

// SetBrandLogo sets the brand logo (base64 encoded).
func (s *SystemService) SetBrandLogo(ctx context.Context, brandLogo string) error {
	return s.setSystemValue(ctx, SystemKeyBrandLogo, brandLogo)
}

// Title retrieves the browser page title.
func (s *SystemService) Title(ctx context.Context) (string, error) {
	sys, err := s.querySystemRow(ctx, SystemKeyTitle)
	if err != nil {
		if ent.IsNotFound(err) {
			return "", nil
		}

		return "", fmt.Errorf("failed to get title: %w", err)
	}

	return sys.Value, nil
}

// SetTitle sets the browser page title.
func (s *SystemService) SetTitle(ctx context.Context, title string) error {
	return s.setSystemValue(ctx, SystemKeyTitle, title)
}

// systemValueMissingTTL bounds how long another instance keeps using a default after the key is
// saved for the first time; the instance that saves it forgets the miss immediately.
const systemValueMissingTTL = 10 * time.Second

// errSystemValueNotSet is returned for keys known to have no row; it satisfies ent.IsNotFound
// so callers keep falling back to their defaults.
var errSystemValueNotSet error = &ent.NotFoundError{}

// missingSystemValues remembers keys that have no row yet. Most settings are never saved and fall
// back to defaults, so without it every lookup on the request path would query the database again.
//
// Entries stay in process memory: a shared cache could not order a miss recorded by another
// instance against a write made here. Within the process every write bumps generation, and a
// lookup only records its miss if no write happened since it started, so a lookup that read
// before a write (or before its commit) can never hide the saved value.
type missingSystemValues struct {
	mu         sync.Mutex
	generation uint64
	expiry     map[string]time.Time
}

func (m *missingSystemValues) contains(key string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()

	expiry, ok := m.expiry[key]
	if !ok {
		return false
	}

	if !now.Before(expiry) {
		delete(m.expiry, key)

		return false
	}

	return true
}

// snapshot returns the write generation; take it before querying the database.
func (m *missingSystemValues) snapshot() uint64 {
	m.mu.Lock()
	defer m.mu.Unlock()

	return m.generation
}

// remember records a miss unless a write happened after snapshot, which would make it stale.
func (m *missingSystemValues) remember(key string, generation uint64, now time.Time) {
	m.mu.Lock()
	defer m.mu.Unlock()

	if generation != m.generation {
		return
	}

	if m.expiry == nil {
		m.expiry = make(map[string]time.Time)
	}

	m.expiry[key] = now.Add(systemValueMissingTTL)
}

// forget drops the miss for key and discards misses from lookups still in flight.
func (m *missingSystemValues) forget(key string) {
	m.mu.Lock()
	defer m.mu.Unlock()

	m.generation++
	delete(m.expiry, key)
}

// getSystemValue is a host read: what it returns, caches, and loads on a miss does not depend on
// who triggered it. Callers that expose a setting must authorize at their own boundary.
func (s *SystemService) getSystemValue(ctx context.Context, key string) (string, error) {
	// A transaction must see its own writes, which another request may have shadowed in the caches
	// with the committed state, and what it reads may be uncommitted or an older snapshot. So it
	// bypasses both caches and never fills them.
	if ent.TxFromContext(ctx) != nil {
		sys, err := s.querySystemRow(ctx, key)
		if err != nil {
			return "", fmt.Errorf("failed to get system value: %w", err)
		}

		return sys.Value, nil
	}

	cacheKey := "system:" + key
	if v, err := s.Cache.Get(ctx, cacheKey); err == nil {
		return v.Value, nil
	}

	now := time.Now()
	if s.missing.contains(key, now) {
		return "", fmt.Errorf("failed to get system value: %w", errSystemValueNotSet)
	}

	generation := s.missing.snapshot()

	sys, err := s.querySystemRow(ctx, key)
	if err != nil {
		if ent.IsNotFound(err) {
			s.missing.remember(key, generation, now)
		}

		return "", fmt.Errorf("failed to get system value: %w", err)
	}

	_ = s.Cache.Set(ctx, cacheKey, *sys)

	return sys.Value, nil
}

// querySystemRow reads a setting row from the database, bypassing the caches, as a host read that
// keeps the caller's transaction client.
func (s *SystemService) querySystemRow(ctx context.Context, key string) (*ent.System, error) {
	return authz.RunAsHost(ctx, s.entFromContext(ctx), "system-settings-read", func(hostCtx context.Context) (*ent.System, error) {
		return ent.FromContext(hostCtx).System.Query().Where(system.KeyEQ(key)).Only(hostCtx)
	})
}

// setSystemValue sets or updates a system key-value pair.
func (s *SystemService) setSystemValue(ctx context.Context, key, value string) error {
	client := s.entFromContext(ctx)

	err := client.System.Create().
		SetKey(key).
		SetValue(value).
		OnConflict(sql.ConflictColumns("key")).
		UpdateNewValues().
		Exec(ctx)
	if err != nil {
		return fmt.Errorf("failed to create system setting: %w", err)
	}

	s.invalidateSystemValueCache(ctx, key)

	return nil
}

// StoragePolicy retrieves the storage policy configuration.
func (s *SystemService) StoragePolicy(ctx context.Context) (*StoragePolicy, error) {
	value, err := s.getSystemValue(ctx, SystemKeyStoragePolicy)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultStoragePolicy), nil
		}

		return nil, fmt.Errorf("failed to get storage policy: %w", err)
	}

	var policy StoragePolicy
	if err := json.Unmarshal([]byte(value), &policy); err != nil {
		return nil, fmt.Errorf("failed to unmarshal storage policy: %w", err)
	}

	// Backward compatibility: if new keys are absent in stored JSON, default them to true
	if !strings.Contains(value, "\"store_request_body\"") {
		policy.StoreRequestBody = true
	}

	if !strings.Contains(value, "\"store_response_body\"") {
		policy.StoreResponseBody = true
	}

	policy.CleanupOptions = mergeCleanupOptions(policy.CleanupOptions)

	return &policy, nil
}

// StoragePolicyOrDefault retrieves the storage policy configuration or returns the default policy.
func (s *SystemService) StoragePolicyOrDefault(ctx context.Context) *StoragePolicy {
	policy, err := s.StoragePolicy(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultStoragePolicy)
		}

		log.Warn(ctx, "failed to get storage policy", log.Cause(err))
		return lo.ToPtr(defaultStoragePolicy)
	}

	return policy
}

// RequestBodyZstdEnabled resolves the override in the policy already loaded by the caller.
func (s *SystemService) RequestBodyZstdEnabled(policy *StoragePolicy) bool {
	if policy != nil && policy.RequestBodyZstd != nil {
		return *policy.RequestBodyZstd
	}

	return s.requestBodyZstd
}

// SetStoragePolicy sets the storage policy configuration.
func (s *SystemService) SetStoragePolicy(ctx context.Context, policy *StoragePolicy) error {
	for _, opt := range policy.CleanupOptions {
		if opt.CleanupDays <= 0 {
			return fmt.Errorf("cleanup_days for %q must be positive; set enabled=false to keep data forever", opt.ResourceType)
		}
	}

	updated := *policy
	if updated.RequestBodyZstd == nil {
		row, err := s.querySystemRow(ctx, SystemKeyStoragePolicy)
		if err != nil && !ent.IsNotFound(err) {
			return fmt.Errorf("failed to load existing storage policy: %w", err)
		}
		if err == nil {
			var previous StoragePolicy
			if err := json.Unmarshal([]byte(row.Value), &previous); err != nil {
				return fmt.Errorf("failed to unmarshal existing storage policy: %w", err)
			}
			updated.RequestBodyZstd = previous.RequestBodyZstd
		}
	}

	jsonBytes, err := json.Marshal(&updated)
	if err != nil {
		return fmt.Errorf("failed to marshal storage policy: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeyStoragePolicy, string(jsonBytes))
}

// RetryPolicy retrieves the retry policy configuration.
func (s *SystemService) RetryPolicy(ctx context.Context) (*RetryPolicy, error) {
	value, err := s.getSystemValue(ctx, SystemKeyRetryPolicy)
	if err != nil {
		if ent.IsNotFound(err) {
			policy := defaultRetryPolicy
			normalizeRetryPolicy(&policy)

			return &policy, nil
		}

		return nil, fmt.Errorf("failed to get retry policy: %w", err)
	}

	var policy RetryPolicy
	if err := json.Unmarshal([]byte(value), &policy); err != nil {
		return nil, fmt.Errorf("failed to unmarshal retry policy: %w", err)
	}

	normalizeRetryPolicy(&policy)

	return &policy, nil
}

func (s *SystemService) RetryPolicyOrDefault(ctx context.Context) *RetryPolicy {
	policy, err := s.RetryPolicy(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultRetryPolicy)
		}

		log.Warn(ctx, "failed to get retry policy", log.Cause(err))

		return lo.ToPtr(defaultRetryPolicy)
	}

	return policy
}

// SetRetryPolicy sets the retry policy configuration.
func (s *SystemService) SetRetryPolicy(ctx context.Context, policy *RetryPolicy) error {
	normalizeRetryPolicy(policy)

	rules, err := normalizeAutoDisableRules(policy.AutoDisableChannel.Rules, false)
	if err != nil {
		return xerrors.ValidationError(err.Error())
	}
	policy.AutoDisableChannel.Rules = rules

	jsonBytes, err := json.Marshal(policy)
	if err != nil {
		return fmt.Errorf("failed to marshal retry policy: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeyRetryPolicy, string(jsonBytes))
}

func normalizeRetryPolicy(policy *RetryPolicy) {
	if policy == nil {
		return
	}

	if policy.LoadBalancerStrategy == "" {
		policy.LoadBalancerStrategy = defaultRetryPolicy.LoadBalancerStrategy
	}

	// The weighted load balancer strategy is deprecated. Use the failover strategy instead.
	if policy.LoadBalancerStrategy == "weighted" {
		policy.LoadBalancerStrategy = LoadBalancerStrategyFailover
	}

	switch policy.LoadBalancerStrategy {
	case LoadBalancerStrategyAdaptive,
		LoadBalancerStrategyFailover,
		LoadBalancerStrategyCircuitBreaker,
		LoadBalancerStrategyRoundRobin,
		LoadBalancerStrategyQuotaPressure:
	default:
		policy.LoadBalancerStrategy = defaultRetryPolicy.LoadBalancerStrategy
	}

	switch policy.TraceStickyMode {
	case TraceStickyDisabled, TraceStickyPreferPreviousChannel:
	default:
		policy.TraceStickyMode = defaultRetryPolicy.TraceStickyMode
	}

	if policy.StreamFirstEventTimeoutSeconds < 0 {
		policy.StreamFirstEventTimeoutSeconds = 0
	}
	if policy.StreamFirstEventTimeoutSeconds > maxRetryResponseTimeoutSeconds {
		policy.StreamFirstEventTimeoutSeconds = maxRetryResponseTimeoutSeconds
	}

	if policy.NonStreamResponseTimeoutSeconds < 0 {
		policy.NonStreamResponseTimeoutSeconds = 0
	}
	if policy.NonStreamResponseTimeoutSeconds > maxRetryResponseTimeoutSeconds {
		policy.NonStreamResponseTimeoutSeconds = maxRetryResponseTimeoutSeconds
	}

	if len(policy.AutoDisableChannel.Rules) == 0 && len(policy.AutoDisableChannel.Statuses) > 0 {
		rules := make([]objects.APIKeyAutoDisableRule, 0, len(policy.AutoDisableChannel.Statuses))
		for _, statusConfig := range policy.AutoDisableChannel.Statuses {
			rules = append(rules, objects.APIKeyAutoDisableRule{
				StatusCodes: []int{statusConfig.Status},
				Times:       statusConfig.Times,
				Action:      objects.APIKeyAutoDisableActionPermanent,
			})
		}
		policy.AutoDisableChannel.Rules = rules
	}
	policy.AutoDisableChannel.Statuses = nil
	if policy.AutoDisableChannel.Rules == nil {
		policy.AutoDisableChannel.Rules = []objects.APIKeyAutoDisableRule{}
	}

	switch policy.UpstreamErrorPolicy.Mode {
	case UpstreamErrorModePassthrough, UpstreamErrorModeHidden, UpstreamErrorModeCustom:
	default:
		policy.UpstreamErrorPolicy.Mode = defaultRetryPolicy.UpstreamErrorPolicy.Mode
	}

	if policy.UpstreamErrorPolicy.Mode == UpstreamErrorModeCustom &&
		strings.TrimSpace(policy.UpstreamErrorPolicy.CustomMessage) == "" {
		policy.UpstreamErrorPolicy.Mode = UpstreamErrorModeHidden
	}
}

func normalizeWebhookNotifierConfig(cfg *WebhookNotifierConfig) {
	if cfg == nil {
		return
	}

	if cfg.Targets == nil {
		cfg.Targets = []WebhookTarget{}
	}

	if cfg.Subscriptions == nil {
		cfg.Subscriptions = []WebhookSubscription{}
	}
}

func (s *SystemService) WebhookNotifierConfig(ctx context.Context) (*WebhookNotifierConfig, error) {
	value, err := s.getSystemValue(ctx, SystemKeyWebhookNotifierConfig)
	if err != nil {
		if ent.IsNotFound(err) {
			cfg := WebhookNotifierConfig{}
			normalizeWebhookNotifierConfig(&cfg)

			return &cfg, nil
		}

		return nil, fmt.Errorf("failed to get webhook notifier config: %w", err)
	}

	var cfg WebhookNotifierConfig
	if err := json.Unmarshal([]byte(value), &cfg); err != nil {
		return nil, fmt.Errorf("failed to unmarshal webhook notifier config: %w", err)
	}

	normalizeWebhookNotifierConfig(&cfg)

	return &cfg, nil
}

func (s *SystemService) WebhookNotifierConfigOrDefault(ctx context.Context) *WebhookNotifierConfig {
	cfg, err := s.WebhookNotifierConfig(ctx)
	if err != nil {
		log.Error(ctx, "failed to get webhook notifier config", log.Cause(err))

		defaultCfg := WebhookNotifierConfig{}
		normalizeWebhookNotifierConfig(&defaultCfg)

		return &defaultCfg
	}

	return cfg
}

func (s *SystemService) SetWebhookNotifierConfig(ctx context.Context, cfg *WebhookNotifierConfig) error {
	normalizeWebhookNotifierConfig(cfg)

	jsonBytes, err := json.Marshal(cfg)
	if err != nil {
		return fmt.Errorf("failed to marshal webhook notifier config: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeyWebhookNotifierConfig, string(jsonBytes))
}

// ModelSettings retrieves the model settings configuration.
func (s *SystemService) ModelSettings(ctx context.Context) (*SystemModelSettings, error) {
	value, err := s.getSystemValue(ctx, SystemKeyModelSettings)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultModelSettings), nil
		}

		return nil, fmt.Errorf("failed to get model settings: %w", err)
	}

	var settings SystemModelSettings
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return nil, fmt.Errorf("failed to unmarshal model settings: %w", err)
	}
	normalizeSystemModelSettings(&settings)

	return &settings, nil
}

// ModelSettingsOrDefault retrieves the model settings or returns the default if not available.
func (s *SystemService) ModelSettingsOrDefault(ctx context.Context) *SystemModelSettings {
	settings, err := s.ModelSettings(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultModelSettings)
		}

		log.Warn(ctx, "failed to get model settings", log.Cause(err))

		return lo.ToPtr(defaultModelSettings)
	}

	return settings
}

// SetModelSettings sets the model settings configuration.
func (s *SystemService) SetModelSettings(ctx context.Context, settings SystemModelSettings) error {
	if err := xregexp.ValidateRegex(settings.ModelBlacklistRegex); err != nil {
		return fmt.Errorf("invalid model blacklist regex: %w", err)
	}

	normalizeSystemModelSettings(&settings)
	if err := validateSystemModelSettings(&settings); err != nil {
		return err
	}

	jsonBytes, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal model settings: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeyModelSettings, string(jsonBytes))
}

func normalizeSystemChannelSettings(setting *SystemChannelSettings) {
	switch setting.AutoSync.Frequency {
	case AutoSyncFrequencyOneHour, AutoSyncFrequencySixHours, AutoSyncFrequencyOneDay:
	default:
		setting.AutoSync.Frequency = defaultChannelSetting.AutoSync.Frequency
	}

	if strings.TrimSpace(setting.TestSystemPrompt) == "" {
		setting.TestSystemPrompt = defaultChannelSetting.TestSystemPrompt
	}
	if strings.TrimSpace(setting.TestUserPrompt) == "" {
		setting.TestUserPrompt = defaultChannelSetting.TestUserPrompt
	}
}

func validateSystemChannelSettings(setting *SystemChannelSettings) error {
	if utf8.RuneCountInString(setting.TestSystemPrompt) > maxChannelTestPromptRunes {
		return fmt.Errorf("test system prompt must not exceed %d characters", maxChannelTestPromptRunes)
	}
	if utf8.RuneCountInString(setting.TestUserPrompt) > maxChannelTestPromptRunes {
		return fmt.Errorf("test user prompt must not exceed %d characters", maxChannelTestPromptRunes)
	}

	return nil
}

// ChannelSetting retrieves the channel setting configuration.
func (s *SystemService) ChannelSetting(ctx context.Context) (*SystemChannelSettings, error) {
	value, err := s.getSystemValue(ctx, SystemKeyChannelSettings)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultChannelSetting), nil
		}

		return nil, fmt.Errorf("failed to get channel setting: %w", err)
	}

	var setting SystemChannelSettings
	if err := json.Unmarshal([]byte(value), &setting); err != nil {
		return nil, fmt.Errorf("failed to unmarshal channel setting: %w", err)
	}

	normalizeSystemChannelSettings(&setting)

	return &setting, nil
}

// ChannelTestPrompts retrieves the effective global prompts for channel tests.
// Channel tests are authorized independently from system settings; the read itself is a host read.
func (s *SystemService) ChannelTestPrompts(ctx context.Context) (string, string, error) {
	setting := s.ChannelSettingOrDefault(ctx)

	return setting.TestSystemPrompt, setting.TestUserPrompt, nil
}

// ChannelSettingOrDefault retrieves the channel setting or returns the default if not available.
func (s *SystemService) ChannelSettingOrDefault(ctx context.Context) *SystemChannelSettings {
	setting, err := s.ChannelSetting(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultChannelSetting)
		}

		log.Warn(ctx, "failed to get channel setting", log.Cause(err))

		return lo.ToPtr(defaultChannelSetting)
	}

	return setting
}

// SetChannelSetting sets the channel setting configuration.
func (s *SystemService) SetChannelSetting(ctx context.Context, setting SystemChannelSettings) error {
	normalizeSystemChannelSettings(&setting)
	if err := validateSystemChannelSettings(&setting); err != nil {
		return err
	}

	jsonBytes, err := json.Marshal(setting)
	if err != nil {
		return fmt.Errorf("failed to marshal channel setting: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeyChannelSettings, string(jsonBytes))
}

// UpdateChannelSetting applies a partial update without losing concurrent changes.
func (s *SystemService) UpdateChannelSetting(ctx context.Context, input UpdateSystemChannelSettings) error {
	client := s.entFromContext(ctx)

	for range maxChannelSettingUpdateAttempts {
		current, err := client.System.Query().Where(system.KeyEQ(SystemKeyChannelSettings)).Only(ctx)
		if ent.IsNotFound(err) {
			setting := defaultChannelSetting
			applySystemChannelSettingsPatch(&setting, input)
			normalizeSystemChannelSettings(&setting)
			if err := validateSystemChannelSettings(&setting); err != nil {
				return err
			}

			jsonBytes, err := json.Marshal(setting)
			if err != nil {
				return fmt.Errorf("failed to marshal channel setting: %w", err)
			}

			err = client.System.Create().
				SetKey(SystemKeyChannelSettings).
				SetValue(string(jsonBytes)).
				Exec(ctx)
			if ent.IsConstraintError(err) {
				continue
			}
			if err != nil {
				return fmt.Errorf("failed to create channel setting: %w", err)
			}

			s.invalidateSystemValueCache(ctx, SystemKeyChannelSettings)
			return nil
		}
		if err != nil {
			return fmt.Errorf("failed to get channel setting: %w", err)
		}

		setting := SystemChannelSettings{}
		if err := json.Unmarshal([]byte(current.Value), &setting); err != nil {
			return fmt.Errorf("failed to unmarshal channel setting: %w", err)
		}
		normalizeSystemChannelSettings(&setting)
		applySystemChannelSettingsPatch(&setting, input)
		normalizeSystemChannelSettings(&setting)
		if err := validateSystemChannelSettings(&setting); err != nil {
			return err
		}

		jsonBytes, err := json.Marshal(setting)
		if err != nil {
			return fmt.Errorf("failed to marshal channel setting: %w", err)
		}
		if string(jsonBytes) == current.Value {
			s.invalidateSystemValueCache(ctx, SystemKeyChannelSettings)
			return nil
		}

		affected, err := client.System.Update().
			Where(
				system.IDEQ(current.ID),
				system.UpdatedAtEQ(current.UpdatedAt),
				system.ValueEQ(current.Value),
			).
			SetValue(string(jsonBytes)).
			Save(ctx)
		if err != nil {
			return fmt.Errorf("failed to update channel setting: %w", err)
		}
		if affected == 0 {
			continue
		}

		s.invalidateSystemValueCache(ctx, SystemKeyChannelSettings)
		return nil
	}

	return fmt.Errorf("failed to update channel setting after %d concurrent attempts", maxChannelSettingUpdateAttempts)
}

func applySystemChannelSettingsPatch(setting *SystemChannelSettings, input UpdateSystemChannelSettings) {
	if input.Probe != nil {
		setting.Probe = *input.Probe
	}
	if input.AutoSync != nil {
		setting.AutoSync = *input.AutoSync
	}
	if input.TestSystemPrompt != nil {
		setting.TestSystemPrompt = *input.TestSystemPrompt
	}
	if input.TestUserPrompt != nil {
		setting.TestUserPrompt = *input.TestUserPrompt
	}
}

// invalidateSystemValueCache drops the cached value and any recorded miss for key.
//
// GraphQL mutations run inside a transaction: until it commits, other requests still read the old
// row (or no row) and may cache it again, so the entries are dropped once more after the commit.
// Writers only delete entries, so concurrent writes, repeated writes to one key and rollbacks can
// never leave an outdated value behind.
func (s *SystemService) invalidateSystemValueCache(ctx context.Context, key string) {
	s.dropSystemValueCache(ctx, key)

	if ent.TxFromContext(ctx) != nil {
		runAfterCommit(ctx, func(ctx context.Context) {
			s.dropSystemValueCache(ctx, key)
		})
	}
}

func (s *SystemService) dropSystemValueCache(ctx context.Context, key string) {
	s.missing.forget(key)

	if err := s.Cache.Delete(ctx, "system:"+key); err != nil {
		log.Warn(ctx, "failed to invalidate cache", log.String("key", key), log.Cause(err))
	}
}

// InvalidateSystemValueCaches clears cached system configuration values after
// they have been restored outside SystemService's usual write path.
func (s *SystemService) InvalidateSystemValueCaches(ctx context.Context, keys ...string) {
	for _, key := range keys {
		s.invalidateSystemValueCache(ctx, key)
	}

	if lo.Contains(keys, SystemKeyGeneralSettings) {
		s.mu.Lock()
		s.timeLocation = nil
		s.mu.Unlock()
	}
}

func (s *SystemService) TimeLocation(ctx context.Context) *time.Location {
	s.mu.RLock()

	if s.timeLocation != nil {
		defer s.mu.RUnlock()
		return s.timeLocation
	}

	s.mu.RUnlock()

	s.mu.Lock()
	defer s.mu.Unlock()

	// Double check
	if s.timeLocation != nil {
		return s.timeLocation
	}

	settings, err := s.GeneralSettings(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			s.timeLocation = time.UTC
			return time.UTC
		}

		log.Warn(ctx, "failed to get general settings", log.Cause(err))

		return time.UTC
	}

	if settings.Timezone == "" {
		s.timeLocation = time.UTC
		return time.UTC
	}

	if l, err := time.LoadLocation(settings.Timezone); err == nil {
		s.timeLocation = l
		return l
	}

	s.timeLocation = time.UTC

	return time.UTC
}

// GeneralSettings retrieves the general settings configuration.
func (s *SystemService) GeneralSettings(ctx context.Context) (*SystemGeneralSettings, error) {
	value, err := s.getSystemValue(ctx, SystemKeyGeneralSettings)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultGeneralSettings), nil
		}

		return nil, fmt.Errorf("failed to get general settings: %w", err)
	}

	var settings SystemGeneralSettings
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return nil, fmt.Errorf("failed to unmarshal general settings: %w", err)
	}

	if settings.CurrencyCode == "" {
		settings.CurrencyCode = defaultGeneralSettings.CurrencyCode
	}

	if settings.Timezone == "" {
		settings.Timezone = defaultGeneralSettings.Timezone
	}

	return &settings, nil
}

// SetGeneralSettings sets the general settings configuration.
func (s *SystemService) SetGeneralSettings(ctx context.Context, settings SystemGeneralSettings) error {
	jsonBytes, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal general settings: %w", err)
	}

	err = s.setSystemValue(ctx, SystemKeyGeneralSettings, string(jsonBytes))
	if err != nil {
		return fmt.Errorf("failed to set general settings: %w", err)
	}

	s.mu.Lock()
	s.timeLocation = nil
	s.mu.Unlock()

	return nil
}

// DefaultDataStorageID retrieves the default data storage ID from system settings.
// Returns 0 if not set.
func (s *SystemService) DefaultDataStorageID(ctx context.Context) (int, error) {
	value, err := s.getSystemValue(ctx, SystemKeyDefaultDataStorage)
	if err != nil {
		if ent.IsNotFound(err) {
			return 0, nil
		}

		return 0, fmt.Errorf("failed to get default data storage ID: %w", err)
	}

	var id int
	if _, err := fmt.Sscanf(value, "%d", &id); err != nil {
		return 0, fmt.Errorf("failed to parse default data storage ID: %w", err)
	}

	return id, nil
}

// SetDefaultDataStorageID sets the default data storage ID.
func (s *SystemService) SetDefaultDataStorageID(ctx context.Context, id int) error {
	return s.setSystemValue(ctx, SystemKeyDefaultDataStorage, fmt.Sprintf("%d", id))
}

// AutoBackupSettings retrieves the auto backup settings configuration.
func (s *SystemService) AutoBackupSettings(ctx context.Context) (*AutoBackupSettings, error) {
	value, err := s.getSystemValue(ctx, SystemKeyAutoBackupSettings)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultAutoBackupSettings), nil
		}

		return nil, fmt.Errorf("failed to get auto backup settings: %w", err)
	}

	var stored autoBackupSettingsJSON
	if err := json.Unmarshal([]byte(value), &stored); err != nil {
		return nil, fmt.Errorf("failed to unmarshal auto backup settings: %w", err)
	}

	includeUsageStats := defaultAutoBackupSettings.IncludeUsageStats
	if stored.IncludeUsageStats != nil {
		includeUsageStats = *stored.IncludeUsageStats
	}
	includeRequestLogs := defaultAutoBackupSettings.IncludeRequestLogs
	if stored.IncludeRequestLogs != nil {
		includeRequestLogs = *stored.IncludeRequestLogs
	}
	includeSystemConfigs := defaultAutoBackupSettings.IncludeSystemConfigs
	if stored.IncludeSystemConfigs != nil {
		includeSystemConfigs = *stored.IncludeSystemConfigs
	}

	settings := AutoBackupSettings{
		Enabled:              stored.Enabled,
		Frequency:            stored.Frequency,
		DataStorageID:        stored.DataStorageID,
		IncludeSystemConfigs: includeSystemConfigs,
		IncludeChannels:      stored.IncludeChannels,
		IncludeModels:        stored.IncludeModels,
		IncludeAPIKeys:       stored.IncludeAPIKeys,
		IncludeModelPrices:   stored.IncludeModelPrices,
		IncludeUsageStats:    includeUsageStats,
		IncludeRequestLogs:   includeRequestLogs,
		RetentionDays:        stored.RetentionDays,
		LastBackupAt:         stored.LastBackupAt,
		LastBackupError:      stored.LastBackupError,
	}

	return &settings, nil
}

// SetAutoBackupSettings sets the auto backup settings configuration.
func (s *SystemService) SetAutoBackupSettings(ctx context.Context, settings AutoBackupSettings) error {
	jsonBytes, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal auto backup settings: %w", err)
	}

	err = s.setSystemValue(ctx, SystemKeyAutoBackupSettings, string(jsonBytes))
	if err != nil {
		return fmt.Errorf("failed to set auto backup settings: %w", err)
	}

	return nil
}

// VideoStorageSettings retrieves the video storage settings configuration.
func (s *SystemService) VideoStorageSettings(ctx context.Context) (*VideoStorageSettings, error) {
	value, err := s.getSystemValue(ctx, SystemKeyVideoStorageSettings)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultVideoStorageSettings), nil
		}

		return nil, fmt.Errorf("failed to get video storage settings: %w", err)
	}

	var settings VideoStorageSettings
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return nil, fmt.Errorf("failed to unmarshal video storage settings: %w", err)
	}

	if settings.ScanIntervalMinutes <= 0 {
		settings.ScanIntervalMinutes = defaultVideoStorageSettings.ScanIntervalMinutes
	}
	if settings.ScanLimit <= 0 {
		settings.ScanLimit = defaultVideoStorageSettings.ScanLimit
	}

	return &settings, nil
}

// SetVideoStorageSettings sets the video storage settings configuration.
func (s *SystemService) SetVideoStorageSettings(ctx context.Context, settings VideoStorageSettings) error {
	if settings.ScanIntervalMinutes <= 0 {
		settings.ScanIntervalMinutes = defaultVideoStorageSettings.ScanIntervalMinutes
	}
	if settings.ScanLimit <= 0 {
		settings.ScanLimit = defaultVideoStorageSettings.ScanLimit
	}

	if settings.Enabled {
		if settings.DataStorageID == 0 {
			return fmt.Errorf("data_storage_id is required when video storage is enabled")
		}

		ds, err := s.entFromContext(ctx).DataStorage.Get(ctx, settings.DataStorageID)
		if err != nil {
			return fmt.Errorf("failed to get data storage: %w", err)
		}

		if ds.Primary || ds.Type == datastorage.TypeDatabase {
			return fmt.Errorf("video storage must use a non-database data storage")
		}
	}

	jsonBytes, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal video storage settings: %w", err)
	}

	err = s.setSystemValue(ctx, SystemKeyVideoStorageSettings, string(jsonBytes))
	if err != nil {
		return fmt.Errorf("failed to set video storage settings: %w", err)
	}

	return nil
}

// UserAgentPassThrough retrieves the user agent pass-through setting.
// When enabled, the original User-Agent header from the client request is passed through to upstream AI providers.
func (s *SystemService) UserAgentPassThrough(ctx context.Context) (bool, error) {
	value, err := s.getSystemValue(ctx, SystemKeyUserAgentPassThrough)
	if err != nil {
		if ent.IsNotFound(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to get user-agent pass-through: %w", err)
	}

	return value == "true", nil
}

// SetUserAgentPassThrough sets the user agent pass-through setting.
func (s *SystemService) SetUserAgentPassThrough(ctx context.Context, enabled bool) error {
	strValue := "false"
	if enabled {
		strValue = "true"
	}

	return s.setSystemValue(ctx, SystemKeyUserAgentPassThrough, strValue)
}

// PassThrough retrieves the global body/response pass-through setting.
// When enabled, channels that do not explicitly override pass-through will forward the
// original request body and the raw provider response/stream to the client without
// re-serialization, as long as the inbound and outbound API formats are identical.
func (s *SystemService) PassThrough(ctx context.Context) (bool, error) {
	value, err := s.getSystemValue(ctx, SystemKeyPassThrough)
	if err != nil {
		if ent.IsNotFound(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to get pass-through: %w", err)
	}

	return value == "true", nil
}

// SetPassThrough sets the global body/response pass-through setting.
func (s *SystemService) SetPassThrough(ctx context.Context, enabled bool) error {
	strValue := "false"
	if enabled {
		strValue = "true"
	}

	return s.setSystemValue(ctx, SystemKeyPassThrough, strValue)
}

// InjectUsageCostEnabled reports whether AxonHub should write calculated cost
// onto client-facing usage.cost. Missing values default to false.
func (s *SystemService) InjectUsageCostEnabled(ctx context.Context) (bool, error) {
	value, err := s.getSystemValue(ctx, SystemKeyInjectUsageCost)
	if err != nil {
		if ent.IsNotFound(err) {
			return false, nil
		}

		return false, fmt.Errorf("failed to get inject usage cost: %w", err)
	}

	return value == "true", nil
}

// SetInjectUsageCostEnabled sets whether AxonHub injects calculated cost onto
// client-facing usage.cost.
func (s *SystemService) SetInjectUsageCostEnabled(ctx context.Context, enabled bool) error {
	strValue := "false"
	if enabled {
		strValue = "true"
	}

	return s.setSystemValue(ctx, SystemKeyInjectUsageCost, strValue)
}

// QuotaRoutingSettings retrieves quota routing settings, lazily mapping the legacy
// quota enforcement setting when the new key is absent.
func (s *SystemService) QuotaRoutingSettings(ctx context.Context) (*QuotaRoutingSettings, error) {
	value, err := s.getSystemValue(ctx, SystemKeyQuotaRoutingSettings)
	if err != nil {
		if !ent.IsNotFound(err) {
			return nil, fmt.Errorf("failed to get quota routing settings: %w", err)
		}

		legacyValue, legacyErr := s.getSystemValue(ctx, legacyQuotaEnforcementSettingsKey)
		if legacyErr != nil {
			if ent.IsNotFound(legacyErr) {
				return lo.ToPtr(defaultQuotaRoutingSettings), nil
			}
			return nil, fmt.Errorf("failed to get legacy quota enforcement settings: %w", legacyErr)
		}

		var legacy legacyQuotaEnforcementSettings
		if err := json.Unmarshal([]byte(legacyValue), &legacy); err != nil {
			log.Warn(ctx, "failed to decode legacy quota enforcement settings, using defaults", log.Cause(err))
			return lo.ToPtr(defaultQuotaRoutingSettings), nil
		}

		return lo.ToPtr(QuotaRoutingSettings{DefaultMode: quotaRoutingModeFromLegacy(legacy)}), nil
	}

	var settings QuotaRoutingSettings
	if err := json.Unmarshal([]byte(value), &settings); err != nil {
		return nil, fmt.Errorf("failed to unmarshal quota routing settings: %w", err)
	}
	if settings.DefaultMode == "" {
		settings.DefaultMode = defaultQuotaRoutingSettings.DefaultMode
	}
	if !isQuotaRoutingMode(settings.DefaultMode) {
		return nil, fmt.Errorf("invalid quota routing mode: %q", settings.DefaultMode)
	}

	return &settings, nil
}

// QuotaRoutingSettingsOrDefault retrieves quota routing settings or returns the default.
func (s *SystemService) QuotaRoutingSettingsOrDefault(ctx context.Context) QuotaRoutingSettings {
	settings, err := s.QuotaRoutingSettings(ctx)
	if err != nil {
		log.Warn(ctx, "failed to get quota routing settings", log.Cause(err))
		return defaultQuotaRoutingSettings
	}
	return *settings
}

// SetQuotaRoutingSettings stores quota routing settings.
func (s *SystemService) SetQuotaRoutingSettings(ctx context.Context, settings QuotaRoutingSettings) error {
	if settings.DefaultMode == "" {
		settings.DefaultMode = defaultQuotaRoutingSettings.DefaultMode
	}
	if !isQuotaRoutingMode(settings.DefaultMode) {
		return fmt.Errorf("invalid quota routing mode: %q", settings.DefaultMode)
	}

	jsonBytes, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal quota routing settings: %w", err)
	}
	return s.setSystemValue(ctx, SystemKeyQuotaRoutingSettings, string(jsonBytes))
}

func isQuotaRoutingMode(mode objects.QuotaRoutingMode) bool {
	switch mode {
	case objects.QuotaRoutingModeIgnoreQuota,
		objects.QuotaRoutingModeRemoveOnExhausted,
		objects.QuotaRoutingModeBackpressure:
		return true
	default:
		return false
	}
}

// SecuritySettings retrieves the security settings.
func (s *SystemService) SecuritySettings(ctx context.Context) (*SecuritySettings, error) {
	value, err := s.getSystemValue(ctx, SystemKeySecuritySettings)
	if err != nil {
		if ent.IsNotFound(err) {
			return lo.ToPtr(defaultSecuritySettings), nil
		}

		return nil, fmt.Errorf("failed to get security settings: %w", err)
	}

	var storedSettings securitySettingsJSON
	if err := json.Unmarshal([]byte(value), &storedSettings); err != nil {
		return nil, fmt.Errorf("failed to unmarshal security settings: %w", err)
	}

	settings := defaultSecuritySettings
	settings.BlockedIPs = storedSettings.BlockedIPs
	if storedSettings.ShowRequestLogIPBanIcon != nil {
		settings.ShowRequestLogIPBanIcon = *storedSettings.ShowRequestLogIPBanIcon
	}

	normalizeSecuritySettings(&settings)

	return &settings, nil
}

// SecuritySettingsOrDefault retrieves the security settings or returns the default.
func (s *SystemService) SecuritySettingsOrDefault(ctx context.Context) *SecuritySettings {
	settings, err := s.SecuritySettings(ctx)
	if err != nil {
		log.Warn(ctx, "failed to get security settings", log.Cause(err))

		return lo.ToPtr(defaultSecuritySettings)
	}

	return settings
}

// SetSecuritySettings sets the security settings.
func (s *SystemService) SetSecuritySettings(ctx context.Context, settings SecuritySettings) error {
	normalizeSecuritySettings(&settings)

	jsonBytes, err := json.Marshal(settings)
	if err != nil {
		return fmt.Errorf("failed to marshal security settings: %w", err)
	}

	return s.setSystemValue(ctx, SystemKeySecuritySettings, string(jsonBytes))
}

func normalizeSecuritySettings(settings *SecuritySettings) {
	if settings == nil {
		return
	}

	if settings.BlockedIPs == nil {
		settings.BlockedIPs = []string{}
	}

	seen := make(map[string]struct{}, len(settings.BlockedIPs))
	blockedIPs := make([]string, 0, len(settings.BlockedIPs))
	for _, value := range settings.BlockedIPs {
		value = strings.TrimSpace(value)
		if value == "" {
			continue
		}

		if _, ok := seen[value]; ok {
			continue
		}

		seen[value] = struct{}{}
		blockedIPs = append(blockedIPs, value)
	}

	settings.BlockedIPs = blockedIPs
}

// UpdateAutoBackupLastRun updates the last backup timestamp and error status.
func (s *SystemService) UpdateAutoBackupLastRun(ctx context.Context, lastError string) error {
	settings, err := s.AutoBackupSettings(ctx)
	if err != nil {
		return err
	}

	settings.LastBackupAt = lo.ToPtr(xtime.UTCNow())
	settings.LastBackupError = lastError

	return s.SetAutoBackupSettings(ctx, *settings)
}
