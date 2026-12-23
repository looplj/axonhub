// 职责: 验证 dl.new 渠道额度解析、URL 构建与纯展示路由行为。
// 关联文件:
//   internal/server/biz/provider_quota/dlnew_checker.go
//   internal/server/biz/provider_quota/neuralwatt_checker_test.go

package provider_quota

import (
	"context"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
)

// All reset timestamps are future-dated: normalization discards past resets.
const dlNewHappyPathBody = `{
	"week": {"start": "2100-01-01T00:00:00Z", "resetsAt": "2100-02-01T00:00:00Z"},
	"totals": {"requests": 42, "counted_tokens": 12345, "output": 6789},
	"models": [
		{"model": "model-a", "limit": {"countedTokensPerWeek": 1000, "countedUsed": 310, "percent": 31, "resetsAt": "2100-02-01T00:00:00Z", "state": "ok"}},
		{"model": "model-b", "limit": {"countedTokensPerWeek": 2000, "countedUsed": 1700, "percent": 85, "resetsAt": "2100-01-25T00:00:00Z", "state": "warning"}},
		{"model": "model-c", "limit": {"countedTokensPerWeek": 500, "countedUsed": 500, "percent": 100, "resetsAt": "2100-02-01T00:00:00Z", "state": "used_up"}}
	],
	"plan": "pro",
	"plansEnforced": true,
	"cachedTokenWeight": 0.5
}`

func dlNewCheckerClient(t *testing.T, body string) *DLNewQuotaChecker {
	t.Helper()
	httpClient := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "https://api.dl.new/v1/usage", req.URL.String())
			require.Equal(t, "Bearer test-api-key", req.Header.Get("Authorization"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(body)),
			}, nil
		}),
	})
	return NewDLNewQuotaChecker(httpClient)
}

func TestDLNew_CheckQuota_HappyPath(t *testing.T) {
	checker := dlNewCheckerClient(t, dlNewHappyPathBody)

	quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{APIKey: "test-api-key"},
	})
	require.NoError(t, err)
	require.Equal(t, "dl_new", quota.ProviderType)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)

	require.Len(t, quota.Limits, 3)
	require.Equal(t, QuotaLimitTypeModelLimit, quota.Limits[0].Type)
	require.Equal(t, "model-a", quota.Limits[0].Window)
	require.InDelta(t, 0.31, quota.Limits[0].UsageRatio, 1e-9)
	require.Equal(t, "available", quota.Limits[0].Status)
	require.True(t, quota.Limits[0].Ready)
	require.Nil(t, quota.Limits[0].PeriodStart)

	require.Equal(t, "model-b", quota.Limits[1].Window)
	require.InDelta(t, 0.85, quota.Limits[1].UsageRatio, 1e-9)
	require.Equal(t, "warning", quota.Limits[1].Status)
	require.True(t, quota.Limits[1].Ready)
	require.Nil(t, quota.Limits[1].PeriodStart)

	require.Equal(t, "model-c", quota.Limits[2].Window)
	require.InDelta(t, 1.0, quota.Limits[2].UsageRatio, 1e-9)
	require.Equal(t, "exhausted", quota.Limits[2].Status)
	require.False(t, quota.Limits[2].Ready)
	require.Nil(t, quota.Limits[2].PeriodStart)

	// The overall reset is the weekly reset, not the earlier model reset.
	require.NotNil(t, quota.NextResetAt)
	weeklyReset, err := time.Parse(time.RFC3339, "2100-02-01T00:00:00Z")
	require.NoError(t, err)
	require.Equal(t, weeklyReset, *quota.NextResetAt)

	require.Contains(t, quota.RawData, "plan")
	require.Equal(t, "pro", quota.RawData["plan"])

	models, ok := quota.RawData["models"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, models, 3)
	require.Equal(t, "model-a", models[0]["model"])
}

func TestDLNew_CheckQuota_PartialModelRowSkipped(t *testing.T) {
	body := `{
		"week": {"start": "2100-01-01T00:00:00Z", "resetsAt": "2100-02-01T00:00:00Z"},
		"models": [
			{"model": "example", "limit": {"state": "ok"}},
			{"model": "model-a", "limit": {"percent": 31, "state": "ok", "resetsAt": "2100-02-01T00:00:00Z"}}
		]
	}`
	// (Timestamps are future-dated; see dlNewHappyPathBody.)
	checker := dlNewCheckerClient(t, body)

	quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{APIKey: "test-api-key"},
	})
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)

	// The partial row (no percent) is skipped; the usable row still parses.
	require.Len(t, quota.Limits, 1)
	require.Equal(t, "model-a", quota.Limits[0].Window)
	require.InDelta(t, 0.31, quota.Limits[0].UsageRatio, 1e-9)

	// The raw models array keeps both rows, including the partial one.
	models, ok := quota.RawData["models"].([]map[string]any)
	require.True(t, ok)
	require.Len(t, models, 2)
	require.Equal(t, "example", models[0]["model"])
}

func TestDLNew_CheckQuota_MissingCredentials(t *testing.T) {
	checker := NewDLNewQuotaChecker(httpclient.NewHttpClient())

	_, err := checker.CheckQuota(context.Background(), &ent.Channel{})
	require.Error(t, err)
	require.Contains(t, err.Error(), "channel has no API key")
}

func TestDLNew_SupportsChannel(t *testing.T) {
	checker := NewDLNewQuotaChecker(nil)

	require.True(t, checker.SupportsChannel(&ent.Channel{
		Type:    channel.TypeOpenai,
		BaseURL: "https://api.dl.new",
	}))
	require.True(t, checker.SupportsChannel(&ent.Channel{
		Type:    channel.TypeOpenaiResponses,
		BaseURL: "https://api.dl.new",
	}))
	require.False(t, checker.SupportsChannel(&ent.Channel{
		Type:    channel.TypeOpenai,
		BaseURL: "https://api.neuralwatt.com",
	}))
	require.False(t, checker.SupportsChannel(&ent.Channel{
		Type:    channel.TypeClaudecode,
		BaseURL: "https://api.dl.new",
	}))
}

func TestDLNew_BuildQuotaURL(t *testing.T) {
	require.Equal(t, "https://api.dl.new/v1/usage", buildDLNewQuotaURL("https://api.dl.new"))
	require.Equal(t, "https://api.dl.new/v1/usage", buildDLNewQuotaURL("http://api.dl.new"))
	// The port is preserved (parsed.Host includes it), mirroring
	// buildNeuralWattQuotaURL.
	require.Equal(t, "https://api.dl.new:443/v1/usage", buildDLNewQuotaURL("https://api.dl.new:443"))
	require.Equal(t, "https://api.dl.new/v1/usage", buildDLNewQuotaURL(""))
}

func TestDLNew_RoutingStaysOpenWithDisplayOnlyLimits(t *testing.T) {
	checker := dlNewCheckerClient(t, dlNewHappyPathBody)

	quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{APIKey: "test-api-key"},
	})
	require.NoError(t, err)

	// The fixture carries a warning row and an earlier model reset, so a
	// missing displayOnlyLimitTypes entry would downgrade the channel status
	// or close routing. Both modalities must stay open.
	now := time.Now()
	state, _ := EvaluateQuotaRouting(quota.Limits, quota.Status, QuotaLimitTypeToken, now)
	require.Equal(t, RoutingOpen, state)
	state, _ = EvaluateQuotaRouting(quota.Limits, quota.Status, QuotaLimitTypeImage, now)
	require.Equal(t, RoutingOpen, state)
}
