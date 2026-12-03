package redis

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	lib_store "github.com/eko/gocache/lib/v4/store"
	redis "github.com/redis/go-redis/v9"
)

// RedisClientInterface represents a go-redis/redis client.
type RedisClientInterface interface {
	Get(ctx context.Context, key string) *redis.StringCmd
	TTL(ctx context.Context, key string) *redis.DurationCmd
	Expire(ctx context.Context, key string, expiration time.Duration) *redis.BoolCmd
	Set(ctx context.Context, key string, values any, expiration time.Duration) *redis.StatusCmd
	Del(ctx context.Context, keys ...string) *redis.IntCmd
	SAdd(ctx context.Context, key string, members ...any) *redis.IntCmd
	SMembers(ctx context.Context, key string) *redis.StringSliceCmd
}

const (
	// RedisType represents the storage type as a string value.
	RedisType = "redis"
	// RedisTagPattern represents the tag pattern to be used as a key in specified storage.
	RedisTagPattern = "gocache_tag_%s"
)

// RedisStore wraps the RedisStore to provide type-safe operations.
type RedisStore[T any] struct {
	client    RedisClientInterface
	options   *lib_store.Options
	keyPrefix string
}

// NewRedisStore creates a generic store. The legacy constructor keeps raw keys
// for direct callers; use NewRedisStoreWithDefaultPrefix for scoped clearing.
func NewRedisStore[T any](client RedisClientInterface, options ...lib_store.Option) *RedisStore[T] {
	return NewRedisStoreWithPrefix[T](client, "", options...)
}

// NewRedisStoreWithDefaultPrefix creates a store scoped to T so Clear and
// Invalidate cannot affect unrelated data in a shared Redis instance.
func NewRedisStoreWithDefaultPrefix[T any](client RedisClientInterface, options ...lib_store.Option) *RedisStore[T] {
	return NewRedisStoreWithPrefix[T](client, defaultKeyPrefix[T](), options...)
}

// NewRedisStoreWithPrefix creates a generic store whose keys use prefix.
func NewRedisStoreWithPrefix[T any](client RedisClientInterface, prefix string, options ...lib_store.Option) *RedisStore[T] {
	return &RedisStore[T]{
		client:    client,
		options:   lib_store.ApplyOptions(options...),
		keyPrefix: prefix,
	}
}

func defaultKeyPrefix[T any]() string {
	return fmt.Sprintf("axonhub:cache:v1:%s:", typeIdentity(reflect.TypeFor[T]()))
}

func typeIdentity(t reflect.Type) string {
	if t == nil {
		return "nil"
	}
	if pkgPath := t.PkgPath(); pkgPath != "" {
		return pkgPath + "." + t.Name()
	}

	switch t.Kind() {
	case reflect.Pointer:
		return "*" + typeIdentity(t.Elem())
	case reflect.Slice:
		return "[]" + typeIdentity(t.Elem())
	case reflect.Array:
		return fmt.Sprintf("[%d]%s", t.Len(), typeIdentity(t.Elem()))
	case reflect.Map:
		return "map[" + typeIdentity(t.Key()) + "]" + typeIdentity(t.Elem())
	default:
		return t.String()
	}
}

func (gs *RedisStore[T]) cacheKey(key any) string {
	//nolint:forcetypeassert // Expected type is string.
	return gs.keyPrefix + key.(string)
}

func (gs *RedisStore[T]) tagKey(tag string) string {
	return gs.keyPrefix + fmt.Sprintf(RedisTagPattern, tag)
}

func escapeRedisGlob(value string) string {
	var escaped strings.Builder
	for _, char := range value {
		switch char {
		case '\\', '*', '?', '[', ']':
			escaped.WriteRune('\\')
		}
		escaped.WriteRune(char)
	}

	return escaped.String()
}

// Get returns typed data stored from a given key.
func (gs *RedisStore[T]) Get(ctx context.Context, key any) (any, error) {
	var result T

	object, err := gs.client.Get(ctx, gs.cacheKey(key)).Result()
	if errors.Is(err, redis.Nil) {
		return result, lib_store.NotFoundWithCause(err)
	}

	if err != nil {
		return result, err
	}

	// JSON object or array - unmarshal into the target type
	if err := json.Unmarshal([]byte(object), &result); err != nil {
		var zero T
		// If JSON decoding fails, return error
		return zero, err
	}

	return result, nil
}

// GetWithTTL returns typed data stored from a given key and its corresponding TTL.
func (gs *RedisStore[T]) GetWithTTL(ctx context.Context, key any) (any, time.Duration, error) {
	var result T

	keyString, ok := key.(string)
	if !ok {
		return result, 0, lib_store.NotFoundWithCause(fmt.Errorf("expected string key, got %T", key))
	}
	cacheKey := gs.cacheKey(keyString)

	object, err := gs.client.Get(ctx, cacheKey).Result()
	if errors.Is(err, redis.Nil) {
		return result, 0, lib_store.NotFoundWithCause(err)
	}

	if err != nil {
		return result, 0, err
	}

	// JSON object or array - unmarshal into the target type
	if err := json.Unmarshal([]byte(object), &result); err != nil {
		var zero T
		// If JSON decoding fails, return error
		return zero, 0, err
	}

	ttl, err := gs.client.TTL(ctx, cacheKey).Result()
	if err != nil {
		var zero T
		return zero, 0, err
	}

	return result, ttl, err
}

