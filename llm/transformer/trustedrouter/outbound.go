// 职责: 为发往 TrustedRouter 的请求附加 AxonHub 的应用标识。
// 关联文件:
//   internal/server/biz/channel_llm.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package trustedrouter

import (
	"context"
	"net/http"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

const appTitle = "AxonHub"

type appTitleOutbound struct {
	transformer.Outbound
}

// WithAppTitle decorates an outbound transformer so its requests carry AxonHub's X-Title.
func WithAppTitle(outbound transformer.Outbound) transformer.Outbound {
	return &appTitleOutbound{Outbound: outbound}
}

func (t *appTitleOutbound) TransformRequest(ctx context.Context, llmReq *llm.Request) (*httpclient.Request, error) {
	httpReq, err := t.Outbound.TransformRequest(ctx, llmReq)
	if err != nil {
		return nil, err
	}

	if httpReq.Headers == nil {
		httpReq.Headers = make(http.Header)
	}

	httpReq.Headers.Set("X-Title", appTitle)

	return httpReq, nil
}
