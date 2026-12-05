package plugin

import (
	"testing"

	"github.com/stretchr/testify/require"
)

func TestHookInputLimitFromEnv(t *testing.T) {
	t.Run("unset keeps default", func(t *testing.T) {
		t.Setenv(hookInputLimitEnv, "")
		require.Zero(t, hookInputLimitFromEnv())

		m := &Manager{}
		require.Equal(t, defaultHookInputLimit, m.hookInputLimitOr())
	})

	t.Run("valid override", func(t *testing.T) {
		t.Setenv(hookInputLimitEnv, "8388608")
		require.Equal(t, 8<<20, hookInputLimitFromEnv())

		m := &Manager{hookInputLimit: hookInputLimitFromEnv()}
		require.Equal(t, 8<<20, m.hookInputLimitOr())
	})

	t.Run("invalid and non-positive keep default", func(t *testing.T) {
		for _, raw := range []string{"not-a-number", "0", "-1"} {
			t.Setenv(hookInputLimitEnv, raw)
			require.Zero(t, hookInputLimitFromEnv(), raw)
		}
	})

	t.Run("manager config wins over env", func(t *testing.T) {
		t.Setenv(hookInputLimitEnv, "8388608")
		m := &Manager{hookInputLimit: 4 << 20}
		require.Equal(t, 4<<20, m.hookInputLimitOr())
	})
}
