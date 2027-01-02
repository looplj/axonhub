// 职责: 验证按 token 预留、证据检查、结算和恢复。
//
// 关联文件:
//
//	internal/server/biz/organization_token_settlement.go
//	internal/server/biz/organization_billing.go
package biz

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/request"
)

func TestOrganizationTokenSettlement(t *testing.T) {
	for _, scenario := range []string{"valid", "missing", "duplicate", "wrong channel", "wrong model", "inconsistent", "over bound"} {
		t.Run(scenario, func(t *testing.T) {
			f, in := setupReservation(t)
			tariff := TokenTariff{InputUnit: 2, OutputUnit: 5, MaxTokens: 10}
			policy := BillingPolicy{EnableInference: true, TokenTariffs: map[string]TokenTariff{"model": tariff}}
			require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, policy))
			req := &ent.Request{ID: 123, ProjectID: f.first, ChannelID: 7, CreatedAt: time.Now().UTC()}
			in.ReservationID = gatewayReference(req)
			row, err := f.service.Reserve(f.member, in)
			require.NoError(t, err)
			require.EqualValues(t, 50, row.Amount)
			require.Equal(t, tokenQuotaScope, row.QuotaScope)
			require.EqualValues(t, 50, f.db.Organization.GetX(f.setup, f.org).HeldBalance)

			changed := BillingPolicy{TokenTariffs: map[string]TokenTariff{"model": {InputUnit: 3, OutputUnit: 5, MaxTokens: 10}}}
			require.Error(t, f.service.SetBillingPolicy(f.owner, f.org, changed))
			require.NoError(t, f.service.StartReservation(f.member, in))
			require.Error(t, f.service.Settle(f.member, f.org, in.ReservationID))

			if scenario != "missing" {
				channel, model, input, output, total := 7, "model", int64(4), int64(3), int64(7)
				switch scenario {
				case "wrong channel":
					channel = 8
				case "wrong model":
					model = "other"
				case "inconsistent":
					total = 8
				case "over bound":
					total, output = 11, 7
				}
				create := func() {
					f.db.UsageLog.Create().SetRequestID(req.ID).SetProjectID(f.first).SetChannelID(channel).
						SetModelID(model).SetPromptTokens(input).SetCompletionTokens(output).SetTotalTokens(total).SaveX(f.setup)
				}
				create()
				if scenario == "duplicate" {
					create()
				}
			}
			requests := &RequestService{AbstractService: f.service.AbstractService, organizations: f.service}
			for range 2 {
				require.NoError(t, requests.finishOperation(f.member, req, request.StatusCompleted, "response", true))
			}
			current := f.db.OrganizationReservation.GetX(f.setup, row.ID)
			wallet := f.db.Organization.GetX(f.setup, f.org)
			if scenario == "valid" {
				require.Equal(t, organizationreservation.StatusSettled, current.Status)
				require.EqualValues(t, 23, current.SettledAmount)
				require.Zero(t, wallet.HeldBalance)
				require.EqualValues(t, 77, wallet.Balance)
				require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, changed))
			} else {
				require.Equal(t, organizationreservation.StatusReview, current.Status)
				require.Zero(t, current.SettledAmount)
				require.EqualValues(t, 50, wallet.HeldBalance)
				require.EqualValues(t, 100, wallet.Balance)
				require.Error(t, f.service.ResolveReservation(f.owner, f.org, in.ReservationID, "success", "operator"))
				require.Error(t, f.service.SetBillingPolicy(f.owner, f.org, changed))
				require.NoError(t, f.service.ResolveReservation(f.owner, f.org, in.ReservationID, "unbilled", "operator"))
				require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, changed))
			}
		})
	}
}

func TestOrganizationTokenCheckpointRecovery(t *testing.T) {
	f, in := setupReservation(t)
	policy := BillingPolicy{TokenTariffs: map[string]TokenTariff{"model": {InputUnit: 2, OutputUnit: 5, MaxTokens: 10}}}
	require.NoError(t, f.service.SetBillingPolicy(f.owner, f.org, policy))
	req := &ent.Request{ID: 124, ProjectID: f.first, ChannelID: 7, CreatedAt: time.Now().UTC()}
	in.ReservationID = gatewayReference(req)
	row, err := f.service.Reserve(f.member, in)
	require.NoError(t, err)
	require.NoError(t, f.service.StartReservation(f.member, in))
	log := f.db.UsageLog.Create().SetRequestID(req.ID).SetProjectID(f.first).SetChannelID(7).
		SetModelID("model").SetPromptTokens(4).SetCompletionTokens(3).SetTotalTokens(7).SaveX(f.setup)
	ready, err := f.service.checkpointTokenUsage(f.member, f.org, in.ReservationID, req, "response")
	require.NoError(t, err)
	require.True(t, ready)
	// Recovery uses the recorded charge even if the original usage is later changed.
	f.db.UsageLog.UpdateOneID(log.ID).SetPromptTokens(9).ExecX(f.setup)
	require.NoError(t, f.service.RecoverReservation(f.member, f.org, in.ReservationID))
	require.NoError(t, f.service.RecoverReservation(f.member, f.org, in.ReservationID))
	current := f.db.OrganizationReservation.GetX(f.setup, row.ID)
	require.Equal(t, organizationreservation.StatusSettled, current.Status)
	require.EqualValues(t, 23, current.SettledAmount)
	require.EqualValues(t, 77, f.db.Organization.GetX(f.setup, f.org).Balance)
}
