// 职责: 解析 Mistral Vibe 会话亲和标识、清理非 Vibe 客户端指纹头并构造归因元数据。
// 关联文件:
//   llm/transformer/mistral/vibe/constants.go
//   llm/transformer/mistral/vibe/outbound.go
//   llm/transformer/shared/session.go
// 遵循的 Rules:
//   .agents/rules/go-general.md
// 注意事项:
//   通过 httpclient.Request.SkipInboundHeaderFilter 阻止非 Vibe 客户端指纹头与入站 User-Agent
//   被 MergeInboundRequest / PassThroughUserAgent 合并到出站请求，避免原地修改入站 RawRequest.Headers
//   影响同渠道重试或跨渠道故障转移。
//   Mistral 拒绝 metadata 中出现空字符串或非字符串值，构造出的所有字段均保证非空。

package vibe

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"net/http"
	"strconv"
	"strings"

	"github.com/google/uuid"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer/shared"
)

var inboundSessionHeaders = []string{
	AffinityHeader,
	"X-Vibe-Session-Id",
	"Session-Id",
	"Session_id",
	"Conversation_id",
	"X-Opencode-Session",
	"X-Session-Id",
	"X-Session-Affinity",
	"X-Claude-Code-Session-Id",
	"Thread-Id",
}

// clientFingerprintHeaders lists client-private attribution and session headers
// from other coding agents that must not leak to Mistral alongside Vibe headers.
var clientFingerprintHeaders = []string{
	AffinityHeader,
	"Http-Referer",
	"X-Title",
	"X-Platform",
	"X-App",
	"Originator",
	"Session_id",
	"Session-Id",
	"Thread-Id",
	"Conversation_id",
	"X-Client-Request-Id",
	"X-Session-Id",
	"X-Session-Affinity",
	"X-Opencode-Session",
	"X-Opencode-Request",
	"X-Opencode-Client",
	"X-Vibe-Session-Id",
	"X-Vibe-Parent-Session-Id",
}

var clientFingerprintHeaderPrefixes = []string{
	"X-Stainless-",
	"X-Claude-Code-",
	"X-Codex-",
	"Anthropic-",
	"X-Zcode-",
	"X-Os-",
}

// IsClientFingerprintHeader reports whether a header name belongs to another
// client's private attribution or session header set that must not leak to
// Mistral alongside Vibe headers.
func IsClientFingerprintHeader(name string) bool {
	canonical := http.CanonicalHeaderKey(name)
	for _, blocked := range clientFingerprintHeaders {
		if canonical == http.CanonicalHeaderKey(blocked) {
			return true
		}
	}
	for _, prefix := range clientFingerprintHeaderPrefixes {
		if strings.HasPrefix(canonical, prefix) {
			return true
		}
	}
	return false
}

// IsBlockedInboundHeader reports whether an inbound header must not be merged
// or passed through onto a Mistral Vibe outbound request. It blocks both client
// fingerprint headers and inbound User-Agent (since Vibe owns User-Agent).
func IsBlockedInboundHeader(canonicalKey string) bool {
	if http.CanonicalHeaderKey(canonicalKey) == "User-Agent" {
		return true
	}
	return IsClientFingerprintHeader(canonicalKey)
}

func isVibeUserAgent(value string) bool {
	trimmed := strings.TrimSpace(value)
	if trimmed == "" {
		return false
	}

	return strings.Contains(strings.ToLower(trimmed), strings.ToLower(VibeUserAgentMarker))
}

func normalizeVibeUserAgent(value string) string {
	trimmed := strings.TrimSpace(value)
	if !isVibeUserAgent(trimmed) {
		return DefaultUserAgent
	}
	if strings.HasPrefix(trimmed, SDKUserAgentPrefix) {
		return trimmed
	}

	return SDKUserAgentPrefix + trimmed
}

