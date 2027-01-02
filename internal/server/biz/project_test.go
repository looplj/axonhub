package biz

import (
	"context"
	"testing"
	"time"

	"github.com/alicebob/miniredis/v2"
	"github.com/google/uuid"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/pkg/xredis"
)

func setupTestProjectService(t *testing.T, cacheConfig xcache.Config) (*ProjectService, *ent.Client) {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=1")

	projectService := &ProjectService{
		ProjectCache: xcache.NewFromConfig[xcache.Entry[ent.Project]](cacheConfig),
	}

	return projectService, client
}

func TestProjectService_DeleteProjectRemovesOrganizationLink(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:delete-project-org-link?mode=memory&_fk=1")
	defer client.Close()
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	owner := client.User.Create().SetEmail("owner@example.com").SetPassword("password").SetIsOwner(true).SaveX(ctx)
	project := client.Project.Create().SetName("delete-me").SaveX(ctx)
	organization := client.Organization.Create().SetName("delete-me-org").SaveX(ctx)
	client.OrganizationProject.Create().SetOrganizationID(organization.ID).SetProjectID(project.ID).SaveX(ctx)

	service := NewProjectService(ProjectServiceParams{Ent: client})
	ownerCtx := contexts.WithUser(authz.NewUserContext(ent.NewContext(context.Background(), client), owner.ID), owner)
	require.NoError(t, service.DeleteProject(ownerCtx, project.ID))
	require.False(t, client.OrganizationProject.Query().Where(organizationproject.ProjectIDEQ(project.ID)).ExistX(ctx))
}

func TestProjectService_GetProjectByID(t *testing.T) {
	// Test with noop cache (no cache configured)
	cacheConfig := xcache.Config{} // Empty config = noop cache

	projectService, client := setupTestProjectService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Create a test project
	projectName := uuid.NewString()
	testProject, err := client.Project.Create().
		SetName(projectName).
		SetDescription(projectName).
		SetStatus(project.StatusActive).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// Test successful project retrieval
	retrievedProject, err := projectService.GetProjectByID(ctx, testProject.ID)
	require.NoError(t, err)
	require.NotNil(t, retrievedProject)
	require.Equal(t, testProject.ID, retrievedProject.ID)
	require.Equal(t, testProject.Name, retrievedProject.Name)
	require.Equal(t, testProject.Status, retrievedProject.Status)

	// Test cache behavior - second call should still work (even with noop cache)
	retrievedProject2, err := projectService.GetProjectByID(ctx, testProject.ID)
	require.NoError(t, err)
	require.Equal(t, testProject.ID, retrievedProject2.ID)

	// Test invalid project ID
	_, err = projectService.GetProjectByID(ctx, 99999)
	require.Error(t, err)
	require.Contains(t, err.Error(), "failed to get project")
}

func TestProjectService_GetProjectByID_WithDifferentCaches(t *testing.T) {
	testCases := []struct {
		name        string
		cacheConfig xcache.Config
	}{
		{
			name:        "Memory Cache",
			cacheConfig: xcache.Config{Mode: xcache.ModeMemory},
		},
		{
			name: "Redis Cache",
			cacheConfig: xcache.Config{
				Mode: xcache.ModeRedis,
				Redis: xredis.Config{
					Addr: miniredis.RunT(t).Addr(),
				},
			},
		},
		{
			name: "Two-Level Cache",
			cacheConfig: xcache.Config{
				Mode: xcache.ModeTwoLevel,
				Redis: xredis.Config{
					Addr: miniredis.RunT(t).Addr(),
				},
			},
		},
		{
			name:        "Noop Cache",
			cacheConfig: xcache.Config{},
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			projectService, client := setupTestProjectService(t, tc.cacheConfig)
			defer client.Close()

			ctx := context.Background()
			ctx = ent.NewContext(ctx, client)
			ctx = authz.WithTestBypass(ctx)

			// Create test project
			projectName := uuid.NewString()
			testProject, err := client.Project.Create().
				SetName(projectName).
				SetDescription(projectName).
				SetStatus(project.StatusActive).
				SetCreatedAt(time.Now()).
				SetUpdatedAt(time.Now()).
				Save(ctx)
			require.NoError(t, err)

			// First retrieval - should hit database
			retrievedProject1, err := projectService.GetProjectByID(ctx, testProject.ID)
			require.NoError(t, err)
			require.Equal(t, testProject.ID, retrievedProject1.ID)
			require.Equal(t, testProject.Name, retrievedProject1.Name)

			// Second retrieval - should hit cache (if cache is enabled)
			retrievedProject2, err := projectService.GetProjectByID(ctx, testProject.ID)
			require.NoError(t, err)
			require.Equal(t, testProject.ID, retrievedProject2.ID)
			require.Equal(t, testProject.Name, retrievedProject2.Name)

			// Update project to invalidate cache
			newName := "Updated " + projectName
			_, err = projectService.UpdateProject(ctx, testProject.ID, ent.UpdateProjectInput{
				Name: &newName,
			})
			require.NoError(t, err)

			// Third retrieval - should hit database again after cache invalidation
			retrievedProject3, err := projectService.GetProjectByID(ctx, testProject.ID)
			require.NoError(t, err)
			require.Equal(t, testProject.ID, retrievedProject3.ID)
			require.Equal(t, newName, retrievedProject3.Name)
		})
	}
}

