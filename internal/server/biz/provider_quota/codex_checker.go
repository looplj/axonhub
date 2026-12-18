package provider_quota

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/transformer/openai/codex"
)

// CodexUsageResponse matches ChatGPT backend API response.
type CodexUsageResponse struct {
	PlanType            string             `json:"plan_type,omitempty"`
	RateLimit           *CodeRateLimitInfo `json:"rate_limit,omitempty"`
	CodeReviewRateLimit *CodeRateLimitInfo `json:"code_review_rate_limit,omitempty"`
	Credits             json.RawMessage    `json:"credits,omitempty"`
}

type CodeRateLimitInfo struct {
	Allowed         *bool            `json:"allowed,omitempty"`
	LimitReached    *bool            `json:"limit_reached,omitempty"`
	PrimaryWindow   *CodeUsageWindow `json:"primary_window,omitempty"`
	SecondaryWindow *CodeUsageWindow `json:"secondary_window,omitempty"`
}

type CodeUsageWindow struct {
	UsedPercent        *float64 `json:"used_percent,omitempty"`
	ResetAt            *int64   `json:"reset_at,omitempty"`
	ResetAfterSeconds  *int     `json:"reset_after_seconds,omitempty"`
	LimitWindowSeconds *int     `json:"limit_window_seconds,omitempty"`
}

type CodexResetCredit struct {
	ID        string `json:"id"`
	Status    string `json:"status"`
	ResetType string `json:"reset_type,omitempty"`
	GrantedAt string `json:"granted_at,omitempty"`
	ExpiresAt string `json:"expires_at,omitempty"`
	Title     string `json:"title,omitempty"`
}

// Expiry returns the reported expiration when it can be parsed.
func (credit CodexResetCredit) Expiry() *time.Time {
	return parseCodexResetTime(credit.ExpiresAt)
}

type CodexResetCreditsResponse struct {
	Credits        []CodexResetCredit `json:"credits"`
	AvailableCount int                `json:"available_count"`
}

type CodexResetConsumeResponse struct {
	Code         string           `json:"code"`
	WindowsReset int              `json:"windows_reset"`
	Credit       CodexResetCredit `json:"credit"`
}

type CodexQuotaChecker struct {
	httpClient *httpclient.HttpClient
}

const codexResetStatusAvailable = "available"

var _ Resetter = (*CodexQuotaChecker)(nil)

func NewCodexQuotaChecker(httpClient *httpclient.HttpClient) *CodexQuotaChecker {
	return &CodexQuotaChecker{
		httpClient: httpClient,
	}
}

func (c *CodexQuotaChecker) Reset(ctx context.Context, ch *ent.Channel) error {
	resets, err := c.ListResets(ctx, ch)
	if err != nil {
		return err
	}

	if len(resets.Resets) == 0 {
		return fmt.Errorf("no available codex reset credit")
	}

	_, err = c.consumeResetCredit(ctx, ch, resets.Resets[0].ID, uuid.NewString())
	return err
}

func (c *CodexQuotaChecker) ListResets(ctx context.Context, ch *ent.Channel) (ResetList, error) {
	credits, err := c.ListCodexResetCredits(ctx, ch)
	if err != nil {
		return ResetList{Supported: true}, err
	}

	resets := make([]Reset, 0, len(credits))
	for _, credit := range credits {
		if credit.Status != codexResetStatusAvailable {
			continue
		}

		resets = append(resets, Reset{
			ID:        credit.ID,
			Status:    credit.Status,
			Type:      credit.ResetType,
			GrantedAt: parseCodexResetTime(credit.GrantedAt),
			ExpiresAt: credit.Expiry(),
			Title:     credit.Title,
		})
	}

	return ResetList{
		Supported: true,
		Resets:    resets,
	}, nil
}

