// 职责: 使用持久化请求用量为按 token 预留记录结算凭据。
//
// 关联文件:
//
//	internal/server/biz/organization_token_pricing.go
//	internal/server/biz/organization_inference.go
//	internal/server/biz/organization_billing.go
//
// 注意事项:
//
//	未获得唯一且完整的匹配用量时保留预留供人工处理。
package biz

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"

	"github.com/looplj/axonhub/internal/ent"
	r "github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

const tokenQuotaScope = "token_v1"

// checkpointTokenUsage records the charge together with the evidence, so recovery
// never has to infer a charge from mutable logs or a later tariff.
func (s *OrganizationService) checkpointTokenUsage(ctx context.Context, org int, id string, req *ent.Request, external string) (bool, error) {
	ready := false
	err := s.withWallet(ctx, org, func(host context.Context, db *ent.Client, o *ent.Organization) error {
		row, err := reservationByID(host, db, org, id)
		if err != nil {
			return err
		}
		if row.Status == r.StatusSettled || row.Status == r.StatusReleased || row.Status == r.StatusReview {
			return nil
		}
		if row.QuotaScope != tokenQuotaScope || row.Status != r.StatusStarted ||
			(row.Operation != "chat" && row.Operation != "stream_chat") {
			return xerrors.ValidationError("invalid token reservation")
		}
		review := func() error {
			return db.OrganizationReservation.UpdateOne(row).SetStatus(r.StatusReview).Exec(host)
		}
		if req == nil || req.ID <= 0 || req.ChannelID <= 0 || req.ProjectID != row.ProjectID ||
			req.APIKeyID != row.APIKeyID || gatewayReference(req) != id ||
			(req.UserID != nil && *req.UserID != row.MemberID) {
			return review()
		}
		// Multiple logs can indicate retries or duplicate persistence. Never sum or
		// pick one without an unambiguous execution identity.
		logs, err := db.UsageLog.Query().Where(usagelog.RequestIDEQ(req.ID)).Limit(2).All(host)
		if err != nil {
			return err
		}
		if len(logs) != 1 {
			return review()
		}
		usage := logs[0]
		if usage.ProjectID != row.ProjectID || usage.APIKeyID != row.APIKeyID ||
			usage.ChannelID != req.ChannelID || usage.ModelID != row.Model {
			return review()
		}
		var policy BillingPolicy
		if err := decodeBillingPolicy(o.BillingPolicy, &policy); err != nil {
			return err
		}
		tariff, ok := policy.TokenTariffs[row.Model]
		maximum, err := tariff.MaximumUnits()
		if !ok || err != nil || maximum != row.Amount || row.PriceSnapshot != maximum {
			return review()
		}
		amount, err := tariff.QuoteUnits(TokenUsage{
			Input: usage.PromptTokens, Output: usage.CompletionTokens, Total: usage.TotalTokens,
		})
		// Both counters must be present and positive. Ent defaults cannot distinguish
		// an omitted counter from an explicit zero, so incomplete evidence stays in review.
		if usage.PromptTokens <= 0 || usage.CompletionTokens <= 0 || err != nil || amount <= 0 || amount > row.Amount {
			return review()
		}
		proof := fmt.Sprintf("%s:%s:%d:%d:%d:%d:%d:%d:%s", id, row.Operation, req.ChannelID,
			usage.ID, usage.PromptTokens, usage.CompletionTokens, usage.TotalTokens, amount, external)
		digest := sha256.Sum256([]byte(proof))
		fingerprint := hex.EncodeToString(digest[:])
		if row.ProviderEvidence != "" {
			if row.ProviderEvidence != fingerprint || row.Outcome != "success" || row.SettledAmount != amount {
				return review()
			}
			ready = true
			return nil
		}
		if err := db.OrganizationReservation.UpdateOne(row).SetProviderEvidence(fingerprint).
			SetOutcome("success").SetSettledAmount(amount).Exec(host); err != nil {
			return err
		}
		ready = true
		return nil
	})
	return ready, err
}
