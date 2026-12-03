// 职责: 测试视频下载大小上限的边界行为。
// 关联文件:
//
//	internal/server/video_storage/worker.go
//
// 遵循的 Rules:
//
//	.agents/rules/go-general.md
package video_storage

import (
	"io"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestMaxBytesReadCloserAllowsExactLimit(t *testing.T) {
	reader := &maxBytesReadCloser{
		ReadCloser: io.NopCloser(strings.NewReader("1234")),
		remaining:  4,
	}

	body, err := io.ReadAll(reader)
	require.NoError(t, err)
	require.Equal(t, "1234", string(body))
}

func TestMaxBytesReadCloserRejectsOverLimit(t *testing.T) {
	reader := &maxBytesReadCloser{
		ReadCloser: io.NopCloser(strings.NewReader("12345")),
		remaining:  4,
	}

	_, err := io.ReadAll(reader)
	require.ErrorIs(t, err, errVideoTooLarge)
}
