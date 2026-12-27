package biz

import (
	"context"
	"encoding/base64"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/role"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/ent/userproject"
)

func setupInvitationService(t *testing.T) (*InvitationService, *ent.Client, context.Context) {
	t.Helper()

	client := enttest.NewEntClient(t, "sqlite3", "file:invitation?mode=memory&cache=shared&_fk=1")
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	service := &InvitationService{
		AbstractService:     &AbstractService{db: client},
		permissionValidator: NewPermissionValidator(),
	}

	return service, client, ctx
}

func createInvitationRole(t *testing.T, client *ent.Client, ctx context.Context, projectID int) *ent.Role {
	t.Helper()

	projectRole, err := client.Role.Create().
		SetName("Developer").
		SetLevel(role.LevelProject).
		SetProjectID(projectID).
		SetScopes([]string{"write_requests"}).
		Save(ctx)
	require.NoError(t, err)
	return projectRole
}

func TestInvitationService_SingleUseInvitation(t *testing.T) {
	service, client, ctx := setupInvitationService(t)
	defer client.Close()

	owner, err := client.User.Create().SetEmail("owner@example.com").SetPassword("password").SetIsOwner(true).Save(ctx)
	require.NoError(t, err)
	project, err := client.Project.Create().SetName("single-use-project").Save(ctx)
	require.NoError(t, err)
	projectRole := createInvitationRole(t, client, ctx, project.ID)

	created, err := service.CreateInvitation(contexts.WithUser(ctx, owner), project.ID, projectRole.ID, nil, 1)
	require.NoError(t, err)

	registered, err := service.RegisterInvitation(ctx, created.Token, "first@example.com", "password", "First", "Member")
	require.NoError(t, err)
	require.Equal(t, "first@example.com", registered.Email)

	_, err = service.RegisterInvitation(ctx, created.Token, "second@example.com", "password", "Second", "Member")
	require.Error(t, err)

	exists, err := client.UserProject.Query().Where(
		userproject.UserIDEQ(registered.ID),
		userproject.ProjectIDEQ(project.ID),
	).Exist(ctx)
	require.NoError(t, err)
	require.True(t, exists)
	hasRole, err := registered.QueryRoles().Where(role.IDEQ(projectRole.ID)).Exist(ctx)
	require.NoError(t, err)
	require.True(t, hasRole)

	userInfo := ConvertUserToUserInfo(ctx, registered)
	require.Len(t, userInfo.Projects, 1)
	require.Contains(t, userInfo.Projects[0].EffectiveScopes, "write_requests")
}

func TestInvitationService_UnlimitedInvitation(t *testing.T) {
	service, client, ctx := setupInvitationService(t)
	defer client.Close()

	owner, err := client.User.Create().SetEmail("owner@example.com").SetPassword("password").SetIsOwner(true).Save(ctx)
	require.NoError(t, err)
	project, err := client.Project.Create().SetName("unlimited-project").Save(ctx)
	require.NoError(t, err)
	projectRole := createInvitationRole(t, client, ctx, project.ID)
	neverExpires := 0
	created, err := service.CreateInvitation(contexts.WithUser(ctx, owner), project.ID, projectRole.ID, &neverExpires, 0)
	require.NoError(t, err)

	first, err := service.RegisterInvitation(ctx, created.Token, "first@example.com", "password", "First", "Member")
	require.NoError(t, err)
	second, err := service.RegisterInvitation(ctx, created.Token, "second@example.com", "password", "Second", "Member")
	require.NoError(t, err)

	info, err := service.GetInvitation(ctx, created.Token)
	require.NoError(t, err)
	require.Equal(t, 0, info.MaxUses)
	require.Equal(t, 2, info.UsedCount)
	require.NotEqual(t, first.ID, second.ID)
}

func TestInvitationService_RejectsUnmigratedLegacyInvitation(t *testing.T) {
	service, client, ctx := setupInvitationService(t)
	defer client.Close()

	project, err := client.Project.Create().SetName("legacy-project").Save(ctx)
	require.NoError(t, err)
	token := "legacy-token"
	_, err = client.Invitation.Create().
		SetTokenHash(hashInvitationToken(token)).
		SetProjectID(project.ID).
		Save(ctx)
	require.NoError(t, err)

	_, err = service.RegisterInvitation(ctx, token, "legacy@example.com", "password", "Legacy", "Member")
	require.ErrorContains(t, err, "invitation role is required")
}

func TestInvitationService_RejectsRoleTheInviterCannotGrant(t *testing.T) {
	service, client, ctx := setupInvitationService(t)
	defer client.Close()

	project, err := client.Project.Create().SetName("restricted-project").Save(ctx)
	require.NoError(t, err)
	projectRole := createInvitationRole(t, client, ctx, project.ID)
	inviter, err := client.User.Create().SetEmail("inviter@example.com").SetPassword("password").Save(ctx)
	require.NoError(t, err)
	_, err = client.UserProject.Create().SetUserID(inviter.ID).SetProjectID(project.ID).SetScopes([]string{"write_users"}).Save(ctx)
	require.NoError(t, err)
	inviter, err = client.User.Query().Where(user.IDEQ(inviter.ID)).WithProjectUsers().WithRoles().Only(ctx)
	require.NoError(t, err)

	_, err = service.CreateInvitation(contexts.WithUser(ctx, inviter), project.ID, projectRole.ID, nil, 1)
	require.ErrorContains(t, err, "permission denied")
}

