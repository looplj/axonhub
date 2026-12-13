// 职责: 验证 API key 用量接口的时间范围、UTC 时间桶、兼容性错误处理与隔离。
// 关联文件:
//   internal/server/api/api_key.go
//   internal/server/api/api_key_usage_query.go
//   internal/server/biz/api_key_usage.go
//   internal/server/api/api_key_test.go
// 注意事项:
//   外键用量和范围边界样本必须保留，防止分组查询改变 self-only 语义。

package api_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/server/api"
	"github.com/looplj/axonhub/internal/server/biz"
)

func getAPIKeyUsage(t *testing.T, env usageTestEnv, key *ent.APIKey, query string) *httptest.ResponseRecorder {
	t.Helper()
	path := "/v1/usage"
	if query != "" {
		path += "?" + query
	}

	response := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodGet, path, nil)
	req.Header.Set("Authorization", "Bearer "+key.Key)
	env.router.ServeHTTP(response, req)

	return response
}

func apiKeyUsageRangeQuery(start, end time.Time, bucket string) string {
	values := url.Values{}
	values.Set("start_time", start.Format(time.RFC3339Nano))
	values.Set("end_time", end.Format(time.RFC3339Nano))
	if bucket != "" {
		values.Set("bucket", bucket)
	}

	return values.Encode()
}

func decodeAPIKeyUsageResponse(t *testing.T, response *httptest.ResponseRecorder) api.APIKeyUsageResponse {
	t.Helper()
	require.Equal(t, http.StatusOK, response.Code, response.Body.String())
	require.Equal(t, "no-store", response.Header().Get("Cache-Control"))

	var got api.APIKeyUsageResponse
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &got))

	return got
}

func TestAPIKeyUsageSeriesClipsAndFillsHourBuckets(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2026, time.January, 2, 0, 30, 0, 0, time.UTC)
	end := time.Date(2026, time.January, 2, 3, 10, 0, 0, time.UTC)
	query := apiKeyUsageRangeQuery(start, end, "hour") + "&api_key_id=" + fmt.Sprint(env.otherKey.ID) + "&key=ignored"

	response := getAPIKeyUsage(t, env, env.seriesKey, query)
	got := decodeAPIKeyUsageResponse(t, response)

	require.Equal(t, int64(4), got.RequestCount, "start must be inclusive and end exclusive")
	require.Equal(t, int64(650), got.TotalTokens)
	require.Equal(t, "4.5", got.TotalCost.String())
	require.Equal(t, "hour", got.Bucket)
	require.NotNil(t, got.StartTime)
	require.NotNil(t, got.EndTime)
	require.True(t, got.StartTime.Equal(start))
	require.True(t, got.EndTime.Equal(end))
	require.Len(t, got.Buckets, 4)

	expectedStarts := []time.Time{
		start,
		start.Add(30 * time.Minute),
		start.Add(90 * time.Minute),
		start.Add(150 * time.Minute),
	}
	expectedEnds := []time.Time{
		start.Add(30 * time.Minute),
		start.Add(90 * time.Minute),
		start.Add(150 * time.Minute),
		end,
	}
	expectedRequests := []int64{2, 1, 0, 1}
	expectedTokens := []int64{150, 200, 0, 300}
	expectedCosts := []string{"1.5", "1", "0", "2"}

	var summedRequests, summedTokens int64
	for i, bucket := range got.Buckets {
		require.True(t, bucket.StartTime.Equal(expectedStarts[i]), "bucket %d start: %s", i, bucket.StartTime)
		require.True(t, bucket.EndTime.Equal(expectedEnds[i]), "bucket %d end: %s", i, bucket.EndTime)
		require.Equal(t, expectedRequests[i], bucket.RequestCount, "bucket %d", i)
		require.Equal(t, expectedTokens[i], bucket.TotalTokens, "bucket %d", i)
		require.Equal(t, expectedCosts[i], bucket.TotalCost.String(), "bucket %d", i)
		summedRequests += bucket.RequestCount
		summedTokens += bucket.TotalTokens
	}
	require.Equal(t, got.RequestCount, summedRequests)
	require.Equal(t, got.TotalTokens, summedTokens)

	var raw map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(response.Body.Bytes(), &raw))
	require.NotEmpty(t, raw["total_cost"])
	require.NotEqual(t, byte('"'), raw["total_cost"][0], "total_cost must remain a JSON number")
}

