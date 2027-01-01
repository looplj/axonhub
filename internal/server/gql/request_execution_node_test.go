// Purpose: Verify that GraphQL node queries enforce the parent request's access rules for executions.
// Related files:
//   internal/server/gql/ent.resolvers.go
//   internal/ent/schema/request_execution.go
//   internal/scopes/rule_user_project_scope_requests.go

package gql

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/scopes"
)

func TestRequestExecutionNodePermissions(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:ent?mode=memory&_fk=0")
	defer client.Close()
	resolver := &queryResolver{&Resolver{client: client}}

	const projectID, otherProjectID, creatorID, memberID = 10, 20, 30, 40
	setup := authz.WithTestBypass(t.Context())
	key := client.APIKey.Create().SetName("personal").SetKey("test-personal").
		SetType(apikey.TypePersonal).SetUserID(creatorID).SetProjectID(projectID).SaveX(setup)
	createExecution := func(builder *ent.RequestCreate) objects.GUID {
		req := builder.SetProjectID(projectID).SetModelID("model").SetStatus(request.StatusCompleted).
			SetRequestBody([]byte(`{}`)).SaveX(setup)
		exec := client.RequestExecution.Create().SetRequestID(req.ID).SetProjectID(req.ProjectID).
			SetModelID(req.ModelID).SetStatus(requestexecution.StatusCompleted).SetRequestBody([]byte(`{}`)).SaveX(setup)
		return objects.GUID{Type: ent.TypeRequestExecution, ID: exec.ID}
	}
	shared := createExecution(client.Request.Create())
	personal := createExecution(client.Request.Create().SetAPIKeyID(key.ID))
	playground := createExecution(client.Request.Create().SetSource(request.SourcePlayground).SetUserID(creatorID))

	ctx := ent.NewContext(t.Context(), client)
	userContext := func(id int, membership *ent.UserProject) context.Context {
		u := &ent.User{ID: id, Edges: ent.UserEdges{ProjectUsers: []*ent.UserProject{membership}}}
		return contexts.WithProjectID(contexts.WithUser(ctx, u), membership.ProjectID)
	}
	serviceContext := func(project int, grants ...string) context.Context {
		return contexts.WithAPIKey(ctx, &ent.APIKey{Type: apikey.TypeServiceAccount, ProjectID: project, Scopes: grants})
	}
	read := []string{string(scopes.ScopeReadRequests)}
	write := string(scopes.ScopeWriteRequests)
	creator := userContext(creatorID, &ent.UserProject{ProjectID: projectID, Scopes: read})
	member := userContext(memberID, &ent.UserProject{ProjectID: projectID, Scopes: read})
	owner := userContext(memberID, &ent.UserProject{ProjectID: projectID, IsOwner: true})

	for _, tc := range []struct {
		name  string
		ctx   context.Context
		id    objects.GUID
		allow bool
	}{
		{"user without project", contexts.WithUser(ctx, &ent.User{ID: memberID}), shared, false},
		{"system reader", contexts.WithUser(ctx, &ent.User{ID: memberID, Scopes: read}), personal, true},
		{"member without scope", userContext(memberID, &ent.UserProject{ProjectID: projectID}), shared, false},
		{"member of another project", userContext(memberID, &ent.UserProject{ProjectID: otherProjectID, Scopes: read}), shared, false},
		{"member shared request", member, shared, true},
		{"member personal request", member, personal, false},
		{"member playground", member, playground, false},
		{"creator personal request", creator, personal, true},
		{"creator playground", creator, playground, true},
		{"project owner", owner, personal, true},
		{"service without scope", serviceContext(projectID), shared, false},
		{"service in another project", serviceContext(otherProjectID, write), shared, false},
		{"service in project", serviceContext(projectID, write), shared, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			node, err := resolver.Node(tc.ctx, tc.id)
			if !tc.allow {
				require.Error(t, err)
				require.Nil(t, node)
				return
			}
			require.NoError(t, err)
			require.IsType(t, &ent.RequestExecution{}, node)
			require.Equal(t, tc.id.ID, node.(*ent.RequestExecution).ID)
		})
	}
}
