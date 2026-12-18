package provider_quota

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestCodexQuotaChecker_UsesMinimalUsageHeaders(t *testing.T) {
	accessToken := buildCodexQuotaTestJWT(t, "acct_test")

	httpClient := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "/backend-api/wham/usage", req.URL.Path)
			require.Equal(t, "axonhub/1.0", req.Header.Get("User-Agent"))
			require.Empty(t, req.Header.Get("Originator"))
			require.Empty(t, req.Header.Get("Chatgpt-Account-Id"))
			require.Equal(t, "Bearer "+accessToken, req.Header.Get("Authorization"))

			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body:       io.NopCloser(strings.NewReader(`{"plan_type":"plus","rate_limit":{"allowed":true}}`)),
			}, nil
		}),
	})

	checker := NewCodexQuotaChecker(httpClient)

	quota, err := checker.CheckQuota(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: accessToken},
		},
	})
	require.NoError(t, err)
	require.Equal(t, "available", quota.Status)
	require.True(t, quota.Ready)
}

type roundTripFunc func(req *http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) {
	return f(req)
}

func buildCodexQuotaTestJWT(t *testing.T, accountID string) string {
	t.Helper()

	return signCodexQuotaTestJWT(t, jwt.MapClaims{
		"https://api.openai.com/auth": map[string]any{
			"chatgpt_account_id": accountID,
		},
	})
}

func signCodexQuotaTestJWT(t *testing.T, claims jwt.MapClaims) string {
	t.Helper()

	token := jwt.NewWithClaims(jwt.SigningMethodNone, claims)
	signed, err := token.SignedString(jwt.UnsafeAllowNoneSignatureType)
	require.NoError(t, err)

	return signed
}

func TestCodexQuotaChecker_ListCodexResetCredits_ReturnsEveryStatus(t *testing.T) {
	accessToken := buildCodexQuotaTestJWT(t, "acct_reset")
	calls := 0
	checker := NewCodexQuotaChecker(httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			require.Equal(t, "GET", req.Method)
			require.Equal(t, "/backend-api/wham/rate-limit-reset-credits", req.URL.Path)
			require.Equal(t, "Bearer "+accessToken, req.Header.Get("Authorization"))
			require.Equal(t, "acct_reset", req.Header.Get("Chatgpt-Account-Id"))
			return &http.Response{
				StatusCode: http.StatusOK,
				Body: io.NopCloser(strings.NewReader(`{"credits":[
					{"id":"current","status":"available","expires_at":"2026-09-08T00:00:00Z"},
					{"id":"used","status":"redeemed"},
					{"id":"past","status":"expired","expires_at":"invalid"},
					{"id":"other","status":"new_status"}
				],"available_count":1}`)),
			}, nil
		}),
	}))

	credits, err := checker.ListCodexResetCredits(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{AccessToken: accessToken}},
	})
	require.NoError(t, err)
	require.Equal(t, 1, calls)
	require.Len(t, credits, 4)
	require.Equal(t, "2026-09-08T00:00:00Z", credits[0].Expiry().Format(time.RFC3339))
	require.Equal(t, "redeemed", credits[1].Status)
	require.Nil(t, credits[1].Expiry())
	require.Equal(t, "expired", credits[2].Status)
	require.Nil(t, credits[2].Expiry())
	require.Equal(t, "new_status", credits[3].Status)
}

