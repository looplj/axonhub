package responses

import (
	"crypto/sha256"
	"encoding/json"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TestResponsesWebSocketRetentionBoundaries(t *testing.T) {
	const limit = defaultWebSocketMaxRetainedTurn
	for _, size := range []int{limit - 1, limit, limit + 1} {
		t.Run(strconv.Itoa(size), func(t *testing.T) {
			pc := &pooledWebSocketConn{budget: shared.NewResponsesBudget(64 << 20)}
			turn := webSocketTurn{input: webSocketInput{count: 1}, output: make([]byte, size-sha256.Size)}
			require.Equal(t, size <= limit, pc.rememberTurn(turn, "provider_id", limit))
			saved, id := pc.previousTurn()
			require.Equal(t, "provider_id", id)
			require.Equal(t, size <= limit, saved.input.count == 1)
		})
	}
}

func TestResponsesWebSocketPoolPayloadPressurePreservesMetadata(t *testing.T) {
	// Each turn costs a digest and a two-byte output array.
	const size = sha256.Size + 2
	budget := shared.NewResponsesBudget(2 * size)
	turn := webSocketTurn{input: webSocketInput{count: 1}, output: json.RawMessage("[]")}
	first := &pooledWebSocketConn{budget: budget}
	second := &pooledWebSocketConn{budget: budget}
	require.True(t, first.rememberTurn(turn, "first", size))
	require.True(t, second.rememberTurn(turn, "second", size))
	turn.output = json.RawMessage("[{}]")
	require.False(t, second.rememberTurn(turn, "still_native", 2*size))
	saved, id := second.previousTurn()
	require.Equal(t, "still_native", id)
	require.Zero(t, saved)
	require.True(t, first.rememberTurn(webSocketTurn{}, "released", size))
	require.True(t, budget.Replace(0, 2*size))
}

func TestWebSocketReusesInputLargerThanRetentionBudget(t *testing.T) {
	pc := &pooledWebSocketConn{budget: shared.NewResponsesBudget(64)}
	lease := &webSocketLease{pooled: pc, owner: &WebSocketExecutor{maxRetainedTurn: defaultWebSocketMaxRetainedTurn}}
	media := strings.Repeat("a", (16<<20)+1)
	first := map[string]any{"input": []any{map[string]any{"role": "user", "content": media}}}
	require.NoError(t, prepareWebSocketPayloadForLease(first, lease))
	require.True(t, lease.rememberTurn("resp", json.RawMessage("[]")))
	require.Equal(t, sha256.Size+2, pc.retainedBytes)

	for _, changed := range []bool{true, false} {
		content := media
		if changed {
			content = media[:len(media)-1] + "b"
		}
		next := map[string]any{"input": []any{map[string]any{"content": content, "role": "user"}, map[string]any{"role": "user", "content": "next"}}}
		require.NoError(t, prepareWebSocketPayloadForLease(next, &webSocketLease{pooled: pc, reused: true}))
		if changed {
			require.NotContains(t, next, "previous_response_id")
			require.Len(t, next["input"], 2)
		} else {
			require.Equal(t, "resp", next["previous_response_id"])
			require.Len(t, next["input"], 1)
		}
	}
}

func TestWebSocketInputFingerprintPreservesNumbersAndIgnoresObjectOrder(t *testing.T) {
	pc := &pooledWebSocketConn{}
	first, err := buildWebSocketCreatePayload([]byte(`{"input":[{"role":"user","n":9007199254740992}]}`))
	require.NoError(t, err)
	lease := &webSocketLease{pooled: pc}
	require.NoError(t, prepareWebSocketPayloadForLease(first, lease))
	require.True(t, lease.rememberTurn("resp", json.RawMessage("[]")))
	for _, n := range []string{"9007199254740993", "9007199254740992"} {
		next, err := buildWebSocketCreatePayload([]byte(`{"input":[{"n":` + n + `,"role":"user"},{"role":"user","content":"next"}]}`))
		require.NoError(t, err)
		require.NoError(t, prepareWebSocketPayloadForLease(next, &webSocketLease{pooled: pc, reused: true}))
		_, matched := next["previous_response_id"]
		require.Equal(t, n == "9007199254740992", matched)
	}
}
