// 职责: 分页导出组织流水并在事务中验证和还原整数余额。
// 关联文件:
//   internal/server/backup/organizations.go
//   internal/server/backup/restore.go
//   internal/server/biz/organization_wallet.go
// 注意事项: 数字用户标识不能跨实例使用；流水执行顺序和每笔余额都必须与备份相符。

package backup

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"math"
	"os"
	"regexp"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organizationentry"
	"github.com/looplj/axonhub/internal/ent/schema/schematype"
	"github.com/looplj/axonhub/internal/ent/user"
)

type organizationLedgerEntry struct {
	ID             int                    `json:"id"`
	OrganizationID int                    `json:"organization_id"`
	ActorEmail     string                 `json:"actor_email"`
	ActorCreatedAt time.Time              `json:"actor_created_at"`
	Reference      string                 `json:"reference"`
	Kind           organizationentry.Kind `json:"kind"`
	Amount         int64                  `json:"amount"`
	Balance        int64                  `json:"balance"`
	CreatedAt      time.Time              `json:"created_at"`
	UpdatedAt      time.Time              `json:"updated_at"`
}

func streamOrganizationLedger(ctx context.Context, db *ent.Client, o *objWriter) error {
	var actors map[int]*ent.User
	return streamArrayField(o, "organization_entries", true, true,
		func(cursor int) ([]*ent.OrganizationEntry, int, error) {
			rows, err := db.OrganizationEntry.Query().Where(organizationentry.IDGT(cursor)).
				Order(ent.Asc(organizationentry.FieldID)).Limit(backupBatchSize).All(ctx)
			if err != nil || len(rows) == 0 {
				return rows, cursor, err
			}
			ids := make([]int, 0, len(rows))
			for _, row := range rows {
				ids = append(ids, row.ActorID)
			}
			// Retained actor rows may be soft deleted after the entry was written.
			users, err := db.User.Query().Where(user.IDIn(ids...)).
				Select(user.FieldID, user.FieldEmail, user.FieldCreatedAt).All(schematype.SkipSoftDelete(ctx))
			actors = make(map[int]*ent.User, len(users))
			for _, actor := range users {
				actors[actor.ID] = actor
			}
			return rows, rows[len(rows)-1].ID, err
		},
		func(row *ent.OrganizationEntry) ([]byte, bool, error) {
			actor := actors[row.ActorID]
			if actor == nil {
				return nil, false, fmt.Errorf("cannot export ledger entry %d without a verifiable actor", row.ID)
			}
			data, err := json.Marshal(organizationLedgerEntry{
				ID: row.ID, OrganizationID: row.OrganizationID, ActorEmail: actor.Email, ActorCreatedAt: actor.CreatedAt,
				Reference: row.Reference, Kind: row.Kind, Amount: row.Amount, Balance: row.Balance,
				CreatedAt: row.CreatedAt, UpdatedAt: row.UpdatedAt,
			})
			return data, true, err
		},
	)
}