// ListCodexResetCredits returns every credit and status reported by the provider.
func (c *CodexQuotaChecker) ListCodexResetCredits(ctx context.Context, ch *ent.Channel) ([]CodexResetCredit, error) {
	accessToken, accountID, err := extractCodexCredentials(ch)
	if err != nil {
		return nil, err
	}

	httpRequest := httpclient.NewRequestBuilder().
		WithMethod("GET").
		WithURL("https://chatgpt.com/backend-api/wham/rate-limit-reset-credits").
		WithBearerToken(accessToken).
		WithHeader("ChatGPT-Account-Id", accountID).
		WithHeader("Content-Type", "application/json").
		Build()

	hc := c.httpClient
	if ch.Settings != nil && ch.Settings.Proxy != nil {
		hc = c.httpClient.WithProxy(ch.Settings.Proxy)
	}

	resp, err := hc.Do(ctx, httpRequest)
	if err != nil {
		return nil, fmt.Errorf("list codex reset credits failed: %w", err)
	}

	var result CodexResetCreditsResponse
	if err := json.Unmarshal(resp.Body, &result); err != nil {
		return nil, fmt.Errorf("failed to parse codex reset credits response: %w", err)
	}

	return result.Credits, nil
}

func parseCodexResetTime(value string) *time.Time {
	if value == "" {
		return nil
	}

	parsed, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return nil
	}

	return &parsed
}

// RedeemCodexResetCredit submits the caller's exact credit and request IDs once.
func (c *CodexQuotaChecker) RedeemCodexResetCredit(ctx context.Context, ch *ent.Channel, creditID, requestID string) (CodexResetConsumeResponse, error) {
	if strings.TrimSpace(creditID) == "" || strings.TrimSpace(requestID) == "" {
		return CodexResetConsumeResponse{}, fmt.Errorf("Codex redemption requires a credit ID and request ID")
	}

	result, err := c.consumeResetCredit(ctx, ch, creditID, requestID)
	if err != nil {
		return CodexResetConsumeResponse{}, err
	}
	if result.Code != "reset" || result.Credit.ID != creditID || result.Credit.Status != "redeemed" {
		return result, fmt.Errorf("Codex did not confirm redemption of the requested credit")
	}

	return result, nil
}

func (c *CodexQuotaChecker) consumeResetCredit(ctx context.Context, ch *ent.Channel, creditID, requestID string) (CodexResetConsumeResponse, error) {
	accessToken, accountID, err := extractCodexCredentials(ch)
	if err != nil {
		return CodexResetConsumeResponse{}, err
	}

	httpRequest := httpclient.NewRequestBuilder().
		WithMethod("POST").
		WithURL("https://chatgpt.com/backend-api/wham/rate-limit-reset-credits/consume").
		WithBearerToken(accessToken).
		WithHeader("ChatGPT-Account-Id", accountID).
		WithHeader("Content-Type", "application/json").
		WithBody(map[string]string{
			"credit_id":         creditID,
			"redeem_request_id": requestID,
		}).
		Build()

	hc := c.httpClient
	if ch.Settings != nil && ch.Settings.Proxy != nil {
		hc = c.httpClient.WithProxy(ch.Settings.Proxy)
	}

	resp, err := hc.WithRejectRedirects().Do(ctx, httpRequest)
	if err != nil {
		return CodexResetConsumeResponse{}, fmt.Errorf("consume codex reset credit failed: %w", err)
	}
	if resp.StatusCode < http.StatusOK || resp.StatusCode >= http.StatusMultipleChoices {
		return CodexResetConsumeResponse{}, fmt.Errorf("consume codex reset credit returned HTTP %d", resp.StatusCode)
	}

	var result CodexResetConsumeResponse
	if err := json.Unmarshal(resp.Body, &result); err != nil {
		return CodexResetConsumeResponse{}, fmt.Errorf("failed to parse codex reset consume response: %w", err)
	}

	return result, nil
}

