package codex

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/google/uuid"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm/oauth"
	"github.com/looplj/axonhub/llm/simulator"
	"github.com/looplj/axonhub/llm/transformer/openai"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

type staticTokenGetter struct {
	creds *oauth.OAuthCredentials
}

const testChatAccountID = "acct_test"

func (g staticTokenGetter) Get(ctx context.Context) (*oauth.OAuthCredentials, error) {
	return g.creds, nil
}

func testAccessTokenWithAccountID(t *testing.T) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodHS256, jwt.MapClaims{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": testChatAccountID,
		},
	})

	signed, err := token.SignedString([]byte("test-secret"))
	require.NoError(t, err)

	return signed
}

func TestCodexOutbound_MinimalIdentityHeaders(t *testing.T) {
	ctx := context.Background()
	accessToken := testAccessTokenWithAccountID(t)
	sim := newCodexSimulatorWithToken(t, accessToken)
	req := newCodexChatCompletionRequest(t)
	req.Header.Set("Conversation_id", "legacy-conversation")
	req.Header.Set("Session_id", "provided-session")
	req.Header.Set("Version", "9.9.9")

	finalReq, err := sim.Simulate(ctx, req)
	require.NoError(t, err)
	require.NotNil(t, finalReq)

	assert.Equal(t, codexAPIURL, finalReq.URL.String())
	assert.Equal(t, "application/json", finalReq.Header.Get("Content-Type"))
	assert.Equal(t, AxonHubOriginator, finalReq.Header.Get("Originator"))
	assert.Equal(t, codexDefaultUserAgent, finalReq.Header.Get("User-Agent"))
	assert.Equal(t, "provided-session", finalReq.Header.Get("Session-Id"))
	assert.Empty(t, finalReq.Header.Get("Session_id"))
	assert.Equal(t, testChatAccountID, finalReq.Header.Get("Chatgpt-Account-Id"))
	assert.Equal(t, "Bearer "+accessToken, finalReq.Header.Get("Authorization"))
	assert.Equal(t, "legacy-conversation", finalReq.Header.Get("Conversation_id"))
	assert.Equal(t, "9.9.9", finalReq.Header.Get("Version"))
}

func TestCodexOutbound_GuardianHeaders(t *testing.T) {
	for _, tc := range []struct {
		name         string
		baseURL      string
		accessToken  string
		model        string
		wantGuardian bool
	}{
		{name: "subscription review", accessToken: testAccessTokenWithAccountID(t), model: AutoReviewModel, wantGuardian: true},
		{name: "subscription chat", accessToken: testAccessTokenWithAccountID(t), model: "gpt-6-luna"},
		{name: "API key", accessToken: "sk-test", model: AutoReviewModel},
		{name: "compatible relay", baseURL: "https://relay.example/v1", accessToken: testAccessTokenWithAccountID(t), model: AutoReviewModel},
	} {
		t.Run(tc.name, func(t *testing.T) {
			outbound, err := NewOutboundTransformer(Params{
				BaseURL: tc.baseURL,
				TokenProvider: staticTokenGetter{
					creds: &oauth.OAuthCredentials{AccessToken: tc.accessToken},
				},
			})
			require.NoError(t, err)

			sim := simulator.NewSimulator(openai.NewInboundTransformer(), outbound)
			body := `{"model":"` + tc.model + `","messages":[{"role":"user","content":"Review this action."}]}`
			req, err := http.NewRequest(http.MethodPost, "http://localhost:8090/v1/chat/completions", strings.NewReader(body))
			require.NoError(t, err)
			req.Header.Set("Content-Type", "application/json")

			finalReq, err := sim.Simulate(context.Background(), req)
			require.NoError(t, err)
			if tc.wantGuardian {
				assert.Equal(t, "reviewer", finalReq.Header.Get("X-Codex-Guardian"))
				assert.Equal(t, "guardian", finalReq.Header.Get("X-Openai-Subagent"))
			} else {
				assert.Empty(t, finalReq.Header.Get("X-Codex-Guardian"))
				assert.Empty(t, finalReq.Header.Get("X-Openai-Subagent"))
			}
		})
	}
}