func TestProjectService_UpdateProjectStatus_CacheInvalidation(t *testing.T) {
	// Test with memory cache
	cacheConfig := xcache.Config{Mode: xcache.ModeMemory}

	projectService, client := setupTestProjectService(t, cacheConfig)
	defer client.Close()

	ctx := context.Background()
	ctx = ent.NewContext(ctx, client)
	ctx = authz.WithTestBypass(ctx)

	// Create test project
	projectName := uuid.NewString()
	testProject, err := client.Project.Create().
		SetName(projectName).
		SetDescription(projectName).
		SetStatus(project.StatusActive).
		SetCreatedAt(time.Now()).
		SetUpdatedAt(time.Now()).
		Save(ctx)
	require.NoError(t, err)

	// First retrieval - populate cache
	retrievedProject1, err := projectService.GetProjectByID(ctx, testProject.ID)
	require.NoError(t, err)
	require.Equal(t, project.StatusActive, retrievedProject1.Status)

	// Update project status
	_, err = projectService.UpdateProjectStatus(ctx, testProject.ID, project.StatusArchived)
	require.NoError(t, err)

	// Second retrieval - should get updated status from database (cache invalidated)
	retrievedProject2, err := projectService.GetProjectByID(ctx, testProject.ID)
	require.NoError(t, err)
	require.Equal(t, project.StatusArchived, retrievedProject2.Status)
}

func TestBuildProjectCacheKey(t *testing.T) {
	testCases := []struct {
		name     string
		id       int
		expected string
	}{
		{
			name:     "ID 1",
			id:       1,
			expected: "project:1",
		},
		{
			name:     "ID 123",
			id:       123,
			expected: "project:123",
		},
		{
			name:     "ID 999999",
			id:       999999,
			expected: "project:999999",
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			result := buildProjectCacheKey(tc.id)
			require.Equal(t, tc.expected, result)
		})
	}
}

func TestValidateProjectProfiles(t *testing.T) {
	testCases := []struct {
		name        string
		profiles    objects.ProjectProfiles
		expectError bool
		errorMsg    string
	}{
		{
			name: "valid profiles",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "Profile1", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny},
					{Name: "Profile2", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAll},
					{Name: "Profile3", ChannelTagsMatchMode: objects.ChannelTagsMatchModeNone},
				},
				ActiveProfile: "Profile1",
			},
			expectError: false,
		},
		{
			name: "valid profiles without active profile",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "Profile1", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny},
				},
			},
			expectError: false,
		},
		{
			name: "empty profile name",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny},
				},
			},
			expectError: true,
			errorMsg:    "profile name cannot be empty",
		},
		{
			name: "empty profile name with spaces",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "   ", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny},
				},
			},
			expectError: true,
			errorMsg:    "profile name cannot be empty",
		},
		{
			name: "duplicate profile names",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "Profile1", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny},
					{Name: "Profile1", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAll},
				},
			},
			expectError: true,
			errorMsg:    "duplicate profile name: Profile1",
		},
		{
			name: "duplicate profile names case insensitive",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "Profile1", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny},
					{Name: "PROFILE1", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAll},
				},
			},
			expectError: true,
			errorMsg:    "duplicate profile name: PROFILE1",
		},
		{
			name: "invalid channelTagsMatchMode",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "Profile1", ChannelTagsMatchMode: "invalid"},
				},
			},
			expectError: true,
			errorMsg:    "profile 'Profile1' channelTagsMatchMode is invalid",
		},
		{
			name: "active profile not found",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "Profile1", ChannelTagsMatchMode: objects.ChannelTagsMatchModeAny},
				},
				ActiveProfile: "NonExistent",
			},
			expectError: true,
			errorMsg:    "active profile 'NonExistent' does not exist in the profiles list",
		},
		{
			name: "empty channelTagsMatchMode is valid",
			profiles: objects.ProjectProfiles{
				Profiles: []objects.ProjectProfile{
					{Name: "Profile1", ChannelTagsMatchMode: ""},
				},
			},
			expectError: false,
		},
	}

	for _, tc := range testCases {
		t.Run(tc.name, func(t *testing.T) {
			err := ValidateProjectProfiles(tc.profiles)
			if tc.expectError {
				require.Error(t, err)
				require.Contains(t, err.Error(), tc.errorMsg)
			} else {
				require.NoError(t, err)
			}
		})
	}
}