func extractCodexAccessToken(ch *ent.Channel) (string, error) {
	if ch.Credentials.OAuth == nil && strings.TrimSpace(ch.Credentials.APIKey) == "" {
		return "", fmt.Errorf("channel has no credentials")
	}

	var accessToken string
	if ch.Credentials.OAuth != nil {
		accessToken = ch.Credentials.OAuth.AccessToken
	} else {
		creds, err := oauth.ParseCredentialsJSON(ch.Credentials.APIKey)
		if err != nil {
			return "", fmt.Errorf("failed to parse OAuth credentials: %w", err)
		}
		accessToken = creds.AccessToken
	}

	if accessToken == "" {
		return "", fmt.Errorf("OAuth missing access_token")
	}

	return accessToken, nil
}

func extractCodexCredentials(ch *ent.Channel) (string, string, error) {
	accessToken, err := extractCodexAccessToken(ch)
	if err != nil {
		return "", "", err
	}
	accountID := codex.ExtractChatGPTAccountIDFromJWT(accessToken)
	if accountID == "" {
		return "", "", fmt.Errorf("failed to extract ChatGPT account id from access token")
	}

	return accessToken, accountID, nil
}

// CodexResetAccountKey identifies the account and login for automatic redemption.
func CodexResetAccountKey(ch *ent.Channel) (string, error) {
	return codexResetAccountKey(ch, false)
}

// CodexManualResetAccountKey also supports legacy credentials with only an account ID.
func CodexManualResetAccountKey(ch *ent.Channel) (string, error) {
	return codexResetAccountKey(ch, true)
}

// CodexResetProviderAccountKey scopes a credit to its upstream account.
func CodexResetProviderAccountKey(ch *ent.Channel) (string, error) {
	_, accountID, err := extractCodexCredentials(ch)
	if err != nil {
		return "", err
	}
	return codexResetProviderAccountKey(accountID), nil
}

func codexResetProviderAccountKey(accountID string) string {
	key := fmt.Appendf(nil, "codex-reset-account %q", accountID)
	return fmt.Sprintf("%x", sha256.Sum256(key))
}

func codexResetAccountKey(ch *ent.Channel, legacy bool) (string, error) {
	claims, err := readCodexResetJWT(ch)
	if err != nil {
		return "", err
	}

	auth, _ := claims["https://api.openai.com/auth"].(map[string]any)
	accountID, _ := auth["chatgpt_account_id"].(string)
	if strings.TrimSpace(accountID) == "" {
		return "", fmt.Errorf("failed to extract ChatGPT account id from access token")
	}

	subject, _ := claims.GetSubject()
	userID, _ := auth["chatgpt_user_id"].(string)
	legacyUserID, _ := auth["user_id"].(string)
	for _, identity := range []string{subject, userID, legacyUserID} {
		if strings.TrimSpace(identity) != "" {
			key := fmt.Appendf(nil, "codex-reset-login %q %q", accountID, identity)
			return fmt.Sprintf("%x", sha256.Sum256(key)), nil
		}
	}

	if legacy {
		return codexResetProviderAccountKey(accountID), nil
	}
	return "", fmt.Errorf("Codex access token has no OAuth login identity")
}

// CodexResetTokenFresh checks the JWT expiry. Imported credentials may have
// a locally estimated expiration even when their JWT expiry is unknown.
func CodexResetTokenFresh(ch *ent.Channel) bool {
	claims, err := readCodexResetJWT(ch)
	if err != nil {
		return false
	}

	now := time.Now()
	expiresAt, err := claims.GetExpirationTime()
	if err != nil || expiresAt == nil || !expiresAt.After(now) {
		return false
	}

	notBefore, err := claims.GetNotBefore()
	return err == nil && (notBefore == nil || !notBefore.After(now))
}

func readCodexResetJWT(ch *ent.Channel) (jwt.MapClaims, error) {
	accessToken, err := extractCodexAccessToken(ch)
	if err != nil {
		return nil, err
	}

	// Claims scope local state. The provider authenticates upstream requests.
	claims := jwt.MapClaims{}
	if _, _, err := jwt.NewParser().ParseUnverified(accessToken, claims); err != nil {
		return nil, fmt.Errorf("failed to read Codex access token claims")
	}
	return claims, nil
}

