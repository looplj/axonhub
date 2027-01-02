package schema

import (
	"entgo.io/ent"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/looplj/axonhub/internal/ent/schema/schematype"
)

type ProviderQuotaStatus struct {
	ent.Schema
}

func (ProviderQuotaStatus) Mixin() []ent.Mixin {
	return []ent.Mixin{
		TimeMixin{},                  // Provides created_at, updated_at
		schematype.SoftDeleteMixin{}, // Provides deleted_at for soft delete
	}
}

func (ProviderQuotaStatus) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("channel_id").Unique(),
		index.Fields("next_check_at"),
		index.Fields("account_key"),
	}
}

func (ProviderQuotaStatus) Fields() []ent.Field {
	return []ent.Field{
		field.Int("channel_id").Immutable(),
		field.Enum("provider_type").
			Values("claudecode", "codex", "antigravity", "xai_subscription", "github_copilot", "nanogpt", "cline", "synthetic", "neuralwatt", "apertis", "opencode_go", "kimi_code", "minimax", "zhipu", "zai", "charm_hyper", "zenmux", "commandcode", "deepseek", "ollama", "mistral"),
		field.Enum("status").
			Values("available", "warning", "exhausted", "unknown").
			Comment("Overall status: available, warning, exhausted, unknown"),
		field.JSON("quota_data", map[string]any{}).
			Comment("Provider-specific quota data"),
		field.Time("next_reset_at").
			Optional().
			Nillable().
			Comment("Timestamp for next quota reset (primary window)"),
		field.Bool("ready").
			Default(true).
			Comment("True if status is available or warning"),
		field.Time("next_check_at").
			Comment("Timestamp for next scheduled quota check"),
		field.String("account_key").
			Optional().
			Default("").
			Comment("Quota account identity shared by channels drawing from the same provider account (e.g. the same ZenMux management key). Empty means the channel has its own quota account. Never stores the raw credential."),
		field.Enum("probe_status").
			Values("healthy", "error", "stale").
			Default("healthy").
			Comment("Health of the latest quota probe: healthy, error, stale"),
		field.Time("last_probe_at").
			Optional().
			Nillable().
			Comment("Timestamp of the latest quota probe attempt"),
		field.Time("last_success_at").
			Optional().
			Nillable().
			Comment("Timestamp of the latest successful quota probe"),
		field.Time("last_error_at").
			Optional().
			Nillable().
			Comment("Timestamp of the latest failed quota probe"),
		field.String("last_error_code").
			Optional().
			Default("").
			Comment("Stable error code from the latest failed quota probe"),
		field.String("last_error_message").
			Optional().
			Default("").
			Comment("Sanitized short error message from the latest failed quota probe"),
		field.Int("consecutive_failures").
			Default(0).
			Comment("Consecutive quota probe failure count for exponential backoff"),
		field.Time("quota_recovery_due_at").
			Optional().
			Nillable().
			Comment("Earliest future reset timestamp among still-exhausted windows for active recovery probing"),
	}
}

func (ProviderQuotaStatus) Edges() []ent.Edge {
	return []ent.Edge{
		edge.From("channel", Channel.Type).
			Ref("provider_quota_status").
			Field("channel_id").
			Required().
			Immutable().
			Unique(),
	}
}
