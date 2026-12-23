package auth

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
)

// ErrNoEligibleAPIKey reports that a channel has enabled credentials, but none
// of them are eligible to serve the requested model's quota pool.
var ErrNoEligibleAPIKey = errors.New("no eligible API key for requested model")

type requestModelState struct {
	model     string
	exhausted bool
}

type requestModelKey struct{}

// WithRequestModel attaches the outbound model ID to ctx so model-aware
// APIKeyProvider implementations can filter credentials eligible for that model.
func WithRequestModel(ctx context.Context, model string) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, requestModelKey{}, &requestModelState{model: model})
}

// RequestModelFromContext returns the outbound model ID attached via WithRequestModel.
func RequestModelFromContext(ctx context.Context) (string, bool) {
	if ctx == nil {
		return "", false
	}
	st, ok := ctx.Value(requestModelKey{}).(*requestModelState)
	if !ok || st == nil || st.model == "" {
		return "", false
	}
	return st.model, true
}

// MarkModelKeyExhausted records on ctx that model-level quota filtering
// eliminated every enabled API key for the current request model.
func MarkModelKeyExhausted(ctx context.Context) {
	if ctx == nil {
		return
	}
	if st, ok := ctx.Value(requestModelKey{}).(*requestModelState); ok && st != nil {
		st.exhausted = true
	}
}

// CheckModelKeyExhausted returns an error wrapping ErrNoEligibleAPIKey when the
// APIKeyProvider eliminated every enabled key for the current request model.
func CheckModelKeyExhausted(ctx context.Context) error {
	if ctx == nil {
		return nil
	}
	if st, ok := ctx.Value(requestModelKey{}).(*requestModelState); ok && st != nil && st.exhausted {
		return fmt.Errorf("%w: model %q", ErrNoEligibleAPIKey, st.model)
	}
	return nil
}

// APIKeyProvider provides API keys for authentication.
// Implementations can support single or multiple API keys with various selection strategies.
type APIKeyProvider interface {
	// Get returns an API key for the given context.
	// The context may contain hints (e.g., trace ID, session ID) that implementations
	// can use to ensure consistent key selection for related requests.
	Get(ctx context.Context) string
}

// StaticKeyProvider is a simple APIKeyProvider that always returns the same API key.
type StaticKeyProvider struct {
	apiKey string
}

// NewStaticKeyProvider creates a new StaticKeyProvider with the given API key.
func NewStaticKeyProvider(apiKey string) *StaticKeyProvider {
	return &StaticKeyProvider{apiKey: apiKey}
}

// Get returns the static API key.
func (p *StaticKeyProvider) Get(_ context.Context) string {
	return p.apiKey
}

// RandomKeyProvider is an APIKeyProvider that randomly selects from multiple API keys.
// This is useful for load balancing across multiple API keys.
type RandomKeyProvider struct {
	apiKeys []string
}

// NewRandomKeyProvider creates a new RandomKeyProvider with the given API keys.
// Panics if no keys are provided.
func NewRandomKeyProvider(apiKeys []string) *RandomKeyProvider {
	if len(apiKeys) == 0 {
		panic("no API keys provided")
	}

	return &RandomKeyProvider{
		apiKeys: apiKeys,
	}
}

// Get returns a randomly selected API key.
func (p *RandomKeyProvider) Get(_ context.Context) string {
	if len(p.apiKeys) == 1 {
		return p.apiKeys[0]
	}

	//nolint:gosec // not a security issue, just a random selection.
	return p.apiKeys[rand.IntN(len(p.apiKeys))]
}