func (c *CodexQuotaChecker) CheckQuota(ctx context.Context, ch *ent.Channel) (QuotaData, error) {
	accessToken, _, err := extractCodexCredentials(ch)
	if err != nil {
		return QuotaData{}, err
	}

	httpRequest := httpclient.NewRequestBuilder().
		WithMethod("GET").
		WithURL("https://chatgpt.com/backend-api/wham/usage").
		WithBearerToken(accessToken).
		WithHeader("Content-Type", "application/json").
		Build()

	// Use proxy-configured HTTP client if available
	hc := c.httpClient
	if ch.Settings != nil && ch.Settings.Proxy != nil {
		hc = c.httpClient.WithProxy(ch.Settings.Proxy)
	}

	resp, err := hc.Do(ctx, httpRequest)
	if err != nil {
		// The usage endpoint is OAuth-backed: a 401 means the stored credential
		// can no longer produce a trustworthy quota answer, not that this poll
		// failed transiently. Other statuses keep their ordinary check error so
		// the existing retry/keep semantics stay unchanged.
		if upstream, ok := errors.AsType[*httpclient.Error](err); ok && upstream.StatusCode == http.StatusUnauthorized {
			return QuotaData{}, errors.Join(ErrInvalidCredentials, &httpclient.Error{StatusCode: upstream.StatusCode})
		}

		return QuotaData{}, fmt.Errorf("quota request failed: %w", err)
	}

	return c.parseResponse(resp.Body)
}

// CodexQuotaHasUsage reads the current provider report for the Codex usage
// windows. Normalized window percentages can use zero for missing usage.
func CodexQuotaHasUsage(quota QuotaData) bool {
	rateLimit, _ := quota.RawData["rate_limit"].(map[string]any)
	if rateLimit["limit_reached"] == true || rateLimit["allowed"] == false {
		return true
	}

	for _, name := range []string{"primary_window", "secondary_window"} {
		window, _ := rateLimit[name].(map[string]any)
		used, ok := window["used_percent"].(float64)
		if ok && isFiniteRatio(used) && used > 0 {
			return true
		}
	}

	return false
}

// CodexResetUsageWindow is an explicitly measured window in a fresh usage response.
type CodexResetUsageWindow struct {
	UsedPercent float64
	ResetAt     *time.Time
}

// CodexResetUsageWindows keeps the provider's primary/secondary identity, even
// when their display labels match. Missing percentages cannot establish a drop.
func CodexResetUsageWindows(quota QuotaData, now time.Time) map[string]CodexResetUsageWindow {
	rateLimit, _ := quota.RawData["rate_limit"].(map[string]any)
	result := make(map[string]CodexResetUsageWindow)
	for _, name := range []string{"primary_window", "secondary_window"} {
		window, _ := rateLimit[name].(map[string]any)
		used, ok := window["used_percent"].(float64)
		if !ok || !isFiniteRatio(used) || used < 0 {
			continue
		}
		resetAt, _ := window["reset_at"].(int64)
		resetAfter, _ := window["reset_after_seconds"].(int)
		result[name] = CodexResetUsageWindow{UsedPercent: used, ResetAt: codexWindowResetAt(&CodeUsageWindow{ResetAt: &resetAt, ResetAfterSeconds: &resetAfter}, now)}
	}
	return result
}

// CodexQuotaUsageCleared requires a reported zero for every present window.
func CodexQuotaUsageCleared(quota QuotaData) bool {
	rateLimit, _ := quota.RawData["rate_limit"].(map[string]any)
	if rateLimit["limit_reached"] == true || rateLimit["allowed"] == false {
		return false
	}

	reported := false
	for _, name := range []string{"primary_window", "secondary_window"} {
		window, exists := rateLimit[name]
		if !exists {
			continue
		}
		windowData, _ := window.(map[string]any)
		used, ok := windowData["used_percent"].(float64)
		if !ok || used != 0 {
			return false
		}
		reported = true
	}

	return reported
}

