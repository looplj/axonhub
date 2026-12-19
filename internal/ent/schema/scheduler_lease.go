// 职责: scheduler 全局选主的数据库租约表定义。
// 关联文件:
//
//	internal/server/scheduler/leader.go
//	internal/server/scheduler/leader_test.go
//
// 注意事项:
//
//	name 唯一；租约时间使用 Unix 毫秒；由 scheduler 在系统 bypass 上下文中读写。
package schema

import (
	"entgo.io/contrib/entgql"
	"entgo.io/ent"
	"entgo.io/ent/privacy"
	"entgo.io/ent/schema"
	"entgo.io/ent/schema/field"
	"entgo.io/ent/schema/index"
)

// SchedulerLease is the single-row coordination record used by the scheduler
// leader election. owner identifies the current leader process, epoch is
// incremented on every leadership acquisition, and lease_until is a Unix
// millisecond deadline after which another instance may take over.
//
// The table is intentionally not exposed through GraphQL. All reads and
// writes go through internal/server/scheduler with a system-bypass context.
type SchedulerLease struct{ ent.Schema }

func (SchedulerLease) Fields() []ent.Field {
	return []ent.Field{
		field.String("name").Immutable().NotEmpty().MaxLen(64),
		field.String("owner").Default("").MaxLen(191),
		field.Int64("epoch").Default(0),
		field.Int64("lease_until").Default(0),
	}
}

func (SchedulerLease) Indexes() []ent.Index {
	return []ent.Index{
		index.Fields("name").StorageKey("scheduler_leases_by_name").Unique(),
	}
}

func (SchedulerLease) Annotations() []schema.Annotation {
	return []schema.Annotation{entgql.Skip(entgql.SkipAll)}
}

func (SchedulerLease) Policy() ent.Policy {
	return privacy.Policy{
		Query:    privacy.QueryPolicy{privacy.AlwaysDenyRule()},
		Mutation: privacy.MutationPolicy{privacy.AlwaysDenyRule()},
	}
}
