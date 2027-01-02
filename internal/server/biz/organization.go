// 职责: 管理组织与项目关联，按当前项目成员关系计算组织访问权限。
// 关联文件:
//   internal/ent/schema/organization.go
//   internal/ent/schema/organization_project.go
//   internal/server/biz/user.go
//   internal/server/api/organization.go
// 注意事项: 组织本身不授予项目权限。组织管理要求拥有所有关联的活跃项目或系统所有权。移除成员还需检查归档项目。

package biz

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organization"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/role"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

type OrganizationService struct {
	*AbstractService

	users *UserService
	keys  *APIKeyService
}

func NewOrganizationService(db *ent.Client, users *UserService) *OrganizationService {
	return &OrganizationService{AbstractService: &AbstractService{db: db}, users: users}
}

func NewOrganizationServiceWithKeys(db *ent.Client, users *UserService, keys *APIKeyService) *OrganizationService {
	s := NewOrganizationService(db, users)
	s.keys = keys
	return s
}

type OrganizationAccess struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	ProjectIDs []int  `json:"projectIDs"`
	Admin      bool   `json:"admin"`
	Archived   bool   `json:"archived"`
}

// Recheck the account and ownership on every request, including cached JWT sessions.
// Ent routes transactions to the primary even when a read replica is configured.
func organizationRead[T any](ctx context.Context, s *OrganizationService, reason string, read func(context.Context, *ent.Client) (T, error)) (T, error) {
	var out T
	err := s.RunInTransaction(ctx, func(tx context.Context) error {
		db := s.entFromContext(tx)
		var err error
		out, err = authz.RunAsHost(tx, db, reason, func(host context.Context) (T, error) { return read(host, db) })
		return err
	})
	return out, err
}

func (s *OrganizationService) actor(ctx context.Context) (*ent.User, error) {
	p, ok := authz.GetPrincipal(ctx)
	u, hasUser := contexts.GetUser(ctx)
	_, key := contexts.GetAPIKey(ctx)
	if !ok || !p.IsUser() || p.UserID == nil || !hasUser || key || *p.UserID != u.ID {
		return nil, xerrors.ForbiddenError("user session required")
	}
	current, err := organizationRead(ctx, s, "organization-session", func(host context.Context, db *ent.Client) (*ent.User, error) {
		return db.User.Query().Where(user.IDEQ(u.ID), user.StatusEQ(user.StatusActivated)).Select(user.FieldID, user.FieldIsOwner).WithProjectUsers().Only(host)
	})
	if ent.IsNotFound(err) {
		return nil, xerrors.ForbiddenError("inactive user")
	}
	if err != nil {
		return nil, err
	}
	if current.IsOwner != u.IsOwner {
		return nil, xerrors.ForbiddenError("user permissions changed")
	}
	// Do not treat a newly granted owner role as active before the user session sees it.
	if !current.IsOwner {
		owners := map[int]bool{}
		for _, m := range u.Edges.ProjectUsers {
			owners[m.ProjectID] = m.IsOwner
		}
		for _, m := range current.Edges.ProjectUsers {
			m.IsOwner = m.IsOwner && owners[m.ProjectID]
		}
	}
	return current, nil
}

func (s *OrganizationService) owner(ctx context.Context) (*ent.User, error) {
	u, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	if !u.IsOwner {
		return nil, xerrors.ForbiddenError("system owner required")
	}
	return u, nil
}

type OrganizationCreateOptions struct {
	ModelGrants      []string `json:"modelGrants"`
	MemberCountLimit int      `json:"memberCountLimit"`
}

func (s *OrganizationService) Create(ctx context.Context, name string, ids []int) (int, error) {
	return s.CreateWithOptions(ctx, name, ids, OrganizationCreateOptions{})
}

