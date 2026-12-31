package orchestrator

import (
	"context"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
)

type admissionProbeEventStream struct {
	lim             *ChannelLimiter
	inFlightAtClose int
}

func (s *admissionProbeEventStream) Next() bool                       { return false }
func (s *admissionProbeEventStream) Current() *httpclient.StreamEvent { return nil }
func (s *admissionProbeEventStream) Err() error                       { return nil }
func (s *admissionProbeEventStream) Close() error {
	s.inFlightAtClose, _ = s.lim.Stats()
	return nil
}

var _ streams.Stream[*httpclient.StreamEvent] = (*admissionProbeEventStream)(nil)

func TestChannelLimiterMiddleware_KeepsSlotAfterUpstreamEOFFUntilRequestEnd(t *testing.T) {
	ch := channelWithLimit(17, "review-shared-channel", 1, 1)
	mgr := NewChannelLimiterManager()
	m := withChannelLimiter(newTestOutbound(ch), mgr, nil).(*channelLimiterMiddleware)
	lim := mgr.GetOrCreate(ch)
	owner, ctx := newStreamLifecycle(t.Context())
	defer owner.Close()

	_, err := m.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)
	recorder := &hardModeStreamRecorder{lim: lim}
	wrapped, err := m.OnOutboundLlmStream(ctx, recorder)
	require.NoError(t, err)
	require.False(t, wrapped.Next())
	require.True(t, recorder.closeCalled)
	require.Equal(t, 1, recorder.inFlightAtClose, "upstream closes before its slot is released")

	waitCtx, cancelWait := context.WithCancel(t.Context())
	defer cancelWait()
	waitDone := make(chan error, 1)
	go func() { waitDone <- lim.Acquire(waitCtx) }()
	require.Eventually(t, func() bool {
		_, waiting := lim.Stats()
		return waiting == 1
	}, time.Second, 5*time.Millisecond, "slot must stay held until request end")

	require.NoError(t, wrapped.Close())
	inFlight, waiting := lim.Stats()
	require.Equal(t, 1, inFlight, "downstream Close must keep the slot until request end")
	require.Equal(t, 1, waiting, "waiter must remain queued until request end")

	owner.ReleaseAdmission()
	select {
	case err := <-waitDone:
		require.NoError(t, err, "waiter must acquire after request end releases the slot")
	case <-time.After(time.Second):
		t.Fatal("waiter was not admitted after request end")
	}
	lim.Release()
}

func TestInboundPersistentStreamCloseReleasesAdmissionAfterStreamCleanup(t *testing.T) {
	ch := channelWithLimit(18, "request-end-release", 1, 0)
	mgr := NewChannelLimiterManager()
	m := withChannelLimiter(newTestOutbound(ch), mgr, nil).(*channelLimiterMiddleware)
	lim := mgr.GetOrCreate(ch)
	owner, ctx := newStreamLifecycle(t.Context())
	defer owner.Close()

	_, err := m.OnOutboundRawRequest(ctx, &httpclient.Request{})
	require.NoError(t, err)

	probe := &admissionProbeEventStream{lim: lim}
	inbound := NewInboundPersistentStream(ctx, probe, nil, nil, nil, nil, nil, &PersistenceState{})
	require.NoError(t, inbound.Close())

	require.Equal(t, 1, probe.inFlightAtClose, "slot must stay held while the stream chain closes")
	inFlight, _ := lim.Stats()
	require.Equal(t, 0, inFlight, "slot must be released when the request finishes closing")
}
