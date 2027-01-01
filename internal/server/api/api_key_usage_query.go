// 职责: 解析并验证 API key 用量查询的 RFC3339 时间范围与时间桶参数。
// 关联文件:
//   internal/server/api/api_key.go
//   internal/server/biz/api_key_usage.go
// 注意事项:
//   bucket 请求必须有显式有限范围；非 bucket 请求保持原有的开放范围行为。

package api

import (
	"errors"
	"fmt"
	"net/url"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/server/biz"
)

type apiKeyUsageQuery struct {
	window *biz.QuotaWindow
	bucket *biz.APIKeyUsageBucketWidth
}

func parseAPIKeyUsageQuery(values url.Values, now time.Time) (apiKeyUsageQuery, error) {
	var query apiKeyUsageQuery

	start, hasStart, err := parseAPIKeyUsageTime(values, "start_time")
	if err != nil {
		return query, err
	}
	end, hasEnd, err := parseAPIKeyUsageTime(values, "end_time")
	if err != nil {
		return query, err
	}
	bucketValues, hasBucket := values["bucket"]
	if hasBucket && len(bucketValues) != 1 {
		return query, errors.New("bucket must be specified exactly once")
	}

	var width biz.APIKeyUsageBucketWidth
	if hasBucket {
		width = biz.APIKeyUsageBucketWidth(strings.TrimSpace(bucketValues[0]))
		if width != biz.APIKeyUsageBucketHour && width != biz.APIKeyUsageBucketDay {
			return query, errors.New("bucket must be hour or day")
		}
		if !hasStart || !hasEnd {
			return query, errors.New("bucket requires explicit start_time and end_time")
		}
		query.bucket = &width
	}

	if !hasStart && !hasEnd && !hasBucket {
		return query, nil
	}
	if start != nil && end != nil && !end.After(*start) {
		return query, errors.New("end_time must be after start_time")
	}

	now = now.UTC()
	window := &biz.QuotaWindow{Start: start, End: end}
	if window.Start != nil && window.End == nil {
		window.End = &now
	}
	query.window = window

	return query, nil
}

func parseAPIKeyUsageTime(values url.Values, name string) (*time.Time, bool, error) {
	rawValues, present := values[name]
	if !present {
		return nil, false, nil
	}
	if len(rawValues) != 1 {
		return nil, true, fmt.Errorf("%s must be specified exactly once", name)
	}

	raw := strings.TrimSpace(rawValues[0])
	if raw == "" {
		return nil, true, fmt.Errorf("%s cannot be empty", name)
	}
	parsed, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return nil, true, fmt.Errorf("%s must be an RFC3339 timestamp", name)
	}
	parsed = parsed.UTC()

	return &parsed, true, nil
}