func (s *OrganizationService) CreateWithOptions(ctx context.Context, name string, ids []int, options OrganizationCreateOptions) (int, error) {
	policy, err := normalizePolicy(BillingPolicy{ModelGrants: options.ModelGrants, MemberCountLimit: options.MemberCountLimit})
	if err != nil {
		return 0, err
	}
	raw, err := mapBillingPolicy(policy)
	if err != nil {
		return 0, err
	}
	if _, err := s.owner(ctx); err != nil {
		return 0, err
	}
	name = strings.TrimSpace(name)
	if name == "" || utf8.RuneCountInString(name) > 100 || len(ids) == 0 || len(ids) > 100 {
		return 0, xerrors.ValidationError("expected a name and 1 to 100 distinct active projects")
	}
	var id int
	err = s.RunInTransaction(ctx, func(ctx context.Context) error {
		db := s.entFromContext(ctx)
		// Serialize link creation with project deletion before checking the active set.
		locked, err := authz.RunAsHost(ctx, db, "lock-organization-projects", func(host context.Context) ([]int, error) {
			return LockLiveProjects(host, db, ids, project.StatusEQ(project.StatusActive))
		})
		if err != nil {
			return err
		}
		if len(locked) != len(ids) {
			return xerrors.ValidationError("invalid or duplicate project")
		}
		if _, err := s.owner(ctx); err != nil {
			return err
		}
		id, err = authz.RunAsHost(ctx, db, "create-organization", func(host context.Context) (int, error) {
			org, err := db.Organization.Create().SetName(name).SetBillingPolicy(raw).Save(host)
			if err != nil {
				return 0, err
			}
			links := make([]*ent.OrganizationProjectCreate, 0, len(ids))
			for _, pid := range ids {
				links = append(links, db.OrganizationProject.Create().SetProjectID(pid).SetOrganizationID(org.ID))
			}
			if err := db.OrganizationProject.CreateBulk(links...).Exec(host); err != nil {
				return 0, err
			}
			if policy.MemberCountLimit > 0 {
				count, err := organizationMemberCount(host, db, org.ID, 0)
				if err != nil {
					return 0, err
				}
				if count > policy.MemberCountLimit {
					return 0, xerrors.ValidationError("member count exceeds limit")
				}
			}
			return org.ID, nil
		})
		return err
	})
	if ent.IsConstraintError(err) {
		return 0, xerrors.AlreadyExistsError("organization name or project association")
	}
	return id, err
}

func (s *OrganizationService) SetArchived(ctx context.Context, id int, archived bool) error {
	return s.RunInTransaction(ctx, func(ctx context.Context) error {
		if _, err := s.owner(ctx); err != nil {
			return err
		}
		db := s.entFromContext(ctx)
		_, err := authz.RunAsHost(ctx, db, "archive-organization", func(host context.Context) (*ent.Organization, error) {
			return db.Organization.UpdateOneID(id).SetArchived(archived).Save(host)
		})
		return err
	})
}

func (s *OrganizationService) List(ctx context.Context) ([]OrganizationAccess, error) {
	u, err := s.actor(ctx)
	if err != nil {
		return nil, err
	}
	return s.access(ctx, u, 0)
}

func (s *OrganizationService) access(ctx context.Context, u *ent.User, id int) ([]OrganizationAccess, error) {
	return organizationRead(ctx, s, "organization-memberships", func(host context.Context, db *ent.Client) ([]OrganizationAccess, error) {
		owned := make(map[int]bool)
		ids := make([]int, 0, len(u.Edges.ProjectUsers))
		for _, m := range u.Edges.ProjectUsers {
			owned[m.ProjectID] = m.IsOwner
			ids = append(ids, m.ProjectID)
		}
		q := db.OrganizationProject.Query()
		if id > 0 {
			q.Where(organizationproject.OrganizationIDEQ(id))
		}
		if !u.IsOwner {
			visible, err := db.OrganizationProject.Query().Where(organizationproject.ProjectIDIn(ids...)).Select(organizationproject.FieldOrganizationID).Ints(host)
			if err != nil {
				return nil, err
			}
			q.Where(organizationproject.OrganizationIDIn(visible...))
		}
		links, err := q.Order(ent.Asc(organizationproject.FieldProjectID)).All(host)
		if err != nil {
			return nil, err
		}
		groups := make(map[int][]int)
		var groupIDs, projectIDs []int
		for _, l := range links {
			if _, ok := groups[l.OrganizationID]; !ok {
				groupIDs = append(groupIDs, l.OrganizationID)
			}
			groups[l.OrganizationID] = append(groups[l.OrganizationID], l.ProjectID)
			projectIDs = append(projectIDs, l.ProjectID)
		}
		active, err := db.Project.Query().Where(project.IDIn(projectIDs...), project.StatusEQ(project.StatusActive)).IDs(host)
		if err != nil {
			return nil, err
		}
		live := make(map[int]bool, len(active))
		for _, pid := range active {
			live[pid] = true
		}
		query := db.Organization.Query()
		if !u.IsOwner {
			query.Where(organization.IDIn(groupIDs...))
		} else if id > 0 {
			query.Where(organization.IDEQ(id))
		}
		orgs, err := query.Order(ent.Asc(organization.FieldID)).All(host)
		if err != nil {
			return nil, err
		}
		out := make([]OrganizationAccess, 0, len(orgs))
		for _, org := range orgs {
			if org.Archived && !u.IsOwner {
				continue
			}
			a := OrganizationAccess{ID: org.ID, Name: org.Name, Archived: org.Archived, Admin: !org.Archived, ProjectIDs: []int{}}
			for _, pid := range groups[org.ID] {
				if !live[pid] {
					continue
				}
				owner, member := owned[pid]
				if !owner && !u.IsOwner {
					a.Admin = false
				}
				if u.IsOwner || member {
					a.ProjectIDs = append(a.ProjectIDs, pid)
				}
			}
			if u.IsOwner || len(a.ProjectIDs) > 0 {
				out = append(out, a)
			}
		}
		return out, nil
	})
}