// TestCodexOutbound_AllowsInboundOriginatorOverride pins the identity override
// split: Originator is still taken from the inbound client, while the client
// User-Agent is not copied (forwarding it is opt-in via the orchestrator's
// user-agent pass-through switch).
func TestCodexOutbound_AllowsInboundOriginatorOverride(t *testing.T) {
	ctx := context.Background()
	sim := newCodexSimulator(t)
	req := newCodexChatCompletionRequest(t)
	req.Header.Set("Originator", legacyCodexOriginator())
	req.Header.Set("User-Agent", legacyCodexUserAgent())

	finalReq, err := sim.Simulate(ctx, req)
	require.NoError(t, err)

	assert.Equal(t, legacyCodexOriginator(), finalReq.Header.Get("Originator"))
	assert.Equal(t, codexDefaultUserAgent, finalReq.Header.Get("User-Agent"))
	assert.NotEqual(t, legacyCodexUserAgent(), finalReq.Header.Get("User-Agent"))
}

func TestCodexOutbound_PassthroughModernCodexHeaders(t *testing.T) {
	ctx := context.Background()
	sim := newCodexSimulator(t)
	req := newCodexChatCompletionRequest(t)
	req.Header.Set("X-Codex-Turn-Metadata", `{"session_id":"turn-session","turn_id":"turn-123"}`)
	req.Header.Set("X-Codex-Window-Id", "window-123")
	req.Header.Set("X-Client-Request-Id", "request-123")
	req.Header.Set("X-Codex-Beta-Features", "js_repl")
	req.Header.Set("Thread-Id", "thread-123")
	req.Header.Set("X-Openai-Internal-Codex-Responses-Lite", "true")

	finalReq, err := sim.Simulate(ctx, req)
	require.NoError(t, err)

	assert.Equal(t, `{"session_id":"turn-session","turn_id":"turn-123"}`, finalReq.Header.Get("X-Codex-Turn-Metadata"))
	assert.Equal(t, "window-123", finalReq.Header.Get("X-Codex-Window-Id"))
	assert.Equal(t, "request-123", finalReq.Header.Get("X-Client-Request-Id"))
	assert.Equal(t, "js_repl", finalReq.Header.Get("X-Codex-Beta-Features"))
	assert.Equal(t, "thread-123", finalReq.Header.Get("Thread-Id"))
	assert.Equal(t, "true", finalReq.Header.Get("X-Openai-Internal-Codex-Responses-Lite"))
}