func TestAPIKeyUsageSeriesDailyTotalsAndRangeOnlyCompatibility(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	end := start.Add(48 * time.Hour)

	response := getAPIKeyUsage(t, env, env.seriesKey, apiKeyUsageRangeQuery(start, end, "day"))
	got := decodeAPIKeyUsageResponse(t, response)

	require.Equal(t, int64(8), got.RequestCount)
	require.Equal(t, int64(2100), got.TotalTokens)
	require.Equal(t, "19", got.TotalCost.String())
	require.Len(t, got.Buckets, 2)
	require.Equal(t, int64(6), got.Buckets[0].RequestCount)
	require.Equal(t, int64(1575), got.Buckets[0].TotalTokens)
	require.Equal(t, "13.75", got.Buckets[0].TotalCost.String())
	require.Equal(t, int64(2), got.Buckets[1].RequestCount)
	require.Equal(t, int64(525), got.Buckets[1].TotalTokens)
	require.Equal(t, "5.25", got.Buckets[1].TotalCost.String())
	require.True(t, got.Buckets[0].StartTime.Equal(start))
	require.True(t, got.Buckets[0].EndTime.Equal(start.Add(24*time.Hour)))
	require.True(t, got.Buckets[1].EndTime.Equal(end))

	rangeOnlyResponse := getAPIKeyUsage(t, env, env.seriesKey, apiKeyUsageRangeQuery(start, end, ""))
	rangeOnly := decodeAPIKeyUsageResponse(t, rangeOnlyResponse)
	require.Equal(t, got.RequestCount, rangeOnly.RequestCount)
	require.Equal(t, got.TotalTokens, rangeOnly.TotalTokens)
	require.Equal(t, got.TotalCost.String(), rangeOnly.TotalCost.String())
	require.Empty(t, rangeOnly.Buckets)

	var fields map[string]json.RawMessage
	require.NoError(t, json.Unmarshal(rangeOnlyResponse.Body.Bytes(), &fields))
	require.Len(t, fields, 3, "range-only responses retain the original aggregate shape")
}

func TestAPIKeyUsageSeriesAdjacentRangesDoNotDoubleCountBoundary(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	boundary := start.Add(24 * time.Hour)
	end := start.Add(48 * time.Hour)

	firstResponse := getAPIKeyUsage(t, env, env.seriesKey, apiKeyUsageRangeQuery(start, boundary, ""))
	secondResponse := getAPIKeyUsage(t, env, env.seriesKey, apiKeyUsageRangeQuery(boundary, end, ""))
	first := decodeAPIKeyUsageResponse(t, firstResponse)
	second := decodeAPIKeyUsageResponse(t, secondResponse)

	require.Equal(t, int64(6), first.RequestCount)
	require.Equal(t, int64(1575), first.TotalTokens)
	require.Equal(t, int64(2), second.RequestCount)
	require.Equal(t, int64(525), second.TotalTokens)
	require.Equal(t, int64(8), first.RequestCount+second.RequestCount)
	require.Equal(t, int64(2100), first.TotalTokens+second.TotalTokens)
}

func TestAPIKeyUsageSeriesAcceptsRFC3339Offsets(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	values := url.Values{}
	values.Set("start_time", "2026-01-01T19:30:00-05:00")
	values.Set("end_time", "2026-01-01T22:10:00-05:00")
	values.Set("bucket", "hour")

	got := decodeAPIKeyUsageResponse(t, getAPIKeyUsage(t, env, env.seriesKey, values.Encode()))
	require.Equal(t, int64(4), got.RequestCount)
	require.Equal(t, int64(650), got.TotalTokens)
	require.Equal(t, time.UTC, got.StartTime.Location())
}

func TestAPIKeyUsageSeriesValidatesQueries(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	validRange := apiKeyUsageRangeQuery(start, start.Add(24*time.Hour), "")

	tests := map[string]string{
		"malformed start":       "start_time=not-a-time&end_time=" + url.QueryEscape(start.Add(time.Hour).Format(time.RFC3339)),
		"date-only start":       "start_time=2026-01-02&end_time=" + url.QueryEscape(start.Add(time.Hour).Format(time.RFC3339)),
		"blank start":           "start_time=&end_time=" + url.QueryEscape(start.Add(time.Hour).Format(time.RFC3339)),
		"duplicate start":       validRange + "&start_time=" + url.QueryEscape(start.Format(time.RFC3339)),
		"duplicate bucket":      validRange + "&bucket=day&bucket=hour",
		"blank bucket":          validRange + "&bucket=",
		"unsupported bucket":    validRange + "&bucket=week",
		"missing bucket bounds": "bucket=day",
		"equal bounds":          apiKeyUsageRangeQuery(start, start, "day"),
		"reversed bounds":       apiKeyUsageRangeQuery(start.Add(time.Hour), start, "hour"),
		"too many hour buckets": apiKeyUsageRangeQuery(start, start.Add(42*24*time.Hour), "hour"),
		"range exceeds maximum": apiKeyUsageRangeQuery(start, start.Add(biz.MaxAPIKeyUsageRange+time.Nanosecond), "day"),
	}

	for name, query := range tests {
		t.Run(name, func(t *testing.T) {
			response := getAPIKeyUsage(t, env, env.seriesKey, query)
			require.Equal(t, http.StatusBadRequest, response.Code, response.Body.String())
			require.Equal(t, "no-store", response.Header().Get("Cache-Control"))
		})
	}
}

