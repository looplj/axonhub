package api

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/stretchr/testify/require"
	"github.com/tidwall/gjson"

	"github.com/looplj/axonhub/internal/server/orchestrator"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/streams"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

func TestResponsesWebSocketInterruptsActiveHTTPStreamAndPreservesCompletedItems(t *testing.T) {
	upstreamCanceled := make(chan struct{})
	turnCount := 0
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		turnCount++
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)

		if turnCount == 1 {
			_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_sse\",\"object\":\"response\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
			_, _ = io.WriteString(w, "event: response.output_item.done\ndata: {\"type\":\"response.output_item.done\",\"sequence_number\":1,\"output_index\":0,\"item\":{\"id\":\"item_done\",\"type\":\"message\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"done\"}]}}\n\n")
			_, _ = io.WriteString(w, "event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"sequence_number\":2,\"item_id\":\"item_partial\",\"delta\":\"half\"}\n\n")
			flusher.Flush()

			select {
			case <-r.Context().Done():
				close(upstreamCanceled)
			case <-time.After(5 * time.Second):
			}
			return
		}

		_, _ = io.WriteString(w, "event: response.completed\ndata: {\"type\":\"response.completed\",\"sequence_number\":0,\"response\":{\"id\":\"resp_next\",\"object\":\"response\",\"status\":\"completed\",\"output\":[]}}\n\n")
		flusher.Flush()
	}))
	defer upstream.Close()

	client := httpclient.NewHttpClientWithClient(upstream.Client())
	defer client.CloseIdleConnections()
	process := func(ctx context.Context, request *httpclient.Request) (orchestrator.ChatCompletionResult, error) {
		upstreamRequest := *request
		upstreamRequest.URL = upstream.URL + "/v1/responses"
		upstreamRequest.Auth = nil
		stream, err := client.DoStream(ctx, &upstreamRequest)
		if err != nil {
			return orchestrator.ChatCompletionResult{}, err
		}
		return orchestrator.ChatCompletionResult{ChatCompletionStream: stream}, nil
	}

	server := newResponsesWebSocketTestServer(t, process, nil)
	conn := dialResponsesWebSocket(t, server.URL, nil)
	defer conn.CloseNow()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-test","input":"hello"}`)))

	for _, wantType := range []string{"response.created", "response.output_item.done", "response.output_text.delta"} {
		_, ev, err := conn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, wantType, gjson.GetBytes(ev, "type").String())
	}

	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.interrupt","response_id":"resp_sse","mode":"discard_partial_items"}`)))

	select {
	case <-upstreamCanceled:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream stream context was not canceled on response.interrupt")
	}

	_, incomplete, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "response.incomplete", gjson.GetBytes(incomplete, "type").String())
	require.Equal(t, "resp_sse", gjson.GetBytes(incomplete, "response.id").String())
	require.Equal(t, "incomplete", gjson.GetBytes(incomplete, "response.status").String())
	require.Equal(t, "interrupted", gjson.GetBytes(incomplete, "response.incomplete_details.reason").String())
	require.Len(t, gjson.GetBytes(incomplete, "response.output").Array(), 1)
	require.Equal(t, "item_done", gjson.GetBytes(incomplete, "response.output.0.id").String())

	// Connection remains healthy and reusable for subsequent response.create turns.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-test","input":"after-interrupt"}`)))
	_, nextEvent, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(nextEvent, "type").String())
	require.Equal(t, "resp_next", gjson.GetBytes(nextEvent, "response.id").String())
}

