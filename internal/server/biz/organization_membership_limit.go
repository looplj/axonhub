// 职责: 在项目成员写入时串行检查组织的独立成员数量上限。
// 关联文件:
//   internal/server/biz/organization_billing.go
//   internal/server/biz/user.go
//   internal/server/biz/invitation.go
// 注意事项: 归档项目的成员也计入上限，避免恢复项目绕过限制。调用方必须位于写事务内。

package biz

import (
	"context"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

func organizationMemberCount(ctx context.Context, db *ent.Client, orgID, includeUser int) (int, error) {
	projects, err := db.OrganizationProject.Query().Where(organizationproject.OrganizationIDEQ(orgID)).
		Select(organizationproject.FieldProjectID).Ints(ctx)
	if err != nil {
		return 0, err
	}
	users, err := db.UserProject.Query().Where(userproject.ProjectIDIn(projects...)).
		Select(userproject.FieldUserID).Ints(ctx)
	if err != nil {
		return 0, err
	}
	unique := make(map[int]struct{}, len(users)+1)
	for _, id := range users {
		unique[id] = struct{}{}
	}
	if includeUser > 0 {
		unique[includeUser] = struct{}{}
	}
	return len(unique), nil
}

func checkOrganizationMembershipLimit(ctx context.Context, db *ent.Client, projectID, userID int) error {
	_, err := authz.RunAsHost(ctx, db, "organization-membership-limit", func(host context.Context) (struct{}, error) {
		link, err := db.OrganizationProject.Query().Where(organizationproject.ProjectIDEQ(projectID)).Only(host)
		if ent.IsNotFound(err) {
			// Link creation locks the project before attaching it to an organization.
			// Hold that lock until the membership is committed if it is still unlinked.
			locked, err := LockLiveProjects(host, db, []int{projectID})
			if err != nil {
				return struct{}{}, err
			}
			if len(locked) != 1 {
				return struct{}{}, xerrors.NotFoundError("project")
			}
			linked, err := db.OrganizationProject.Query().Where(organizationproject.ProjectIDEQ(projectID)).Exist(host)
			if err != nil {
				return struct{}{}, err
			}
			if linked {
				// Retry with the organization lock first to preserve lock ordering.
				return struct{}{}, xerrors.ValidationError("project organization changed; retry membership")
			}
			return struct{}{}, nil
		}
		if err != nil {
			return struct{}{}, err
		}
		// Use the same row lock as billing policy changes and reservations.
		org, err := db.Organization.UpdateOneID(link.OrganizationID).AddHeldBalance(0).Save(host)
		if err != nil {
			return struct{}{}, err
		}
		var policy BillingPolicy
		if err := decodeBillingPolicy(org.BillingPolicy, &policy); err != nil {
			return struct{}{}, err
		}
		if policy.MemberCountLimit <= 0 {
			return struct{}{}, nil
		}
		count, err := organizationMemberCount(host, db, org.ID, userID)
		if err != nil {
			return struct{}{}, err
		}
		if count > policy.MemberCountLimit {
			return struct{}{}, xerrors.ValidationError("organization member limit exceeded")
		}
		return struct{}{}, nil
	})
	return err
}
