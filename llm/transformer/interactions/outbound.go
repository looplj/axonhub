// 职责: 构造 Interactions 请求和视频任务资源请求。
// 关联文件:
//
//	llm/transformer/interfaces.go
//	llm/transformer/interactions/convert.go
//
// 注意事项: 凭证解析结果仅属于当前请求，不能写回共享配置。
package interactions

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

type PlatformType string

const (
	PlatformDeveloper PlatformType = "developer"
	PlatformVertex    PlatformType = "vertex"
)

type Config struct {
	BaseURL            string
	APIKeyProvider     auth.APIKeyProvider
	EndpointPath       string
	CredentialResolver func(context.Context) (string, *httpclient.AuthConfig, error)
	APIVersion         string
	PlatformType       PlatformType
}
type OutboundTransformer struct{ config Config }

var _ transformer.Outbound = (*OutboundTransformer)(nil)
var _ transformer.VideoTaskOutbound = (*OutboundTransformer)(nil)

func NewOutboundTransformerWithConfig(c Config) (*OutboundTransformer, error) {
	if c.BaseURL == "" {
		c.BaseURL = "https://generativelanguage.googleapis.com/"
		if c.APIVersion == "" {
			c.APIVersion = "v1beta"
		}
		c.BaseURL += c.APIVersion
	}
	u, e := url.Parse(c.BaseURL)
	if e != nil || u.Host == "" || (u.Scheme != "https" && u.Scheme != "http") {
		return nil, fmt.Errorf("invalid interactions base URL")
	}
	if c.EndpointPath == "" && strings.Trim(u.Path, "/") == "" && c.PlatformType != PlatformVertex {
		version := c.APIVersion
		if version == "" {
			version = "v1beta"
		}
		c.BaseURL = strings.TrimRight(c.BaseURL, "/") + "/" + version
	}
	return &OutboundTransformer{config: c}, nil
}
func (t *OutboundTransformer) APIFormat() llm.APIFormat { return llm.APIFormatGeminiInteractions }
func (t *OutboundTransformer) transport(ctx context.Context, method, id string) (*httpclient.Request, error) {
	if method != http.MethodPost && (strings.TrimSpace(id) == "" || id == "." || id == "..") {
		return nil, fmt.Errorf("invalid interaction resource ID")
	}
	base := t.config.BaseURL
	var a *httpclient.AuthConfig
	if t.config.CredentialResolver != nil {
		var e error
		base, a, e = t.config.CredentialResolver(ctx)
		if e != nil {
			return nil, e
		}
	} else if t.config.APIKeyProvider != nil {
		a = &httpclient.AuthConfig{Type: httpclient.AuthTypeAPIKey, HeaderKey: "x-goog-api-key", APIKey: t.config.APIKeyProvider.Get(ctx)}
	}
	endpoint := t.config.EndpointPath
	if endpoint == "" {
		endpoint = "/interactions"
	}
	target := strings.TrimRight(base, "/") + "/" + strings.Trim(endpoint, "/")
	if id != "" {
		if strings.HasPrefix(id, "projects/") {
			parts := strings.Split(id, "/")
			if len(parts) != 6 || parts[2] != "locations" || parts[4] != "interactions" {
				return nil, fmt.Errorf("invalid interaction resource name")
			}
			if !strings.HasSuffix(strings.TrimRight(base, "/"), "/"+strings.Join(parts[:4], "/")) || parts[5] == "" || parts[5] == "." || parts[5] == ".." {
				return nil, fmt.Errorf("interaction resource does not match the selected project and location")
			}
			id = parts[5]
		}
		target += "/" + url.PathEscape(id)
	}
	return &httpclient.Request{Method: method, URL: target, Auth: a, Headers: http.Header{"Content-Type": []string{"application/json"}}, ContentType: "application/json", APIFormat: string(t.APIFormat()), RequestType: string(llm.RequestTypeChat), SkipInboundQueryMerge: true}, nil
}
func (t *OutboundTransformer) TransformRequest(ctx context.Context, r *llm.Request) (*httpclient.Request, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil request", transformer.ErrInvalidRequest)
	}
	w, e := toWire(r)
	if e != nil {
		return nil, fmt.Errorf("%w: %w", transformer.ErrInvalidRequest, e)
	}
	h, e := t.transport(ctx, http.MethodPost, "")
	if e != nil {
		return nil, e
	}
	h.Body, e = json.Marshal(w)
	if e != nil {
		return nil, fmt.Errorf("encode interactions request: %w", e)
	}
	if r.Image != nil {
		h.RequestType = string(llm.RequestTypeImage)
	}
	if r.Video != nil {
		h.RequestType = string(llm.RequestTypeVideo)
	}
	return h, nil
}
func (t *OutboundTransformer) TransformResponse(ctx context.Context, r *httpclient.Response) (*llm.Response, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil response", transformer.ErrInvalidResponse)
	}
	return decodeResponse(r.Body, r.Request)
}
func (t *OutboundTransformer) BuildGetVideoTaskRequest(ctx context.Context, id string) (*httpclient.Request, error) {
	r, e := t.transport(ctx, http.MethodGet, id)
	if r != nil {
		r.RequestType = string(llm.RequestTypeVideo)
	}
	return r, e
}
func (t *OutboundTransformer) BuildDeleteVideoTaskRequest(ctx context.Context, id string) (*httpclient.Request, error) {
	r, e := t.transport(ctx, http.MethodDelete, id)
	if r != nil {
		r.RequestType = string(llm.RequestTypeVideo)
	}
	return r, e
}
func (t *OutboundTransformer) ParseGetVideoTaskResponse(ctx context.Context, r *httpclient.Response) (*llm.Response, error) {
	if r == nil {
		return nil, fmt.Errorf("%w: nil video response", transformer.ErrInvalidResponse)
	}
	return decodeResponse(r.Body, &httpclient.Request{RequestType: string(llm.RequestTypeVideo)})
}
func (t *OutboundTransformer) TransformError(ctx context.Context, e *httpclient.Error) *llm.ResponseError {
	if e == nil {
		return &llm.ResponseError{StatusCode: 500}
	}
	var r llm.ResponseError
	r.StatusCode = e.StatusCode
	r.Cause = e
	_ = json.Unmarshal(e.Body, &r)
	return &r
}
