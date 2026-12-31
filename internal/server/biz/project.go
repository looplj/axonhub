package biz

import (
	"context"
	"fmt"
	"strings"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"go.uber.org/fx"
	"go.uber.org/zap"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/predicate"
	"github.com/looplj/axonhub/internal/ent/privacy"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/role"
	"github.com/looplj/axonhub/internal/ent/userproject"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/scopes"
)

const negativeCacheTTL = 5 * time.Second

type ProjectServiceParams struct {
	fx.In

	CacheConfig xcache.Config
	Ent         *ent.Client
}

type ProjectService struct {
	*AbstractService

	ProjectCache        xcache.Cache[xcache.Entry[ent.Project]]
	permissionValidator *PermissionValidator
}

func NewProjectService(params ProjectServiceParams) *ProjectService {
	return &ProjectService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		ProjectCache:        xcache.NewFromConfig[xcache.Entry[ent.Project]](params.CacheConfig),
		permissionValidator: NewPermissionValidator(),
	}
}

// CreateProject creates a new project with owner role and assigns the creator as owner.
// It also creates three default project-level roles: admin, developer, and viewer.
func (s *ProjectService) CreateProject(ctx context.Context, input ent.CreateProjectInput) (*ent.Project, error) {
	currentUser, ok := contexts.GetUser(ctx)
	if !ok || currentUser == nil {
		return nil, fmt.Errorf("user not found in context")
	}

	client := s.entFromContext(ctx)

	// Check for duplicate project name
	exists, err := client.Project.Query().
		Where(project.NameEQ(input.Name)).
		Exist(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to check project name uniqueness: %w", err)
	}

	if exists {
		return nil, xerrors.DuplicateNameError("project", input.Name)
	}

	// Create the project
	createProject := client.Project.Create().
		SetName(input.Name)

	if input.Description != nil {
		createProject.SetDescription(*input.Description)
	}

	proj, err := createProject.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create project: %w", err)
	}

	// Create project-level role presets. System infrastructure remains system-scoped.
	// Project Admin role - full project management permissions.
	adminScopes := []string{
		string(scopes.ScopeReadUsers),
		string(scopes.ScopeWriteUsers),
		string(scopes.ScopeReadRoles),
		string(scopes.ScopeWriteRoles),
		string(scopes.ScopeReadAPIKeys),
		string(scopes.ScopeWriteAPIKeys),
		string(scopes.ScopeReadRequests),
		string(scopes.ScopeWriteRequests),
		string(scopes.ScopeReadPrompts),
		string(scopes.ScopeWritePrompts),
	}

	_, err = client.Role.Create().
		SetName("Admin").
		SetLevel(role.LevelProject).
		SetProjectID(proj.ID).
		SetScopes(adminScopes).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create admin role: %w", err)
	}

	// Developer role - use the project without gaining global Channel access.
	developerScopes := []string{
		string(scopes.ScopeReadAPIKeys),
		string(scopes.ScopeWriteAPIKeys),
		string(scopes.ScopeReadRequests),
		string(scopes.ScopeWriteRequests),
	}

	_, err = client.Role.Create().
		SetName("Developer").
		SetLevel(role.LevelProject).
		SetProjectID(proj.ID).
		SetScopes(developerScopes).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create developer role: %w", err)
	}

	// Viewer role - inspect project content without changing it.
	viewerScopes := []string{
		string(scopes.ScopeReadPrompts),
		string(scopes.ScopeReadRequests),
	}

	_, err = client.Role.Create().
		SetName("Viewer").
		SetLevel(role.LevelProject).
		SetProjectID(proj.ID).
		SetScopes(viewerScopes).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to create viewer role: %w", err)
	}

	// Assign the creator as project owner
	_, err = client.UserProject.Create().
		SetUserID(currentUser.ID).
		SetProjectID(proj.ID).
		SetIsOwner(true).
		SetScopes([]string{}).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to assign user to project: %w", err)
	}

	return proj, nil
}