func (c *CodexQuotaChecker) parseResponse(body []byte) (QuotaData, error) {
	var response CodexUsageResponse

	if err := json.Unmarshal(body, &response); err != nil {
		return QuotaData{}, fmt.Errorf("failed to parse codex usage response: %w", err)
	}

	// Convert to raw data map
	rawData := map[string]any{
		"plan_type": response.PlanType,
	}

	if response.RateLimit != nil {
		rawData["rate_limit"] = convertRateLimitToMap(response.RateLimit)
	}

	if response.CodeReviewRateLimit != nil {
		rawData["code_review_rate_limit"] = convertRateLimitToMap(response.CodeReviewRateLimit)
	}

	// Extra credits are display-only. They are neither routing limits nor quota resets.
	if credits := parseCodexCredits(response.Credits); credits != nil {
		rawData["credits"] = credits
	}

	now := time.Now()
	limits := make([]QuotaLimitStatus, 0, 2)
	if response.RateLimit != nil {
		rateLimitExhausted := codexRateLimitExhausted(response.RateLimit)
		windows := []struct {
			name  string
			value *CodeUsageWindow
		}{
			{name: QuotaWindowPrimary, value: response.RateLimit.PrimaryWindow},
			{name: QuotaWindowSecondary, value: response.RateLimit.SecondaryWindow},
		}

		for _, candidate := range windows {
			limit, ok := buildCodexQuotaLimit(candidate.name, candidate.value, rateLimitExhausted, now)
			if ok {
				limits = append(limits, limit)
			}
		}
	}

	normalizedStatus := codexAggregateStatus(response.RateLimit, limits)
	nextResetAt := codexEarliestFutureReset(limits, now)

	return NormalizeQuotaData(QuotaData{
		Status:       normalizedStatus,
		ProviderType: "codex",
		RawData:      rawData,
		NextResetAt:  nextResetAt,
		Ready:        IsReadyStatus(normalizedStatus),
		Limits:       limits,
	}), nil
}

// Decode optional fields independently so malformed credit data cannot fail a quota check.
func parseCodexCredits(raw json.RawMessage) map[string]any {
	var fields map[string]json.RawMessage
	if len(raw) == 0 || json.Unmarshal(raw, &fields) != nil || fields == nil {
		return nil
	}

	credits := make(map[string]any)
	for _, key := range []string{"has_credits", "unlimited"} {
		var flag *bool
		if json.Unmarshal(fields[key], &flag) == nil && flag != nil {
			credits[key] = *flag
		}
	}

	// Both quoted and numeric decimals must survive the JSON round trip without rounding.
	var balance json.Number
	if json.Unmarshal(fields["balance"], &balance) == nil && balance != "" {
		credits["balance"] = balance.String()
	}

	return credits
}

func codexRateLimitExhausted(rateLimit *CodeRateLimitInfo) bool {
	return rateLimit.LimitReached != nil && *rateLimit.LimitReached ||
		(rateLimit.Allowed != nil && !*rateLimit.Allowed)
}

func buildCodexQuotaLimit(name string, window *CodeUsageWindow, rateLimitExhausted bool, now time.Time) (QuotaLimitStatus, bool) {
	if window == nil {
		return QuotaLimitStatus{}, false
	}

	duration, ok := codexWindowDuration(window.LimitWindowSeconds)
	if !ok || window.UsedPercent != nil && (math.IsNaN(*window.UsedPercent) || math.IsInf(*window.UsedPercent, 0) || *window.UsedPercent < 0) {
		return QuotaLimitStatus{}, false
	}

	usageRatio := 0.0
	status := "available"
	if window.UsedPercent != nil {
		usageRatio = min(*window.UsedPercent/100, 1)
		if usageRatio >= 1 {
			status = "exhausted"
		} else if usageRatio >= WarningThresholdRatio {
			status = "warning"
		}
	}

	// The flags apply to the whole account; infer usage only when this window
	// does not report its own percentage.
	if rateLimitExhausted && window.UsedPercent == nil {
		status = "exhausted"
		usageRatio = 1
	}

	resetAt := codexWindowResetAt(window, now)
	label := NormalizeQuotaWindowLabel(duration)
	if label == "" {
		label = name
	}

	return NewTokenLimitStatus(status, usageRatio, resetAt).WithWindow(label, duration), true
}

