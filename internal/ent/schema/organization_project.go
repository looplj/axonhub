// 职责: 将一个原生项目限定在一个组织中。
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

type OrganizationProject struct{ ent.Schema }

func (OrganizationProject) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }

func (OrganizationProject) Fields() []ent.Field {
	return []ent.Field{
		field.Int("organization_id").Positive().Immutable(),
		field.Int("project_id").Positive().Immutable(),
	}
}

func (OrganizationProject) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("project_id").Unique().StorageKey("organization_projects_by_project"),
		index.Fields("organization_id").StorageKey("organization_projects_by_organization"),
	}
}

func (OrganizationProject) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip(entgql.SkipAll)}
}

func (OrganizationProject) Policy() ent.Policy { return scopes.Policy{} }
