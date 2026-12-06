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

// kvWritesPerMinuteEnv overrides the per-plugin sliding window of host KV
// writes. Each plugin.edit call is one write; ctx.kv.set and ctx.kv.delete each
// count as one.
//
// The 60 default suits plugins that write on a rare event. A plugin that records
// something on every request reaches the ceiling at 60 writes a minute, and the
// rejected writes are invisible unless the plugin reports them. Raise it for
// such plugins; the ceiling exists so one plugin cannot saturate the database.
const kvWritesPerMinuteEnv = "AXONHUB_PLUGIN_KV_WRITES_PER_MINUTE"

// kvWritesPerCallEnv overrides how many host KV writes one hook call may make.
const kvWritesPerCallEnv = "AXONHUB_PLUGIN_KV_WRITES_PER_CALL"

// kvListLimitEnv overrides the page size ceiling of ctx.kv.list.
const kvListLimitEnv = "AXONHUB_PLUGIN_KV_LIST_LIMIT"

func positiveIntFromEnv(name string) int {
	raw := os.Getenv(name)
	if raw == "" {
		return 0
	}

	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 {
		return 0
	}

	return value
}

// kvListLimitOr returns the ctx.kv.list page size ceiling, honouring the
// environment override so a plugin can page through a large key space without
// the 100-row default forcing one list call per hundred entries.
func kvListLimitOr() int {
	if value := positiveIntFromEnv(kvListLimitEnv); value > 0 {
		return value
	}

	return kvListLimit
}
