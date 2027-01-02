package contexts

import (
	"context"
	"slices"

	"github.com/looplj/axonhub/internal/authz/identity"
	"github.com/looplj/axonhub/internal/ent"
)

// ContextKey defines the context key type.
type ContextKey string

const (
	// containerContextKey is used to store the context container in the context.
	containerContextKey           ContextKey = "context_container"
	basePathContextKey            ContextKey = "base_path"
	traceStickyDisabledContextKey ContextKey = "trace_sticky_disabled"
)

// WithBasePath stores the configured public mount path for this request.
func WithBasePath(ctx context.Context, basePath string) context.Context {
	return context.WithValue(ctx, basePathContextKey, basePath)
}

// GetBasePath returns the public mount path, or an empty string for a root mount.
func GetBasePath(ctx context.Context) string {
	basePath, _ := ctx.Value(basePathContextKey).(string)
	return basePath
}

// EnsureContainer installs the mutable request-scoped value container when a
// caller may need to update it through an interface that cannot return context.
func EnsureContainer(ctx context.Context) context.Context {
	return withContainer(ctx, getContainer(ctx))
}

// WithAPIKey stores the API key entity in the context.
func WithAPIKey(ctx context.Context, apiKey *ent.APIKey) context.Context {
	container := getContainer(ctx)
	container.APIKey = apiKey

	return withContainer(ctx, container)
}

// GetAPIKey retrieves the API key entity from the context.
func GetAPIKey(ctx context.Context) (*ent.APIKey, bool) {
	container := getContainer(ctx)
	return container.APIKey, container.APIKey != nil
}

// GetAPIKeyString retrieves the API key string from the context (for backward compatibility).
func GetAPIKeyString(ctx context.Context) (string, bool) {
	apiKey, ok := GetAPIKey(ctx)
	if !ok || apiKey == nil {
		return "", false
	}

	return apiKey.Key, true
}

// WithUser stores the user entity in the context.
func WithUser(ctx context.Context, user *ent.User) context.Context {
	container := getContainer(ctx)
	container.User = user

	return withContainer(ctx, container)
}

// GetUser retrieves the user entity from the context.
// A delegated (plugin) context always returns the restricted view pinned at delegation,
// even if the container user was replaced afterwards.
func GetUser(ctx context.Context) (*ent.User, bool) {
	if view, ok := identity.DelegatedUserView(ctx); ok {
		user, _ := view.(*ent.User)
		return user, user != nil
	}

	container := getContainer(ctx)
	return container.User, container.User != nil
}

// WithTraceID stores the trace id in the context.
func WithTraceID(ctx context.Context, traceID string) context.Context {
	container := getContainer(ctx)
	container.TraceID = &traceID

	return withContainer(ctx, container)
}

// GetTraceID retrieves the trace id from the context.
func GetTraceID(ctx context.Context) (string, bool) {
	container := getContainer(ctx)
	if container.TraceID != nil {
		return *container.TraceID, true
	}

	return "", false
}

// WithOperationName stores the operation name in the context.
func WithOperationName(ctx context.Context, name string) context.Context {
	container := getContainer(ctx)
	container.OperationName = &name

	return withContainer(ctx, container)
}

// GetOperationName retrieves the operation name from the context.
func GetOperationName(ctx context.Context) (string, bool) {
	container := getContainer(ctx)
	if container.OperationName != nil {
		return *container.OperationName, true
	}

	return "", false
}

// WithRequestID stores the request id in the context.
func WithRequestID(ctx context.Context, requestID string) context.Context {
	container := getContainer(ctx)
	container.RequestID = &requestID

	return withContainer(ctx, container)
}

// GetRequestID retrieves the request id from the context.
func GetRequestID(ctx context.Context) (string, bool) {
	container := getContainer(ctx)
	if container.RequestID != nil {
		return *container.RequestID, true
	}

	return "", false
}

// WithChannelAPIKey stores the channel API key in the context.
func WithChannelAPIKey(ctx context.Context, apiKey string) context.Context {
	container := getContainer(ctx)
	container.mu.Lock()
	container.ChannelAPIKey = &apiKey
	container.mu.Unlock()

	return withContainer(ctx, container)
}

