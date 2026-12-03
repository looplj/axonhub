package redis

import (
	"context"
	"errors"
	"testing"
	"time"

	lib_store "github.com/eko/gocache/lib/v4/store"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"go.uber.org/mock/gomock"

	miniredis "github.com/alicebob/miniredis/v2"
	redis "github.com/redis/go-redis/v9"
)

// Test struct for JSON encoding/decoding.
type TestStruct struct {
	Name  string `json:"name"`
	Value int    `json:"value"`
}

func TestRedisStoreSetAndGetWithStruct(t *testing.T) {
	// Given
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctx := context.Background()

	client := NewMockRedisClientInterface(ctrl)

	testValue := TestStruct{Name: "test", Value: 123}

	// Expect the client to receive the JSON-encoded value
	client.EXPECT().Set(ctx, "my-key", "{\"name\":\"test\",\"value\":123}", time.Duration(0)).Return(&redis.StatusCmd{})
	client.EXPECT().Get(ctx, "my-key").Return(redis.NewStringResult("{\"name\":\"test\",\"value\":123}", nil))

	// When
	RedisStore := NewRedisStore[TestStruct](client)
	err := RedisStore.Set(ctx, "my-key", testValue)
	assert.NoError(t, err)

	value, err := RedisStore.Get(ctx, "my-key")

	// Then
	assert.NoError(t, err)

	tv, ok := value.(TestStruct)
	assert.True(t, ok)
	assert.Equal(t, testValue.Name, tv.Name)
	assert.Equal(t, testValue.Value, tv.Value)
}

func TestRedisStoreGetWithTTL(t *testing.T) {
	// Given
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctx := context.Background()

	client := NewMockRedisClientInterface(ctrl)

	testValue := TestStruct{Name: "test", Value: 123}
	ttlValue := 10 * time.Second

	client.EXPECT().Get(ctx, "my-key").Return(redis.NewStringResult("{\"name\":\"test\",\"value\":123}", nil))
	client.EXPECT().TTL(ctx, "my-key").Return(redis.NewDurationResult(ttlValue, nil))

	// When
	RedisStore := NewRedisStore[TestStruct](client)
	value, ttl, err := RedisStore.GetWithTTL(ctx, "my-key")

	// Then
	assert.NoError(t, err)
	assert.Equal(t, ttlValue, ttl)

	tv, ok := value.(TestStruct)
	assert.True(t, ok)
	assert.Equal(t, testValue.Name, tv.Name)
	assert.Equal(t, testValue.Value, tv.Value)
}

func TestRedisStoreWithString(t *testing.T) {
	// Given
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctx := context.Background()

	client := NewMockRedisClientInterface(ctrl)
	expectedValue := `test string`
	encodedValue := `"test string"`

	client.EXPECT().Set(ctx, "my-key", encodedValue, time.Duration(0)).Return(&redis.StatusCmd{})
	client.EXPECT().Get(ctx, "my-key").Return(redis.NewStringResult(encodedValue, nil))

	// When
	RedisStore := NewRedisStore[string](client)
	err := RedisStore.Set(ctx, "my-key", expectedValue)
	assert.NoError(t, err)

	value, err := RedisStore.Get(ctx, "my-key")

	// Then
	assert.NoError(t, err)
	assert.Equal(t, expectedValue, value.(string))
}

func TestRedisStoreWithInt(t *testing.T) {
	// Given
	ctrl := gomock.NewController(t)
	defer ctrl.Finish()

	ctx := context.Background()

	client := NewMockRedisClientInterface(ctrl)
	testValue := 42

	// When storing int, it's formatted as a string "42"
	client.EXPECT().Set(ctx, "my-key", "42", time.Duration(0)).Return(&redis.StatusCmd{})
	// When retrieving, we try to unmarshal "42" which should work for int
	client.EXPECT().Get(ctx, "my-key").Return(redis.NewStringResult("42", nil))

	// When
	RedisStore := NewRedisStore[int](client)
	err := RedisStore.Set(ctx, "my-key", testValue)
	assert.NoError(t, err)

	value, err := RedisStore.Get(ctx, "my-key")

	// Then
	assert.NoError(t, err)
	assert.Equal(t, testValue, value.(int))
}