func TestResponsesWebSocketInterruptIsolatesNamedLanesAndHandlesNoOps(t *testing.T) {
	startedA := make(chan struct{})
	startedB := make(chan struct{})
	releaseB := make(chan struct{})

	process := func(ctx context.Context, request *httpclient.Request) (orchestrator.ChatCompletionResult, error) {
		input := gjson.GetBytes(request.Body, "input").String()
		switch input {
		case "turn-a":
			close(startedA)
			<-ctx.Done()
			return orchestrator.ChatCompletionResult{}, ctx.Err()
		case "turn-b":
			close(startedB)
			<-releaseB
			return orchestrator.ChatCompletionResult{
				ChatCompletionStream: streams.SliceStream([]*httpclient.StreamEvent{{
					Type: "response.completed",
					Data: []byte(`{"type":"response.completed","response":{"id":"resp_b","status":"completed"}}`),
				}}),
			}, nil
		default:
			return orchestrator.ChatCompletionResult{
				ChatCompletionStream: streams.SliceStream([]*httpclient.StreamEvent{{
					Type: "response.completed",
					Data: []byte(`{"type":"response.completed","response":{"id":"resp_followup","status":"completed"}}`),
				}}),
			}, nil
		}
	}

	server := newResponsesWebSocketTestServer(t, process, nil)
	conn := dialResponsesWebSocket(t, server.URL, nil)
	defer conn.CloseNow()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Invalid interrupt fields return 400 without closing the socket.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.interrupt","response_id":123}`)))
	_, badEv, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "error", gjson.GetBytes(badEv, "type").String())
	require.Equal(t, int64(http.StatusBadRequest), gjson.GetBytes(badEv, "status").Int())
	require.Equal(t, "response_id", gjson.GetBytes(badEv, "error.param").String())

	// Interrupting when no turn is active is a benign no-op.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.interrupt","response_id":"resp_missing"}`)))

	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","stream_id":"lane-a","model":"gpt-test","input":"turn-a"}`)))
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","stream_id":"lane-b","model":"gpt-test","input":"turn-b"}`)))
	<-startedA
	<-startedB

	// Interrupt only lane-a; lane-b must keep running cleanly.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.interrupt","stream_id":"lane-a","mode":"discard_partial_items"}`)))
	_, evA, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "response.incomplete", gjson.GetBytes(evA, "type").String())
	require.Equal(t, "lane-a", gjson.GetBytes(evA, "stream_id").String())

	// Subsequent turn on lane-a works immediately; release lane-b so both complete.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","stream_id":"lane-a","model":"gpt-test","input":"followup"}`)))
	close(releaseB)
	seen := map[string]string{}
	for range 2 {
		_, ev, err := conn.Read(ctx)
		require.NoError(t, err)
		require.Equal(t, "response.completed", gjson.GetBytes(ev, "type").String())
		seen[gjson.GetBytes(ev, "stream_id").String()] = gjson.GetBytes(ev, "response.id").String()
	}
	require.Equal(t, "resp_b", seen["lane-b"])
	require.Equal(t, "resp_followup", seen["lane-a"])
}

func TestResponsesWebSocketInterruptByResponseIDSkipsUnknownDefaultLane(t *testing.T) {
	defaultStarted := make(chan struct{})
	releaseDefault := make(chan struct{})
	upstreamB := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		w.WriteHeader(http.StatusOK)
		flusher := w.(http.Flusher)
		_, _ = io.WriteString(w, "event: response.created\ndata: {\"type\":\"response.created\",\"sequence_number\":0,\"response\":{\"id\":\"resp_b\",\"object\":\"response\",\"status\":\"in_progress\",\"output\":[]}}\n\n")
		flusher.Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
	}))
	defer upstreamB.Close()

	client := httpclient.NewHttpClientWithClient(upstreamB.Client())
	defer client.CloseIdleConnections()
	process := func(ctx context.Context, request *httpclient.Request) (orchestrator.ChatCompletionResult, error) {
		input := gjson.GetBytes(request.Body, "input").String()
		if input == "default-waiting" {
			close(defaultStarted)
			<-releaseDefault
			return orchestrator.ChatCompletionResult{
				ChatCompletionStream: streams.SliceStream([]*httpclient.StreamEvent{{
					Type: "response.completed",
					Data: []byte(`{"type":"response.completed","response":{"id":"resp_default","status":"completed"}}`),
				}}),
			}, nil
		}
		upstreamRequest := *request
		upstreamRequest.URL = upstreamB.URL + "/v1/responses"
		upstreamRequest.Auth = nil
		stream, err := client.DoStream(ctx, &upstreamRequest)
		if err != nil {
			return orchestrator.ChatCompletionResult{}, err
		}
		return orchestrator.ChatCompletionResult{ChatCompletionStream: stream}, nil
	}

	server := newResponsesWebSocketTestServer(t, process, nil)
	conn := dialResponsesWebSocket(t, server.URL, nil)
	defer conn.CloseNow()

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()

	// Default lane is active but has not announced a response ID yet.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","model":"gpt-test","input":"default-waiting"}`)))
	<-defaultStarted

	// Named lane announces resp_b.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.create","stream_id":"lane-b","model":"gpt-test","input":"named-b"}`)))
	_, evCreated, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "response.created", gjson.GetBytes(evCreated, "type").String())
	require.Equal(t, "resp_b", gjson.GetBytes(evCreated, "response.id").String())

	// Interrupt targeting resp_b without stream_id must not hit default lane.
	require.NoError(t, conn.Write(ctx, websocket.MessageText, []byte(`{"type":"response.interrupt","response_id":"resp_b"}`)))
	_, evIncomplete, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "response.incomplete", gjson.GetBytes(evIncomplete, "type").String())
	require.Equal(t, "lane-b", gjson.GetBytes(evIncomplete, "stream_id").String())
	require.Equal(t, "resp_b", gjson.GetBytes(evIncomplete, "response.id").String())

	// Default lane remains uninterrupted and completes normally.
	close(releaseDefault)
	_, evDefault, err := conn.Read(ctx)
	require.NoError(t, err)
	require.Equal(t, "response.completed", gjson.GetBytes(evDefault, "type").String())
	require.Equal(t, "resp_default", gjson.GetBytes(evDefault, "response.id").String())
}

