package biz

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/providerquotastatus"
	"github.com/looplj/axonhub/llm/httpclient"
)

type quotaCheckGroup struct {
	channels   []*ent.Channel
	accountKey string

	// suppressWebhooks skips the quota state transition webhook for this
	// group's refresh, saving the status as-is. ResetChannelQuotaNow sets
	// it when the reload of the channel after the reset fails: the previous
	// edge from before the reset is stale, so a re-emit of a transition
	// (e.g. exhausted → available) that has already been fired would be
	// a duplicate. The guard is only against duplicates — saveQuotaStatus
	// recomputes the transition against that last known status, and it
	// fires when there genuinely is one (e.g. the new check reports a
	// transition away from the stale status).
	suppressWebhooks bool
}

type quotaCheckGroupKey struct {
	accountKey string
	proxy      httpclient.ProxyConfig
	hasProxy   bool
}

func quotaAccountKey(providerType string, ch *ent.Channel) string {
	if providerType != "zenmux" {
		return ""
	}

	managementKey := strings.TrimSpace(ch.Credentials.ManagementAPIKey)
	if managementKey == "" {
		return ""
	}

	digest := sha256.Sum256([]byte(providerType + ":" + managementKey))
	return hex.EncodeToString(digest[:])[:16]
}

func (svc *ProviderQuotaService) groupChannelsByQuotaAccount(channels []*ent.Channel) []quotaCheckGroup {
	groups := make([]quotaCheckGroup, 0, len(channels))
	groupIndexes := make(map[quotaCheckGroupKey]int)

	for _, ch := range channels {
		accountKey := quotaAccountKey(svc.getProviderType(ch), ch)
		if accountKey == "" {
			groups = append(groups, quotaCheckGroup{channels: []*ent.Channel{ch}})
			continue
		}

		groupKey := newQuotaCheckGroupKey(accountKey, ch)
		if index, ok := groupIndexes[groupKey]; ok {
			groups[index].channels = append(groups[index].channels, ch)
			continue
		}

		groupIndexes[groupKey] = len(groups)
		groups = append(groups, quotaCheckGroup{
			channels:   []*ent.Channel{ch},
			accountKey: accountKey,
		})
	}

	return groups
}

func newQuotaCheckGroupKey(accountKey string, ch *ent.Channel) quotaCheckGroupKey {
	key := quotaCheckGroupKey{accountKey: accountKey}
	if ch.Settings != nil && ch.Settings.Proxy != nil {
		key.proxy = *ch.Settings.Proxy
		key.hasProxy = true
	}
	return key
}

func quotaCheckGroupIsDue(group quotaCheckGroup, now time.Time) bool {
	for _, ch := range group.channels {
		status := ch.Edges.ProviderQuotaStatus
		if status == nil || !status.NextCheckAt.After(now) {
			return true
		}
		if isQuotaRecoveryProbeDue(ch, status, now) {
			return true
		}
	}
	return false
}

func isQuotaRecoveryProbeDue(ch *ent.Channel, status *ent.ProviderQuotaStatus, now time.Time) bool {
	if !isQuotaAutoDisabledChannel(ch) || status == nil || status.QuotaRecoveryDueAt == nil {
		return false
	}
	if status.LastProbeAt != nil && !status.LastProbeAt.Before(*status.QuotaRecoveryDueAt) {
		return false
	}

	recoveryProbeAt := status.QuotaRecoveryDueAt.Add(quotaRecoveryJitter(ch.ID, *status.QuotaRecoveryDueAt))
	return !recoveryProbeAt.After(now)
}

func nextQuotaGroupErrorCount(channels []*ent.Channel, providerType string) int {
	provider := providerquotastatus.ProviderType(providerType)
	previousFailures := 0

	for _, ch := range channels {
		existing := ch.Edges.ProviderQuotaStatus
		if existing == nil || existing.ProviderType != provider {
			continue
		}

		previousFailures = max(previousFailures, max(existing.ConsecutiveFailures, quotaErrorCount(existing.QuotaData)))
	}

	return nextQuotaErrorCount(previousFailures)
}