// GetChannelAPIKey retrieves the channel API key from the context.
func GetChannelAPIKey(ctx context.Context) (string, bool) {
	container := getContainer(ctx)
	container.mu.RLock()
	defer container.mu.RUnlock()

	if container.ChannelAPIKey != nil {
		return *container.ChannelAPIKey, true
	}

	return "", false
}

// WithProjectID stores the project ID in the context.
func WithProjectID(ctx context.Context, projectID int) context.Context {
	container := getContainer(ctx)
	container.ProjectID = &projectID

	return withContainer(ctx, container)
}

// AttemptChannel is the selected channel for one outbound attempt.
// Request hooks read it to build ctx.attempt. It does not include credentials.
type AttemptChannel struct {
	ID   int
	Name string
	Type string
}

type attemptChannelKey struct{}

// WithAttemptChannel attaches the channel selected for the current attempt.
func WithAttemptChannel(ctx context.Context, channel AttemptChannel) context.Context {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithValue(ctx, attemptChannelKey{}, channel)
}

// GetAttemptChannel returns the channel attached by WithAttemptChannel.
func GetAttemptChannel(ctx context.Context) (AttemptChannel, bool) {
	if ctx == nil {
		return AttemptChannel{}, false
	}
	channel, ok := ctx.Value(attemptChannelKey{}).(AttemptChannel)
	return channel, ok
}

// SetRequestHookState stores plugin request-hook bookkeeping on the request container.
// The context must already carry a container; EnsureContainer does that.
func SetRequestHookState(ctx context.Context, state any) {
	if ctx == nil {
		return
	}
	container := getContainer(ctx)
	container.mu.Lock()
	container.RequestHookState = state
	container.mu.Unlock()
}

// GetRequestHookState returns the value stored by SetRequestHookState.
func GetRequestHookState(ctx context.Context) any {
	if ctx == nil {
		return nil
	}
	container := getContainer(ctx)
	container.mu.RLock()
	defer container.mu.RUnlock()
	return container.RequestHookState
}

// WithTraceStickyDisabled returns a derived context with the request-scoped
// trace sticky opt-out flag set without mutating the parent context container.
func WithTraceStickyDisabled(ctx context.Context, disabled bool) context.Context {
	return context.WithValue(ctx, traceStickyDisabledContextKey, disabled)
}

// SetTraceStickyDisabled updates the request-scoped trace sticky opt-out flag
// on the request container. The context must already carry a container.
func SetTraceStickyDisabled(ctx context.Context, disabled bool) {
	if ctx == nil {
		return
	}
	container := getContainer(ctx)
	container.mu.Lock()
	container.TraceStickyDisabled = disabled
	container.mu.Unlock()
}

// IsTraceStickyDisabled reports whether the current request opted out of
// trace/thread sticky routing via a trusted request-scoped override or plugin
// server middleware context.
func IsTraceStickyDisabled(ctx context.Context) bool {
	if ctx == nil {
		return false
	}
	if disabled, ok := ctx.Value(traceStickyDisabledContextKey).(bool); ok {
		return disabled
	}
	if GetPluginRequestContext(ctx).TraceStickyDisabled {
		return true
	}
	container := getContainer(ctx)
	container.mu.RLock()
	defer container.mu.RUnlock()
	return container.TraceStickyDisabled
}

// GetProjectID retrieves the project ID from the context.
func GetProjectID(ctx context.Context) (int, bool) {
	container := getContainer(ctx)
	if container.ProjectID != nil {
		return *container.ProjectID, true
	}

	return 0, false
}

// AddError appends an error to the context's error list.
// Will do nothing if the context is not initialized.
// But in real world, it should be initialized.
func AddError(ctx context.Context, err error) {
	if err == nil {
		return
	}

	container := getContainer(ctx)

	container.mu.Lock()
	defer container.mu.Unlock()

	container.Errors = append(container.Errors, err)
}

// GetErrors retrieves all errors from the context.
// Will return nil if the context is not initialized.
// But in real world, it should be initialized.
func GetErrors(ctx context.Context) []error {
	container := getContainer(ctx)

	container.mu.RLock()
	defer container.mu.RUnlock()

	return slices.Clone(container.Errors)
}
