// 职责: 为 Vertex Interactions 复用渠道凭证解析并校验资源地址。
// 关联文件:
//
//	internal/server/biz/channel_vertex_credentials.go
//	internal/server/biz/channel_llm.go
//	llm/transformer/interactions/outbound.go
//
// 注意事项: Interactions 只支持 global、us、eu；认证与项目地址必须来自同一次凭证选择。
package biz

import (
	"context"
	"fmt"
	"net/url"
	"strings"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/interactions"
)

func newVertexInteractionsOutbound(ch *Channel, baseURL, endpointPath string) (transformer.Outbound, error) {
	primary, err := newVertexOutbound(ch, baseURL, "")
	if err != nil {
		return nil, err
	}
	vertex, ok := primary.(*gemini.OutboundTransformer)
	if !ok || vertex.CredentialResolver() == nil {
		return nil, fmt.Errorf("Vertex Interactions requires a Vertex credential resolver")
	}
	resolve := vertex.CredentialResolver()
	return interactions.NewOutboundTransformerWithConfig(interactions.Config{
		BaseURL: baseURL, EndpointPath: endpointPath, PlatformType: gemini.PlatformVertex,
		CredentialResolver: func(ctx context.Context) (string, *httpclient.AuthConfig, error) {
			root, credentials, err := resolve(ctx)
			if err != nil {
				return "", nil, err
			}
			root, err = vertexInteractionsRoot(root)
			return root, credentials, err
		},
	})
}

func vertexInteractionsRoot(root string) (string, error) {
	u, err := url.Parse(strings.TrimRight(root, "/"))
	if err != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return "", fmt.Errorf("invalid Vertex Interactions resource URL")
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) < 5 {
		return "", fmt.Errorf("Vertex Interactions requires a project and location binding")
	}
	resource := parts[len(parts)-5:]
	if (resource[0] != "v1" && resource[0] != "v1beta1") || resource[1] != "projects" || resource[3] != "locations" || !validVertexResourceSegment(resource[2]) {
		return "", fmt.Errorf("Vertex Interactions requires a project and location binding")
	}
	location := resource[4]
	if location != "global" && location != "us" && location != "eu" {
		return "", fmt.Errorf("Vertex Interactions supports only global, us and eu locations, got %q", location)
	}
	// Preserve explicitly configured proxies; choose Google's matching multi-region host.
	if u.Hostname() == "aiplatform.googleapis.com" || strings.HasSuffix(u.Hostname(), "-aiplatform.googleapis.com") {
		u.Host = "aiplatform.googleapis.com"
		if location != "global" {
			u.Host = "aiplatform." + location + ".rep.googleapis.com"
		}
	}
	resource[0] = "v1beta1"
	u.Path = "/" + strings.Join(parts, "/")
	u.RawPath = ""
	return u.String(), nil
}