func TestCodexOutbound_NonCodexInboundDefaults(t *testing.T) {
	ctx := context.Background()
	sim := newCodexSimulator(t)
	// Plain OpenAI-compatible client: no Session-Id / Thread-Id / X-Codex-* headers.
	req := newCodexChatCompletionRequest(t)
	req.Header.Set("Session-Id", "fixed-session")

	finalReq, err := sim.Simulate(ctx, req)
	require.NoError(t, err)

	sessionID := "fixed-session"
	windowID := sessionID + ":0"

	// Identity headers are fabricated from the resolved session so the upstream
	// sees a complete Codex session shape even for non-Codex clients.
	assert.Equal(t, sessionID, finalReq.Header.Get("Thread-Id"))
	assert.Equal(t, sessionID, finalReq.Header.Get("Conversation_id"))
	assert.Equal(t, windowID, finalReq.Header.Get("X-Codex-Window-Id"))
	assert.Equal(t, fabricatedBetaFeatures, finalReq.Header.Get("X-Codex-Beta-Features"))
	// Responses Lite is a private protocol mode and must not be fabricated for
	// ordinary OpenAI-compatible clients.
	assert.Empty(t, finalReq.Header.Get("X-Openai-Internal-Codex-Responses-Lite"))

	// X-Client-Request-Id and the turn id are per-request UUIDs.
	clientRequestID := finalReq.Header.Get("X-Client-Request-Id")
	require.NotEmpty(t, clientRequestID)
	_, err = uuid.Parse(clientRequestID)
	assert.NoError(t, err)

	var turnMetadata TurnMetadata
	require.NoError(t, json.Unmarshal([]byte(finalReq.Header.Get("X-Codex-Turn-Metadata")), &turnMetadata))
	// installation_id is deterministically derived from the ChatGPT account id.
	assert.Equal(t, uuid.NewSHA1(uuid.NameSpaceOID, []byte(testChatAccountID)).String(), turnMetadata.InstallationID)
	assert.Equal(t, sessionID, turnMetadata.SessionID)
	assert.Equal(t, sessionID, turnMetadata.ThreadID)
	assert.Equal(t, windowID, turnMetadata.WindowID)
	assert.Equal(t, "turn", turnMetadata.RequestKind)
	assert.Equal(t, "user", turnMetadata.ThreadSource)
	assert.Equal(t, "none", turnMetadata.Sandbox)
	assert.Empty(t, turnMetadata.Workspaces)
	_, err = uuid.Parse(turnMetadata.TurnID)
	assert.NoError(t, err)

	// turn_started_at_unix_ms is deterministic per session and stays inside the
	// current 10-minute bucket.
	nowMS := time.Now().UnixMilli()
	const bucketMS = int64(10 * time.Minute / time.Millisecond)
	bucketStart := nowMS - nowMS%bucketMS
	assert.GreaterOrEqual(t, turnMetadata.TurnStartedAtUnixMS, bucketStart)
	assert.Less(t, turnMetadata.TurnStartedAtUnixMS, bucketStart+bucketMS)

	// A second request for the same session fabricates the same turn started time.
	req2 := newCodexChatCompletionRequest(t)
	req2.Header.Set("Session-Id", "fixed-session")
	finalReq2, err := sim.Simulate(ctx, req2)
	require.NoError(t, err)
	var turnMetadata2 TurnMetadata
	require.NoError(t, json.Unmarshal([]byte(finalReq2.Header.Get("X-Codex-Turn-Metadata")), &turnMetadata2))
	assert.Equal(t, turnMetadata.TurnStartedAtUnixMS, turnMetadata2.TurnStartedAtUnixMS)
}