func TestResponsesWebSocketActiveTurnRetainedBudgetLifecycle(t *testing.T) {
	budget := shared.NewResponsesBudget(64)
	turn := &responsesWebSocketActiveTurn{budget: budget}

	turn.observeResponse([]byte(`{"type":"response.created","response":{"id":"r1"}}`))
	turn.observeDeliveredEvent([]byte(`{"type":"response.output_item.done","sequence_number":1,"item":{"id":"i1"}}`))

	_, _, _, items, truncated := turn.snapshotForIncomplete()
	require.False(t, truncated)
	require.Len(t, items, 1)

	turn.observeDeliveredEvent([]byte(`{"type":"response.output_item.done","sequence_number":2,"item":{"id":"i2","text":"01234567890123456789012345678901234567890123456789"}}`))

	_, _, _, items, truncated = turn.snapshotForIncomplete()
	require.True(t, truncated)
	require.Empty(t, items)

	turn.releaseRetained()
	require.True(t, budget.Replace(0, 64))
	require.True(t, budget.Replace(64, 0))
}

func TestResponsesWebSocketInterruptedRetainedBudgetOverflowWritesError(t *testing.T) {
	budget := shared.NewResponsesBudget(64)
	turn := &responsesWebSocketActiveTurn{budget: budget}
	turn.observeResponse([]byte(`{"type":"response.created","response":{"id":"r1"}}`))
	turn.observeDeliveredEvent([]byte(`{"type":"response.output_item.done","sequence_number":1,"item":{"id":"i1"}}`))
	turn.observeDeliveredEvent([]byte(`{"type":"response.output_item.done","sequence_number":2,"item":{"id":"i2","text":"01234567890123456789012345678901234567890123456789"}}`))

	errCh := make(chan error, 1)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		conn, err := websocket.Accept(w, r, nil)
		if err != nil {
			errCh <- err
			return
		}
		defer conn.CloseNow()

		writer := &responsesWebSocketWriter{conn: conn}
		errCh <- writeResponsesWebSocketInterrupted(r.Context(), writer, turn, "lane-overflow")
		_ = conn.Close(websocket.StatusNormalClosure, "done")
	}))
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	wsURL := "ws" + srv.URL[len("http"):]
	conn, resp, err := websocket.Dial(ctx, wsURL, nil)
	if resp != nil && resp.Body != nil {
		_ = resp.Body.Close()
	}
	require.NoError(t, err)
	defer conn.CloseNow()

	_, ev, err := conn.Read(ctx)
	require.NoError(t, err)
	require.NoError(t, <-errCh)

	require.Equal(t, "error", gjson.GetBytes(ev, "type").String())
	require.Equal(t, int64(http.StatusInternalServerError), gjson.GetBytes(ev, "status").Int())
	require.Equal(t, "lane-overflow", gjson.GetBytes(ev, "stream_id").String())
	require.Equal(t, "server_error", gjson.GetBytes(ev, "error.type").String())
	require.Equal(t, "responses_incomplete_output_budget_exceeded", gjson.GetBytes(ev, "error.code").String())
}
