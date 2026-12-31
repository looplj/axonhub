package orchestrator

import (
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestStreamTerminalTracker_ChunkedRequestUsesLiveInput(t *testing.T) {
	request := &ent.Request{RequestBodyChunked: true, RequestBody: []byte(`{"version":1,"chunks":4}`)}
	state := &PersistenceState{RawRequest: &httpclient.Request{JSONBody: []byte(`{"n":2,"stream":true}`)}}
	tracker := NewStreamTerminalTrackerForRequest(request, state)
	require.Equal(t, 2, tracker.expectedChoices)
	require.False(t, tracker.Observe(&httpclient.StreamEvent{Data: []byte(`{"choices":[{"index":0,"finish_reason":"stop"}]}`)}))
	require.True(t, tracker.Observe(&httpclient.StreamEvent{Data: []byte(`{"choices":[{"index":1,"finish_reason":"stop"}]}`)}))

	state.RawRequest = &httpclient.Request{Body: []byte(`{"stream":true}`)}
	require.Equal(t, 1, NewStreamTerminalTrackerForRequest(request, state).expectedChoices)
}

func TestStreamTerminalTracker_RequiresEveryObservedChoice(t *testing.T) {
	tracker := NewStreamTerminalTracker(2)
	require.False(t, tracker.Observe(&httpclient.StreamEvent{Data: []byte(`{"choices":[{"index":0,"finish_reason":"stop"},{"index":1,"finish_reason":null}]}`)}))
	require.True(t, tracker.Observe(&httpclient.StreamEvent{Data: []byte(`{"choices":[{"index":1,"finish_reason":"stop"}]}`)}))

	unknown := NewStreamTerminalTracker(0)
	require.False(t, unknown.Observe(&httpclient.StreamEvent{Data: []byte(`{"choices":[{"index":0,"finish_reason":"stop"}]}`)}))
	require.False(t, unknown.Observe(&httpclient.StreamEvent{Data: []byte(`{"choices":[{"index":1,"finish_reason":null}]}`)}))
}

func TestStreamTerminalTracker_Interactions(t *testing.T) {
	for status, want := range map[string]streamTerminalState{
		"completed": streamTerminalCompleted, "requires_action": streamTerminalCompleted,
		"failed": streamTerminalFailed, "cancelled": streamTerminalCanceled, "incomplete": streamTerminalIncomplete,
	} {
		t.Run(status, func(t *testing.T) {
			tracker := NewStreamTerminalTracker(1)
			require.False(t, tracker.Observe(&httpclient.StreamEvent{Type: "step.stop", Data: []byte(`{"index":0}`)}))
			event := &httpclient.StreamEvent{Data: []byte(`{"event_type":"interaction.completed","interaction":{"status":"` + status + `"}}`)}
			require.True(t, tracker.Observe(event))
			require.Equal(t, want, classifyAcceptedTerminalEvent(event))
		})
	}
}