func TestCodexQuotaChecker_RedeemCodexResetCredit_UsesExactIDsAndChecksOutcome(t *testing.T) {
	accessToken := buildCodexQuotaTestJWT(t, "acct_reset")
	ch := &ent.Channel{
		Credentials: objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{AccessToken: accessToken}},
	}
	for _, tc := range []struct {
		name      string
		body      string
		confirmed bool
	}{
		{"confirmed", `{"code":"reset","windows_reset":1,"credit":{"id":"target","status":"redeemed"}}`, true},
		{"wrong credit", `{"code":"reset","windows_reset":1,"credit":{"id":"other","status":"redeemed"}}`, false},
		{"not redeemed", `{"code":"reset","credit":{"id":"target","status":"available"}}`, false},
		{"missing code", `{"credit":{"id":"target","status":"redeemed"}}`, false},
		{"invalid body", `?`, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			checker := NewCodexQuotaChecker(httpclient.NewHttpClientWithClient(&http.Client{
				Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
					calls++
					require.Equal(t, "POST", req.Method)
					require.Equal(t, "/backend-api/wham/rate-limit-reset-credits/consume", req.URL.Path)
					require.Equal(t, "Bearer "+accessToken, req.Header.Get("Authorization"))
					require.Equal(t, "acct_reset", req.Header.Get("Chatgpt-Account-Id"))
					body, err := io.ReadAll(req.Body)
					require.NoError(t, err)
					require.JSONEq(t, `{"credit_id":"target","redeem_request_id":"persisted"}`, string(body))
					return &http.Response{
						StatusCode: http.StatusOK,
						Body:       io.NopCloser(strings.NewReader(tc.body)),
					}, nil
				}),
			}))

			result, err := checker.RedeemCodexResetCredit(context.Background(), ch, "target", "persisted")
			require.Equal(t, 1, calls)
			if tc.confirmed {
				require.NoError(t, err)
				require.Equal(t, CodexResetConsumeResponse{
					Code:         "reset",
					WindowsReset: 1,
					Credit:       CodexResetCredit{ID: "target", Status: "redeemed"},
				}, result)
			} else {
				require.Error(t, err)
			}
		})
	}
}

func TestCodexQuotaChecker_RedeemCodexResetCredit_DoesNotFollowRedirect(t *testing.T) {
	calls := 0
	checker := NewCodexQuotaChecker(httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			calls++
			return &http.Response{
				StatusCode: http.StatusTemporaryRedirect,
				Header:     http.Header{"Location": []string{"/redirected"}},
				Body:       http.NoBody,
			}, nil
		}),
	}))

	_, err := checker.RedeemCodexResetCredit(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: buildCodexQuotaTestJWT(t, "acct_reset")},
		},
	}, "target", "persisted")
	require.Error(t, err)
	require.Equal(t, 1, calls)
}

func TestCodexResetAccountKey_RotationAndLegacyCredentials(t *testing.T) {
	now := time.Now()
	buildChannel := func(accountID, login, secondaryLogin, refresh string, expiresAt time.Time) *ent.Channel {
		auth := map[string]any{"chatgpt_account_id": accountID}
		if secondaryLogin != "" {
			auth["chatgpt_user_id"] = secondaryLogin
		}
		claims := jwt.MapClaims{"https://api.openai.com/auth": auth}
		if login != "" {
			claims["sub"] = login
		}
		if !expiresAt.IsZero() {
			claims["exp"] = expiresAt.Unix()
		}
		return &ent.Channel{Credentials: objects.ChannelCredentials{OAuth: &objects.OAuthCredentials{
			AccessToken:  signCodexQuotaTestJWT(t, claims),
			RefreshToken: refresh,
			ExpiresAt:    now.Add(time.Hour),
		}}}
	}

	original := buildChannel("account", "login", "", "refresh1", now.Add(time.Hour))
	key, err := CodexResetAccountKey(original)
	require.NoError(t, err)
	require.Regexp(t, `^[a-f0-9]{64}$`, key)
	require.True(t, CodexResetTokenFresh(original))

	for _, ch := range []*ent.Channel{
		buildChannel("account", "login", "other-claim", "refresh2", now.Add(2*time.Hour)),
		buildChannel("account", "", "login", "refresh2", now.Add(time.Hour)),
		buildChannel("account", "login", "", "refresh2", now.Add(-time.Hour)),
	} {
		rotatedKey, err := CodexResetAccountKey(ch)
		require.NoError(t, err)
		require.Equal(t, key, rotatedKey)
		manualKey, err := CodexManualResetAccountKey(ch)
		require.NoError(t, err)
		require.Equal(t, key, manualKey)
	}
	require.False(t, CodexResetTokenFresh(buildChannel("account", "login", "", "refresh", now.Add(-time.Hour))))
	require.False(t, CodexResetTokenFresh(buildChannel("account", "login", "", "refresh", time.Time{})))

	for _, ch := range []*ent.Channel{
		buildChannel("different-account", "login", "", "refresh", now.Add(time.Hour)),
		buildChannel("account", "different-login", "", "refresh", now.Add(time.Hour)),
	} {
		different, err := CodexResetAccountKey(ch)
		require.NoError(t, err)
		require.NotEqual(t, key, different)
	}

	legacy := buildChannel("account", "", "", "refresh", time.Time{})
	raw, err := json.Marshal(legacy.Credentials.OAuth)
	require.NoError(t, err)
	legacy.Credentials.OAuth = nil
	legacy.Credentials.APIKey = string(raw)
	_, err = CodexResetAccountKey(legacy)
	require.Error(t, err)
	manualKey, err := CodexManualResetAccountKey(legacy)
	require.NoError(t, err)
	require.NotEqual(t, key, manualKey)
	providerKey, err := CodexResetProviderAccountKey(original)
	require.NoError(t, err)
	require.Equal(t, providerKey, manualKey)
}

