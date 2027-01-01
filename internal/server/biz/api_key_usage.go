// 职责: 按认证 API key 聚合指定时间范围和 UTC 时间桶内的用量。
// 关联文件:
//   internal/server/biz/quota.go
//   internal/server/api/api_key.go
//   internal/ent/schema/usage_log.go
// 遵循的 Rules:
//   .agents/rules/biz-services.md
// 注意事项:
//   时间桶查询必须使用已认证 key ID；不得接受调用方传入的目标 key。

package biz

import (
	"context"
	"errors"
	"fmt"
	"time"

	"entgo.io/ent/dialect"
	"entgo.io/ent/dialect/sql"
	"github.com/shopspring/decimal"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent/usagelog"
)

const (
	APIKeyUsageBucketHour APIKeyUsageBucketWidth = "hour"
	APIKeyUsageBucketDay  APIKeyUsageBucketWidth = "day"

	MaxAPIKeyUsageRange   = 366 * 24 * time.Hour
	maxAPIKeyUsageBuckets = 1000
)

var ErrInvalidAPIKeyUsageRange = errors.New("invalid API key usage range")

type APIKeyUsageBucketWidth string

type APIKeyUsageBucket struct {
	Start time.Time
	End   time.Time
	Usage QuotaUsage
}

type APIKeyUsageSeries struct {
	Usage   QuotaUsage
	Buckets []APIKeyUsageBucket
}

func currentAPIKeyID(ctx context.Context) (int, error) {
	principal, ok := authz.GetPrincipal(ctx)
	apiKey, keyOK := contexts.GetAPIKey(ctx)
	if !ok || !principal.IsAPIKey() || principal.APIKeyID == nil || *principal.APIKeyID <= 0 ||
		!keyOK || apiKey == nil || apiKey.ID != *principal.APIKeyID {
		return 0, ErrCurrentAPIKeyRequired
	}

	return apiKey.ID, nil
}

// CurrentAPIKeyUsageInWindow returns usage for the authenticated key within an
// optional time window. It never accepts a target-key identifier from a caller.
func (s *QuotaService) CurrentAPIKeyUsageInWindow(ctx context.Context, window QuotaWindow) (QuotaUsage, error) {
	apiKeyID, err := currentAPIKeyID(ctx)
	if err != nil {
		return QuotaUsage{}, err
	}
	if err := validateAPIKeyUsageWindow(window); err != nil {
		return QuotaUsage{}, err
	}

	return s.usageForWindow(ctx, apiKeyID, window)
}

// CurrentAPIKeyUsageSeries returns totals and zero-filled UTC buckets in one
// grouped scan. Filtering always uses the captured authenticated key ID.
func (s *QuotaService) CurrentAPIKeyUsageSeries(
	ctx context.Context,
	window QuotaWindow,
	width APIKeyUsageBucketWidth,
) (APIKeyUsageSeries, error) {
	apiKeyID, err := currentAPIKeyID(ctx)
	if err != nil {
		return APIKeyUsageSeries{}, err
	}
	if window.Start == nil || window.End == nil || window.EndInclusive {
		return APIKeyUsageSeries{}, ErrInvalidAPIKeyUsageRange
	}
	if err := validateAPIKeyUsageWindow(window); err != nil {
		return APIKeyUsageSeries{}, err
	}
	if window.End.Sub(*window.Start) > MaxAPIKeyUsageRange {
		return APIKeyUsageSeries{}, fmt.Errorf("%w: range exceeds %s", ErrInvalidAPIKeyUsageRange, MaxAPIKeyUsageRange)
	}

	duration, err := apiKeyUsageBucketDuration(width)
	if err != nil {
		return APIKeyUsageSeries{}, err
	}
	frames, err := apiKeyUsageBucketFrames(*window.Start, *window.End, duration)
	if err != nil {
		return APIKeyUsageSeries{}, err
	}

	rows, err := s.queryAPIKeyUsageBuckets(ctx, apiKeyID, *window.Start, *window.End, duration)
	if err != nil {
		return APIKeyUsageSeries{}, err
	}

	byStart := make(map[int64]QuotaUsage, len(rows))
	for _, row := range rows {
		if row.BucketStart == nil {
			return APIKeyUsageSeries{}, errors.New("usage bucket timestamp is NULL")
		}
		byStart[*row.BucketStart] = QuotaUsage{
			RequestCount: row.RequestCount,
			TotalTokens:  row.TotalTokens,
			TotalCost:    decimal.NewFromFloat(row.TotalCost),
		}
	}

	series := APIKeyUsageSeries{
		Usage:   QuotaUsage{TotalCost: decimal.Zero},
		Buckets: make([]APIKeyUsageBucket, 0, len(frames)),
	}
	for _, frame := range frames {
		usage := QuotaUsage{TotalCost: decimal.Zero}
		if bucketUsage, ok := byStart[frame.groupStart]; ok {
			usage = bucketUsage
		}
		series.Usage.RequestCount += usage.RequestCount
		series.Usage.TotalTokens += usage.TotalTokens
		series.Usage.TotalCost = series.Usage.TotalCost.Add(usage.TotalCost)
		series.Buckets = append(series.Buckets, APIKeyUsageBucket{
			Start: frame.start,
			End:   frame.end,
			Usage: usage,
		})
	}

	return series, nil
}