func TestAPIKeyUsageSeriesAllowsMaximumDayRange(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2026, time.January, 2, 0, 0, 0, 0, time.UTC)
	got := decodeAPIKeyUsageResponse(t, getAPIKeyUsage(t, env, env.seriesKey, apiKeyUsageRangeQuery(start, start.Add(biz.MaxAPIKeyUsageRange), "day")))

	require.Len(t, got.Buckets, 366)
	require.NotZero(t, got.RequestCount, "the first day contains fixture usage")
}

func TestAPIKeyUsageOpenEndedRanges(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2026, time.January, 3, 0, 0, 0, 0, time.UTC)

	startOnly := url.Values{}
	startOnly.Set("start_time", start.Format(time.RFC3339))
	startOnlyResponse := getAPIKeyUsage(t, env, env.seriesKey, startOnly.Encode())
	startOnlyUsage := decodeAPIKeyUsageResponse(t, startOnlyResponse)
	require.Equal(t, int64(3), startOnlyUsage.RequestCount)
	require.Equal(t, int64(1425), startOnlyUsage.TotalTokens)
	require.Equal(t, "14.25", startOnlyUsage.TotalCost.String())

	endOnly := url.Values{}
	endOnly.Set("end_time", start.Format(time.RFC3339))
	endOnlyResponse := getAPIKeyUsage(t, env, env.seriesKey, endOnly.Encode())
	endOnlyUsage := decodeAPIKeyUsageResponse(t, endOnlyResponse)
	require.Equal(t, int64(6), endOnlyUsage.RequestCount)
	require.Equal(t, int64(1575), endOnlyUsage.TotalTokens)
	require.Equal(t, "13.75", endOnlyUsage.TotalCost.String())

	for name, response := range map[string]*httptest.ResponseRecorder{
		"start only": startOnlyResponse,
		"end only":   endOnlyResponse,
	} {
		t.Run(name+" preserves aggregate shape", func(t *testing.T) {
			var fields map[string]json.RawMessage
			require.NoError(t, json.Unmarshal(response.Body.Bytes(), &fields))
			require.Len(t, fields, 3)
		})
	}
}

func TestAPIKeyUsageSeriesReturnsAllZeroBuckets(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2027, time.January, 1, 4, 30, 0, 0, time.UTC)
	end := start.Add(2 * time.Hour)
	got := decodeAPIKeyUsageResponse(t, getAPIKeyUsage(t, env, env.seriesKey, apiKeyUsageRangeQuery(start, end, "hour")))

	require.Zero(t, got.RequestCount)
	require.Zero(t, got.TotalTokens)
	require.Equal(t, "0", got.TotalCost.String())
	require.Len(t, got.Buckets, 3)
	for _, bucket := range got.Buckets {
		require.Zero(t, bucket.RequestCount)
		require.Zero(t, bucket.TotalTokens)
		require.Equal(t, "0", bucket.TotalCost.String())
	}
}

func TestAPIKeyUsageSeriesAllowsUnalignedMaximumRange(t *testing.T) {
	env := setupAPIKeyUsageTest(t)
	start := time.Date(2026, time.January, 2, 0, 30, 0, 0, time.UTC)
	got := decodeAPIKeyUsageResponse(t, getAPIKeyUsage(t, env, env.seriesKey, apiKeyUsageRangeQuery(start, start.Add(biz.MaxAPIKeyUsageRange), "day")))

	require.Len(t, got.Buckets, 367)
	require.True(t, got.Buckets[0].StartTime.Equal(start))
	require.True(t, got.Buckets[len(got.Buckets)-1].EndTime.Equal(start.Add(biz.MaxAPIKeyUsageRange)))
}