func TestCodexQuotaUsageSignals(t *testing.T) {
	checker := NewCodexQuotaChecker(nil)
	for _, tc := range []struct {
		name    string
		body    string
		used    bool
		cleared bool
	}{
		{"positive usage", `{"rate_limit":{"primary_window":{"used_percent":1}}}`, true, false},
		{"explicit exhaustion", `{"rate_limit":{"limit_reached":true}}`, true, false},
		{"disallowed", `{"rate_limit":{"allowed":false}}`, true, false},
		{"absent percentages", `{"rate_limit":{"allowed":true,"primary_window":{"reset_after_seconds":20}}}`, false, false},
		{"absent usage windows", `{"rate_limit":{"allowed":true}}`, false, false},
		{"all reported zero", `{"rate_limit":{"primary_window":{"used_percent":0},"secondary_window":{"used_percent":0}}}`, false, true},
		{"one unknown window", `{"rate_limit":{"primary_window":{"used_percent":0},"secondary_window":{}}}`, false, false},
		{"review only", `{"code_review_rate_limit":{"limit_reached":true,"primary_window":{"used_percent":100}}}`, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			quota, err := checker.parseResponse([]byte(tc.body))
			require.NoError(t, err)
			require.Equal(t, tc.used, CodexQuotaHasUsage(quota))
			require.Equal(t, tc.cleared, CodexQuotaUsageCleared(quota))
		})
	}
}

func TestCodexQuotaChecker_ListResets_ReturnsAvailableResets(t *testing.T) {
	accessToken := buildCodexQuotaTestJWT(t, "acct_reset")

	httpClient := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			require.Equal(t, "GET", req.Method)
			require.Equal(t, "/backend-api/wham/rate-limit-reset-credits", req.URL.Path)
			require.Equal(t, "Bearer "+accessToken, req.Header.Get("Authorization"))
			require.Equal(t, "acct_reset", req.Header.Get("Chatgpt-Account-Id"))

			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{
					"credits": [
						{"id": "cred_1", "status": "available", "reset_type": "codex_rate_limits", "granted_at": "2026-09-01T00:00:00Z", "expires_at": "2026-09-08T00:00:00Z"},
						{"id": "cred_2", "status": "redeemed"}
					],
					"available_count": 1
				}`)),
			}, nil
		}),
	})

	checker := NewCodexQuotaChecker(httpClient)
	resets, err := checker.ListResets(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: accessToken},
		},
	})

	require.NoError(t, err)
	require.True(t, resets.Supported)
	require.Len(t, resets.Resets, 1)
	require.Equal(t, "cred_1", resets.Resets[0].ID)
	require.Equal(t, "available", resets.Resets[0].Status)
	require.Equal(t, "codex_rate_limits", resets.Resets[0].Type)
	require.Equal(t, "2026-09-01T00:00:00Z", resets.Resets[0].GrantedAt.Format(time.RFC3339))
	require.Equal(t, "2026-09-08T00:00:00Z", resets.Resets[0].ExpiresAt.Format(time.RFC3339))
}

func TestCodexQuotaChecker_ListResets_ReturnsEmptyAvailability(t *testing.T) {
	accessToken := buildCodexQuotaTestJWT(t, "acct_reset")

	httpClient := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{
					"credits": [
						{"id": "cred_1", "status": "redeemed"}
					],
					"available_count": 0
				}`)),
			}, nil
		}),
	})

	checker := NewCodexQuotaChecker(httpClient)
	resets, err := checker.ListResets(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: accessToken},
		},
	})

	require.NoError(t, err)
	require.True(t, resets.Supported)
	require.Empty(t, resets.Resets)
}