func (s *OrganizationService) admin(ctx context.Context, id int) (OrganizationAccess, error) {
	u, err := s.actor(ctx)
	if err != nil {
		return OrganizationAccess{}, err
	}
	return s.adminFor(ctx, u, id)
}

func (s *OrganizationService) adminFor(ctx context.Context, u *ent.User, id int) (OrganizationAccess, error) {
	if id > 0 {
		groups, err := s.access(ctx, u, id)
		if err != nil {
			return OrganizationAccess{}, err
		}
		if len(groups) == 1 && groups[0].Admin {
			return groups[0], nil
		}
	}
	return OrganizationAccess{}, xerrors.NotFoundError("organization")
}

type OrganizationGrant struct {
	ProjectID int `json:"projectID"`
	RoleID    int `json:"roleID"`
}

// AddMemberships never changes an existing membership or grants ownership.
func (s *OrganizationService) AddMemberships(ctx context.Context, id, target int, grants []OrganizationGrant) error {
	if len(grants) == 0 || len(grants) > 100 {
		return xerrors.ValidationError("expected 1 to 100 project grants")
	}
	return s.RunInTransaction(ctx, func(ctx context.Context) error {
		a, memberships, err := s.memberProjects(ctx, id, target)
		if err != nil {
			return err
		}
		caller, _ := contexts.GetUser(ctx)
		db := s.entFromContext(ctx)
		if len(memberships) == 0 && !caller.IsOwner {
			return xerrors.NotFoundError("member")
		}
		if len(memberships) == 0 {
			exists, err := db.User.Query().Where(user.IDEQ(target), user.StatusEQ(user.StatusActivated), user.IsOwnerEQ(false)).Exist(ctx)
			if err != nil {
				return err
			}
			if !exists {
				return xerrors.NotFoundError("member")
			}
		}
		for _, g := range grants {
			if g.RoleID <= 0 || memberships[g.ProjectID] || !slices.Contains(a.ProjectIDs, g.ProjectID) {
				return xerrors.ValidationError("invalid project grant")
			}
			memberships[g.ProjectID] = true
			pc := contexts.WithProjectUser(ctx, g.ProjectID)
			valid, err := db.Role.Query().Where(role.IDEQ(g.RoleID), role.ProjectIDEQ(g.ProjectID), role.LevelEQ(role.LevelProject)).Exist(pc)
			if err != nil {
				return err
			}
			if !valid {
				return xerrors.ValidationError("invalid project role")
			}
			if _, err := s.users.AddUserToProject(pc, target, g.ProjectID, nil, nil, []int{g.RoleID}); err != nil {
				return xerrors.ValidationError("could not assign project membership").WithCause(err)
			}
		}
		return nil
	})
}

