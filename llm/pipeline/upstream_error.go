package pipeline

import (
	"errors"
	"strings"

	"github.com/looplj/axonhub/llm"
)

// UpstreamError marks errors that originate from the upstream provider path.
type UpstreamError struct {
	Err error
}

func (e *UpstreamError) Error() string {
	if e == nil || e.Err == nil {
		return "upstream error"
	}

	return e.Err.Error()
}

func (e *UpstreamError) Unwrap() error {
	if e == nil {
		return nil
	}

	return e.Err
}

func WrapUpstreamError(err error) error {
	if err == nil {
		return nil
	}

	var upstreamErr *UpstreamError
	if errors.As(err, &upstreamErr) {
		return err
	}

	return &UpstreamError{Err: err}
}

func IsUpstreamError(err error) bool {
	var upstreamErr *UpstreamError
	return errors.As(err, &upstreamErr)
}

// IsNonFailoverClientError reports whether err is an explicit client request
// error that should fail fast without same-channel model retries or
// cross-channel failover.
func IsNonFailoverClientError(err error) bool {
	if err == nil {
		return false
	}

	respErr, ok := errors.AsType[*llm.ResponseError](err)
	if !ok || respErr == nil {
		return false
	}

	switch strings.ToLower(strings.TrimSpace(respErr.Detail.Code)) {
	case "context_length_exceeded",
		"content_policy_violation",
		"moderation_blocked":
		return true
	default:
		return false
	}
}