// decodeBackup spools ledger entries independently of JSON field order. Other
// backup fields retain their existing representation.
func decodeBackup(data io.Reader, includeProjects bool) (_ BackupData, _ io.ReadSeeker, _ func(), err error) {
	dec := json.NewDecoder(data)
	open, err := dec.Token()
	if err != nil || open != json.Delim('{') {
		return BackupData{}, nil, nil, fmt.Errorf("invalid backup object")
	}
	var backup BackupData
	fields := map[string]any{
		"version": &backup.Version, "timestamp": &backup.Timestamp,
		"system_configs": &backup.SystemConfigs, "projects": &backup.Projects,
		"organizations": &backup.Organizations, "organization_projects": &backup.OrganizationLinks,
		"channels": &backup.Channels, "models": &backup.Models, "channel_model_prices": &backup.ChannelModelPrices,
		"api_keys": &backup.APIKeys, "usage_requests": &backup.UsageRequests, "usage_logs": &backup.UsageLogs,
	}
	var file *os.File
	cleanup := func() {
		if file != nil {
			_ = file.Close()
			_ = os.Remove(file.Name())
		}
	}
	defer func() {
		if err != nil {
			cleanup()
		}
	}()
	for dec.More() {
		key, err := dec.Token()
		if err != nil {
			return BackupData{}, nil, nil, err
		}
		name, ok := key.(string)
		if !ok {
			return BackupData{}, nil, nil, fmt.Errorf("expected a backup object key")
		}
		if name == "organization_entries" {
			if file != nil {
				return BackupData{}, nil, nil, fmt.Errorf("duplicate organization ledger section")
			}
			if !includeProjects {
				if err := skipBackupValue(dec); err != nil {
					return BackupData{}, nil, nil, err
				}
				continue
			}
			open, err := dec.Token()
			if err != nil || open != json.Delim('[') {
				return BackupData{}, nil, nil, fmt.Errorf("invalid organization ledger array")
			}
			file, err = os.CreateTemp("", "axonhub-restore-ledger-*")
			if err != nil {
				return BackupData{}, nil, nil, err
			}
			enc := json.NewEncoder(file)
			for dec.More() {
				var entry organizationLedgerEntry
				if err := dec.Decode(&entry); err != nil {
					return BackupData{}, nil, nil, err
				}
				if err := enc.Encode(entry); err != nil {
					return BackupData{}, nil, nil, err
				}
			}
			if _, err := dec.Token(); err != nil {
				return BackupData{}, nil, nil, err
			}
			continue
		}
		if target, ok := fields[name]; ok {
			err = dec.Decode(target)
		} else {
			err = skipBackupValue(dec)
		}
		if err != nil {
			return BackupData{}, nil, nil, err
		}
	}
	if _, err := dec.Token(); err != nil {
		return BackupData{}, nil, nil, err
	}
	if _, err := dec.Token(); err != io.EOF {
		return BackupData{}, nil, nil, fmt.Errorf("unexpected trailing data after backup")
	}
	if file == nil {
		return backup, nil, cleanup, nil
	}
	if _, err := file.Seek(0, io.SeekStart); err != nil {
		return BackupData{}, nil, nil, err
	}
	return backup, file, cleanup, nil
}

func skipBackupValue(dec *json.Decoder) error {
	for depth := 0; ; {
		token, err := dec.Token()
		if err != nil {
			return err
		}
		switch token {
		case json.Delim('{'), json.Delim('['):
			depth++
		case json.Delim('}'), json.Delim(']'):
			depth--
		}
		if depth == 0 {
			return nil
		}
	}
}

func identity(email string, created time.Time) OrganizationIdentity {
	return OrganizationIdentity{Email: email, CreatedAt: created.UTC().Truncate(time.Microsecond)}
}

