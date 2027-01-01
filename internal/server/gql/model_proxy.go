package gql

import (
	"fmt"
	"strings"

	"github.com/looplj/axonhub/internal/pkg/xerrors"
	"github.com/looplj/axonhub/llm/httpclient"
)

// normalizeFetchModelsProxy maps the GraphQL ProxyType enum onto the lowercase
// values the HTTP client understands. gqlgen preserves the caller's casing
// (and gqlparser validates enum values case-insensitively), while the HTTP
// client falls back to the environment proxy for unknown types.
func normalizeFetchModelsProxy(proxy *httpclient.ProxyConfig) (*httpclient.ProxyConfig, error) {
	if proxy == nil {
		return nil, nil
	}

	normalized := *proxy
	switch {
	case strings.EqualFold(strings.TrimSpace(string(proxy.Type)), string(httpclient.ProxyTypeDisabled)):
		normalized.Type = httpclient.ProxyTypeDisabled
	case strings.EqualFold(strings.TrimSpace(string(proxy.Type)), string(httpclient.ProxyTypeEnvironment)):
		normalized.Type = httpclient.ProxyTypeEnvironment
	case strings.EqualFold(strings.TrimSpace(string(proxy.Type)), string(httpclient.ProxyTypeURL)):
		normalized.Type = httpclient.ProxyTypeURL
	default:
		return nil, xerrors.NewCodedError(
			xerrors.ErrCodeInvalidInput,
			fmt.Sprintf("invalid proxy type %q: must be disabled, environment, or url", proxy.Type),
		)
	}

	return &normalized, nil
}
