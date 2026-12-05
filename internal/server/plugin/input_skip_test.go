package plugin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

// An oversized hook input is ordinary traffic, not a plugin fault. Counting it
// as a failure let one large batch trip the circuit pause and disable the
// plugin for every later request.
func TestInputSkipDoesNotTripCircuit(t *testing.T) {
	m := &Manager{}

	item := &LoadedPlugin{PluginID: "local.example", ID: 7}

	// More skips than the circuit allows consecutive failures.
	for i := 0; i < circuitFailureLimit*3; i++ {
		m.noteInputSkipped(t.Context(), item, onAttemptExport, (2<<20)+1, 2<<20)
	}

	exec := m.execFor(item.ID)
	require.Zero(t, exec.circuit.consecutiveFailures(),
		"input skips must not feed the circuit breaker")
	require.False(t, exec.circuit.rejectCall(m.nowCall()),
		"input skips must not pause the plugin")

	counter := m.hookCounter(item.ID)
	require.EqualValues(t, circuitFailureLimit*3, counter.inputSkipped)
}

// A real plugin failure still trips the circuit.
func TestCallFailureStillTripsCircuit(t *testing.T) {
	m := &Manager{}
	item := &LoadedPlugin{PluginID: "local.example", ID: 7}

	for i := 0; i < circuitFailureLimit; i++ {
		m.noteCallFailure(item.ID)
	}

	exec := m.execFor(item.ID)
	require.True(t, exec.circuit.rejectCall(m.nowCall()),
		"consecutive real failures must still pause the plugin")
}