func (s *OrganizationService) RemoveMember(ctx context.Context, id, target int) error {
	return s.RunInTransaction(ctx, func(ctx context.Context) error {
		caller, err := s.actor(ctx)
		if err != nil {
			return err
		}
		if _, err := s.adminFor(ctx, caller, id); err != nil {
			return err
		}
		if target <= 0 || caller.ID == target {
			return xerrors.ValidationError("invalid member")
		}

		// Reporting excludes archived projects. Revocation must cover them too.
		db := s.entFromContext(ctx)
		memberships, err := authz.RunAsHost(ctx, db, "organization-removal-memberships", func(host context.Context) ([]*ent.UserProject, error) {
			ids, err := db.OrganizationProject.Query().Where(organizationproject.OrganizationIDEQ(id)).
				Select(organizationproject.FieldProjectID).Ints(host)
			if err != nil {
				return nil, err
			}
			return db.UserProject.Query().Where(userproject.UserIDEQ(target), userproject.ProjectIDIn(ids...)).
				Order(ent.Asc(userproject.FieldProjectID)).All(host)
		})
		if err != nil {
			return err
		}
		owned := make(map[int]bool, len(caller.Edges.ProjectUsers))
		for _, m := range caller.Edges.ProjectUsers {
			owned[m.ProjectID] = m.IsOwner
		}
		for _, m := range memberships {
			if !caller.IsOwner && !owned[m.ProjectID] {
				return xerrors.ForbiddenError("cannot remove all project memberships")
			}
			if m.IsOwner {
				return xerrors.ForbiddenError("project owners must be managed individually")
			}
		}
		for _, m := range memberships {
			if err := s.users.RemoveUserFromProject(contexts.WithProjectUser(ctx, m.ProjectID), target, m.ProjectID); err != nil {
				return fmt.Errorf("remove organization member: %w", err)
			}
		}
		return nil
	})
}

type OrganizationRoleChange struct {
	ProjectID int   `json:"projectID"`
	Add       []int `json:"add"`
	Remove    []int `json:"remove"`
}

func (s *OrganizationService) ChangeRoles(ctx context.Context, id, target int, changes []OrganizationRoleChange) error {
	if len(changes) == 0 || len(changes) > 100 {
		return xerrors.ValidationError("expected 1 to 100 project role changes")
	}
	return s.RunInTransaction(ctx, func(ctx context.Context) error {
		_, memberships, err := s.memberProjects(ctx, id, target)
		if err != nil {
			return err
		}
		for _, change := range changes {
			pid := change.ProjectID
			if !memberships[pid] || len(change.Add)+len(change.Remove) == 0 || len(change.Add)+len(change.Remove) > 100 {
				return xerrors.ValidationError("invalid project role change")
			}
			delete(memberships, pid)
			roles := slices.Concat(change.Add, change.Remove)
			slices.Sort(roles)
			if roles[0] <= 0 || len(slices.Compact(roles)) != len(roles) {
				return xerrors.ValidationError("invalid or duplicate role")
			}
			pc := contexts.WithProjectUser(ctx, pid)
			count, err := s.entFromContext(pc).Role.Query().Where(role.IDIn(roles...), role.ProjectIDEQ(pid), role.LevelEQ(role.LevelProject)).Count(pc)
			if err != nil {
				return err
			}
			if count != len(roles) {
				return xerrors.ValidationError("invalid project role")
			}
			if _, err := s.users.UpdateProjectUser(pc, target, pid, nil, nil, change.Add, change.Remove); err != nil {
				return xerrors.ValidationError("could not update project roles").WithCause(err)
			}
		}
		return nil
	})
}

func (s *OrganizationService) memberProjects(ctx context.Context, id, target int) (OrganizationAccess, map[int]bool, error) {
	a, err := s.admin(ctx, id)
	if err != nil {
		return a, nil, err
	}
	caller, _ := contexts.GetUser(ctx)
	if target <= 0 || caller.ID == target {
		return a, nil, xerrors.ValidationError("invalid member")
	}
	db := s.entFromContext(ctx)
	memberships := map[int]bool{}
	for _, pid := range a.ProjectIDs {
		pc := contexts.WithProjectUser(ctx, pid)
		m, err := db.UserProject.Query().Where(userproject.ProjectIDEQ(pid), userproject.UserIDEQ(target)).Only(pc)
		if ent.IsNotFound(err) {
			continue
		}
		if err != nil {
			return a, nil, err
		}
		if m.IsOwner {
			return a, nil, xerrors.ForbiddenError("project owners must be managed individually")
		}
		memberships[pid] = true
	}
	return a, memberships, nil
}
