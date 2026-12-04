// 职责: 验证执行记录 error_message 的截断逻辑，覆盖字符数上限与多字节字符边界。
// 关联文件:
//   internal/server/biz/request_error_message.go
//   internal/server/biz/request.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   按 rune 而不是字节截断，测试不能用纯 ASCII 替代多字节用例。

package biz

import (
	"context"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

func TestTruncateExecutionErrorMessage(t *testing.T) {
	t.Parallel()

	short := strings.Repeat("a", 255)
	require.Equal(t, short, truncateExecutionErrorMessage(short))
	require.Equal(t, "", truncateExecutionErrorMessage(""))

	long := truncateExecutionErrorMessage(strings.Repeat("a", 650))
	require.Equal(t, 255, utf8.RuneCountInString(long))
	require.True(t, strings.HasSuffix(long, "…"))

	multi := truncateExecutionErrorMessage(strings.Repeat("错", 300))
	require.True(t, utf8.ValidString(multi))
	require.Equal(t, 255, utf8.RuneCountInString(multi))
	require.Equal(t, strings.Repeat("错", 254)+"…", multi)
}

func TestUpdateRequestExecutionStatusTruncatesErrorMessage(t *testing.T) {
	client := enttest.NewEntClient(t, "sqlite3", "file:request-error-message?mode=memory&cache=shared&_fk=0")
	defer client.Close()

	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))
	system := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	storage := NewDataStorageService(DataStorageServiceParams{Client: client, SystemService: system, CacheConfig: system.CacheConfig})
	svc := NewRequestService(client, system.CacheConfig, system, nil, storage, NewLiveStreamRegistry())

	req := client.Request.Create().SetModelID("model").SetRequestBody([]byte(`{}`)).SetStatus(request.StatusProcessing).SaveX(ctx)
	exec := client.RequestExecution.Create().SetRequestID(req.ID).SetModelID("model").SetRequestBody([]byte(`{}`)).SetStatus(requestexecution.StatusProcessing).SaveX(ctx)

	require.NoError(t, svc.UpdateRequestExecutionStatus(ctx, exec.ID, requestexecution.StatusFailed, strings.Repeat("错", 650), nil))

	got := client.RequestExecution.GetX(ctx, exec.ID)
	require.Equal(t, requestexecution.StatusFailed, got.Status)
	require.Equal(t, 255, utf8.RuneCountInString(got.ErrorMessage))
}