// UpdateProject updates an existing project.
func (s *ProjectService) UpdateProject(ctx context.Context, id int, input ent.UpdateProjectInput) (*ent.Project, error) {
	if input.ClearUsers || len(input.AddUserIDs) > 0 || len(input.RemoveUserIDs) > 0 {
		return nil, privacy.Denyf("use project membership operations to change project members")
	}
	client := s.entFromContext(ctx)

	mut := client.Project.UpdateOneID(id)
	mut.SetNillableName(input.Name)
	mut.SetNillableDescription(input.Description)

	project, err := mut.Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update project: %w", err)
	}

	// Invalidate cache
	s.InvalidateProjectCache(ctx, id)

	return project, nil
}

func (s *ProjectService) GetProjectByID(ctx context.Context, id int) (*ent.Project, error) {
	cacheKey := buildProjectCacheKey(id)

	// Try to get from cache
	if entry, err := s.ProjectCache.Get(ctx, cacheKey); err == nil {
		if !entry.IsExpired() {
			if entry.IsEmpty {
				return nil, fmt.Errorf("failed to get project: %w (id: %d)", ErrProjectNotFound, id)
			}

			// Guard against stale cache entries from older versions
			// (e.g., cache stored bare ent.Project instead of xcache.Entry[ent.Project]).
			if entry.Value.ID != 0 {
				return &entry.Value, nil
			}
		}
	}

	client := s.entFromContext(ctx)
	if client == nil {
		return nil, fmt.Errorf("ent client not found in context")
	}

	proj, err := client.Project.Get(ctx, id)
	if err != nil {
		// Cache negative result to prevent cache penetration
		if ent.IsNotFound(err) {
			emptyEntry := xcache.NewEmptyEntry[ent.Project](negativeCacheTTL)
			_ = s.ProjectCache.Set(ctx, cacheKey, *emptyEntry)

			return nil, fmt.Errorf("failed to get project: %w (id: %d)", ErrProjectNotFound, id)
		}
		return nil, fmt.Errorf("failed to get project: %w", err)
	}

	// Cache positive result
	entry := xcache.NewEntry(*proj, 0) // Use default TTL

	err = s.ProjectCache.Set(ctx, cacheKey, *entry)
	if err != nil {
		log.Warn(ctx, "failed to cache project", zap.Error(err))
	}

	return proj, nil
}

// UpdateProjectProfiles updates the profiles of a project.
func (s *ProjectService) UpdateProjectProfiles(ctx context.Context, id int, profiles objects.ProjectProfiles) (*ent.Project, error) {
	// Validate profiles
	if err := ValidateProjectProfiles(profiles); err != nil {
		return nil, err
	}

	client := s.entFromContext(ctx)

	proj, err := client.Project.UpdateOneID(id).
		SetProfiles(&profiles).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update project profiles: %w", err)
	}

	// Invalidate cache
	s.InvalidateProjectCache(ctx, id)

	return proj, nil
}

// ValidateProjectProfiles validates that profile names are unique and the active profile exists.
func ValidateProjectProfiles(profiles objects.ProjectProfiles) error {
	// Validate that profile names are unique (case-insensitive)
	seen := make(map[string]bool)

	for _, profile := range profiles.Profiles {
		nameLower := strings.ToLower(strings.TrimSpace(profile.Name))
		if nameLower == "" {
			return fmt.Errorf("profile name cannot be empty")
		}

		if seen[nameLower] {
			return fmt.Errorf("duplicate profile name: %s", profile.Name)
		}

		seen[nameLower] = true

		if !profile.ChannelTagsMatchMode.IsValid() {
			return fmt.Errorf("profile '%s' channelTagsMatchMode is invalid", profile.Name)
		}
	}

	// Validate that active profile exists in the profiles list (if set)
	if profiles.ActiveProfile != "" {
		found := false

		for _, profile := range profiles.Profiles {
			if profile.Name == profiles.ActiveProfile {
				found = true

				break
			}
		}

		if !found {
			return fmt.Errorf("active profile '%s' does not exist in the profiles list", profiles.ActiveProfile)
		}
	}

	return nil
}

