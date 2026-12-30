// 职责: 将组织及其项目关联纳入可移植备份，并在还原时重映射项目标识。
// 关联文件:
//   internal/server/backup/backup_ops.go
//   internal/server/backup/restore.go
//   internal/server/backup/types.go
//   internal/server/biz/project.go
// 注意事项: 来源数据库的数字标识仅用于关联备份记录，不能直接用作目标库标识。

package backup

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"time"
	"unicode/utf8"

	"entgo.io/ent/dialect"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organization"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/server/biz"
)

type BackupOrganization struct {
	ID            int                    `json:"id"`
	Name          string                 `json:"name"`
	Archived      bool                   `json:"archived"`
	Balance       *int64                 `json:"balance,omitempty"`
	BillingPolicy map[string]interface{} `json:"billing_policy,omitempty"`
	CreatedAt     time.Time              `json:"created_at"`
	UpdatedAt     time.Time              `json:"updated_at"`
}

type BackupOrganizationLink struct {
	OrganizationID int       `json:"organization_id"`
	ProjectID      int       `json:"project_id"`
	CreatedAt      time.Time `json:"created_at"`
	UpdatedAt      time.Time `json:"updated_at"`
}

func (svc *BackupService) requireBackupOwner(ctx context.Context) error {
	tx, err := svc.db.Tx(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	return checkBackupOwner(ctx, tx.Client())
}

func checkBackupOwner(ctx context.Context, db *ent.Client) error {
	if err := authz.RequireDirectUser(ctx); err != nil {
		return err
	}
	actor, _ := contexts.GetUser(ctx)
	if _, isKey := contexts.GetAPIKey(ctx); isKey || !actor.IsOwner {
		return fmt.Errorf("only system owners can manage backups")
	}
	ok, err := authz.RunAsHost(ctx, db, "backup-owner", func(host context.Context) (bool, error) {
		return db.User.Query().Where(user.IDEQ(actor.ID), user.StatusEQ(user.StatusActivated), user.IsOwnerEQ(true)).Exist(host)
	})
	if err != nil {
		return err
	}
	if !ok {
		return fmt.Errorf("only active system owners can manage backups")
	}
	return nil
}

func (svc *BackupService) streamProjectSnapshot(ctx context.Context, o *objWriter, opts BackupOptions) error {
	if !opts.IncludeProjects {
		return nil
	}
	var tx *ent.Tx
	var err error
	if svc.db.Driver().Dialect() == dialect.SQLite {
		tx, err = svc.db.Tx(ctx)
	} else {
		tx, err = svc.db.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	}
	if err != nil {
		return fmt.Errorf("start project backup snapshot: %w", err)
	}
	defer tx.Rollback()
	db := tx.Client()
	_, err = authz.RunAsHost(ctx, db, "backup-project-organizations", func(host context.Context) (struct{}, error) {
		if err := streamProjects(host, db, o); err != nil {
			return struct{}{}, err
		}
		if err := streamOrganizations(host, db, o); err != nil {
			return struct{}{}, err
		}
		return struct{}{}, streamOrganizationLedger(host, db, o)
	})
	if err != nil {
		return err
	}
	return tx.Commit()
}

func streamOrganizations(ctx context.Context, db *ent.Client, o *objWriter) error {
	// Portable exports contain the ledger but cannot reconstruct in-flight reservations.
	// Refuse a snapshot that would restore held units as spendable credit.
	held, err := db.Organization.Query().Where(organization.HeldBalanceNEQ(0)).Exist(ctx)
	if err != nil {
		return err
	}
	if held {
		return fmt.Errorf("organization funds are reserved: reconcile open holds before exporting projects or take a full database snapshot")
	}
	reservations, err := db.OrganizationReservation.Query().Exist(ctx)
	if err != nil {
		return err
	}
	if reservations {
		return fmt.Errorf("organization reservations exist: reconcile reservations before exporting projects")
	}
	if err := streamArrayField(o, "organizations", true, true,
		func(cursor int) ([]*ent.Organization, int, error) {
			rows, err := db.Organization.Query().Where(organization.IDGT(cursor)).
				Order(ent.Asc(organization.FieldID)).Limit(backupBatchSize).All(ctx)
			if len(rows) > 0 {
				cursor = rows[len(rows)-1].ID
			}
			return rows, cursor, err
		},
		func(org *ent.Organization) ([]byte, bool, error) {
			data, err := json.Marshal(BackupOrganization{
				ID: org.ID, Name: org.Name, Archived: org.Archived, Balance: &org.Balance, BillingPolicy: org.BillingPolicy, CreatedAt: org.CreatedAt, UpdatedAt: org.UpdatedAt,
			})
			return data, true, err
		},
	); err != nil {
		return err
	}
	return streamArrayField(o, "organization_projects", true, true,
		func(cursor int) ([]*ent.OrganizationProject, int, error) {
			rows, err := db.OrganizationProject.Query().Where(organizationproject.IDGT(cursor)).
				Order(ent.Asc(organizationproject.FieldID)).Limit(backupBatchSize).All(ctx)
			if len(rows) > 0 {
				cursor = rows[len(rows)-1].ID
			}
			return rows, cursor, err
		},
		func(link *ent.OrganizationProject) ([]byte, bool, error) {
			data, err := json.Marshal(BackupOrganizationLink{
				OrganizationID: link.OrganizationID, ProjectID: link.ProjectID, CreatedAt: link.CreatedAt, UpdatedAt: link.UpdatedAt,
			})
			return data, true, err
		},
	)
}

func restoreOrganizationBackup(ctx context.Context, db *ent.Client, backup BackupData, ledger io.ReadSeeker) error {
	if len(backup.Organizations) == 0 && len(backup.OrganizationLinks) == 0 && ledger == nil {
		return nil
	}
	_, err := authz.RunAsHost(ctx, db, "restore-project-organizations", func(host context.Context) (struct{}, error) {
		organizations, err := restoreOrganizationStructure(host, db, backup)
		if err != nil {
			return struct{}{}, err
		}
		return struct{}{}, restoreOrganizationLedger(host, db, backup.Organizations, organizations, ledger)
	})
	return err
}

func restoreOrganizationStructure(ctx context.Context, db *ent.Client, backup BackupData) (map[int]*ent.Organization, error) {
	orgs := make(map[int]*ent.Organization, len(backup.Organizations))
	names := make(map[string]bool, len(backup.Organizations))
	for _, src := range backup.Organizations {
		if src.ID <= 0 || orgs[src.ID] != nil || names[src.Name] || strings.TrimSpace(src.Name) == "" ||
			utf8.RuneCountInString(src.Name) > 100 || src.CreatedAt.IsZero() || src.UpdatedAt.Before(src.CreatedAt) {
			return nil, fmt.Errorf("invalid or duplicate organization in backup")
		}
		names[src.Name] = true
		dst, err := db.Organization.Query().Where(organization.NameEQ(src.Name)).Only(ctx)
		if ent.IsNotFound(err) {
			policy := src.BillingPolicy
			if policy == nil {
				policy = map[string]interface{}{}
			}
			dst, err = db.Organization.Create().SetName(src.Name).SetArchived(src.Archived).SetBillingPolicy(policy).
				SetCreatedAt(src.CreatedAt).SetUpdatedAt(src.UpdatedAt).Save(ctx)
		}
		if err != nil {
			return nil, err
		}
		policy := src.BillingPolicy
		if policy == nil {
			policy = map[string]interface{}{}
		}
		if dst.Name != src.Name || !sameBackupIdentityTime(dst.CreatedAt, src.CreatedAt) || dst.Archived != src.Archived || !reflect.DeepEqual(dst.BillingPolicy, policy) {
			return nil, fmt.Errorf("organization %q conflicts with the destination", src.Name)
		}
		orgs[src.ID] = dst
	}

	projectNames := make(map[int]string, len(backup.Projects))
	for _, src := range backup.Projects {
		if src != nil {
			if _, duplicate := projectNames[src.ID]; duplicate {
				return nil, fmt.Errorf("duplicate project ID in organization backup")
			}
			projectNames[src.ID] = src.Name
		}
	}
	projects := make(map[int]int, len(backup.OrganizationLinks))
	seen := make(map[int]bool, len(backup.OrganizationLinks))
	ids := make([]int, 0, len(backup.OrganizationLinks))
	for _, link := range backup.OrganizationLinks {
		name, ok := projectNames[link.ProjectID]
		if !ok || name == "" || link.ProjectID <= 0 || orgs[link.OrganizationID] == nil ||
			projects[link.ProjectID] != 0 || link.CreatedAt.IsZero() || link.UpdatedAt.Before(link.CreatedAt) {
			return nil, fmt.Errorf("invalid or unresolved organization project in backup")
		}
		dst, err := db.Project.Query().Where(project.NameEQ(name)).Only(ctx)
		if err != nil {
			return nil, fmt.Errorf("resolve organization project %q: %w", name, err)
		}
		if dst.Name != name || seen[dst.ID] {
			return nil, fmt.Errorf("ambiguous organization project %q", name)
		}
		projects[link.ProjectID], seen[dst.ID] = dst.ID, true
		ids = append(ids, dst.ID)
	}
	slices.Sort(ids)
	// Bound the number of bind parameters on databases with a small limit.
	for start := 0; start < len(ids); start += backupBatchSize {
		batch := ids[start:min(start+backupBatchSize, len(ids))]
		locked, err := biz.LockLiveProjects(ctx, db, batch)
		if err != nil {
			return nil, err
		}
		if len(locked) != len(batch) {
			return nil, fmt.Errorf("organization project changed during restore")
		}
	}
	for _, link := range backup.OrganizationLinks {
		orgID, projectID := orgs[link.OrganizationID].ID, projects[link.ProjectID]
		existing, err := db.OrganizationProject.Query().Where(organizationproject.ProjectIDEQ(projectID)).Only(ctx)
		switch {
		case ent.IsNotFound(err):
			err = db.OrganizationProject.Create().SetOrganizationID(orgID).SetProjectID(projectID).
				SetCreatedAt(link.CreatedAt).SetUpdatedAt(link.UpdatedAt).Exec(ctx)
		case err == nil && existing.OrganizationID != orgID:
			return nil, fmt.Errorf("project %q already belongs to a different organization", projectNames[link.ProjectID])
		}
		if err != nil {
			return nil, err
		}
	}
	return orgs, nil
}

// Portable backups can cross databases with different timestamp precision.
func sameBackupIdentityTime(a, b time.Time) bool {
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}
