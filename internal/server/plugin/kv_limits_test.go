package plugin

import (
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/pkg/xcache"
)

// The KV write ceilings default to values that suit occasional writers. A plugin
// that records on every request hits them, so each ceiling has to be raisable
// without rebuilding.
func TestKVLimitsFromEnv(t *testing.T) {
	t.Run("per minute", func(t *testing.T) {
		t.Setenv(kvWritesPerMinuteEnv, "120")
		limiter := newPluginWriteLimiter()
		require.Equal(t, 120, limiter.perMinute)

		now := time.Now()
		for range 120 {
			require.True(t, limiter.allow(now, "acme.guard"))
		}
		require.False(t, limiter.allow(now, "acme.guard"))
	})

	t.Run("per minute default", func(t *testing.T) {
		t.Setenv(kvWritesPerMinuteEnv, "")
		require.Equal(t, maxWritesPerMinute, newPluginWriteLimiter().perMinute)
	})

	t.Run("invalid values fall back", func(t *testing.T) {
		for _, raw := range []string{"0", "-5", "abc"} {
			t.Setenv(kvWritesPerMinuteEnv, raw)
			require.Equal(t, maxWritesPerMinute, newPluginWriteLimiter().perMinute, "input %q", raw)
		}
	})

	t.Run("per call", func(t *testing.T) {
		t.Setenv(kvWritesPerCallEnv, "25")
		require.Equal(t, 25, positiveIntFromEnv(kvWritesPerCallEnv))
		require.Equal(t, maxWritesPerCall, (*Manager)(nil).kvWritesPerCallOr())

		m := &Manager{kvWritesPerCall: 25}
		require.Equal(t, 25, m.kvWritesPerCallOr())
	})

	t.Run("list limit", func(t *testing.T) {
		t.Setenv(kvListLimitEnv, "500")
		require.Equal(t, 500, kvListLimitOr())

		t.Setenv(kvListLimitEnv, "")
		require.Equal(t, kvListLimit, kvListLimitOr())
	})
}

// One hook call may write more entries than the default per-call ceiling after
// the override, up to the configured value.
func TestPerCallWriteCeilingFromEnv(t *testing.T) {
	t.Setenv(kvWritesPerCallEnv, "13")

	client := enttest.NewEntClient(t, "sqlite3", "file:per_call?mode=memory&cache=shared&_fk=0")
	t.Cleanup(func() { require.NoError(t, client.Close()) })

	m, err := newManager(ManagerParams{
		Client: client,
		Cache:  xcache.Config{Mode: xcache.ModeMemory},
	}, managerConfig{refreshInterval: time.Hour, debounce: time.Hour})
	require.NoError(t, err)
	t.Cleanup(func() { _ = m.Stop(t.Context()) })

	require.Equal(t, 13, m.kvWritesPerCallOr())
}