func (s *QuotaService) usageForWindow(ctx context.Context, apiKeyID int, window QuotaWindow) (QuotaUsage, error) {
	// The caller authorized access to the key; the usage aggregates are host reads.
	reqCount, err := authz.RunAsHost(ctx, s.ent, "quota-request-count", func(hostCtx context.Context) (int64, error) {
		return s.requestCount(hostCtx, apiKeyID, window)
	})
	if err != nil {
		return QuotaUsage{}, err
	}

	usageAgg, err := authz.RunAsHost(ctx, s.ent, "quota-usage-agg", func(hostCtx context.Context) (usageAggResult, error) {
		return s.usageAgg(hostCtx, apiKeyID, window, true, true)
	})
	if err != nil {
		return QuotaUsage{}, err
	}

	return QuotaUsage{
		RequestCount: reqCount,
		TotalTokens:  usageAgg.TotalTokens,
		TotalCost:    usageAgg.TotalCost,
	}, nil
}

func validateAPIKeyUsageWindow(window QuotaWindow) error {
	if window.Start != nil && window.End != nil && !window.End.After(*window.Start) {
		return fmt.Errorf("%w: end_time must be after start_time", ErrInvalidAPIKeyUsageRange)
	}

	return nil
}

func apiKeyUsageBucketDuration(width APIKeyUsageBucketWidth) (time.Duration, error) {
	switch width {
	case APIKeyUsageBucketHour:
		return time.Hour, nil
	case APIKeyUsageBucketDay:
		return 24 * time.Hour, nil
	default:
		return 0, fmt.Errorf("%w: bucket must be hour or day", ErrInvalidAPIKeyUsageRange)
	}
}

type apiKeyUsageBucketFrame struct {
	start      time.Time
	end        time.Time
	groupStart int64
}

func apiKeyUsageBucketFrames(start, end time.Time, width time.Duration) ([]apiKeyUsageBucketFrame, error) {
	start = start.UTC()
	end = end.UTC()

	var groupStart time.Time
	if width == 24*time.Hour {
		groupStart = time.Date(start.Year(), start.Month(), start.Day(), 0, 0, 0, 0, time.UTC)
	} else {
		groupStart = time.Date(start.Year(), start.Month(), start.Day(), start.Hour(), 0, 0, 0, time.UTC)
	}

	frames := make([]apiKeyUsageBucketFrame, 0)
	for groupStart.Before(end) {
		if len(frames) >= maxAPIKeyUsageBuckets {
			return nil, fmt.Errorf("%w: more than %d buckets requested", ErrInvalidAPIKeyUsageRange, maxAPIKeyUsageBuckets)
		}

		bucketEnd := groupStart.Add(width)
		clippedStart := groupStart
		if start.After(groupStart) {
			clippedStart = start
		}
		clippedEnd := bucketEnd
		if end.Before(bucketEnd) {
			clippedEnd = end
		}
		frames = append(frames, apiKeyUsageBucketFrame{
			start:      clippedStart,
			end:        clippedEnd,
			groupStart: groupStart.Unix(),
		})
		groupStart = bucketEnd
	}

	return frames, nil
}

type apiKeyUsageBucketRow struct {
	BucketStart  *int64  `json:"bucket_start"`
	TotalTokens  int64   `json:"total_tokens"`
	TotalCost    float64 `json:"total_cost"`
	RequestCount int64   `json:"request_count"`
}

func (s *QuotaService) queryAPIKeyUsageBuckets(
	ctx context.Context,
	apiKeyID int,
	start time.Time,
	end time.Time,
	width time.Duration,
) ([]apiKeyUsageBucketRow, error) {
	epochExpr, err := apiKeyUsageEpochExpression(s.ent.Driver().Dialect())
	if err != nil {
		return nil, err
	}
	seconds := int64(width / time.Second)
	groupExpr := fmt.Sprintf("(FLOOR((%s) / %d) * %d)", epochExpr, seconds, seconds)

	return authz.RunAsHost(ctx, s.ent, "api-key-usage-buckets", func(hostCtx context.Context) ([]apiKeyUsageBucketRow, error) {
		var rows []apiKeyUsageBucketRow
		err := s.ent.UsageLog.Query().
			Where(usagelog.APIKeyIDEQ(apiKeyID), usagelog.CreatedAtGTE(start), usagelog.CreatedAtLT(end)).
			Modify(func(selector *sql.Selector) {
				createdAt := selector.C(usagelog.FieldCreatedAt)
				selector.Select(
					sql.As(groupExpr, "bucket_start"),
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", selector.C(usagelog.FieldTotalTokens)), "total_tokens"),
					sql.As(fmt.Sprintf("COALESCE(SUM(%s), 0)", selector.C(usagelog.FieldTotalCost)), "total_cost"),
					sql.As(sql.Count(createdAt), "request_count"),
				).
					GroupBy(groupExpr).
					OrderBy("bucket_start")
			}).
			Scan(hostCtx, &rows)
		if err != nil {
			return nil, fmt.Errorf("failed to aggregate API key usage buckets: %w", err)
		}

		return rows, nil
	})
}

func apiKeyUsageEpochExpression(driverDialect string) (string, error) {
	column := usagelog.Table + "." + usagelog.FieldCreatedAt

	switch driverDialect {
	case dialect.SQLite:
		// Ent stores UTC timestamps as high-precision text in SQLite. Strip the
		// fractional part before strftime, otherwise it can return NULL and group
		// every row into one bucket.
		return fmt.Sprintf("CAST(strftime('%%s', substr(%s, 1, 19)) AS INTEGER)", column), nil
	case dialect.MySQL:
		// Ent stores UTC timestamps. TIMESTAMPDIFF compares their representation
		// directly with the UTC epoch without applying the session time zone.
		return fmt.Sprintf("TIMESTAMPDIFF(SECOND, '1970-01-01 00:00:00', %s)", column), nil
	case dialect.Postgres:
		return fmt.Sprintf("FLOOR(EXTRACT(EPOCH FROM %s))", column), nil
	default:
		return "", fmt.Errorf("%w: unsupported database dialect %q", ErrInvalidAPIKeyUsageRange, driverDialect)
	}
}
