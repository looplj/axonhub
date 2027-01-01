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
	entsql "entgo.io/ent/dialect/sql"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organization"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/ent/organizationproject"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/predicate"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/ent/user"
	"github.com/looplj/axonhub/internal/server/biz"
)

type BackupOrganization struct {
	ID            int                          `json:"id"`
	Name          string                       `json:"name"`
	Archived      bool                         `json:"archived"`
	Balance       *int64                       `json:"balance,omitempty"`
	Members       map[int]OrganizationIdentity `json:"billing_members,omitempty"`
	BillingPolicy map[string]any               `json:"billing_policy,omitempty"`
	CreatedAt     time.Time                    `json:"created_at"`
	UpdatedAt     time.Time                    `json:"updated_at"`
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
	defer func() { _ = tx.Rollback() }()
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
	defer func() { _ = tx.Rollback() }()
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
	reservations, err := db.OrganizationReservation.Query().Where(organizationreservation.StatusNotIn(organizationreservation.StatusSettled, organizationreservation.StatusReleased)).Exist(ctx)
	if err != nil {
		return err
	}
	if reservations {
		return fmt.Errorf("organization reservations exist: reconcile open reservations before exporting projects")
	}
	if err := verifySettledDebits(ctx, db); err != nil {
		return err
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
			members, err := billingMembers(ctx, db, org.BillingPolicy)
			if err != nil {
				return nil, false, err
			}
			data, err := json.Marshal(BackupOrganization{
				ID:            org.ID,
				Name:          org.Name,
				Archived:      org.Archived,
				Balance:       &org.Balance,
				BillingPolicy: org.BillingPolicy,
				Members:       members,
				CreatedAt:     org.CreatedAt,
				UpdatedAt:     org.UpdatedAt,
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

func restoreWallets(ctx context.Context, db *ent.Client, backup BackupData, ledger io.Reader) (map[int]*ent.Organization, error) {
	orgs := make(map[int]*ent.Organization, len(backup.Organizations))
	names := make(map[string]bool, len(backup.Organizations))
	// Acquire every wallet in stable order before any project write, including
	// overwrites. Admission holds the wallet while locking the live project.
	sources := slices.Clone(backup.Organizations)
	slices.SortFunc(sources, func(a, b BackupOrganization) int { return strings.Compare(a.Name, b.Name) })
	for _, src := range sources {
		if src.ID <= 0 || orgs[src.ID] != nil || names[src.Name] || strings.TrimSpace(src.Name) == "" ||
			utf8.RuneCountInString(src.Name) > 100 || src.CreatedAt.IsZero() || src.UpdatedAt.Before(src.CreatedAt) {
			return nil, fmt.Errorf("invalid or duplicate organization in backup")
		}
		names[src.Name] = true
		query := db.Organization.Query().Where(organization.NameEQ(src.Name))
		if db.Driver().Dialect() != dialect.SQLite {
			query.Unique(false).Modify(func(selector *entsql.Selector) { selector.ForUpdate() })
		}
		dst, err := query.Only(ctx)
		if ent.IsNotFound(err) {
			dst, err = db.Organization.Create().SetName(src.Name).SetArchived(src.Archived).SetBillingPolicy(src.BillingPolicy).
				SetCreatedAt(src.CreatedAt).SetUpdatedAt(src.UpdatedAt).Save(ctx)
		}
		if err != nil {
			return nil, err
		}
		if dst.HeldBalance != 0 {
			return nil, fmt.Errorf("organization %q has outstanding holds", src.Name)
		}
		if dst.Name != src.Name || !sameBackupIdentityTime(dst.CreatedAt, src.CreatedAt) || dst.Archived != src.Archived || !reflect.DeepEqual(dst.BillingPolicy, src.BillingPolicy) {
			return nil, fmt.Errorf("organization %q conflicts with the destination", src.Name)
		}
		orgs[src.ID] = dst
	}

	if err := restoreOrganizationLedger(ctx, db, sources, orgs, ledger, backup.resolvedActors); err != nil {
		return nil, err
	}
	return orgs, nil
}

func restoreOrganizationLinks(ctx context.Context, db *ent.Client, backup BackupData, orgs map[int]*ent.Organization) error {
	if len(backup.OrganizationLinks) == 0 {
		return nil
	}
	projectNames := make(map[int]string, len(backup.Projects))
	for _, src := range backup.Projects {
		if src != nil {
			if _, duplicate := projectNames[src.ID]; duplicate {
				return fmt.Errorf("duplicate project ID in organization backup")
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
			return fmt.Errorf("invalid or unresolved organization project in backup")
		}
		dst, err := db.Project.Query().Where(project.NameEQ(name)).Only(ctx)
		if err != nil {
			return fmt.Errorf("resolve organization project %q: %w", name, err)
		}
		if dst.Name != name || seen[dst.ID] {
			return fmt.Errorf("ambiguous organization project %q", name)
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
			return err
		}
		if len(locked) != len(batch) {
			return fmt.Errorf("organization project changed during restore")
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
			return fmt.Errorf("project %q already belongs to a different organization", projectNames[link.ProjectID])
		}
		if err != nil {
			return err
		}
	}
	return nil
}

// Portable backups can cross databases with different timestamp precision.
func sameBackupIdentityTime(a, b time.Time) bool {
	return a.Truncate(time.Microsecond).Equal(b.Truncate(time.Microsecond))
}

// Member IDs are local to the source instance. Keep the rest of the policy intact.
func policyLimits(raw map[string]any) ([]biz.MemberLimit, error) {
	for key := range raw {
		if strings.EqualFold(key, "memberLimits") && key != "memberLimits" {
			return nil, fmt.Errorf("noncanonical memberLimits key")
		}
	}
	data, err := json.Marshal(raw["memberLimits"])
	if err != nil {
		return nil, err
	}
	var limits []biz.MemberLimit
	if err := json.Unmarshal(data, &limits); err != nil {
		return nil, err
	}
	return limits, nil
}

func billingMembers(ctx context.Context, db *ent.Client, raw map[string]any) (map[int]OrganizationIdentity, error) {
	limits, err := policyLimits(raw)
	if err != nil {
		return nil, err
	}
	members := make(map[int]OrganizationIdentity, len(limits))
	for start := 0; start < len(limits); start += backupBatchSize {
		var ids []int
		for _, limit := range limits[start:min(start+backupBatchSize, len(limits))] {
			ids = append(ids, limit.UserID)
		}
		users, err := db.User.Query().Where(user.IDIn(ids...)).Select(user.FieldID, user.FieldEmail, user.FieldCreatedAt).All(schematype.SkipSoftDelete(ctx))
		if err != nil {
			return nil, err
		}
		for _, u := range users {
			members[u.ID] = identity(u.Email, u.CreatedAt)
		}
	}
	if len(members) != len(limits) {
		return nil, fmt.Errorf("missing or duplicate billing member")
	}
	return members, nil
}

func (org *BackupOrganization) remapMembers(resolve func(organizationLedgerEntry) (int, error)) error {
	if org.BillingPolicy == nil {
		org.BillingPolicy = map[string]any{}
	}
	limits, err := policyLimits(org.BillingPolicy)
	if err != nil {
		return err
	}
	seen := map[int]bool{}
	for i, limit := range limits {
		member, ok := org.Members[limit.UserID]
		if !ok || limit.UserID <= 0 {
			return fmt.Errorf("missing billing member identity %d", limit.UserID)
		}
		id, err := resolve(organizationLedgerEntry{ActorEmail: member.Email, ActorCreatedAt: member.CreatedAt})
		if err != nil {
			return fmt.Errorf("billing member %d: %w", limit.UserID, err)
		}
		if seen[id] {
			return fmt.Errorf("duplicate destination billing member")
		}
		seen[id] = true
		limits[i].UserID = id
	}
	if len(limits) > 0 {
		data, err := json.Marshal(limits)
		if err != nil {
			return err
		}
		var values []any
		if err := json.Unmarshal(data, &values); err != nil {
			return err
		}
		org.BillingPolicy["memberLimits"] = values
	}
	return nil
}

// A settlement is portable only when its immutable debit carries the same
// member, amount and idempotency reference. Bound each lookup by the page size.
func verifySettledDebits(ctx context.Context, db *ent.Client) error {
	const pageSize = backupBatchSize / 2
	type key struct {
		org int
		ref string
	}
	for cursor := 0; ; {
		rows, err := db.OrganizationReservation.Query().Where(organizationreservation.StatusEQ(organizationreservation.StatusSettled), organizationreservation.IDGT(cursor)).Order(ent.Asc(organizationreservation.FieldID)).Limit(pageSize).All(ctx)
		if err != nil {
			return err
		}
		if len(rows) == 0 {
			return nil
		}
		matches := make([]predicate.OrganizationEntry, 0, len(rows))
		pending := make(map[key]*ent.OrganizationReservation)
		for _, row := range rows {
			ref := biz.ReservationDebitReference(row.ReservationID)
			pending[key{row.OrganizationID, ref}] = row
			matches = append(matches, organizationentry.And(organizationentry.OrganizationIDEQ(row.OrganizationID), organizationentry.ReferenceEQ(ref)))
			cursor = row.ID
		}
		entries, err := db.OrganizationEntry.Query().Where(organizationentry.KindEQ(organizationentry.KindDebit), organizationentry.Or(matches...)).All(ctx)
		if err != nil {
			return err
		}
		for _, e := range entries {
			k := key{e.OrganizationID, e.Reference}
			if r := pending[k]; r != nil && r.MemberID == e.ActorID && r.SettledAmount == e.Amount && e.Amount > 0 {
				delete(pending, k)
			}
		}
		if len(pending) > 0 {
			return fmt.Errorf("settled organization reservations exist without matching ledger debits")
		}
		if len(rows) < pageSize {
			return nil
		}
	}
}