// Resolve once per source identity so every policy and debit uses the same account.
func (backup *BackupData) resolveOrganizationUsers(ctx context.Context, db *ent.Client, ledger io.ReadSeeker, opts RestoreOptions) error {
	backup.resolvedActors = make(map[OrganizationIdentity]int)
	destinations := make(map[int]OrganizationIdentity)
	bind := func(source OrganizationIdentity, id int) error {
		if source.Email == "" || source.CreatedAt.IsZero() || id <= 0 || backup.resolvedActors[source] != 0 || destinations[id].Email != "" {
			return fmt.Errorf("invalid or ambiguous organization user mapping")
		}
		backup.resolvedActors[source], destinations[id] = id, source
		return nil
	}
	for source, id := range opts.OrganizationUserIDs {
		if _, err := db.User.Get(ctx, id); err != nil {
			return fmt.Errorf("invalid destination organization user %d: %w", id, err)
		}
		if err := bind(identity(source.Email, source.CreatedAt), id); err != nil {
			return err
		}
	}
	// Resolve explicit email pairs against active destination accounts. Keep them
	// separate from the backup so an uploaded file cannot request reassignment.
	byEmail := make(map[string]int, len(opts.OrganizationUserMappings))
	for _, m := range opts.OrganizationUserMappings {
		if m == nil || strings.TrimSpace(m.SourceEmail) == "" || strings.TrimSpace(m.DestinationEmail) == "" || byEmail[m.SourceEmail] != 0 {
			return fmt.Errorf("invalid or duplicate organization user mapping")
		}
		target, err := db.User.Query().Where(user.EmailEQ(m.DestinationEmail), user.StatusEQ(user.StatusActivated), user.DeletedAtEQ(0)).Select(user.FieldID, user.FieldEmail).Only(ctx)
		if err != nil {
			return fmt.Errorf("resolve destination account %q: %w", m.DestinationEmail, err)
		}
		if target.Email != m.DestinationEmail {
			return fmt.Errorf("destination email must match exactly")
		}
		byEmail[m.SourceEmail] = target.ID
	}
	used := make(map[string]OrganizationIdentity)
	resolve := func(entry organizationLedgerEntry) (int, error) {
		key := identity(entry.ActorEmail, entry.ActorCreatedAt)
		if target := byEmail[key.Email]; target != 0 {
			if previous, ok := used[key.Email]; ok {
				if previous != key {
					return 0, fmt.Errorf("ambiguous source account %q", key.Email)
				}
				return target, nil
			}
			used[key.Email] = key
			return target, bind(key, target)
		}
		if id := backup.resolvedActors[key]; id != 0 {
			return id, nil
		}
		actor, err := findOrganizationLedgerActor(ctx, db, entry)
		if err != nil {
			return 0, err
		}
		return actor.ID, bind(key, actor.ID)
	}
	for i := range backup.Organizations {
		org := &backup.Organizations[i]
		if err := org.remapMembers(resolve); err != nil {
			return fmt.Errorf("organization %q: %w", org.Name, err)
		}
	}
	if ledger == nil {
		if len(used) != len(byEmail) {
			return fmt.Errorf("unused organization user mapping")
		}
		return nil
	}
	dec := json.NewDecoder(ledger)
	for {
		var entry organizationLedgerEntry
		if err := dec.Decode(&entry); err == io.EOF {
			break
		} else if err != nil {
			return err
		}
		if _, err := resolve(entry); err != nil {
			return err
		}
	}
	if len(used) != len(byEmail) {
		return fmt.Errorf("unused organization user mapping")
	}
	_, err := ledger.Seek(0, io.SeekStart)
	return err
}

type ledgerRestoreState struct {
	source      BackupOrganization
	destination *ent.Organization
	balance     int64
	cursor      int
	importing   bool
}

var ledgerReference = regexp.MustCompile(`^[a-z0-9][a-z0-9._:-]{0,95}$`)

func restoreOrganizationLedger(ctx context.Context, db *ent.Client, sources []BackupOrganization,
	organizations map[int]*ent.Organization, ledger io.Reader, actors map[OrganizationIdentity]int,
) error {
	wallets := make(map[int]*ledgerRestoreState, len(sources))
	for _, src := range sources {
		if src.Balance == nil {
			continue
		}
		dst, err := db.Organization.UpdateOneID(organizations[src.ID].ID).AddBalance(0).SetUpdatedAt(src.UpdatedAt).Save(ctx)
		if err != nil {
			return err
		}
		hasEntries, err := db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(dst.ID)).Exist(ctx)
		if err != nil {
			return err
		}
		wallets[src.ID] = &ledgerRestoreState{source: src, destination: dst, importing: !hasEntries && dst.Balance == 0}
	}

	if ledger != nil {
		dec := json.NewDecoder(ledger)
		for cursor := 0; ; {
			var entry organizationLedgerEntry
			err := dec.Decode(&entry)
			if err == io.EOF {
				break
			}
			if err != nil {
				return err
			}
			wallet := wallets[entry.OrganizationID]
			if entry.ID <= cursor || wallet == nil {
				return fmt.Errorf("invalid ledger order or unknown organization")
			}
			if err := wallet.restoreEntry(ctx, db, entry, actors[identity(entry.ActorEmail, entry.ActorCreatedAt)]); err != nil {
				return err
			}
			cursor = entry.ID
		}
	}

	for _, wallet := range wallets {
		if wallet.balance != *wallet.source.Balance {
			return fmt.Errorf("backup balance for %q does not match the ledger", wallet.source.Name)
		}
		if wallet.importing {
			if err := db.Organization.UpdateOneID(wallet.destination.ID).SetBalance(wallet.balance).
				SetUpdatedAt(wallet.source.UpdatedAt).Exec(ctx); err != nil {
				return err
			}
			continue
		}
		more, err := db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(wallet.destination.ID),
			organizationentry.IDGT(wallet.cursor)).Exist(ctx)
		if err != nil {
			return err
		}
		if wallet.destination.Balance != wallet.balance || more {
			return fmt.Errorf("existing wallet for %q differs from backup", wallet.source.Name)
		}
	}
	return nil
}

