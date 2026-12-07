package shared

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestDecodeOpenAIEncryptedContent(t *testing.T) {
	tests := []struct {
		name     string
		content  *string
		expected *string
	}{
		{
			name:     "nil content",
			content:  nil,
			expected: nil,
		},
		{
			name:     "empty string - rejected",
			content:  new(""),
			expected: nil,
		},
		{
			name:     "openai-like encrypted content (gAAAA prefix)",
			content:  new("gAAAAABpg2hk4yLqQUPBKlNLPwYE5lSfBmhv0P1P10QyeNeFLD2yVYYnLJY8"),
			expected: new("gAAAAABpg2hk4yLqQUPBKlNLPwYE5lSfBmhv0P1P10QyeNeFLD2yVYYnLJY8"),
		},
		{
			name:     "anthropic-like signature (Eq prefix) - rejected",
			content:  new("EqQBCAEDEgQIAhAEGAAgAigBMOzOAg=="),
			expected: nil,
		},
		{
			name:     "gemini-like protobuf base64 - rejected",
			content:  new("CgNmb28="),
			expected: nil,
		},
		{
			name:     "unknown standard base64 - rejected",
			content:  new("SGVsbG8="),
			expected: nil,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := DecodeOpenAIEncryptedContent(tt.content)
			if tt.expected == nil {
				require.Nil(t, result)
			} else {
				require.NotNil(t, result)
				require.Equal(t, *tt.expected, *result)
			}
		})
	}
}

func TestEncodeOpenAIEncryptedContent(t *testing.T) {
	tests := []struct {
		name     string
		content  *string
		expected *string
	}{
		{
			name:     "nil content",
			content:  nil,
			expected: nil,
		},
		{
			name:     "valid content",
			content:  new("gAAAAABpg2hk4yLqQUPBKlNLPwYE5lSfBmhv0"),
			expected: new("gAAAAABpg2hk4yLqQUPBKlNLPwYE5lSfBmhv0"),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			result := EncodeOpenAIEncryptedContent(tt.content)
			if tt.expected == nil {
				require.Nil(t, result)
			} else {
				require.NotNil(t, result)
				require.Equal(t, *tt.expected, *result)
			}
		})
	}
}

func TestClampGeneratedPromptCacheKey(t *testing.T) {
	tests := []struct {
		name      string
		key       string
		unchanged bool
	}{
		{name: "short key", key: "session-123", unchanged: true},
		{name: "64-character boundary", key: strings.Repeat("a", 64), unchanged: true},
		{name: "65-character boundary", key: strings.Repeat("b", 65)},
		{name: "64-character multibyte boundary", key: strings.Repeat("界", 64), unchanged: true},
		{name: "65-character multibyte boundary", key: strings.Repeat("界", 65)},
		{name: "long key", key: strings.Repeat("c", 128)},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := ClampGeneratedPromptCacheKey(tt.key)
			if tt.unchanged {
				require.Equal(t, tt.key, got)
				return
			}

			digest := sha256.Sum256([]byte(tt.key))
			require.Len(t, got, 32)
			require.Regexp(t, `^[0-9a-f]{32}$`, got)
			require.Equal(t, hex.EncodeToString(digest[:])[:32], got)
			require.Equal(t, got, ClampGeneratedPromptCacheKey(tt.key))
		})
	}
}

func TestOpenAIEncodeDecodeRoundTrip(t *testing.T) {
	original := new("gAAAAABpg2hk4yLqQUPBKlNLPwYE5lSfBmhv0")

	encoded := EncodeOpenAIEncryptedContent(original)
	require.NotNil(t, encoded)
	require.Equal(t, *original, *encoded)

	decoded := DecodeOpenAIEncryptedContent(encoded)
	require.NotNil(t, decoded)
	require.Equal(t, *original, *decoded)
}
