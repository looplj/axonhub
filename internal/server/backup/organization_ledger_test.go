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

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/server/biz"
)

func TestOrganizationLedgerBackupDeletedAuthor(t *testing.T) {
	source, backup, srcSetup, srcOwner := organizationBackupDB(t)
	actor := source.User.Create().SetEmail("former-owner@example.com").SetPassword("unused").SetIsOwner(true).SaveX(srcSetup)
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
		SetCreatedAt(actor.CreatedAt).SaveX(dstSetup)
	require.NoError(t, dest.User.DeleteOneID(dstActor.ID).Exec(dstSetup))
	require.NoError(t, restore.Restore(dstOwner, bytes.NewReader(raw), RestoreOptions{IncludeProjects: true}))

	dst := dest.Organization.Query().OnlyX(dstSetup)
	require.EqualValues(t, 50, dst.Balance)
	entry := dest.OrganizationEntry.Query().OnlyX(dstSetup)
	require.Equal(t, dstActor.ID, entry.ActorID)
}

func TestOrganizationLedgerBackupRestore(t *testing.T) {
	source, backup, srcSetup, _ := organizationBackupDB(t)
	actor := source.User.Create().SetEmail("ledger-actor@example.com").SetPassword("unused").SetIsOwner(true).SaveX(srcSetup)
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
		name      string
		mutate    func([]organizationLedgerEntry)
		create    bool
		badActor  bool
		wantError string
	}{
		{name: "fresh-and-repeat", create: true},
		{name: "missing-actor", wantError: "no verifiable actor"},
		{name: "ambiguous-actor", create: true, badActor: true, wantError: "no verifiable actor"},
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
			if test.create {
				creation := actor.CreatedAt
				if test.badActor {
					creation = creation.AddDate(0, 0, 1)
				}
				dstActor = dest.User.Create().SetEmail(actor.Email).SetPassword("unused").SetCreatedAt(creation).SaveX(dstSetup)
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