func TestInvitationService_RejectsDeletedInvitationRole(t *testing.T) {
	service, client, ctx := setupInvitationService(t)
	defer client.Close()

	owner, err := client.User.Create().SetEmail("owner@example.com").SetPassword("password").SetIsOwner(true).Save(ctx)
	require.NoError(t, err)
	project, err := client.Project.Create().SetName("deleted-role-project").Save(ctx)
	require.NoError(t, err)
	projectRole := createInvitationRole(t, client, ctx, project.ID)
	created, err := service.CreateInvitation(contexts.WithUser(ctx, owner), project.ID, projectRole.ID, nil, 1)
	require.NoError(t, err)
	require.NoError(t, client.Role.DeleteOneID(projectRole.ID).Exec(ctx))

	_, err = service.RegisterInvitation(ctx, created.Token, "member@example.com", "password", "Member", "User")
	require.ErrorContains(t, err, "invitation role is no longer available")
}

func TestInvitationService_ExpiringInvitationRoundTrip(t *testing.T) {
	service, client, setup := setupInvitationService(t)
	defer client.Close()
	project := client.Project.Create().SetName("expiring").SaveX(setup)
	role := createInvitationRole(t, client, setup, project.ID)
	owner := client.User.Create().SetEmail("owner@example.com").SetPassword("password").SetIsOwner(true).SaveX(setup)
	ctx := ent.NewContext(context.Background(), client)
	manager := contexts.WithUser(authz.NewUserContext(ctx, owner.ID), owner)
	hour := 1
	created, err := service.CreateInvitation(manager, project.ID, role.ID, &hour, 1)
	require.NoError(t, err)
	info, err := service.GetInvitation(ctx, created.Token)
	require.NoError(t, err)
	require.NotNil(t, info.ExpiresAt)
	require.True(t, info.ExpiresAt.Equal(*created.Info.ExpiresAt))
	require.Equal(t, time.UTC, created.Info.ExpiresAt.Location())
	_, err = service.RegisterInvitation(ctx, created.Token, "new@example.com", "password", "New", "Member")
	require.NoError(t, err)

	// Older installations stored local wall time. This link is still valid for an hour.
	legacyExpiry := time.Now().In(time.FixedZone("EST", -5*60*60)).Add(time.Hour)
	client.Invitation.Create().SetProjectID(project.ID).SetRoleID(role.ID).
		SetTokenHash(hashInvitationToken("legacy")).SetExpiresAt(legacyExpiry).SaveX(setup)
	_, err = service.RegisterInvitation(ctx, "legacy", "legacy@example.com", "password", "Legacy", "Member")
	require.NoError(t, err)
}

func TestInvitationService_ExpiredInvitation(t *testing.T) {
	service, client, ctx := setupInvitationService(t)
	defer client.Close()

	owner, err := client.User.Create().SetEmail("owner@example.com").SetPassword("password").SetIsOwner(true).Save(ctx)
	require.NoError(t, err)
	project, err := client.Project.Create().SetName("expired-project").Save(ctx)
	require.NoError(t, err)
	projectRole := createInvitationRole(t, client, ctx, project.ID)
	oneHour := 1
	created, err := service.CreateInvitation(contexts.WithUser(ctx, owner), project.ID, projectRole.ID, &oneHour, 1)
	require.NoError(t, err)

	invitation, err := client.Invitation.Query().Only(ctx)
	require.NoError(t, err)
	require.NoError(t, client.Invitation.UpdateOneID(invitation.ID).SetExpiresAt(time.Now().UTC().Add(-time.Hour)).Exec(ctx))

	_, err = service.GetInvitation(ctx, created.Token)
	require.Error(t, err)
	_, err = service.RegisterInvitation(ctx, created.Token, "member@example.com", "password", "Member", "User")
	require.Error(t, err)
}

func TestGenerateInvitationToken(t *testing.T) {
	token, err := generateInvitationToken()
	require.NoError(t, err)
	require.Len(t, token, 8)

	bytes, err := base64.RawURLEncoding.DecodeString(token)
	require.NoError(t, err)
	require.Len(t, bytes, 6)
}