// Set defines data in Redis for given key identifier.
func (s *RedisStore[T]) Set(ctx context.Context, key any, value any, options ...lib_store.Option) error {
	opts := lib_store.ApplyOptionsWithDefault(s.options, options...)

	raw, err := json.Marshal(value)
	if err != nil {
		return err
	}

	encodedValue := string(raw)

	cacheKey := s.cacheKey(key)
	err = s.client.Set(ctx, cacheKey, encodedValue, opts.Expiration).Err()
	if err != nil {
		return err
	}

	if tags := opts.Tags; len(tags) > 0 {
		if ttl := opts.TagsTTL; ttl == 0 {
			s.setTags(ctx, cacheKey, tags)
		} else {
			s.setTagsWithTTL(ctx, cacheKey, tags, ttl)
		}
	}

	return nil
}

func (s *RedisStore[T]) setTagsWithTTL(ctx context.Context, key string, tags []string, ttl time.Duration) {
	for _, tag := range tags {
		tagKey := s.tagKey(tag)
		s.client.SAdd(ctx, tagKey, key)
		s.client.Expire(ctx, tagKey, ttl)
	}
}

func (s *RedisStore[T]) setTags(ctx context.Context, key string, tags []string) {
	s.setTagsWithTTL(ctx, key, tags, 720*time.Hour)
}

// Delete removes data from Redis for given key identifier.
func (gs *RedisStore[T]) Delete(ctx context.Context, key any) error {
	return gs.client.Del(ctx, gs.cacheKey(key)).Err()
}

// GetType returns the store type.
func (gs *RedisStore[T]) GetType() string {
	return RedisType
}

// redisScanClient is implemented by go-redis clients and kept separate from
// RedisClientInterface so existing mocks and lightweight clients still work.
type redisScanClient interface {
	Scan(ctx context.Context, cursor uint64, match string, count int64) *redis.ScanCmd
}

type redisScanDeleteClient interface {
	redisScanClient
	Del(ctx context.Context, keys ...string) *redis.IntCmd
}

type redisClusterScanner interface {
	ForEachMaster(ctx context.Context, fn func(ctx context.Context, client *redis.Client) error) error
}

type redisRingScanner interface {
	ForEachShard(ctx context.Context, fn func(ctx context.Context, client *redis.Client) error) error
}

// Clear resets data in this cache only. A shared Redis instance may contain
// unrelated application data, so FLUSHALL is never used here.
func (gs *RedisStore[T]) Clear(ctx context.Context) error {
	if gs.keyPrefix == "" {
		return errors.New("redis cache clear requires a key prefix")
	}

	pattern := escapeRedisGlob(gs.keyPrefix) + "*"
	switch client := gs.client.(type) {
	case redisClusterScanner:
		return client.ForEachMaster(ctx, func(ctx context.Context, node *redis.Client) error {
			return deleteByPattern(ctx, node, pattern, false)
		})
	case redisRingScanner:
		return client.ForEachShard(ctx, func(ctx context.Context, node *redis.Client) error {
			return deleteByPattern(ctx, node, pattern, false)
		})
	default:
		scanner, ok := gs.client.(redisScanDeleteClient)
		if !ok {
			return errors.New("redis client does not support SCAN")
		}

		return deleteByPattern(ctx, scanner, pattern, true)
	}
}

func deleteByPattern(ctx context.Context, client redisScanDeleteClient, pattern string, batchDelete bool) error {
	var cursor uint64
	for {
		keys, next, err := client.Scan(ctx, cursor, pattern, 100).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if batchDelete {
				if err := client.Del(ctx, keys...).Err(); err != nil {
					return err
				}
			} else {
				// Redis Cluster rejects multi-key DEL across hash slots. Ring
				// clients also route a multi-key command to only one shard.
				for _, key := range keys {
					if err := client.Del(ctx, key).Err(); err != nil {
						return err
					}
				}
			}
		}

		cursor = next
		if cursor == 0 {
			return nil
		}
	}
}

func (gs *RedisStore[T]) deleteKeys(ctx context.Context, keys []string) error {
	switch gs.client.(type) {
	case redisClusterScanner, redisRingScanner:
		for _, key := range keys {
			if err := gs.client.Del(ctx, key).Err(); err != nil {
				return err
			}
		}

		return nil
	default:
		return gs.client.Del(ctx, keys...).Err()
	}
}

// Invalidate invalidates cache data for the given tags. Without tags it clears
// only this cache namespace, matching the in-memory store semantics.
func (gs *RedisStore[T]) Invalidate(ctx context.Context, options ...lib_store.InvalidateOption) error {
	opts := lib_store.ApplyInvalidateOptions(options...)
	if len(opts.Tags) == 0 {
		return gs.Clear(ctx)
	}

	for _, tag := range opts.Tags {
		tagKey := gs.tagKey(tag)
		keys, err := gs.client.SMembers(ctx, tagKey).Result()
		if err != nil {
			return err
		}
		if len(keys) > 0 {
			if err := gs.deleteKeys(ctx, keys); err != nil {
				return err
			}
		}
		if err := gs.client.Del(ctx, tagKey).Err(); err != nil {
			return err
		}
	}

	return nil
}
