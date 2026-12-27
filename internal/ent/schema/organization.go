// 职责: 保存组织名称、归档状态与整数余额。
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

type Organization struct{ ent.Schema }

func (Organization) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }

func (Organization) Fields() []ent.Field {
	return []ent.Field{
		field.String("name").NotEmpty().MaxLen(100).Immutable(),
		field.Bool("archived").Default(false),
		field.Int64("balance").NonNegative().Default(0),
		field.Int64("held_balance").NonNegative().Default(0),
		field.JSON("billing_policy", map[string]any{}).Default(map[string]any{}),
	}
}

func (Organization) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("name").Unique().StorageKey("organizations_by_name"),
	}
}

func (Organization) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip(entgql.SkipAll)}
}

func (Organization) Policy() ent.Policy { return scopes.Policy{} }
