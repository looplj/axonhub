// 职责: 解析 Vercel AI Gateway 密钥的团队归属摘要（budget_group）与主站账户风控状态（softBlock）。
// 关联文件:
//   internal/server/biz/provider_quota/vercel_checker.go
//   internal/server/biz/provider_quota/vercel_cache.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
//   .agents/rules/go-general.md
// 注意事项:
//   仅在官方默认网关 ai-gateway.vercel.sh 下启用本地 OIDC owner_id 解码或请求 api.vercel.com/v1/user 与 /v9/projects；自定义网关严禁外联主站或生成 OIDC budget_group。
//   RawData 严禁写入原始 user/team ID、邮箱或用户名，团队标识仅输出不可逆 SHA-256 摘要 vteam_<12hex>。
//   未确认密钥属于 defaultTeamId 时（含 401/403 跨团队密钥与瞬态故障），仅透传平台级全局封禁原因，防止个人 Hobby 默认团队的 FAIR_USE_LIMITS_EXCEEDED 误停跨团队 Pro 密钥。

package provider_quota

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
	"time"

	"github.com/looplj/axonhub/llm/httpclient"
)

type vercelOwnershipInspection struct {
	budgetGroup     string
	softBlocked     bool
	softBlockReason string
}

func (c *VercelQuotaChecker) inspectKeyOwnership(
	ctx context.Context,
	hc *httpclient.HttpClient,
	gatewayRoot string,
	apiKey string,
	now time.Time,
) vercelOwnershipInspection {
	if !isOfficialVercelGatewayRoot(gatewayRoot) {
		return vercelOwnershipInspection{}
	}

	if oidcTeamID := extractVercelOIDCTeamID(apiKey); oidcTeamID != "" {
		return vercelOwnershipInspection{
			budgetGroup: vercelBudgetGroup(oidcTeamID),
		}
	}

	platformRoot := strings.TrimRight(strings.TrimSpace(c.platformAPIRoot), "/")
	if platformRoot == "" {
		return vercelOwnershipInspection{}
	}

	cacheKey := vercelScopeCacheKey(gatewayRoot, apiKey)
	cachedKey := c.getKeyCacheEntry(cacheKey)
	userBody, userStatus, userErr := fetchVercelEndpoint(ctx, hc, platformRoot+vercelPlatformUserPath, apiKey)
	if userErr != nil || userStatus != http.StatusOK {
		return vercelOwnershipInspection{
			budgetGroup: cachedKey.budgetGroup,
		}
	}

	var payload struct {
		User *struct {
			UID           string          `json:"uid"`
			ID            string          `json:"id"`
			DefaultTeamID string          `json:"defaultTeamId"`
			SoftBlock     json.RawMessage `json:"softBlock"`
		} `json:"user"`
	}
	if err := json.Unmarshal(userBody, &payload); err != nil || payload.User == nil {
		return vercelOwnershipInspection{
			budgetGroup: cachedKey.budgetGroup,
		}
	}

	softBlocked, softBlockReason := parseVercelSoftBlock(payload.User.SoftBlock)
	unverifiedTeamOwnership := func() vercelOwnershipInspection {
		if softBlocked && isGlobalVercelSoftBlockReason(softBlockReason) {
			return vercelOwnershipInspection{
				softBlocked:     true,
				softBlockReason: softBlockReason,
			}
		}
		return vercelOwnershipInspection{}
	}

	defaultTeamID := strings.TrimSpace(payload.User.DefaultTeamID)
	if defaultTeamID == "" {
		c.clearTeamOwnershipCache(cacheKey, now)
		return unverifiedTeamOwnership()
	}

	if cachedKey.teamAuth != nil && cachedKey.teamAuth.teamID == defaultTeamID && cachedKey.teamAuth.isFresh(now) {
		if !cachedKey.teamAuth.authorized {
			return unverifiedTeamOwnership()
		}
		return vercelOwnershipInspection{
			budgetGroup:     vercelBudgetGroup(defaultTeamID),
			softBlocked:     softBlocked,
			softBlockReason: softBlockReason,
		}
	}

	verifyURL := platformRoot + vercelPlatformProjectsPath + "?limit=1&teamId=" + url.QueryEscape(defaultTeamID)
	_, projStatus, projErr := fetchVercelEndpoint(ctx, hc, verifyURL, apiKey)
	switch {
	case projErr == nil && projStatus == http.StatusOK:
		bg := vercelBudgetGroup(defaultTeamID)
		c.updateTeamOwnershipCache(cacheKey, defaultTeamID, true, bg, now)
		return vercelOwnershipInspection{
			budgetGroup:     bg,
			softBlocked:     softBlocked,
			softBlockReason: softBlockReason,
		}
	case projErr == nil && (projStatus == http.StatusForbidden || projStatus == http.StatusUnauthorized):
		c.updateTeamOwnershipCache(cacheKey, defaultTeamID, false, "", now)
		return unverifiedTeamOwnership()
	default:
		out := unverifiedTeamOwnership()
		if cachedKey.teamAuth == nil || cachedKey.teamAuth.teamID == defaultTeamID {
			out.budgetGroup = cachedKey.budgetGroup
		}
		return out
	}
}

func isGlobalVercelSoftBlockReason(reason string) bool {
	switch strings.ToUpper(strings.TrimSpace(reason)) {
	case "BLOCKED_FOR_PLATFORM_ABUSE", "ADMIN_SOFT_BLOCK", "ENTERPRISE_SLA_VIOLATION":
		return true
	default:
		return false
	}
}

func isOfficialVercelGatewayRoot(gatewayRoot string) bool {
	return strings.EqualFold(strings.TrimRight(strings.TrimSpace(gatewayRoot), "/"), vercelDefaultGatewayOrigin)
}

func vercelBudgetGroup(teamID string) string {
	cleaned := strings.TrimSpace(teamID)
	if cleaned == "" {
		return ""
	}
	sum := sha256.Sum256([]byte("vercel-team\x00" + cleaned))
	return "vteam_" + hex.EncodeToString(sum[:12])
}

func extractVercelOIDCTeamID(token string) string {
	parts := strings.Split(strings.TrimSpace(token), ".")
	if len(parts) != 3 {
		return ""
	}
	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return ""
	}
	var claims struct {
		Issuer  string `json:"iss"`
		OwnerID string `json:"owner_id"`
	}
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return ""
	}
	iss := strings.TrimRight(strings.TrimSpace(claims.Issuer), "/")
	if iss != "https://oidc.vercel.com" && !strings.HasPrefix(iss, "https://oidc.vercel.com/") {
		return ""
	}
	return strings.TrimSpace(claims.OwnerID)
}

func parseVercelSoftBlock(raw json.RawMessage) (bool, string) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) || bytes.Equal(trimmed, []byte("false")) {
		return false, ""
	}
	if trimmed[0] == '{' {
		var obj struct {
			Reason string `json:"reason"`
		}
		if err := json.Unmarshal(trimmed, &obj); err == nil {
			return true, sanitizeVercelEnumToken(obj.Reason)
		}
	}
	return true, ""
}