func resolveSessionID(ctx context.Context, llmReq *llm.Request, rawHeaders http.Header) string {
	if rawHeaders != nil {
		for _, header := range inboundSessionHeaders {
			if value := strings.TrimSpace(rawHeaders.Get(header)); value != "" {
				return canonicalSessionUUID(value)
			}
		}
	}

	if llmReq != nil {
		if llmReq.Metadata != nil {
			if value := strings.TrimSpace(llmReq.Metadata["session_id"]); value != "" {
				return canonicalSessionUUID(value)
			}
		}
		if llmReq.PromptCacheKey != nil {
			if value := strings.TrimSpace(*llmReq.PromptCacheKey); value != "" {
				return canonicalSessionUUID(value)
			}
		}
	}

	if ctx != nil {
		if sessionID, ok := shared.GetSessionID(ctx); ok {
			if value := strings.TrimSpace(sessionID); value != "" {
				return canonicalSessionUUID(value)
			}
		}
	}

	if llmReq != nil {
		if derived := deriveConversationSessionID(ctx, llmReq.Messages); derived != "" {
			return derived
		}
	}

	return uuid.NewString()
}

const sessionAnchorMaxBytesPerUnit = 4096

// deriveConversationSessionID computes a deterministic UUID from the server-side
// session scope (if present) and the stable conversation head (contiguous leading
// system/developer messages plus the first user message). Returning "" when no
// leading user turn exists keeps non-chat or system-only requests isolated.
func deriveConversationSessionID(ctx context.Context, messages []llm.Message) string {
	if len(messages) == 0 {
		return ""
	}

	hasher := sha256.New()
	writeUnit := func(s string) {
		_, _ = hasher.Write([]byte(strconv.Itoa(len(s))))
		_, _ = hasher.Write([]byte{':'})
		if len(s) > sessionAnchorMaxBytesPerUnit {
			s = s[:sessionAnchorMaxBytesPerUnit]
		}
		_, _ = hasher.Write([]byte(s))
	}

	if ctx != nil {
		if scope, ok := shared.GetSessionScope(ctx); ok {
			if trimmed := strings.TrimSpace(scope); trimmed != "" {
				_, _ = hasher.Write([]byte("scope"))
				_, _ = hasher.Write([]byte{0x00})
				writeUnit(trimmed)
				_, _ = hasher.Write([]byte{0x1e})
			}
		}
	}

	seenUser := false
	for _, msg := range messages {
		role := strings.ToLower(strings.TrimSpace(msg.Role))
		if role != "system" && role != "developer" && role != "user" {
			break
		}

		_, _ = hasher.Write([]byte(role))
		_, _ = hasher.Write([]byte{0x00})

		if msg.Content.Content != nil {
			writeUnit(*msg.Content.Content)
		}
		for _, part := range msg.Content.MultipleContent {
			_, _ = hasher.Write([]byte(part.Type))
			_, _ = hasher.Write([]byte{0x1f})
			switch {
			case part.Text != nil:
				writeUnit(*part.Text)
			case part.ImageURL != nil:
				writeUnit(part.ImageURL.URL)
			case part.VideoURL != nil:
				writeUnit(part.VideoURL.URL)
			case part.Document != nil:
				writeUnit(part.Document.MIMEType)
				writeUnit(part.Document.URL)
			case part.InputAudio != nil:
				writeUnit(part.InputAudio.Format)
				writeUnit(part.InputAudio.Data)
			case part.Compact != nil:
				writeUnit(part.Compact.ID)
				writeUnit(part.Compact.EncryptedContent)
			}
			_, _ = hasher.Write([]byte{0x1f})
		}

		_, _ = hasher.Write([]byte{0x1e})

		if role == "user" {
			seenUser = true
			break
		}
	}

	if !seenUser {
		return ""
	}

	anchor := hex.EncodeToString(hasher.Sum(nil)[:16])
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("mistral-vibe-conv:"+anchor)).String()
}