func TestCodexQuotaChecker_Reset_ConsumesFirstAvailableReset(t *testing.T) {
	accessToken := buildCodexQuotaTestJWT(t, "acct_reset")
	requestCount := 0

	httpClient := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			requestCount++
			switch requestCount {
			case 1:
				require.Equal(t, "GET", req.Method)
				require.Equal(t, "/backend-api/wham/rate-limit-reset-credits", req.URL.Path)
				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{
						"credits": [
							{"id": "cred_1", "status": "redeemed"},
							{"id": "cred_2", "status": "available", "reset_type": "codex_rate_limits"}
						],
						"available_count": 1
					}`)),
				}, nil
			case 2:
				require.Equal(t, "POST", req.Method)
				require.Equal(t, "/backend-api/wham/rate-limit-reset-credits/consume", req.URL.Path)
				require.Equal(t, "acct_reset", req.Header.Get("Chatgpt-Account-Id"))

				body, err := io.ReadAll(req.Body)
				require.NoError(t, err)
				require.Contains(t, string(body), `"credit_id":"cred_2"`)
				require.Contains(t, string(body), `"redeem_request_id":"`)

				return &http.Response{
					StatusCode: http.StatusOK,
					Header:     make(http.Header),
					Body: io.NopCloser(strings.NewReader(`{
						"code": "reset",
						"windows_reset": 1,
						"credit": {"id": "cred_2", "status": "redeemed", "redeemed_at": "2026-06-13T13:12:31Z"}
					}`)),
				}, nil
			default:
				t.Fatalf("unexpected request: %d", requestCount)
				return nil, nil
			}
		}),
	})

	checker := NewCodexQuotaChecker(httpClient)
	err := checker.Reset(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: accessToken},
		},
	})

	require.NoError(t, err)
	require.Equal(t, 2, requestCount)
}

func TestCodexQuotaChecker_Reset_ReturnsErrorWhenNoAvailableReset(t *testing.T) {
	accessToken := buildCodexQuotaTestJWT(t, "acct_reset")

	httpClient := httpclient.NewHttpClientWithClient(&http.Client{
		Transport: roundTripFunc(func(req *http.Request) (*http.Response, error) {
			return &http.Response{
				StatusCode: http.StatusOK,
				Header:     make(http.Header),
				Body: io.NopCloser(strings.NewReader(`{
					"credits": [{"id": "cred_1", "status": "redeemed"}],
					"available_count": 0
				}`)),
			}, nil
		}),
	})

	checker := NewCodexQuotaChecker(httpClient)
	err := checker.Reset(context.Background(), &ent.Channel{
		Credentials: objects.ChannelCredentials{
			OAuth: &objects.OAuthCredentials{AccessToken: accessToken},
		},
	})

	require.Error(t, err)
	require.Contains(t, err.Error(), "no available codex reset credit")
}
