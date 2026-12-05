package plugin

import (
	"os"
	"strconv"
)

// hookInputLimitEnv overrides the serialized request-hook input ceiling.
//
// A request whose onRequest or onAttempt input serializes to more bytes than
// the ceiling skips the hook. The 2 MiB default suits conversational traffic;
// raise it when legitimate requests are larger, such as bulk batches or long
// documents routed through a request hook. Each call is parsed into the plugin
// VM, so a larger ceiling raises memory use and the chance of exhausting the
// hook budget.
const hookInputLimitEnv = "AXONHUB_PLUGIN_HOOK_INPUT_LIMIT_BYTES"

func hookInputLimitFromEnv() int {
	raw := os.Getenv(hookInputLimitEnv)
	if raw == "" {
		return 0
	}

	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0
	}

	return value
}
