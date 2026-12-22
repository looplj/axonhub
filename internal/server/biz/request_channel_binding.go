// 职责: 核实粘性路由选中的渠道是否已为当前项目和 API Key 成功完成上一轮请求。
// 关联文件:
//   internal/contexts/context.go
//   internal/server/biz/request.go
//   internal/server/orchestrator/codex_credit_continuation.go
// 注意事项:
//   粘性缓存在请求发出前更新。先找该绑定下的最新一轮，再判断成功状态，避免跳过失败、取消或仍在处理的请求。

package biz

import (
	"context"
	"fmt"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/trace"
	"github.com/looplj/axonhub/internal/pkg/xerrors"
)

// HasCompletedChannelBinding is called only for an active sticky candidate
// before the current request is persisted. Historical rows cannot revive a lost binding.
func (s *RequestService) HasCompletedChannelBinding(ctx context.Context, channelID int) (bool, error) {
	key, ok := contexts.GetAPIKeyForCurrentProject(ctx)
	if !ok || channelID <= 0 {
		return false, nil
	}

	projectID := key.ProjectID
	client := s.entFromContext(ctx)
	query := client.Request.Query().Where(request.ProjectIDEQ(projectID), request.CreatedAtGT(time.Now().Add(-previousChannelTTL)))
	current, hasTrace := contexts.GetTrace(ctx)
	traceMatch := false
	if hasTrace {
		if current.ProjectID != projectID {
			return false, nil
		}
		id, err := s.GetPreviousChannelID(ctx, current.ID)
		if err != nil {
			return false, xerrors.NewCodedError(xerrors.ErrCodeInternalServerError,
				fmt.Sprintf("read previous channel for trace %d", current.ID)).WithCause(err)
		}
		traceMatch = id == channelID
	}
	if traceMatch {
		query.Where(request.TraceIDEQ(current.ID))
	} else {
		threadID := 0
		if thread, ok := contexts.GetThread(ctx); ok {
			if thread.ProjectID != projectID {
				return false, nil
			}
			threadID = thread.ID
		} else if hasTrace {
			threadID = current.ThreadID
		}
		if threadID <= 0 {
			return false, nil
		}
		id, err := s.GetPreviousChannelIDByThread(ctx, threadID)
		if err != nil {
			return false, xerrors.NewCodedError(xerrors.ErrCodeInternalServerError,
				fmt.Sprintf("read previous channel for thread %d", threadID)).WithCause(err)
		}
		if id != channelID {
			return false, nil
		}
		query.Where(request.HasTraceWith(trace.ProjectIDEQ(projectID), trace.ThreadIDEQ(threadID)))
	}

	last, err := authz.RunAsHost(ctx, client, "verify-request-channel-binding", func(hostCtx context.Context) (*ent.Request, error) {
		return query.Select(request.FieldAPIKeyID, request.FieldChannelID, request.FieldStatus).
			Order(ent.Desc(request.FieldCreatedAt), ent.Desc(request.FieldID)).
			First(hostCtx)
	})
	if ent.IsNotFound(err) {
		return false, nil
	}
	if err != nil {
		return false, xerrors.NewCodedError(xerrors.ErrCodeInternalServerError, "read latest bound request").WithCause(err)
	}
	return last.APIKeyID == key.ID && last.ChannelID == channelID && last.Status == request.StatusCompleted, nil
}
