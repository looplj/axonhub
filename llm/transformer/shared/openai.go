package shared

import (
	"crypto/sha256"
	"encoding/hex"
	"unicode/utf8"
)

// EncodeOpenAIEncryptedContent encodes raw OpenAI encrypted content for storage.
// OpenAI encrypted_content is already base64-encoded, so this is a passthrough.
func EncodeOpenAIEncryptedContent(content *string) *string {
	if content == nil {
		return nil
	}
	return content
}

// DecodeOpenAIEncryptedContent checks whether a blob is safe to use as OpenAI encrypted content.
// Returns the raw value only if the blob is recognized as OpenAI.
// Returns nil for signatures from other providers (Anthropic/Gemini) or unknown formats.
func DecodeOpenAIEncryptedContent(content *string) *string {
	if content == nil {
		return nil
	}

	result := GuessSignatureProvider(*content)
	if result.Provider != ProviderOpenAI {
		return nil
	}

	return content
}

// maxGeneratedPromptCacheKeyLength is measured in characters (JSON Schema maxLength semantics).
const maxGeneratedPromptCacheKeyLength = 64

// ClampGeneratedPromptCacheKey keeps AxonHub-generated OpenAI fallback keys within the provider limit.
// Client-supplied keys should not be passed to this function.
func ClampGeneratedPromptCacheKey(key string) string {
	if utf8.RuneCountInString(key) <= maxGeneratedPromptCacheKeyLength {
		return key
	}

	digest := sha256.Sum256([]byte(key))
	return hex.EncodeToString(digest[:])[:32]
}