func (w *ledgerRestoreState) restoreEntry(ctx context.Context, db *ent.Client, entry organizationLedgerEntry, actorID int) error {
	if !ledgerReference.MatchString(entry.Reference) || entry.Amount <= 0 ||
		entry.CreatedAt.IsZero() || entry.UpdatedAt.Before(entry.CreatedAt) {
		return fmt.Errorf("invalid ledger entry %d", entry.ID)
	}
	switch entry.Kind {
	case organizationentry.KindCredit:
		if entry.Amount > math.MaxInt64-w.balance {
			return fmt.Errorf("ledger balance overflow at entry %d", entry.ID)
		}
		w.balance += entry.Amount
	case organizationentry.KindDebit:
		if entry.Amount > w.balance {
			return fmt.Errorf("ledger balance underflow at entry %d", entry.ID)
		}
		w.balance -= entry.Amount
	default:
		return fmt.Errorf("invalid ledger kind at entry %d", entry.ID)
	}
	if entry.Balance != w.balance {
		return fmt.Errorf("invalid running balance at ledger entry %d", entry.ID)
	}
	if actorID <= 0 {
		return fmt.Errorf("unmapped actor for ledger entry %d", entry.ID)
	}
	if w.importing {
		return db.OrganizationEntry.Create().SetOrganizationID(w.destination.ID).SetActorID(actorID).
			SetReference(entry.Reference).SetKind(entry.Kind).SetAmount(entry.Amount).SetBalance(entry.Balance).
			SetCreatedAt(entry.CreatedAt).SetUpdatedAt(entry.UpdatedAt).Exec(ctx)
	}
	existing, err := db.OrganizationEntry.Query().Where(organizationentry.OrganizationIDEQ(w.destination.ID),
		organizationentry.IDGT(w.cursor)).Order(ent.Asc(organizationentry.FieldID)).First(ctx)
	if ent.IsNotFound(err) {
		return fmt.Errorf("existing ledger for %q differs from backup", w.source.Name)
	}
	if err != nil {
		return err
	}
	if existing.Reference != entry.Reference || existing.ActorID != actorID || existing.Kind != entry.Kind ||
		existing.Amount != entry.Amount || existing.Balance != entry.Balance ||
		!sameBackupIdentityTime(existing.CreatedAt, entry.CreatedAt) || !sameBackupIdentityTime(existing.UpdatedAt, entry.UpdatedAt) {
		return fmt.Errorf("existing ledger for %q differs from backup", w.source.Name)
	}
	w.cursor = existing.ID
	return nil
}

// findOrganizationLedgerActor filters the indexed email candidates in batches.
// SQLite timestamp text can vary by format and time zone. Compare decoded times at backup precision.
func findOrganizationLedgerActor(ctx context.Context, db *ent.Client, entry organizationLedgerEntry) (*ent.User, error) {
	ctx = schematype.SkipSoftDelete(ctx)
	query := db.User.Query().Where(user.EmailEQ(entry.ActorEmail)).
		Order(ent.Asc(user.FieldID)).Limit(backupBatchSize)
	var actor *ent.User
	for page := query.Clone(); ; {
		candidates, err := page.Select(user.FieldID, user.FieldEmail, user.FieldCreatedAt).All(ctx)
		if err != nil {
			return nil, err
		}
		for _, candidate := range candidates {
			if candidate.Email != entry.ActorEmail || !sameBackupIdentityTime(candidate.CreatedAt, entry.ActorCreatedAt) {
				continue
			}
			if actor != nil {
				return nil, fmt.Errorf("no verifiable actor for ledger entry %d: multiple matching accounts", entry.ID)
			}
			actor = candidate
		}
		if len(candidates) < backupBatchSize {
			break
		}
		page = query.Clone().Where(user.IDGT(candidates[len(candidates)-1].ID))
	}
	if actor == nil {
		return nil, fmt.Errorf("no verifiable actor for ledger entry %d: map source user %q created at %s in the project restore settings", entry.ID, entry.ActorEmail, entry.ActorCreatedAt.UTC().Format(time.RFC3339Nano))
	}
	return actor, nil
}