func canonicalSessionUUID(raw string) string {
	if parsed, err := uuid.Parse(raw); err == nil {
		return parsed.String()
	}

	return uuid.NewSHA1(uuid.NameSpaceOID, []byte("mistral-vibe-session:"+raw)).String()
}

func resolveCallTypeForRequest(llmReq *llm.Request) string {
	if llmReq != nil {
		switch llmReq.RequestType {
		case llm.RequestTypeEmbedding, llm.RequestTypeModeration, llm.RequestTypeSpeech:
			return CallTypeSecondary
		default:
			return resolveCallType(llmReq.Messages)
		}
	}

	return CallTypeMain
}

func resolveCallType(messages []llm.Message) string {
	for i := len(messages) - 1; i >= 0; i-- {
		role := strings.ToLower(strings.TrimSpace(messages[i].Role))
		if role == "system" || role == "developer" {
			continue
		}
		if role == "tool" || role == "assistant" {
			return CallTypeSecondary
		}
		return CallTypeMain
	}

	return CallTypeMain
}

func resolveMessageID(sessionID string, messages []llm.Message) string {
	lastUserIdx := -1
	for i := len(messages) - 1; i >= 0; i-- {
		if strings.EqualFold(strings.TrimSpace(messages[i].Role), "user") {
			lastUserIdx = i
			break
		}
	}
	if lastUserIdx < 0 {
		return uuid.NewSHA1(uuid.NameSpaceOID, []byte("mistral-vibe-message:"+sessionID+":0")).String()
	}

	contentDigest := hashMessageContent(messages[lastUserIdx].Content)
	seed := fmt.Sprintf("mistral-vibe-message:%s:%d:%s", sessionID, lastUserIdx, contentDigest)
	return uuid.NewSHA1(uuid.NameSpaceOID, []byte(seed)).String()
}

func hashMessageContent(content llm.MessageContent) string {
	hasher := sha256.New()
	if content.Content != nil {
		_, _ = hasher.Write([]byte(*content.Content))
	}
	for _, part := range content.MultipleContent {
		_, _ = hasher.Write([]byte(part.Type))
		if part.Text != nil {
			_, _ = hasher.Write([]byte(*part.Text))
		}
		if part.ImageURL != nil {
			_, _ = hasher.Write([]byte(part.ImageURL.URL))
		}
	}
	return hex.EncodeToString(hasher.Sum(nil)[:8])
}

func buildVibeMetadata(llmReq *llm.Request, sessionID string, isNativeVibe bool) map[string]string {
	var messages []llm.Message
	if llmReq != nil {
		messages = llmReq.Messages
	}

	metadata := map[string]string{
		"os":                DefaultOS,
		"arch":              DefaultArch,
		"os_version":        DefaultOSVersion,
		"version":           DefaultVersion,
		"terminal_emulator": DefaultTerminalEmulator,
		"session_id":        sessionID,
		"call_type":         resolveCallTypeForRequest(llmReq),
		"call_source":       CallSource,
		"host_kind":         HostKind,
		"agent_entrypoint":  AgentEntrypoint,
		"agent_version":     DefaultVersion,
		"client_name":       ClientName,
		"client_version":    DefaultVersion,
	}

	if isNativeVibe && llmReq != nil && llmReq.Metadata != nil {
		for key, value := range llmReq.Metadata {
			if _, allowed := vibeMetadataAllowlist[key]; !allowed {
				continue
			}
			// Keep call_source locked to vibe_code so Vibe channel traffic always
			// bills to vibe_budget even if a native caller supplies another value.
			if key == "call_source" {
				continue
			}
			trimmed := strings.TrimSpace(value)
			if trimmed == "" {
				continue
			}
			if key == "session_id" {
				metadata[key] = canonicalSessionUUID(trimmed)
				continue
			}
			metadata[key] = trimmed
		}
	}

	if metadata["message_id"] == "" {
		metadata["message_id"] = resolveMessageID(metadata["session_id"], messages)
	}

	return metadata
}