func TestRedisStoreInvalidateIsScopedToTagAndCachePrefix(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()

	ctx := context.Background()
	stringsStore := NewRedisStoreWithDefaultPrefix[string](client)
	intsStore := NewRedisStoreWithDefaultPrefix[int](client)

	require.NoError(t, stringsStore.Set(ctx, "grouped", "value", lib_store.WithTags([]string{"group"})))
	require.NoError(t, stringsStore.Set(ctx, "kept", "value", lib_store.WithTags([]string{"other"})))
	require.NoError(t, intsStore.Set(ctx, "same-tag", 42, lib_store.WithTags([]string{"group"})))

	require.NoError(t, stringsStore.Invalidate(ctx, lib_store.WithInvalidateTags([]string{"group"})))

	_, err := stringsStore.Get(ctx, "grouped")
	require.Error(t, err)

	value, err := stringsStore.Get(ctx, "kept")
	require.NoError(t, err)
	require.Equal(t, "value", value)

	value, err = intsStore.Get(ctx, "same-tag")
	require.NoError(t, err)
	require.Equal(t, 42, value)
}

func TestRedisStoreClearScansAllClusterMasters(t *testing.T) {
	firstServer := miniredis.RunT(t)
	secondServer := miniredis.RunT(t)

	first := redis.NewClient(&redis.Options{Addr: firstServer.Addr()})
	second := redis.NewClient(&redis.Options{Addr: secondServer.Addr()})
	defer first.Close()
	defer second.Close()

	ctx := context.Background()
	cluster := &testClusterClient{Client: first, nodes: []*redis.Client{first, second}}
	store := NewRedisStoreWithDefaultPrefix[string](cluster)

	require.NoError(t, first.Set(ctx, store.keyPrefix+"first", `"value"`, 0).Err())
	require.NoError(t, second.Set(ctx, store.keyPrefix+"second", `"value"`, 0).Err())
	require.NoError(t, second.Set(ctx, "unrelated", "kept", 0).Err())

	require.NoError(t, store.Clear(ctx))

	_, err := first.Get(ctx, store.keyPrefix+"first").Result()
	require.ErrorIs(t, err, redis.Nil)

	_, err = second.Get(ctx, store.keyPrefix+"second").Result()
	require.ErrorIs(t, err, redis.Nil)

	kept, err := second.Get(ctx, "unrelated").Result()
	require.NoError(t, err)
	require.Equal(t, "kept", kept)
}

func TestRedisStoreClearIsScopedToCachePrefix(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()

	ctx := context.Background()
	stringsStore := NewRedisStoreWithDefaultPrefix[string](client)
	intsStore := NewRedisStoreWithDefaultPrefix[int](client)

	require.NoError(t, stringsStore.Set(ctx, "inside", "value"))
	require.NoError(t, intsStore.Set(ctx, "outside", 42))
	require.NoError(t, client.Set(ctx, "unrelated", "kept", 0).Err())

	require.NoError(t, stringsStore.Clear(ctx))

	_, err := stringsStore.Get(ctx, "inside")
	require.Error(t, err)

	value, err := intsStore.Get(ctx, "outside")
	require.NoError(t, err)
	require.Equal(t, 42, value)

	kept, err := client.Get(ctx, "unrelated").Result()
	require.NoError(t, err)
	require.Equal(t, "kept", kept)
}

type rejectBatchRedisClient struct {
	*redis.Client
}

func (c *rejectBatchRedisClient) Del(ctx context.Context, keys ...string) *redis.IntCmd {
	if len(keys) > 1 {
		cmd := redis.NewIntCmd(ctx)
		cmd.SetErr(errors.New("cross slot delete"))

		return cmd
	}

	return c.Client.Del(ctx, keys...)
}

func TestDeleteByPatternDeletesClusterKeysIndividually(t *testing.T) {
	server := miniredis.RunT(t)
	client := redis.NewClient(&redis.Options{Addr: server.Addr()})
	defer client.Close()

	ctx := context.Background()
	wrapped := &rejectBatchRedisClient{Client: client}

	require.NoError(t, client.Set(ctx, "prefix:first", "value", 0).Err())
	require.NoError(t, client.Set(ctx, "prefix:second", "value", 0).Err())
	require.NoError(t, client.Set(ctx, "unrelated", "kept", 0).Err())

	require.NoError(t, deleteByPattern(ctx, wrapped, "prefix:*", false))

	_, err := client.Get(ctx, "prefix:first").Result()
	require.ErrorIs(t, err, redis.Nil)

	_, err = client.Get(ctx, "prefix:second").Result()
	require.ErrorIs(t, err, redis.Nil)

	value, err := client.Get(ctx, "unrelated").Result()
	require.NoError(t, err)
	require.Equal(t, "kept", value)
}

type testClusterClient struct {
	*redis.Client

	nodes []*redis.Client
}

func (c *testClusterClient) ForEachMaster(ctx context.Context, fn func(context.Context, *redis.Client) error) error {
	for _, node := range c.nodes {
		if err := fn(ctx, node); err != nil {
			return err
		}
	}

	return nil
}
