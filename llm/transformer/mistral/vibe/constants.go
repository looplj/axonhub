// 职责: 定义 Mistral Vibe CLI 出站模拟所用的固定版本、请求头和归因元数据常量。
// 关联文件:
//   llm/transformer/mistral/vibe/outbound.go
//   llm/transformer/mistral/vibe/headers.go
// 遵循的 Rules:
//   .agents/rules/go-general.md

package vibe

const (
	// DefaultVersion tracks the Mistral Vibe CLI release simulated on the wire.
	DefaultVersion = "3.2.1"

	// DefaultUserAgent matches Mistral Vibe CLI's Mistral-backend User-Agent
	// (`vibe/utils/http.py:get_user_agent("mistral")`).
	DefaultUserAgent = "mistral-client-python/Mistral-Vibe/" + DefaultVersion

	// SDKUserAgentPrefix is the prefix mistralai Python SDK checks before
	// rewriting a User-Agent header.
	SDKUserAgentPrefix = "mistral-client-python/"

	// VibeUserAgentMarker identifies native Mistral Vibe CLI User-Agent headers.
	VibeUserAgentMarker = "Mistral-Vibe/"

	// AffinityHeader carries session cache affinity to api.mistral.ai.
	AffinityHeader = "X-Affinity"

	// CallSource routes billing on api.mistral.ai to vibe_budget.
	CallSource        = "vibe_code"
	HostKind          = "local"
	AgentEntrypoint   = "cli"
	ClientName        = "vibe_rs"
	CallTypeMain      = "main_call"
	CallTypeSecondary = "secondary_call"

	DefaultOS               = "darwin"
	DefaultArch             = "arm64"
	DefaultOSVersion        = "15.3"
	DefaultTerminalEmulator = "apple_terminal"
)

// vibeMetadataAllowlist lists the TelemetryRequestMetadata keys official Vibe CLI
// sends in Mistral request bodies (`vibe/core/telemetry/types.py`).
var vibeMetadataAllowlist = map[string]struct{}{
	"os":                {},
	"arch":              {},
	"os_version":        {},
	"version":           {},
	"terminal_emulator": {},
	"session_id":        {},
	"parent_session_id": {},
	"user_plan":         {},
	"agent_entrypoint":  {},
	"agent_version":     {},
	"client_name":       {},
	"client_version":    {},
	"call_type":         {},
	"call_source":       {},
	"host_kind":         {},
	"message_id":        {},
}
