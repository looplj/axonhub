// 职责: 验证可移植备份中的组织流水、余额及操作人身份匹配。
// 关联文件:
//   internal/server/backup/organization_ledger.go
//   internal/server/backup/organizations_test.go
//   internal/server/biz/organization_wallet.go
// 注意事项: 目标实例的数字用户标识不能用来确定流水的归属。

package backup

import (
	"bytes"
	"encoding/json"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestOrganizationLedgerBackupDeletedAuthor(t *testing.T) {
	source, backup, srcSetup, srcOwner := organizationBackupDB(t)
	createdAt := time.Date(2026, 8, 1, 1, 0, 0, 123456100, time.UTC)
	actor := source.User.Create().SetEmail("former-owner@example.com").SetPassword("unused").
		SetIsOwner(true).SetCreatedAt(createdAt).SaveX(srcSetup)
	session := contexts.WithUser(authz.NewUserContext(t.Context(), actor.ID), actor)
	organization := source.Organization.Create().SetName("team").SaveX(srcSetup)
	_, err := biz.NewOrganizationService(source, nil).RecordPayment(session, organization.ID, biz.UnitPayment{
		Reference: "credit", Kind: organizationentry.KindCredit, Amount: 50,
	})
	require.NoError(t, err)
	require.NoError(t, source.User.UpdateOneID(actor.ID).SetIsOwner(false).Exec(srcSetup))
	require.NoError(t, source.User.DeleteOneID(actor.ID).Exec(srcSetup))

	raw, err := backup.Backup(srcOwner, BackupOptions{IncludeProjects: true})
	require.NoError(t, err)
	require.Contains(t, string(raw), "former-owner@example.com")

	dest, restore, dstSetup, dstOwner := organizationBackupDB(t)
	dstActor := dest.User.Create().SetEmail(actor.Email).SetPassword("unused").
		SetCreatedAt(createdAt.Add(800 * time.Nanosecond)).SaveX(dstSetup)
	require.NoError(t, dest.User.DeleteOneID(dstActor.ID).Exec(dstSetup))
	dest.User.Create().SetEmail(actor.Email).SetPassword("unused").
		SetCreatedAt(createdAt.Add(time.Microsecond)).SaveX(dstSetup)
	options := RestoreOptions{IncludeProjects: true}
	require.NoError(t, restore.Restore(dstOwner, bytes.NewReader(raw), options))
	require.NoError(t, restore.Restore(dstOwner, bytes.NewReader(raw), options))

	dst := dest.Organization.Query().OnlyX(dstSetup)
	require.EqualValues(t, 50, dst.Balance)
	entry := dest.OrganizationEntry.Query().OnlyX(dstSetup)
	require.Equal(t, dstActor.ID, entry.ActorID)
}

func TestOrganizationLedgerBackupRestore(t *testing.T) {
	source, backup, srcSetup, _ := organizationBackupDB(t)
	createdAt := time.Date(2026, 8, 1, 1, 0, 0, 123456100, time.UTC)
	actor := source.User.Create().SetEmail("ledger-actor@example.com").SetPassword("unused").
		SetIsOwner(true).SetCreatedAt(createdAt).SaveX(srcSetup)
	session := contexts.WithUser(authz.NewUserContext(t.Context(), actor.ID), actor)
	organization := source.Organization.Create().SetName("team").SaveX(srcSetup)
	organizations := biz.NewOrganizationService(source, nil)
	_, err := organizations.RecordPayment(session, organization.ID, biz.UnitPayment{
		Reference: "credit", Kind: organizationentry.KindCredit, Amount: 100,
	})
	require.NoError(t, err)
	_, err = organizations.RecordPayment(session, organization.ID, biz.UnitPayment{
		Reference: "debit", Kind: organizationentry.KindDebit, Amount: 19,
	})
	require.NoError(t, err)
	raw, err := backup.Backup(session, BackupOptions{IncludeProjects: true})
	require.NoError(t, err)
	require.NotContains(t, string(raw), "unused")

	for _, test := range []struct {
		name       string
		mutate     func([]organizationLedgerEntry)
		create     bool
		actorShift time.Duration
		oldShift   time.Duration
		wantError  string
	}{
		{name: "fresh-and-repeat", create: true, oldShift: -time.Hour},
		{name: "missing-actor", wantError: "no verifiable actor"},
		{name: "reused-email-with-no-match", create: true, actorShift: time.Microsecond, oldShift: -time.Microsecond, wantError: "no verifiable actor"},
		{name: "ambiguous-actor", create: true, oldShift: 100 * time.Nanosecond, wantError: "no verifiable actor"},
		{name: "duplicate-reference", create: true, mutate: func(rows []organizationLedgerEntry) {
			rows[1].Reference = rows[0].Reference
		}, wantError: "constraint"},
		{name: "invalid-balance", create: true, mutate: func(rows []organizationLedgerEntry) {
			rows[1].Balance++
		}, wantError: "invalid running balance"},
	} {
		t.Run(test.name, func(t *testing.T) {
			dest, restore, dstSetup, dstOwner := organizationBackupDB(t)
			dest.User.Create().SetEmail("unrelated@example.com").SetPassword("unused").SaveX(dstSetup)
			var dstActor *ent.User
			if test.oldShift != 0 {
				former := dest.User.Create().SetEmail(actor.Email).SetPassword("unused").
					SetCreatedAt(createdAt.Add(test.oldShift)).SaveX(dstSetup)
				require.NoError(t, dest.User.DeleteOneID(former.ID).Exec(dstSetup))
			}
			if test.create {
				dstActor = dest.User.Create().SetEmail(actor.Email).SetPassword("unused").
					SetCreatedAt(createdAt.Add(test.actorShift)).SaveX(dstSetup)
				require.NotEqual(t, actor.ID, dstActor.ID)
			}
			input := raw
			if test.mutate != nil {
				var backup map[string]json.RawMessage
				require.NoError(t, json.Unmarshal(raw, &backup))
				var entries []organizationLedgerEntry
				require.NoError(t, json.Unmarshal(backup["organization_entries"], &entries))
				test.mutate(entries)
				backup["organization_entries"], err = json.Marshal(entries)
				require.NoError(t, err)
				input, err = json.Marshal(backup)
				require.NoError(t, err)
			}
			options := RestoreOptions{IncludeProjects: true}
			err := restore.Restore(dstOwner, bytes.NewReader(input), options)
			if test.wantError != "" {
				require.ErrorContains(t, err, test.wantError)
				require.Zero(t, dest.Organization.Query().CountX(dstSetup))
				require.Zero(t, dest.OrganizationEntry.Query().CountX(dstSetup))
				return
			}
			require.NoError(t, err)
			require.NoError(t, restore.Restore(dstOwner, bytes.NewReader(input), options))
			dst := dest.Organization.Query().OnlyX(dstSetup)
			require.EqualValues(t, 81, dst.Balance)
			entries := dest.OrganizationEntry.Query().Order(ent.Asc(organizationentry.FieldID)).AllX(dstSetup)
			require.Len(t, entries, 2)
			require.Equal(t, dstActor.ID, entries[0].ActorID)
			require.EqualValues(t, 81, entries[1].Balance)

			_, err = biz.NewOrganizationService(dest, nil).RecordPayment(dstOwner, dst.ID, biz.UnitPayment{
				Reference: "additional", Kind: organizationentry.KindCredit, Amount: 1,
			})
			require.NoError(t, err)
			require.ErrorContains(t, restore.Restore(dstOwner, bytes.NewReader(input), options), "differs from backup")
			require.EqualValues(t, 82, dest.Organization.GetX(dstSetup, dst.ID).Balance)
			require.Equal(t, 3, dest.OrganizationEntry.Query().CountX(dstSetup))
		})
	}
}

func TestOrganizationBackupDoesNotReleaseHolds(t *testing.T) {
	db, backup, setup, owner := organizationBackupDB(t)
	actor := db.User.Query().OnlyX(setup)
	org := db.Organization.Create().SetName("team").SetBalance(20).SetHeldBalance(7).SaveX(setup)
	db.OrganizationEntry.Create().SetOrganizationID(org.ID).SetActorID(actor.ID).
		SetReference("credit").SetKind("credit").SetAmount(20).SetBalance(20).SaveX(setup)
	options := BackupOptions{IncludeProjects: true}
	_, err := backup.Backup(owner, options)
	require.ErrorContains(t, err, "reconcile open holds")
	require.EqualValues(t, 7, db.Organization.GetX(setup, org.ID).HeldBalance)

	// A completed charge can be restored from its immutable debit without replay.
	db.Organization.UpdateOne(org).SetBalance(13).SetHeldBalance(0).ExecX(setup)
	db.OrganizationEntry.Create().SetOrganizationID(org.ID).SetActorID(actor.ID).
		SetReference("reservation:completed").SetKind("debit").SetAmount(7).SetBalance(13).SaveX(setup)
	raw, err := backup.Backup(owner, options)
	require.NoError(t, err)
	require.NoError(t, backup.Restore(owner, bytes.NewReader(raw), RestoreOptions{IncludeProjects: true}))
	require.EqualValues(t, 13, db.Organization.GetX(setup, org.ID).Balance)
	require.Equal(t, 2, db.OrganizationEntry.Query().CountX(setup))
}

func TestOrganizationRestoreEmailMappingRejectsAmbiguity(t *testing.T) {
	db, _, setup, _ := organizationBackupDB(t)
	target := db.User.Query().OnlyX(setup)
	mapping := &OrganizationUserMapping{SourceEmail: "history@example.com", DestinationEmail: target.Email}
	opts := RestoreOptions{IncludeProjects: true, OrganizationUserMappings: []*OrganizationUserMapping{mapping}}
	var data BackupData
	var ledger bytes.Buffer
	for i := range 2 {
		entry := organizationLedgerEntry{ID: i + 1, ActorEmail: mapping.SourceEmail, ActorCreatedAt: target.CreatedAt.Add(time.Duration(i) * time.Hour)}
		require.NoError(t, json.NewEncoder(&ledger).Encode(entry))
	}
	require.ErrorContains(t, data.resolveOrganizationUsers(setup, db, bytes.NewReader(ledger.Bytes()), opts), "ambiguous source account")
	require.ErrorContains(t, data.resolveOrganizationUsers(setup, db, nil, opts), "unused organization user mapping")
	mapping.DestinationEmail = "absent@example.com"
	require.ErrorContains(t, data.resolveOrganizationUsers(setup, db, nil, opts), "resolve destination account")
}
