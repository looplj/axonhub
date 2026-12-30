// 职责: 使用真实 JWT 中间件验证组织管理接口与身份撤销。
// 关联文件:
//   internal/server/api/organization.go
//   internal/server/middleware/auth.go
//   internal/server/biz/organization.go

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gin-gonic/gin"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/internal/server/api"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/middleware"
)

func TestOrganizationJWT(t *testing.T) {
	db := enttest.NewEntClient(t, "sqlite3", "file:organization-http?mode=memory&_fk=1")
	defer db.Close()
	setup := authz.WithTestBypass(ent.NewContext(t.Context(), db))
	secret, err := biz.GenerateSecretKey()
	require.NoError(t, err)
	db.System.Create().SetKey(biz.SystemKeySecretKey).SetValue(secret).SaveX(setup)
	owner := db.User.Create().SetEmail("owner@example.com").SetPassword("unused").SetIsOwner(true).SaveX(setup)
	other := db.User.Create().SetEmail("other@example.com").SetPassword("unused").SaveX(setup)
	project := db.Project.Create().SetName("team").SaveX(setup)
	users := biz.NewUserService(biz.UserServiceParams{Ent: db, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	auth := biz.NewAuthService(biz.AuthServiceParams{Ent: db, UserService: users, SystemService: &biz.SystemService{Cache: xcache.NewFromConfig[ent.System](xcache.Config{})}})
	token, err := auth.GenerateJWTToken(setup, owner)
	require.NoError(t, err)
	otherToken, err := auth.GenerateJWTToken(setup, other)
	require.NoError(t, err)
	router := gin.New()
	router.Use(middleware.WithEntClient(db))
	api.RegisterOrganizationRoutes(router.Group("/admin/organizations", middleware.WithJWTAuth(auth)), biz.NewOrganizationService(db, users))
	call := func(method, path, body, bearer string, code int) string {
		req := httptest.NewRequest(method, "/admin/organizations"+path, strings.NewReader(body))
		if bearer != "" {
			req.Header.Set("Authorization", "Bearer "+bearer)
		}
		w := httptest.NewRecorder()
		router.ServeHTTP(w, req)
		require.Equal(t, code, w.Code, w.Body.String())
		return w.Body.String()
	}
	call("GET", "", "", "", http.StatusUnauthorized)
	call("GET", "", "", "invalid", http.StatusUnauthorized)
	body := fmt.Sprintf(`{"name":"Team","projectIDs":[%d]}`, project.ID)
	call("POST", "", body, otherToken, http.StatusForbidden)
	call("POST", "", body, token, http.StatusCreated)
	id := db.Organization.Query().OnlyX(setup).ID
	path := fmt.Sprintf("/%d", id)
	require.JSONEq(t, "[]", call("GET", "", "", otherToken, http.StatusOK))
	call("GET", path+"/members", "", otherToken, http.StatusNotFound)
	call("POST", path+"/payments", `{"kind":"credit","amount":2.5,"reference":"fraction"}`, token, http.StatusBadRequest)
	call("POST", path+"/payments", `{"kind":"credit","amount":10,"reference":"example"}`, token, http.StatusOK)
	require.Contains(t, call("GET", path+"/wallet", "", token, http.StatusOK), `"balance":10`)
	t.Run("owner review pages", func(t *testing.T) {
		digest := strings.Repeat("a", 64)
		foreign := db.Organization.Create().SetName("foreign").SaveX(setup)
		for i := 0; i < 102; i++ {
			org := id
			if i == 1 {
				org = foreign.ID
			}
			evidence := digest
			if i == 101 {
				evidence = "legacy-raw-proof"
			}
			db.OrganizationReservation.Create().SetOrganizationID(org).SetReservationID(fmt.Sprintf("review-%d", i)).
				SetProjectID(project.ID).SetMemberID(other.ID).SetModel("model").SetAmount(7).
				SetStatus("review").SetOutcome("success").SetProviderEvidence(evidence).SaveX(setup)
		}
		call("GET", path+"/reviews", "", otherToken, http.StatusForbidden)
		call("GET", path+"/reviews?after=-1", "", token, http.StatusBadRequest)
		page := call("GET", path+"/reviews", "", token, http.StatusOK)
		var rows []map[string]any
		require.NoError(t, json.Unmarshal([]byte(page), &rows))
		require.Len(t, rows, 100)
		require.Equal(t, "review-0", rows[0]["reservation_id"])
		require.Equal(t, "review-2", rows[1]["reservation_id"])
		require.EqualValues(t, 7, rows[0]["amount"])
		require.Equal(t, "success", rows[0]["outcome"])
		require.Equal(t, digest, rows[0]["provider_evidence_digest"])
		page = call("GET", fmt.Sprintf("%s/reviews?after=%v", path, rows[99]["id"]), "", token, http.StatusOK)
		require.NotContains(t, page, "legacy-raw-proof")
		require.NoError(t, json.Unmarshal([]byte(page), &rows))
		require.Len(t, rows, 1)
		require.Equal(t, "review-101", rows[0]["reservation_id"])
	})
	call("PUT", path+"/archive", `{"archived":true}`, token, http.StatusNoContent)
	call("POST", path+"/payments", `{"kind":"credit","amount":10,"reference":"next"}`, token, http.StatusNotFound)
	db.User.UpdateOne(owner).SetStatus(user.StatusDeactivated).ExecX(setup)
	req := httptest.NewRequest(http.MethodGet, "/admin/organizations", nil)
	req.Header.Set("Authorization", "Bearer "+token)
	w := httptest.NewRecorder()
	router.ServeHTTP(w, req)
	require.Contains(t, []int{http.StatusUnauthorized, http.StatusForbidden}, w.Code)
}
