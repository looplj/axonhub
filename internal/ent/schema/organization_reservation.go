// 职责: 保存组织请求的额度预留及最终结算状态。
// 关联文件:
//   internal/ent/schema/organization.go
//   internal/server/biz/organization_billing.go
//   internal/server/api/organization.go
// 注意事项: reservation_id 必须由调用方提供的稳定请求标识组成，用于幂等重试。

package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
	"github.com/looplj/axonhub/internal/scopes"
)

type OrganizationReservation struct{ ent.Schema }

func (OrganizationReservation) Mixin() []ent.Mixin { return []ent.Mixin{TimeMixin{}} }
func (OrganizationReservation) Fields() []ent.Field {
	return []ent.Field{
		field.String("reservation_id").NotEmpty().MaxLen(128).Immutable(),
		field.Int("organization_id").Positive().Immutable(),
		field.Int("member_id").Positive().Immutable(),
		field.Int("project_id").Positive().Immutable(),
		field.String("model").NotEmpty().MaxLen(200).Immutable(),
		field.Int64("amount").Positive().Immutable(),
		field.Int("api_key_id").Optional().Immutable(),
		field.String("principal").Optional().MaxLen(32).Immutable(),
		field.String("operation").Optional().MaxLen(64).Immutable(),
		field.String("quota_scope").Optional().MaxLen(32).Immutable(),
		field.Int64("price_snapshot").Optional().Immutable(),
		field.String("provider_evidence").Optional().MaxLen(128),
		field.String("outcome").Optional().MaxLen(32),
		field.Time("dispatch_before").Optional().Nillable().Immutable(),
		field.Int64("settled_amount").NonNegative().Default(0),
		field.Enum("status").Values("pending", "started", "settled", "released", "review").Default("pending"),
	}
}
func (OrganizationReservation) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("organization_id", "reservation_id").Unique().StorageKey("organization_reservations_by_id"),
		index.Fields("reservation_id").StorageKey("organization_reservations_by_reservation_id"),
		index.Fields("organization_id", "member_id", "status").StorageKey("organization_reservations_by_member"),
	}
}
func (OrganizationReservation) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip(entgql.SkipAll)}
}
func (OrganizationReservation) Policy() ent.Policy { return scopes.Policy{} }