func TestCodexOutbound_SessionIDPrecedence(t *testing.T) {
	t.Run("inbound Session_id header is used", func(t *testing.T) {
		ctx := shared.WithSessionID(context.Background(), "context-session")
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)
		req.Header.Set("Session_id", "header-session")

		finalReq, err := sim.Simulate(ctx, req)
		require.NoError(t, err)

		assert.Equal(t, "header-session", finalReq.Header.Get("Session-Id"))
		assert.Empty(t, finalReq.Header.Get("Session_id"))
	})

	t.Run("inbound Session-Id (hyphen) header is used", func(t *testing.T) {
		ctx := shared.WithSessionID(context.Background(), "context-session")
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)
		req.Header.Set("Session-Id", "hyphen-session")

		finalReq, err := sim.Simulate(ctx, req)
		require.NoError(t, err)

		assert.Equal(t, "hyphen-session", finalReq.Header.Get("Session-Id"))
		assert.Empty(t, finalReq.Header.Get("Session_id"))
	})

	t.Run("no inbound Session_id uses session_id from X-Codex-Turn-Metadata", func(t *testing.T) {
		ctx := shared.WithSessionID(context.Background(), "context-session")
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)
		req.Header.Set("X-Codex-Turn-Metadata", `{"session_id":"turn-session","turn_id":"turn-123"}`)

		finalReq, err := sim.Simulate(ctx, req)
		require.NoError(t, err)

		assert.Equal(t, "turn-session", finalReq.Header.Get("Session-Id"))
		assert.Empty(t, finalReq.Header.Get("Session_id"))
	})

	t.Run("no inbound header but context has session uses context", func(t *testing.T) {
		ctx := shared.WithSessionID(context.Background(), "context-session")
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)

		finalReq, err := sim.Simulate(ctx, req)
		require.NoError(t, err)

		assert.Equal(t, "context-session", finalReq.Header.Get("Session-Id"))
		assert.Empty(t, finalReq.Header.Get("Session_id"))
	})

	t.Run("prompt cache session wins over per-request context session", func(t *testing.T) {
		ctx := shared.WithPromptCacheSessionID(shared.WithSessionID(context.Background(), "context-session"), "responses-stable")
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)

		finalReq, err := sim.Simulate(ctx, req)
		require.NoError(t, err)

		assert.Equal(t, "responses-stable", finalReq.Header.Get("Session-Id"))
		assert.Equal(t, "responses-stable", finalReq.Header.Get("Thread-Id"))
		var turnMetadata TurnMetadata
		require.NoError(t, json.Unmarshal([]byte(finalReq.Header.Get("X-Codex-Turn-Metadata")), &turnMetadata))
		assert.Equal(t, "responses-stable", turnMetadata.SessionID)
	})

	t.Run("inbound Session-Id header wins over prompt cache session", func(t *testing.T) {
		ctx := shared.WithPromptCacheSessionID(context.Background(), "responses-stable")
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)
		req.Header.Set("Session-Id", "hyphen-session")

		finalReq, err := sim.Simulate(ctx, req)
		require.NoError(t, err)

		assert.Equal(t, "hyphen-session", finalReq.Header.Get("Session-Id"))
	})

	t.Run("invalid X-Codex-Turn-Metadata falls back to context session", func(t *testing.T) {
		ctx := shared.WithSessionID(context.Background(), "context-session")
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)
		req.Header.Set("X-Codex-Turn-Metadata", `{"session_id":`)

		finalReq, err := sim.Simulate(ctx, req)
		require.NoError(t, err)

		assert.Equal(t, "context-session", finalReq.Header.Get("Session-Id"))
		assert.Empty(t, finalReq.Header.Get("Session_id"))
	})

	t.Run("no inbound no context generates uuid", func(t *testing.T) {
		sim := newCodexSimulator(t)
		req := newCodexChatCompletionRequest(t)

		finalReq, err := sim.Simulate(context.Background(), req)
		require.NoError(t, err)

		sessionID := finalReq.Header.Get("Session-Id")
		assert.NotEmpty(t, sessionID)
		_, parseErr := uuid.Parse(sessionID)
		assert.NoError(t, parseErr)
		assert.Empty(t, finalReq.Header.Get("Session_id"))

		assert.Equal(t, sessionID, finalReq.Header.Get("Conversation_id"))
		assert.Equal(t, codexDefaultVersion, finalReq.Header.Get("Version"))
	})
}

func newCodexSimulator(t *testing.T) *simulator.Simulator {
	t.Helper()

	return newCodexSimulatorWithToken(t, testAccessTokenWithAccountID(t))
}

func newCodexSimulatorWithToken(t *testing.T, accessToken string) *simulator.Simulator {
	t.Helper()

	inbound := openai.NewInboundTransformer()
	outbound, err := NewOutboundTransformer(Params{
		TokenProvider: staticTokenGetter{
			creds: &oauth.OAuthCredentials{
				AccessToken: accessToken,
				ExpiresAt:   time.Now().Add(time.Hour),
			},
		},
	})
	require.NoError(t, err)

	return simulator.NewSimulator(inbound, outbound)
}

func newCodexChatCompletionRequest(t *testing.T) *http.Request {
	t.Helper()

	bodyBytes, err := json.Marshal(map[string]any{
		"model": "gpt-5-codex",
		"messages": []map[string]any{{
			"role":    "user",
			"content": "Hello",
		}},
	})
	require.NoError(t, err)

	req, err := http.NewRequest(http.MethodPost, "http://localhost:8090/v1/chat/completions", bytes.NewReader(bodyBytes))
	require.NoError(t, err)
	req.Header.Set("Content-Type", "application/json")

	return req
}