func TestInvitationService_LimitedInvitation(t *testing.T) {
	// WAL lets a reader retain its snapshot while the winning connection commits.
	dsn := "file:" + filepath.Join(t.TempDir(), "claims.db") + "?_fk=1&_pragma=journal_mode(WAL)&_pragma=busy_timeout(5000)"
	client := enttest.NewEntClient(t, "sqlite3", dsn)
	service := NewInvitationService(InvitationServiceParams{Ent: client})
	setup := authz.WithTestBypass(ent.NewContext(t.Context(), client))
	defer client.Close()

	project := client.Project.Create().SetName("team").SaveX(setup)
	projectRole := createInvitationRole(t, client, setup, project.ID)
	member := client.User.Create().SetEmail("manager@example.com").SetPassword("password").SaveX(setup)
	client.UserProject.Create().SetUserID(member.ID).SetProjectID(project.ID).SetScopes([]string{"write_users", "write_requests"}).SaveX(setup)
	member = client.User.Query().Where(user.IDEQ(member.ID)).WithProjectUsers().WithRoles().OnlyX(setup)
	ctx := ent.NewContext(context.Background(), client)
	manager := contexts.WithUser(authz.NewUserContext(ctx, member.ID), member)

	_, err := service.CreateInvitation(manager, project.ID, projectRole.ID, nil, -1)
	require.Error(t, err)
	neverExpires := 0
	created, err := service.CreateInvitation(manager, project.ID, projectRole.ID, &neverExpires, 2)
	require.NoError(t, err)
	require.Equal(t, 2, created.Info.RemainingUses)

	first, err := service.RegisterInvitation(ctx, created.Token, "first@example.com", "password", "First", "Member")
	require.NoError(t, err)
	require.False(t, first.IsOwner)
	require.Len(t, first.Edges.ProjectUsers, 1)
	require.Equal(t, project.ID, first.Edges.ProjectUsers[0].ProjectID)
	require.False(t, first.Edges.ProjectUsers[0].IsOwner)
	require.Len(t, first.Edges.Roles, 1)
	require.Equal(t, projectRole.ID, first.Edges.Roles[0].ID)

	_, err = service.RegisterInvitation(ctx, created.Token, first.Email, "password", "First", "Member")
	require.ErrorContains(t, err, "already exists")
	info, err := service.GetInvitation(ctx, created.Token)
	require.NoError(t, err)
	require.Equal(t, 1, info.RemainingUses)

	secondClient, err := ent.Open("sqlite3", dsn)
	require.NoError(t, err)
	defer secondClient.Close()
	secondService := &InvitationService{AbstractService: &AbstractService{db: secondClient}, permissionValidator: NewPermissionValidator()}
	start := make(chan struct{})
	var wg sync.WaitGroup
	var results [2]error
	for i, email := range []string{"second@example.com", "third@example.com"} {
		i, email := i, email
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if recovered := recover(); recovered != nil {
					t.Errorf("claim panic: %v", recovered)
				}
			}()
			<-start
			registerService, registerCtx := service, ctx
			if i == 1 {
				registerService = secondService
				registerCtx = authz.WithTestBypass(ent.NewContext(context.Background(), secondClient))
			}
			_, results[i] = registerService.RegisterInvitation(registerCtx, created.Token, email, "password", "Team", "Member")
		}()
	}
	close(start)
	// Both registrations use independent database connections and begin together.
	// The conditional update must allow exactly one caller to claim the last use.
	wg.Wait()
	if results[0] != nil {
		results[0], results[1] = results[1], results[0]
	}
	require.NoError(t, results[0])
	// SQLite can report a transient writer lock for the losing connection. In
	// either case, only one caller may claim the final use.
	require.Error(t, results[1])
	_, err = service.GetInvitation(ctx, created.Token)
	require.ErrorContains(t, err, "no longer valid")
	require.Equal(t, 2, client.Invitation.Query().OnlyX(setup).UsedCount)
}

func TestInvitationClaimRechecksValidity(t *testing.T) {
	for _, limit := range []int{0, 2} {
		for _, revoke := range []bool{false, true} {
			t.Run(fmt.Sprintf("limit=%d/revoke=%t", limit, revoke), func(t *testing.T) {
				s, db, ctx := setupInvitationService(t)
				defer db.Close()
				project := db.Project.Create().SetName("team").SaveX(ctx)
				role := createInvitationRole(t, db, ctx, project.ID)
				row := db.Invitation.Create().SetProjectID(project.ID).SetRoleID(role.ID).SetMaxUses(limit).SetTokenHash(hashInvitationToken(t.Name())).SaveX(ctx)
				// Inject the change after lookup, immediately before the conditional write.
				injected := false
				db.Invitation.Use(func(next ent.Mutator) ent.Mutator {
					return ent.MutateFunc(func(ctx context.Context, m ent.Mutation) (ent.Value, error) {
						if !injected && m.Op() == ent.OpUpdate {
							injected = true
							update := m.(*ent.InvitationMutation).Client().Invitation.UpdateOneID(row.ID)
							if revoke {
								update.SetDeletedAt(1)
							} else {
								update.SetExpiresAt(time.Now().UTC().Add(-time.Hour))
							}
							if err := update.Exec(ctx); err != nil {
								return nil, err
							}
						}
						return next.Mutate(ctx, m)
					})
				})
				_, err := s.RegisterInvitation(ctx, t.Name(), "claim@example.com", "password", "New", "Member")
				require.True(t, injected)
				require.ErrorContains(t, err, "no longer valid")
				require.Zero(t, db.Invitation.GetX(ctx, row.ID).UsedCount)
				require.Zero(t, db.UserProject.Query().CountX(ctx))
			})
		}
	}
}
