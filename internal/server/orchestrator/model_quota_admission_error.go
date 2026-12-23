// 职责: 定义渠道无合资格 API key 可服务当前请求模型时的本地准入拒绝错误。
// 关联文件:
//   internal/server/orchestrator/local_admission_error.go
//   internal/server/orchestrator/outbound.go
//   internal/server/biz/channel_apikey_model_quota.go
//   llm/auth/api_key_provider.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   属于本地准入拒绝而非上游故障，不得计入渠道错误率、熔断、限流冷却或密钥自动禁用计数。

package orchestrator

import (
	"errors"
	"fmt"
	"net/http"

	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

var ErrLocalModelQuotaExhausted = errors.New("local channel model quota exhausted")

// LocalModelQuotaExhaustedError reports that none of the currently enabled API
// keys on a channel snapshot are eligible to serve the requested actual model.
type LocalModelQuotaExhaustedError struct {
	ChannelID   int
	ChannelName string
	Model       string

	httpErr *httpclient.Error
}

func newLocalModelQuotaExhaustedError(ch *biz.Channel, model string) *LocalModelQuotaExhaustedError {
	var (
		channelID   int
		channelName string
	)
	if ch != nil && ch.Channel != nil {
		channelID = ch.ID
		channelName = ch.Name
	}
	message := fmt.Sprintf("channel %s has no eligible API key with remaining quota for model %s", channelName, model)
	body := fmt.Appendf(nil, `{"error":{"code":"channel_model_quota_exhausted","message":%q,"type":"rate_limit_error"}}`, message)

	return &LocalModelQuotaExhaustedError{
		ChannelID:   channelID,
		ChannelName: channelName,
		Model:       model,
		httpErr: &httpclient.Error{
			StatusCode: http.StatusTooManyRequests,
			Status:     http.StatusText(http.StatusTooManyRequests),
			Body:       body,
		},
	}
}

func (e *LocalModelQuotaExhaustedError) Error() string {
	return fmt.Sprintf("channel %q (id=%d) has no eligible API key for model %q", e.ChannelName, e.ChannelID, e.Model)
}

func (e *LocalModelQuotaExhaustedError) Unwrap() []error {
	return []error{ErrLocalModelQuotaExhausted, auth.ErrNoEligibleAPIKey, e.httpErr}
}

func isLocalModelQuotaExhaustedError(err error) bool {
	_, ok := xerrors.As[*LocalModelQuotaExhaustedError](err)
	return ok
}