// UpdateProjectStatus updates the status of a project.
func (s *ProjectService) UpdateProjectStatus(ctx context.Context, id int, status project.Status) (*ent.Project, error) {
	client := s.entFromContext(ctx)

	proj, err := client.Project.UpdateOneID(id).
		SetStatus(status).
		Save(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to update project status: %w", err)
	}

	// Invalidate cache
	s.InvalidateProjectCache(ctx, id)

	return proj, nil
}

func buildProjectCacheKey(id int) string {
	return fmt.Sprintf("project:%d", id)
}

// InvalidateProjectCache evicts both cached projects and cached misses after a write.
func (s *ProjectService) InvalidateProjectCache(ctx context.Context, id int) {
	cacheKey := buildProjectCacheKey(id)
	_ = s.ProjectCache.Delete(ctx, cacheKey)
}

// LockLiveProjects runs inside the caller's transaction and holds the lock until
// commit. SQLite acquires its writer lock with an UPDATE that preserves metadata.
func LockLiveProjects(ctx context.Context, db *ent.Client, ids []int, filters ...predicate.Project) ([]int, error) {
	query := db.Project.Query().Where(project.IDIn(ids...), project.DeletedAtEQ(0)).Where(filters...)
	driver := db.Driver()
	if driver.Dialect() == dialect.SQLite {
		statement, args := sql.Dialect(dialect.SQLite).Update(project.Table).
			Set(project.FieldUpdatedAt, sql.Expr(project.FieldUpdatedAt)).
			Where(sql.And(sql.InInts(project.FieldID, ids...), sql.EQ(project.FieldDeletedAt, 0))).
			Query()
		if err := driver.Exec(ctx, statement, args, nil); err != nil {
			return nil, err
		}
	} else {
		query.Unique(false).Order(ent.Asc(project.FieldID)).Modify(func(selector *sql.Selector) {
			selector.ForUpdate()
		})
	}
	return query.IDs(ctx)
}

// DeleteProject soft deletes a project and handles all related data.
// This method performs the following operations:
// 1. Validates permissions
// 2. Deletes UserProject relationships
// 3. Deletes project-level roles
// 4. Deletes project API keys
// 5. Soft deletes the project
// 6. Invalidates project cache.
func (s *ProjectService) DeleteProject(ctx context.Context, id int) error {
	// Validate permissions before deleting
	if err := s.permissionValidator.CanDeleteProject(ctx, id); err != nil {
		return fmt.Errorf("permission denied: %w", err)
	}

	return s.RunInTransaction(ctx, func(ctx context.Context) error {
		client := s.entFromContext(ctx)

		// Serialize deletion with organization link creation before removing links.
		locked, err := authz.RunAsHost(ctx, client, "lock-project-delete", func(host context.Context) ([]int, error) {
			return LockLiveProjects(host, client, []int{id})
		})
		if err != nil {
			return err
		}
		if len(locked) == 0 {
			return xerrors.NotFoundError("project")
		}
		proj, err := client.Project.Get(ctx, id)
		if err != nil {
			return fmt.Errorf("failed to get project: %w", err)
		}

		// 1. Delete UserProject relationships
		_, err = client.UserProject.Delete().
			Where(userproject.ProjectIDEQ(id)).
			Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project users: %w", err)
		}

		// 2. Delete project-level roles
		_, err = client.Role.Delete().
			Where(role.ProjectIDEQ(proj.ID)).
			Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project roles: %w", err)
		}

		// 3. Delete project API keys
		_, err = client.APIKey.Delete().
			Where(apikey.ProjectIDEQ(proj.ID)).
			Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project API keys: %w", err)
		}

		// 4. Remove organization links before soft deleting the project.
		if _, err = authz.RunAsHost(ctx, client, "project-delete-organization-links", func(hostCtx context.Context) (int, error) {
			return client.OrganizationProject.Delete().Where(organizationproject.ProjectIDEQ(id)).Exec(hostCtx)
		}); err != nil {
			return fmt.Errorf("failed to delete organization links: %w", err)
		}

		// 5. Soft delete the project
		err = client.Project.DeleteOneID(id).Exec(ctx)
		if err != nil {
			return fmt.Errorf("failed to delete project: %w", err)
		}

		// 6. Invalidate project cache
		s.InvalidateProjectCache(ctx, id)

		return nil
	})
}
