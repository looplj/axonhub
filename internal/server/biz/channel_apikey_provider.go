package biz

import (
	"context"
	"hash/fnv"
	"math/rand/v2"
	"slices"

	lru "github.com/hashicorp/golang-lru/v2"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/llm/auth"
)

// traceStickyLRUSize is the default LRU cache size for trace-to-key mappings.
const traceStickyLRUSize = 1024

type channelAPIKeyContextProvider struct {
	inner auth.APIKeyProvider
}

func NewChannelAPIKeyContextProvider(inner auth.APIKeyProvider) auth.APIKeyProvider {
	return &channelAPIKeyContextProvider{inner: inner}
}

func (p *channelAPIKeyContextProvider) Get(ctx context.Context) string {
	contexts.WithChannelAPIKeyModelScope(ctx, "")
	key := p.inner.Get(ctx)
	if key != "" {
		contexts.WithChannelAPIKey(ctx, key)
	}
	return key
}

// TraceStickyKeyProvider selects an API key deterministically per traceID (if present),
// using cached enabled keys from the channel snapshot.
//
// An LRU cache remembers previous traceID→key selections so that, as long as
// the previously chosen key is still enabled, the same key is returned even when
// the enabled-key set changes (e.g. a new key is added). This improves sticky
// stability compared to pure rendezvous hashing alone.
//
//nolint:revive // exported for use in transformers via interface.
type TraceStickyKeyProvider struct {
	channel *Channel
	cache   *lru.Cache[string, string]
}

func NewTraceStickyKeyProvider(channel *Channel) *TraceStickyKeyProvider {
	cache, _ := lru.New[string, string](traceStickyLRUSize)

	return &TraceStickyKeyProvider{
		channel: channel,
		cache:   cache,
	}
}

func (p *TraceStickyKeyProvider) Get(ctx context.Context) string {
	eligible, model, narrowed := selectableKeysForContext(ctx, p.channel)
	if len(eligible) == 0 {
		return ""
	}

	if len(eligible) == 1 {
		contexts.WithChannelAPIKey(ctx, eligible[0])
		return eligible[0]
	}

	var selectedKey string

	if trace, ok := contexts.GetTrace(ctx); ok && trace != nil {
		if cached, ok := p.cache.Get(trace.TraceID); ok && slices.Contains(eligible, cached) {
			selectedKey = cached
		} else if narrowed {
			scopedKey := trace.TraceID + "\x00" + p.channel.resolveActualModelForQuota(model)
			if cachedScoped, ok := p.cache.Get(scopedKey); ok && slices.Contains(eligible, cachedScoped) {
				selectedKey = cachedScoped
			} else {
				selectedKey = rendezvousSelect(eligible, trace.TraceID)
				p.cache.Add(scopedKey, selectedKey)
				if _, hadTrace := p.cache.Peek(trace.TraceID); !hadTrace {
					p.cache.Add(trace.TraceID, selectedKey)
				}
			}
		} else {
			selectedKey = rendezvousSelect(eligible, trace.TraceID)
			p.cache.Add(trace.TraceID, selectedKey)
		}

		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "Trace sticky key selected",
				log.String("trace_id", trace.TraceID),
				log.String("key_prefix", safeAPIKeyPrefix(selectedKey)),
			)
		}
	} else {
		//nolint:gosec // not a security issue, just a random selection.
		selectedKey = eligible[rand.IntN(len(eligible))]
		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "Random key selected",
				log.String("key_prefix", safeAPIKeyPrefix(selectedKey)),
			)
		}
	}

	contexts.WithChannelAPIKey(ctx, selectedKey)

	return selectedKey
}

// rendezvousSelect picks a key using Highest Random Weight (Rendezvous) hashing.
// This is stable when the key set changes (minimal remapping compared to modulo).
func rendezvousSelect(keys []string, seed string) string {
	bestKey := keys[0]
	bestScore := hashAPIKey(seed + "|" + bestKey)

	for i := 1; i < len(keys); i++ {
		k := keys[i]

		s := hashAPIKey(seed + "|" + k)
		if s > bestScore {
			bestScore = s
			bestKey = k
		}
	}

	return bestKey
}

func hashAPIKey(s string) uint64 {
	h := fnv.New64a()
	_, _ = h.Write([]byte(s))

	return h.Sum64()
}

func safeAPIKeyPrefix(key string) string {
	if len(key) >= 2 {
		return key[:2]
	}

	return key
}
