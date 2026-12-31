package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/edge"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

type Channel struct {
	ent.Schema
}

func (Channel) Mixin() []ent.Mixin {
	return []ent.Mixin{
		TimeMixin{},
		schematype.SoftDeleteMixin{},
	}
}

func (Channel) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("name", "deleted_at").
			StorageKey("channels_by_name").
			Unique(),
	}
}

func (Channel) Fields() []ent.Field {
	return []ent.Field{
		field.Enum("type").
			Values(
				"openai",
				"openai_responses",
				"atlascloud",
				"cline",
				"mistral_studio",
				"mistral_vibe",
				"codex",
				"vercel",
				"anthropic",
				"anthropic_aws",
				"anthropic_gcp",
				"gemini_openai",
				"gemini",
				"gemini_vertex",
				"deepseek",
				"deepseek_anthropic",
				"deepinfra",
				"qiniu",
				"fireworks",
				"doubao",
				"doubao_anthropic",
				"moonshot",
				"moonshot_anthropic",
				"zhipu",
				"zai",
				"zhipu_anthropic",
				"zai_anthropic",
				"anthropic_fake",
				"openai_fake",
				"openrouter",
				"xiaomi",
				"xiaomi_anthropic",
				"xai",
				"xai_responses",
				"xai_subscription",
				"ppio",
				"siliconflow",
				"volcengine",
				"volcengine_anthropic",
				"longcat",
				"longcat_anthropic",
				"minimax",
				"minimax_anthropic",
				"aihubmix",
				"aihubmix_anthropic",
				"burncloud",
				"modelscope",
				"bailian",
				"bailian_responses",
				"bailian_anthropic",
				"moonshot_coding",
				"jina",
				"github",
				"github_copilot",
				"claudecode",
				"cerebras",
				"antigravity",
				"nanogpt",
				"nanogpt_responses",
				"opencode_go",
				"opencode_go_anthropic",
				"ollama",
				"ollama_anthropic",
				"evolink",
				"evolink_anthropic",
				"quicksilverpro",
				"quicksilverpro_anthropic",
				"groq",
				"qiniu_anthropic",
				"fenno",
				"zenmux",
				"zenmux_responses",
				"zenmux_anthropic",
				"zenmux_gemini",
				"zenmux_video",
				"commandcode",
				"commandcode_anthropic",
				"typesafe",
				"cloudflare",
				"opencode",
				"opencode_responses",
				"opencode_anthropic",
			).
			Annotations(
				entgql.OrderField("TYPE"),
			),
		field.String("base_url").Optional(),
		field.String("name").
			Annotations(
				entgql.OrderField("NAME"),
			),
		field.Enum("status").Values("enabled", "disabled", "archived").Default("disabled").
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput),
				entgql.OrderField("STATUS"),
			),
		field.Bool("routing_paused").Default(false).
			Comment("Operator pause for routing. Does not disable the channel or stop quota collection.").
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
			),
		field.JSON("credentials", objects.ChannelCredentials{}).Sensitive(),
		field.JSON("disabled_api_keys", []objects.DisabledAPIKey{}).
			Default([]objects.DisabledAPIKey{}).
			Optional().
			Sensitive().
			Comment("Disabled API keys with metadata (sensitive; requires channel write permission)").
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
			),
		field.Strings("supported_models"),
		field.Strings("manual_models").Optional().Default([]string{}),
		field.Bool("auto_sync_supported_models").Default(false),
		field.String("auto_sync_model_pattern").Optional().Default("").
			Comment("Regex pattern to filter models during auto-sync. Empty string means no filtering."),
		field.Strings("tags").Optional().Default([]string{}),
		field.String("default_test_model"),
		field.JSON("policies", objects.ChannelPolicies{}).
			Default(objects.ChannelPolicies{
				Stream: objects.CapabilityPolicyUnlimited,
			}).
			Annotations(
				entgql.Directives(forceResolver()),
			).
			Optional(),
		field.JSON("settings", &objects.ChannelSettings{}).
			Default(&objects.ChannelSettings{
				ModelMappings: []objects.ModelMapping{},
			}).
			Annotations(
				entgql.Directives(forceResolver()),
			).
			Optional(),
		field.Int("ordering_weight").Default(0).Comment("Ordering weight for display sorting").
			Annotations(
				entgql.OrderField("ORDERING_WEIGHT"),
			),
		field.String("error_message").
			Optional().Nillable().
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput),
			),
		field.Time("auto_disabled_at").
			Optional().Nillable().
			Comment("Set when the channel was disabled automatically, and cleared when it recovers; distinguishes an automatic disable from an operator one.").
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
			),
		field.Time("auto_disable_expires_at").
			Optional().Nillable().
			Comment("When set together with auto_disabled_at, the cleanup task re-enables the channel after this instant. Operator disables leave this null.").
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
			),
		field.String("remark").
			Optional().Nillable().
			Comment("User-defined remark or note for the channel"),
		field.JSON("endpoints", []objects.ChannelEndpoint{}).
			Default([]objects.ChannelEndpoint{}).
			Optional().
			Comment("Outbound API endpoints for this channel. Each endpoint specifies api_format and optional path. When empty, defaults are derived from channel type."),
	}
}

func (Channel) Edges() []ent.Edge {
	return []ent.Edge{
		edge.To("requests", Request.Type).
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
				entgql.RelayConnection(),
			),
		edge.To("executions", RequestExecution.Type).
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
				entgql.RelayConnection(),
			),
		edge.To("usage_logs", UsageLog.Type).
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
				entgql.RelayConnection(),
			),
		edge.To("channel_probes", ChannelProbe.Type).
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
			),
		edge.To("channel_model_prices", ChannelModelPrice.Type).
			Annotations(
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
			),
		edge.To("provider_quota_status", ProviderQuotaStatus.Type).
			Unique().
			Annotations(
				entgql.Directives(forceResolver()),
				entgql.Skip(entgql.SkipMutationCreateInput, entgql.SkipMutationUpdateInput),
			),
	}
}

func (Channel) Annotations() []schema.Annotation {
	return []schema.Annotation{
		entgql.QueryField(),
		entgql.RelayConnection(),
		entgql.Mutations(entgql.MutationCreate(), entgql.MutationUpdate()),
	}
}

// Policy 定义 Channel 的权限策略.
func (Channel) Policy() ent.Policy {
	return scopes.Policy{
		Query: scopes.QueryPolicy{
			scopes.APIKeyScopeQueryRule(scopes.ScopeReadChannels),
			scopes.OwnerRule(), // owner 用户可以访问所有渠道
			scopes.UserReadScopeRule(scopes.ScopeReadChannels), // 需要 channels 读取权限
		},
		Mutation: scopes.MutationPolicy{
			scopes.OwnerRule(), // owner 用户可以修改所有渠道
			scopes.UserWriteScopeRule(scopes.ScopeWriteChannels), // 需要 channels 写入权限
		},
	}
}