func codexWindowDuration(seconds *int) (time.Duration, bool) {
	if seconds == nil {
		return 0, true
	}

	const maxDurationSeconds = int64(1<<63-1) / int64(time.Second)
	if *seconds <= 0 || int64(*seconds) > maxDurationSeconds {
		return 0, false
	}

	return time.Duration(*seconds) * time.Second, true
}

func codexWindowResetAt(window *CodeUsageWindow, now time.Time) *time.Time {
	if window.ResetAt != nil && *window.ResetAt > 0 {
		resetAt := time.Unix(*window.ResetAt, 0)
		return &resetAt
	}

	if resetAfter, ok := codexWindowDuration(window.ResetAfterSeconds); ok && resetAfter > 0 {
		resetAt := now.Add(resetAfter)
		return &resetAt
	}

	return nil
}

func codexAggregateStatus(rateLimit *CodeRateLimitInfo, limits []QuotaLimitStatus) string {
	status := "unknown"
	if rateLimit != nil && rateLimit.Allowed != nil && *rateLimit.Allowed {
		status = "available"
	}
	if rateLimit != nil && codexRateLimitExhausted(rateLimit) {
		status = "exhausted"
	}

	for _, limit := range limits {
		if codexStatusRank(limit.Status) > codexStatusRank(status) {
			status = limit.Status
		}
	}

	return status
}

func codexStatusRank(status string) int {
	switch status {
	case "exhausted":
		return 3
	case "warning":
		return 2
	case "available":
		return 1
	default:
		return 0
	}
}

func codexEarliestFutureReset(limits []QuotaLimitStatus, now time.Time) *time.Time {
	var earliest *time.Time
	for _, limit := range limits {
		if limit.NextResetAt == nil || !limit.NextResetAt.After(now) {
			continue
		}
		if earliest == nil || limit.NextResetAt.Before(*earliest) {
			resetAt := *limit.NextResetAt
			earliest = &resetAt
		}
	}

	return earliest
}

func (c *CodexQuotaChecker) SupportsChannel(ch *ent.Channel) bool {
	return ch.Type == channel.TypeCodex
}

func convertRateLimitToMap(rateLimit *CodeRateLimitInfo) map[string]any {
	result := make(map[string]any)

	if rateLimit.Allowed != nil {
		result["allowed"] = *rateLimit.Allowed
	}

	if rateLimit.LimitReached != nil {
		result["limit_reached"] = *rateLimit.LimitReached
	}

	if rateLimit.PrimaryWindow != nil {
		result["primary_window"] = convertWindowToMap(rateLimit.PrimaryWindow)
	}

	if rateLimit.SecondaryWindow != nil {
		result["secondary_window"] = convertWindowToMap(rateLimit.SecondaryWindow)
	}

	return result
}

func convertWindowToMap(window *CodeUsageWindow) map[string]any {
	result := make(map[string]any)
	if window.UsedPercent != nil {
		result["used_percent"] = *window.UsedPercent
	}

	if window.ResetAt != nil {
		result["reset_at"] = *window.ResetAt
	}

	if window.ResetAfterSeconds != nil {
		result["reset_after_seconds"] = *window.ResetAfterSeconds
	}

	if window.LimitWindowSeconds != nil {
		result["limit_window_seconds"] = *window.LimitWindowSeconds
	}

	return result
}
