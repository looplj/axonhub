// 职责: 验证 API key 分时用量的时间桶边界、数量上限和数据库表达式。
// 关联文件:
//   internal/server/biz/api_key_usage.go
// 注意事项:
//   SQLite 时间戳规范化和明确的 Postgres/MySQL UTC 表达式不得回退。

package biz

import (
	"strings"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	"github.com/stretchr/testify/require"
)

func TestAPIKeyUsageBucketFramesClipOuterBucketsAndFillGaps(t *testing.T) {
	start := time.Date(2026, time.March, 1, 7, 0, 0, 123, time.FixedZone("offset", 5*60*60+30*60))
	end := time.Date(2026, time.March, 1, 8, 40, 0, 456, start.Location())

	frames, err := apiKeyUsageBucketFrames(start, end, time.Hour)
	require.NoError(t, err)
	require.Len(t, frames, 3)

	for i, frame := range frames {
		if i > 0 {
			require.True(t, frame.start.Equal(frames[i-1].end), "frames must not have gaps")
			require.Equal(t, frames[i-1].groupStart+3600, frame.groupStart)
		}
		require.True(t, frame.start.Before(frame.end))
	}
	require.True(t, frames[0].start.Equal(start))
	require.True(t, frames[len(frames)-1].end.Equal(end))
	require.Equal(t, time.Hour, frames[1].end.Sub(frames[1].start))
}

func TestAPIKeyUsageBucketFramesCapsAllocation(t *testing.T) {
	start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)

	frames, err := apiKeyUsageBucketFrames(start, start.Add(1000*time.Hour), time.Hour)
	require.NoError(t, err)
	require.Len(t, frames, maxAPIKeyUsageBuckets)

	_, err = apiKeyUsageBucketFrames(start, start.Add(1001*time.Hour), time.Hour)
	require.ErrorIs(t, err, ErrInvalidAPIKeyUsageRange)
}

func TestAPIKeyUsageEpochExpressionIsExplicitAndDialectSpecific(t *testing.T) {
	tests := []struct {
		driverDialect string
		contains      []string
		notContains   []string
	}{
		{
			driverDialect: dialect.SQLite,
			contains:      []string{"strftime", "substr(usage_logs.created_at, 1, 19)"},
		},
		{
			driverDialect: dialect.MySQL,
			contains:      []string{"TIMESTAMPDIFF(SECOND, '1970-01-01 00:00:00', usage_logs.created_at)"},
			notContains:   []string{"UNIX_TIMESTAMP", "CONVERT_TZ"},
		},
		{
			driverDialect: dialect.Postgres,
			contains:      []string{"EXTRACT(EPOCH FROM usage_logs.created_at)"},
		},
	}

	for _, tt := range tests {
		t.Run(tt.driverDialect, func(t *testing.T) {
			expression, err := apiKeyUsageEpochExpression(tt.driverDialect)
			require.NoError(t, err)
			for _, part := range tt.contains {
				require.Contains(t, expression, part)
			}
			for _, part := range tt.notContains {
				require.False(t, strings.Contains(expression, part), expression)
			}
		})
	}

	_, err := apiKeyUsageEpochExpression("unknown")
	require.ErrorIs(t, err, ErrInvalidAPIKeyUsageRange)
}

func TestAPIKeyUsageBucketDurationRejectsUnknownWidth(t *testing.T) {
	_, err := apiKeyUsageBucketDuration("week")
	require.ErrorIs(t, err, ErrInvalidAPIKeyUsageRange)
}
