package server

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
)

func TestNewAppliesMaxRequestBodySize(t *testing.T) {
	originalLimit := httpclient.MaxRequestBodySize()
	t.Cleanup(func() {
		httpclient.SetMaxRequestBodySize(originalLimit)
	})

	const customLimit = 256 << 20
	_ = New(Config{MaxRequestBodySize: customLimit})
	require.Equal(t, customLimit, httpclient.MaxRequestBodySize())

	// Zero leaves the current limit untouched.
	_ = New(Config{})
	require.Equal(t, customLimit, httpclient.MaxRequestBodySize())
}
