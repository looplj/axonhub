// 职责: 记录组织的整数收支与操作后的余额。
// 关联文件:
//   internal/server/biz/organization.go
//   internal/server/api/organization.go
// 注意事项: 仅通过组织服务访问，不暴露通用 GraphQL 节点。

package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"

	"github.com/looplj/axonhub/internal/scopes"
)

type OrganizationEntry struct{ ent.Schema }

func (OrganizationEntry) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }

func (OrganizationEntry) Fields() []ent.Field {
	return []ent.Field{
		field.Int("organization_id").Positive().Immutable(),
		field.Int("actor_id").Positive().Immutable(),
		field.Enum("kind").Values("credit", "debit").Immutable(),
		field.String("reference").NotEmpty().MaxLen(96).Immutable(),
		field.Int64("amount").Positive().Immutable(),
		field.Int64("balance").NonNegative().Immutable(),
	}
}

func (OrganizationEntry) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("organization_id", "reference").Unique().StorageKey("organization_entries_by_reference"),
		index.Fields("organization_id", "id").StorageKey("organization_entries_by_organization_id"),
		index.Fields("organization_id", "actor_id", "id").StorageKey("organization_entries_by_member_cursor"),
	}
}

func (OrganizationEntry) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip(entgql.SkipAll)}
}

func (OrganizationEntry) Policy() ent.Policy { return scopes.Policy{} }
