// 职责: 通过原生项目密钥服务管理组织关联项目的服务账号密钥。
// 关联文件:
//   internal/server/biz/organization.go
//   internal/server/biz/api_key.go
//   internal/server/api/organization.go
// 注意事项: 仅返回新签发或轮换后的密钥值。个人密钥不属于组织管理范围。

package biz

import (
	"context"
	"slices"
	"strings"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/apikey"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

type OrganizationKeyInput struct {
	Name   string   `json:"name"`
	Scopes []string `json:"scopes"`
}

type OrganizationKey struct {
	ID        int           `json:"id"`
	ProjectID int           `json:"projectID"`
	CreatorID int           `json:"creatorID"`
	Name      string        `json:"name"`
	Status    apikey.Status `json:"status"`
	Scopes    []string      `json:"scopes"`
	Key       string        `json:"key,omitempty"`
}

func organizationKeyView(key *ent.APIKey, reveal bool) OrganizationKey {
	out := OrganizationKey{ID: key.ID, ProjectID: key.ProjectID, CreatorID: key.UserID, Name: key.Name, Status: key.Status, Scopes: key.Scopes}
	if reveal {
		out.Key = key.Key
	}
	return out
}

func (s *OrganizationService) keyProject(ctx context.Context, orgID, projectID int) (context.Context, error) {
	access, err := s.admin(ctx, orgID)
	if err != nil {
		return nil, err
	}
	if !slices.Contains(access.ProjectIDs, projectID) {
		return nil, xerrors.NotFoundError("organization project")
	}
	return contexts.WithProjectUser(ctx, projectID), nil
}

// OrganizationKeys lists only service-account metadata from the organization's active projects.
func (s *OrganizationService) OrganizationKeys(ctx context.Context, orgID int) ([]OrganizationKey, error) {
	access, err := s.admin(ctx, orgID)
	if err != nil {
		return nil, err
	}
	out := make([]OrganizationKey, 0)
	db := s.entFromContext(ctx)
	for _, pid := range access.ProjectIDs {
		rows, err := db.APIKey.Query().Where(apikey.ProjectIDEQ(pid), apikey.TypeEQ(apikey.TypeServiceAccount)).Order(ent.Asc(apikey.FieldID)).All(contexts.WithProjectUser(ctx, pid))
		if err != nil {
			return nil, err
		}
		for _, key := range rows {
			out = append(out, organizationKeyView(key, false))
		}
	}
	return out, nil
}

func (s *OrganizationService) IssueOrganizationKey(ctx context.Context, orgID, projectID int, input OrganizationKeyInput) (OrganizationKey, error) {
	pc, err := s.keyProject(ctx, orgID, projectID)
	if err != nil {
		return OrganizationKey{}, err
	}
	input.Name = strings.TrimSpace(input.Name)
	if input.Name == "" || len(input.Name) > 100 || len(input.Scopes) == 0 {
		return OrganizationKey{}, xerrors.ValidationError("expected a key name and scopes")
	}
	kind := apikey.TypeServiceAccount
	key, err := s.keys.CreateAPIKey(pc, ent.CreateAPIKeyInput{Name: input.Name, ProjectID: projectID, Type: &kind, Scopes: input.Scopes})
	if err != nil {
		return OrganizationKey{}, err
	}
	return organizationKeyView(key, true), nil
}

func (s *OrganizationService) managedOrganizationKey(ctx context.Context, orgID, projectID, keyID int) (context.Context, error) {
	pc, err := s.keyProject(ctx, orgID, projectID)
	if err != nil {
		return nil, err
	}
	key, err := s.entFromContext(pc).APIKey.Query().Where(apikey.IDEQ(keyID), apikey.ProjectIDEQ(projectID), apikey.TypeEQ(apikey.TypeServiceAccount)).Only(pc)
	if err != nil {
		return nil, err
	}
	caller, _ := contexts.GetUser(pc)
	if key.UserID != caller.ID && !caller.IsOwner {
		return nil, xerrors.ForbiddenError("only the key creator or system owner can manage this key")
	}
	if key.Status == apikey.StatusArchived {
		return nil, xerrors.ForbiddenError("archived key")
	}
	return pc, nil
}

func (s *OrganizationService) RotateOrganizationKey(ctx context.Context, orgID, projectID, keyID int) (OrganizationKey, error) {
	pc, err := s.managedOrganizationKey(ctx, orgID, projectID, keyID)
	if err != nil {
		return OrganizationKey{}, err
	}
	old, err := s.entFromContext(pc).APIKey.Get(pc, keyID)
	if err != nil {
		return OrganizationKey{}, err
	}
	key, err := s.keys.RotateAPIKey(pc, keyID)
	if err != nil {
		return OrganizationKey{}, err
	}
	s.keys.APIKeyCache.Invalidate(buildAPIKeyCacheKey(old.Key))
	s.keys.APIKeyCache.Invalidate(buildAPIKeyCacheKey(key.Key))
	return organizationKeyView(key, true), nil
}

func (s *OrganizationService) RevokeOrganizationKey(ctx context.Context, orgID, projectID, keyID int) error {
	pc, err := s.managedOrganizationKey(ctx, orgID, projectID, keyID)
	if err != nil {
		return err
	}
	key, err := s.entFromContext(pc).APIKey.Get(pc, keyID)
	if err != nil {
		return err
	}
	_, err = s.keys.UpdateAPIKeyStatus(pc, keyID, apikey.StatusArchived)
	if err == nil {
		s.keys.APIKeyCache.Invalidate(buildAPIKeyCacheKey(key.Key))
	}
	return err
}
