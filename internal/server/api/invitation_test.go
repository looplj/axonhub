// 职责: 验证项目邀请撤销的权限边界和注册行为。
// 关联文件:
//   internal/server/api/invitation.go
//   internal/server/biz/invitation.go
//   internal/server/routes.go

package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/role"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestRevokeProjectInvitation(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:revoke-invite?mode=memory&_fk=1")
	defer db.Close()
	ctx := ent.NewContext(context.Background(), db)
	setup := authz.WithTestBypass(ctx)
	project := db.Project.Create().SetName("team").SaveX(setup)
	other := db.Project.Create().SetName("other").SaveX(setup)
	developer := db.Role.Create().SetName("Developer").SetLevel(role.LevelProject).SetProjectID(project.ID).SetScopes([]string{"write_requests"}).SaveX(setup)
	manager := db.User.Create().SetEmail("manager@example.com").SetPassword("password").SaveX(setup)
	db.UserProject.Create().SetUserID(manager.ID).SetProjectID(project.ID).SetScopes([]string{"write_users", "write_requests"}).SaveX(setup)
	manager = db.User.Query().Where(user.IDEQ(manager.ID)).WithProjectUsers().WithRoles().OnlyX(setup)
	managerCtx := contexts.WithUser(authz.NewUserContext(ctx, manager.ID), manager)
	service := biz.NewInvitationService(biz.InvitationServiceParams{Ent: db})
	handler := InvitationHandlers{InvitationService: service}
	neverExpires := 0
	created, err := service.CreateInvitation(managerCtx, project.ID, developer.ID, &neverExpires, 0)
	require.NoError(t, err)
	member, err := service.RegisterInvitation(ctx, created.Token, "member@example.com", "password", "Team", "Member")
	require.NoError(t, err)
	memberCtx := contexts.WithUser(authz.NewUserContext(ctx, member.ID), member)

	router := gin.New()
	router.POST("/admin/invitations/revoke", handler.Revoke)
	revoke := func(ctx context.Context, body string) int {
		recorder := httptest.NewRecorder()
		req := httptest.NewRequestWithContext(ctx, http.MethodPost, "/admin/invitations/revoke", strings.NewReader(body))
		router.ServeHTTP(recorder, req)
		require.NotContains(t, recorder.Body.String(), created.Token)
		return recorder.Code
	}
	body := `{"token":"` + created.Token + `"}`
	require.Equal(t, http.StatusBadRequest, revoke(managerCtx, body))
	require.Equal(t, http.StatusForbidden, revoke(contexts.WithProjectID(memberCtx, project.ID), body))
	require.Equal(t, http.StatusForbidden, revoke(contexts.WithProjectID(managerCtx, other.ID), body))

	owner := db.User.Create().SetEmail("owner@example.com").SetPassword("password").SetIsOwner(true).SaveX(setup)
	ownerCtx := contexts.WithUser(authz.NewUserContext(ctx, owner.ID), owner)
	require.Equal(t, http.StatusNoContent, revoke(contexts.WithProjectID(ownerCtx, other.ID), body))
	selected := contexts.WithProjectID(managerCtx, project.ID)
	require.Equal(t, http.StatusBadRequest, revoke(selected, "{}"))
	require.Equal(t, http.StatusNoContent, revoke(selected, `{"token":"unknown"}`))
	_, err = service.GetInvitation(ctx, created.Token)
	require.NoError(t, err)

	require.Equal(t, http.StatusNoContent, revoke(selected, body))
	require.Equal(t, http.StatusNoContent, revoke(selected, body))
	_, err = service.GetInvitation(ctx, created.Token)
	require.Error(t, err)
	_, err = service.RegisterInvitation(ctx, created.Token, "later@example.com", "password", "Later", "Member")
	require.Error(t, err)
	require.Equal(t, 1, member.QueryProjectUsers().CountX(setup))
}
