// 职责: 验证分块请求正文事务在客户端取消、外层事务与写入失败下的提交边界。
// 关联文件:
//
//	internal/server/biz/request.go
//	internal/server/biz/request_body_chunks.go
//	internal/server/biz/abstract.go
//
// 注意事项: 驱动包装模拟 pgx 沿用开始事务时的上下文提交，服务端已提交但客户端仍收到上下文错误。

package biz

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"entgo.io/ent/dialect"
	entsql "entgo.io/ent/dialect/sql"
	"entgo.io/ent/dialect/sql/schema"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/migrate"
	"github.com/looplj/axonhub/internal/ent/migrate/schemahook"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestbodychunkref"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

const chunkTxTestChannelAPIKey = "sk-channel-4321"

func chunkTxTestBody(label string) []byte {
	return []byte(`{"model":"test","input":[{"type":"function_call_output","namespace":"agent","output":"` +
		strings.Repeat(label+" history ", 3000) + `"}]}`)
}

// chunkCommitWindowDriver reproduces pgx stdlib's commit window: the context
// passed to Tx is kept and used to report commit errors, while the server can
// still commit successfully after the client context is canceled.
type chunkCommitWindowDriver struct {
	dialect.Driver

	mu       sync.Mutex
	onCommit func()
	txCount  int
	commits  int
}

func (d *chunkCommitWindowDriver) Tx(ctx context.Context) (dialect.Tx, error) {
	// Begin the real transaction without cancellation so Commit can model a
	// server-side commit that succeeds while the client context is gone.
	tx, err := d.Driver.Tx(context.WithoutCancel(ctx))
	if err != nil {
		return nil, err
	}

	d.mu.Lock()
	d.txCount++
	d.mu.Unlock()

	return &chunkCommitWindowTx{Tx: tx, ctx: ctx, driver: d}, nil
}

func (d *chunkCommitWindowDriver) setOnCommit(fn func()) {
	d.mu.Lock()
	defer d.mu.Unlock()
	d.onCommit = fn
}

func (d *chunkCommitWindowDriver) stats() (transactions, commits int) {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.txCount, d.commits
}

type chunkCommitWindowTx struct {
	dialect.Tx

	ctx    context.Context
	driver *chunkCommitWindowDriver
}

func (tx *chunkCommitWindowTx) Commit() error {
	tx.driver.mu.Lock()
	onCommit := tx.driver.onCommit
	tx.driver.commits++
	tx.driver.mu.Unlock()

	if onCommit != nil {
		onCommit()
	}

	if err := tx.Tx.Commit(); err != nil {
		return err
	}

	return tx.ctx.Err()
}

type chunkTxHarness struct {
	service *RequestService
	client  *ent.Client
	driver  *chunkCommitWindowDriver
	ctx     context.Context
	project *ent.Project
	apiKey  *ent.APIKey
	user    *ent.User
	trace   *ent.Trace
	channel *ent.Channel
}

func newChunkTxHarness(t *testing.T) *chunkTxHarness {
	t.Helper()

	return newChunkTxHarnessWithConns(t, 1)
}

// newChunkTxHarnessWithConns builds the harness on a shared-cache in-memory
// database. Tests that keep an outer transaction open while the code under test
// also reads through the base client need more than the single connection
// enttest normally configures.
func newChunkTxHarnessWithConns(t *testing.T, maxConns int) *chunkTxHarness {
	t.Helper()

	sqlDB, err := sql.Open("sqlite3", "file:"+strings.ReplaceAll(t.Name(), "/", "-")+"?mode=memory&cache=shared&_fk=0")
	require.NoError(t, err)
	sqlDB.SetMaxOpenConns(maxConns)
	sqlDB.SetMaxIdleConns(maxConns)

	base := enttest.NewClient(t,
		enttest.WithOptions(ent.Driver(entsql.OpenDB(dialect.SQLite, sqlDB))),
		enttest.WithMigrateOptions(
			migrate.WithGlobalUniqueID(false),
			migrate.WithForeignKeys(false),
			migrate.WithDropIndex(true),
			migrate.WithDropColumn(true),
			schema.WithHooks(schemahook.V0_3_0),
		),
	)
	t.Cleanup(func() { _ = base.Close() })
	driver := &chunkCommitWindowDriver{Driver: base.Driver()}
	client := ent.NewClient(ent.Driver(driver))
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	system := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	channels := NewChannelServiceForTest(client)
	storage := NewDataStorageService(DataStorageServiceParams{
		Client:        client,
		SystemService: system,
		CacheConfig:   xcache.Config{Mode: xcache.ModeMemory},
	})
	service := NewRequestService(
		client,
		system.CacheConfig,
		system,
		NewUsageLogService(client, system, channels),
		storage,
		NewLiveStreamRegistry(),
	)

	project := client.Project.Create().SetName("chunk-tx").SaveX(ctx)
	user := client.User.Create().SetEmail("chunk-tx@example.com").SetPassword("password").SaveX(ctx)
	apiKey := client.APIKey.Create().SetKey("chunk-tx-user-key").SetName("chunk-tx-user-key").SetProjectID(project.ID).SaveX(ctx)
	trace := client.Trace.Create().SetTraceID("chunk-tx-trace").SetProjectID(project.ID).SaveX(ctx)
	channelRow := client.Channel.Create().SetName("chunk-tx-channel").SetType(channel.TypeOpenai).
		SetBaseURL("https://example.test").SetCredentials(objects.ChannelCredentials{APIKey: chunkTxTestChannelAPIKey}).
		SetSupportedModels([]string{"test"}).SetDefaultTestModel("test").SaveX(ctx)
	client.DataStorage.Create().SetName("chunk-tx-primary").SetDescription("test storage").SetPrimary(true).
		SetType("database").SetSettings(&objects.DataStorageSettings{}).SaveX(ctx)

	return &chunkTxHarness{
		service: service,
		client:  client,
		driver:  driver,
		ctx:     ctx,
		project: project,
		apiKey:  apiKey,
		user:    user,
		trace:   trace,
		channel: channelRow,
	}
}

func (h *chunkTxHarness) requestContext(source request.Source) context.Context {
	ctx := ent.NewContext(context.Background(), h.client)
	ctx = authz.WithTestBypass(ctx)
	ctx = contexts.WithProjectID(ctx, h.project.ID)
	ctx = contexts.WithAPIKey(ctx, h.apiKey)
	ctx = contexts.WithSource(ctx, source)
	ctx = contexts.WithUser(ctx, h.user)
	ctx = contexts.WithTrace(ctx, h.trace)

	return ctx
}

// requestContextWithoutTrace omits the trace so a transaction-only caller does
// not trigger the post-transaction trace timestamp update, which reads through
// the base client and would block behind the outer SQLite write transaction.
func (h *chunkTxHarness) requestContextWithoutTrace(source request.Source) context.Context {
	ctx := ent.NewContext(context.Background(), h.client)
	ctx = authz.WithTestBypass(ctx)
	ctx = contexts.WithProjectID(ctx, h.project.ID)
	ctx = contexts.WithAPIKey(ctx, h.apiKey)
	ctx = contexts.WithSource(ctx, source)
	ctx = contexts.WithUser(ctx, h.user)

	return ctx
}

// seedDisabledStoragePolicy stores a policy that forbids request body storage
// without filling the service's cache, so the next policy read hits the DB.
func seedDisabledStoragePolicy(t *testing.T, h *chunkTxHarness) {
	t.Helper()

	policy := defaultStoragePolicy
	policy.StoreRequestBody = false
	raw, err := json.Marshal(policy)
	require.NoError(t, err)
	h.client.System.Create().SetKey(SystemKeyStoragePolicy).SetValue(string(raw)).ExecX(h.ctx)

	// Verify the stored row through a separate service so the harness cache
	// stays cold.
	verifier := NewSystemService(SystemServiceParams{Ent: h.client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	stored, err := verifier.StoragePolicy(h.ctx)
	require.NoError(t, err)
	require.False(t, stored.StoreRequestBody)
}

// warmTxOnlyStorageLookups prepares the system default and caches for a
// transaction-only context, whose pre-transaction reads fall back to the base
// client and would otherwise dereference a missing context client.
func (h *chunkTxHarness) warmTxOnlyStorageLookups(t *testing.T) {
	t.Helper()

	primary := h.client.DataStorage.Query().OnlyX(h.ctx)
	require.NoError(t, h.service.SystemService.SetDefaultDataStorageID(h.ctx, primary.ID))
	_, err := h.service.DataStorageService.GetPrimaryDataStorage(h.ctx)
	require.NoError(t, err)
	_, err = h.service.DataStorageService.GetDataStorageByID(h.ctx, primary.ID)
	require.NoError(t, err)
}

func requireDetachedChunkTxContext(t *testing.T, ctx context.Context, projectID, apiKeyID int) {
	t.Helper()

	require.NoError(t, ctx.Err())
	projectIDFromCtx, ok := contexts.GetProjectID(ctx)
	require.True(t, ok)
	require.Equal(t, projectID, projectIDFromCtx)
	keyFromCtx, ok := contexts.GetAPIKey(ctx)
	require.True(t, ok)
	require.NotNil(t, keyFromCtx)
	require.Equal(t, apiKeyID, keyFromCtx.ID)
	deadline, ok := ctx.Deadline()
	require.True(t, ok, "detached chunked transaction must be bounded")
	remaining := time.Until(deadline)
	require.Positive(t, remaining)
	require.LessOrEqual(t, remaining, 10*time.Second)
}

func TestCreateRequestChunkedTransactionDetachesClientCancel(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		h := newChunkTxHarness(t)
		body := chunkTxTestBody("request cancel")
		var seen int
		h.client.Use(func(next ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(saveCtx context.Context, m ent.Mutation) (ent.Value, error) {
				if m.Type() == "Request" {
					seen++
					requireDetachedChunkTxContext(t, saveCtx, h.project.ID, h.apiKey.ID)
					source, ok := contexts.GetSource(saveCtx)
					require.True(t, ok)
					require.Equal(t, request.SourcePlayground, source)
				}
				return next.Mutate(saveCtx, m)
			})
		})

		callerCtx, cancel := context.WithCancel(h.requestContext(request.SourcePlayground))
		defer cancel()
		h.driver.setOnCommit(cancel)

		req, err := h.service.CreateRequest(
			callerCtx,
			&llm.Request{Model: "test"},
			&httpclient.Request{JSONBody: body},
			llm.APIFormatOpenAIResponse,
		)
		require.NoError(t, err)
		require.NotNil(t, req)
		require.ErrorIs(t, callerCtx.Err(), context.Canceled)
		require.Equal(t, 1, seen)

		transactions, commits := h.driver.stats()
		require.Equal(t, 1, transactions)
		require.Equal(t, 1, commits)

		stored := h.client.Request.GetX(h.ctx, req.ID)
		require.Equal(t, h.project.ID, stored.ProjectID)
		require.Equal(t, h.apiKey.ID, stored.APIKeyID)
		require.Equal(t, request.SourcePlayground, stored.Source)
		require.NotNil(t, stored.UserID)
		require.Equal(t, h.user.ID, *stored.UserID)
		require.Equal(t, h.trace.ID, stored.TraceID)
		require.True(t, stored.RequestBodyChunked)
		require.Positive(t, h.client.RequestBodyChunk.Query().CountX(h.ctx))
		require.Positive(t, h.client.RequestBodyChunkRef.Query().Where(requestbodychunkref.RequestIDEQ(req.ID)).CountX(h.ctx))
		loaded, err := LoadChunkedRequestBody(h.ctx, h.client, h.project.ID, req.ID, 0, stored.RequestBody)
		require.NoError(t, err)
		require.Equal(t, body, []byte(loaded))

		// The returned entity must be usable outside the finished transaction
		// with a fresh context: Unwrap must have rebound it to the base driver.
		executionCount, err := req.QueryExecutions().Count(h.ctx)
		require.NoError(t, err)
		require.Zero(t, executionCount)
	})

	t.Run("execution", func(t *testing.T) {
		h := newChunkTxHarness(t)
		req, err := h.service.CreateRequest(
			h.requestContext(request.SourceAPI),
			&llm.Request{Model: "test"},
			&httpclient.Request{JSONBody: chunkTxTestBody("request before execution")},
			llm.APIFormatOpenAIResponse,
		)
		require.NoError(t, err)
		require.NotNil(t, req)

		body := chunkTxTestBody("execution cancel")
		var seen int
		h.client.Use(func(next ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(saveCtx context.Context, m ent.Mutation) (ent.Value, error) {
				if m.Type() == "RequestExecution" {
					seen++
					requireDetachedChunkTxContext(t, saveCtx, h.project.ID, h.apiKey.ID)
					channelKey, ok := contexts.GetChannelAPIKey(saveCtx)
					require.True(t, ok)
					require.Equal(t, chunkTxTestChannelAPIKey, channelKey)
				}
				return next.Mutate(saveCtx, m)
			})
		})

		callerCtx, cancel := context.WithCancel(h.requestContext(request.SourceAPI))
		defer cancel()
		callerCtx = contexts.WithChannelAPIKey(callerCtx, chunkTxTestChannelAPIKey)
		h.driver.setOnCommit(cancel)

		execution, err := h.service.CreateRequestExecution(
			callerCtx,
			&Channel{Channel: h.channel},
			"test",
			req,
			httpclient.Request{JSONBody: body},
			llm.APIFormatOpenAIResponse,
			false,
		)
		require.NoError(t, err)
		require.NotNil(t, execution)
		require.ErrorIs(t, callerCtx.Err(), context.Canceled)
		require.Equal(t, 1, seen)

		transactions, commits := h.driver.stats()
		require.Equal(t, 2, transactions)
		require.Equal(t, 2, commits)

		stored := h.client.RequestExecution.GetX(h.ctx, execution.ID)
		require.Equal(t, req.ID, stored.RequestID)
		require.Equal(t, h.project.ID, stored.ProjectID)
		require.Equal(t, h.channel.ID, stored.ChannelID)
		require.True(t, stored.RequestBodyChunked)
		require.NotNil(t, stored.ChannelAPIKeySuffix)
		require.Equal(t, "4321", *stored.ChannelAPIKeySuffix)
		require.Positive(t, h.client.RequestBodyChunkRef.Query().Where(requestbodychunkref.ExecutionIDEQ(execution.ID)).CountX(h.ctx))
		loaded, err := LoadChunkedRequestBody(h.ctx, h.client, h.project.ID, 0, execution.ID, stored.RequestBody)
		require.NoError(t, err)
		require.Equal(t, body, []byte(loaded))

		owner, err := execution.QueryRequest().Only(h.ctx)
		require.NoError(t, err)
		require.Equal(t, req.ID, owner.ID)
	})
}

func TestCreateRequestChunkedTransactionRejectsCanceledCallerBeforePolicyFallback(t *testing.T) {
	for _, tc := range []struct {
		name    string
		cancel  func(context.Context) (context.Context, context.CancelFunc)
		wantErr error
	}{
		{
			name: "canceled",
			cancel: func(parent context.Context) (context.Context, context.CancelFunc) {
				ctx, cancel := context.WithCancel(parent)
				cancel()
				return ctx, cancel
			},
			wantErr: context.Canceled,
		},
		{
			name: "deadline exceeded",
			cancel: func(parent context.Context) (context.Context, context.CancelFunc) {
				return context.WithDeadline(parent, time.Now().Add(-time.Second))
			},
			wantErr: context.DeadlineExceeded,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Run("request", func(t *testing.T) {
				h := newChunkTxHarness(t)
				seedDisabledStoragePolicy(t, h)

				callerCtx, cancel := tc.cancel(h.requestContext(request.SourcePlayground))
				defer cancel()

				req, err := h.service.CreateRequest(
					callerCtx,
					&llm.Request{Model: "test"},
					&httpclient.Request{JSONBody: chunkTxTestBody("canceled before request tx")},
					llm.APIFormatOpenAIResponse,
				)
				require.Nil(t, req)
				require.ErrorIs(t, err, tc.wantErr)
				require.ErrorIs(t, callerCtx.Err(), tc.wantErr)

				transactions, commits := h.driver.stats()
				require.Zero(t, transactions, "a caller that is already gone must not start a chunked transaction")
				require.Zero(t, commits)
				require.Zero(t, h.client.Request.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunk.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunkRef.Query().CountX(h.ctx))
			})

			t.Run("execution", func(t *testing.T) {
				h := newChunkTxHarness(t)
				seedDisabledStoragePolicy(t, h)
				owner := h.client.Request.Create().SetProjectID(h.project.ID).SetModelID("test").
					SetRequestBody([]byte(`{}`)).SetStatus(request.StatusProcessing).SaveX(h.ctx)

				callerCtx, cancel := tc.cancel(h.requestContext(request.SourceAPI))
				defer cancel()
				callerCtx = contexts.WithChannelAPIKey(callerCtx, chunkTxTestChannelAPIKey)

				execution, err := h.service.CreateRequestExecution(
					callerCtx,
					&Channel{Channel: h.channel},
					"test",
					owner,
					httpclient.Request{JSONBody: chunkTxTestBody("canceled before execution tx")},
					llm.APIFormatOpenAIResponse,
					false,
				)
				require.Nil(t, execution)
				require.ErrorIs(t, err, tc.wantErr)
				require.ErrorIs(t, callerCtx.Err(), tc.wantErr)

				transactions, commits := h.driver.stats()
				require.Zero(t, transactions, "a caller that is already gone must not start a chunked transaction")
				require.Zero(t, commits)
				require.Equal(t, 1, h.client.Request.Query().Where(request.ID(owner.ID)).CountX(h.ctx))
				require.Zero(t, h.client.RequestExecution.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunk.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunkRef.Query().CountX(h.ctx))
			})
		})
	}
}

func TestCreateRequestChunkedTransactionPreservesContextValues(t *testing.T) {
	h := newChunkTxHarness(t)
	ctx := h.requestContext(request.SourcePlayground)
	ctx = contexts.WithChannelAPIKey(ctx, chunkTxTestChannelAPIKey)

	var requestSeen, executionSeen bool
	h.client.Use(func(next ent.Mutator) ent.Mutator {
		return ent.MutateFunc(func(saveCtx context.Context, m ent.Mutation) (ent.Value, error) {
			switch m.Type() {
			case "Request":
				requestSeen = true
				requireDetachedChunkTxContext(t, saveCtx, h.project.ID, h.apiKey.ID)
				require.Equal(t, request.SourcePlayground, contexts.GetSourceOrDefault(saveCtx, request.SourceAPI))
				user, ok := contexts.GetUser(saveCtx)
				require.True(t, ok)
				require.Equal(t, h.user.ID, user.ID)
				trace, ok := contexts.GetTrace(saveCtx)
				require.True(t, ok)
				require.Equal(t, h.trace.ID, trace.ID)
			case "RequestExecution":
				executionSeen = true
				requireDetachedChunkTxContext(t, saveCtx, h.project.ID, h.apiKey.ID)
				channelKey, ok := contexts.GetChannelAPIKey(saveCtx)
				require.True(t, ok)
				require.Equal(t, chunkTxTestChannelAPIKey, channelKey)
			}
			return next.Mutate(saveCtx, m)
		})
	})

	req, err := h.service.CreateRequest(
		ctx,
		&llm.Request{Model: "test"},
		&httpclient.Request{JSONBody: chunkTxTestBody("preserve request")},
		llm.APIFormatOpenAIResponse,
	)
	require.NoError(t, err)
	require.NotNil(t, req)
	require.True(t, requestSeen)

	execution, err := h.service.CreateRequestExecution(
		ctx,
		&Channel{Channel: h.channel},
		"test",
		req,
		httpclient.Request{JSONBody: chunkTxTestBody("preserve execution")},
		llm.APIFormatOpenAIResponse,
		false,
	)
	require.NoError(t, err)
	require.NotNil(t, execution)
	require.True(t, executionSeen)

	storedReq := h.client.Request.GetX(h.ctx, req.ID)
	require.Equal(t, h.project.ID, storedReq.ProjectID)
	require.Equal(t, h.apiKey.ID, storedReq.APIKeyID)
	require.Equal(t, request.SourcePlayground, storedReq.Source)
	require.NotNil(t, storedReq.UserID)
	require.Equal(t, h.user.ID, *storedReq.UserID)
	require.Equal(t, h.trace.ID, storedReq.TraceID)

	storedExecution := h.client.RequestExecution.GetX(h.ctx, execution.ID)
	require.Equal(t, h.project.ID, storedExecution.ProjectID)
	require.NotNil(t, storedExecution.ChannelAPIKeySuffix)
	require.Equal(t, "4321", *storedExecution.ChannelAPIKeySuffix)
}

func TestCreateRequestChunkedTransactionRespectsOuterTransaction(t *testing.T) {
	t.Run("rolls back with outer transaction", func(t *testing.T) {
		for _, tc := range []struct {
			name       string
			maxConns   int
			withTx     bool
			withClient bool
		}{
			{name: "tx and client", maxConns: 1, withTx: true, withClient: true},
			{name: "tx only", maxConns: 4, withTx: true, withClient: false},
			{name: "client only", maxConns: 1, withTx: false, withClient: true},
		} {
			t.Run(tc.name, func(t *testing.T) {
				h := newChunkTxHarnessWithConns(t, tc.maxConns)
				if !tc.withClient {
					h.warmTxOnlyStorageLookups(t)
				}
				outer, err := h.client.Tx(h.ctx)
				require.NoError(t, err)

				var txCtx context.Context
				if tc.withClient {
					txCtx = h.requestContext(request.SourcePlayground)
				} else {
					// Drop the harness client so this is a genuine
					// transaction-only context.
					txCtx = ent.NewContext(h.requestContextWithoutTrace(request.SourcePlayground), nil)
				}
				if tc.withTx {
					txCtx = ent.NewTxContext(txCtx, outer)
				}
				if tc.withClient {
					txCtx = ent.NewContext(txCtx, outer.Client())
				}

				req, err := h.service.CreateRequest(
					txCtx,
					&llm.Request{Model: "test"},
					&httpclient.Request{JSONBody: chunkTxTestBody("outer request")},
					llm.APIFormatOpenAIResponse,
				)
				require.NoError(t, err)
				require.NotNil(t, req)
				execution, err := h.service.CreateRequestExecution(
					txCtx,
					&Channel{Channel: h.channel},
					"test",
					req,
					httpclient.Request{JSONBody: chunkTxTestBody("outer execution")},
					llm.APIFormatOpenAIResponse,
					false,
				)
				require.NoError(t, err)
				require.NotNil(t, execution)

				// The returned entities must stay bound to the outer transaction
				// instead of waiting for a second connection to the test DB.
				queryCtx, cancel := context.WithTimeout(ent.NewContext(h.requestContext(request.SourcePlayground), outer.Client()), 2*time.Second)
				defer cancel()
				count, err := req.QueryExecutions().Count(queryCtx)
				require.NoError(t, err)
				require.Equal(t, 1, count)
				owner, err := execution.QueryRequest().Only(queryCtx)
				require.NoError(t, err)
				require.Equal(t, req.ID, owner.ID)
				require.Positive(t, outer.Client().RequestBodyChunk.Query().CountX(queryCtx))
				require.Positive(t, outer.Client().RequestBodyChunkRef.Query().
					Where(requestbodychunkref.RequestIDEQ(req.ID)).CountX(queryCtx))
				require.Positive(t, outer.Client().RequestBodyChunkRef.Query().
					Where(requestbodychunkref.ExecutionIDEQ(execution.ID)).CountX(queryCtx))

				require.NoError(t, outer.Rollback())

				require.Zero(t, h.client.Request.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestExecution.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunk.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunkRef.Query().CountX(h.ctx))
				transactions, commits := h.driver.stats()
				require.Equal(t, 1, transactions, "the chunked save must reuse the outer transaction")
				require.Zero(t, commits)
			})
		}
	})

	t.Run("keeps caller context cancellation", func(t *testing.T) {
		for _, withClient := range []bool{true, false} {
			name := "tx only"
			if withClient {
				name = "tx and client"
			}
			t.Run(name, func(t *testing.T) {
				h := newChunkTxHarness(t)
				owner := h.client.Request.Create().SetProjectID(h.project.ID).SetModelID("test").
					SetRequestBody([]byte(`{}`)).SetStatus(request.StatusProcessing).SaveX(h.ctx)
				outer, err := h.client.Tx(h.ctx)
				require.NoError(t, err)

				canceledCtx, cancel := context.WithCancel(h.requestContext(request.SourceAPI))
				cancel()
				txCtx := ent.NewTxContext(canceledCtx, outer)
				if withClient {
					txCtx = ent.NewContext(txCtx, outer.Client())
				}

				_, err = h.service.CreateRequest(
					txCtx,
					&llm.Request{Model: "test"},
					&httpclient.Request{JSONBody: chunkTxTestBody("canceled outer request")},
					llm.APIFormatOpenAIResponse,
				)
				require.Error(t, err, "an outer transaction must keep the caller's canceled context")

				_, err = h.service.CreateRequestExecution(
					txCtx,
					&Channel{Channel: h.channel},
					"test",
					owner,
					httpclient.Request{JSONBody: chunkTxTestBody("canceled outer execution")},
					llm.APIFormatOpenAIResponse,
					false,
				)
				require.Error(t, err, "an outer transaction must keep the caller's canceled context")

				require.NoError(t, outer.Rollback())
				require.Equal(t, 1, h.client.Request.Query().Where(request.ID(owner.ID)).CountX(h.ctx))
				require.Zero(t, h.client.Request.Query().Where(request.IDNEQ(owner.ID)).CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunk.Query().CountX(h.ctx))
				require.Zero(t, h.client.RequestBodyChunkRef.Query().CountX(h.ctx))
				transactions, commits := h.driver.stats()
				require.Equal(t, 1, transactions)
				require.Zero(t, commits)
			})
		}
	})
}

func TestCreateRequestChunkedTransactionRollsBackOnWriteFailure(t *testing.T) {
	t.Run("request", func(t *testing.T) {
		h := newChunkTxHarness(t)
		failure := errors.New("chunk reference write rejected")
		h.client.RequestBodyChunkRef.Use(func(ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) {
				return nil, failure
			})
		})

		_, err := h.service.CreateRequest(
			h.requestContext(request.SourceAPI),
			&llm.Request{Model: "test"},
			&httpclient.Request{JSONBody: chunkTxTestBody("request failure")},
			llm.APIFormatOpenAIResponse,
		)
		require.ErrorIs(t, err, failure)
		require.Zero(t, h.client.Request.Query().CountX(h.ctx))
		require.Zero(t, h.client.RequestBodyChunk.Query().CountX(h.ctx))
		require.Zero(t, h.client.RequestBodyChunkRef.Query().CountX(h.ctx))
	})

	t.Run("execution", func(t *testing.T) {
		h := newChunkTxHarness(t)
		owner := h.client.Request.Create().SetProjectID(h.project.ID).SetModelID("test").
			SetRequestBody([]byte(`{}`)).SetStatus(request.StatusProcessing).SaveX(h.ctx)
		failure := errors.New("chunk reference write rejected")
		h.client.RequestBodyChunkRef.Use(func(ent.Mutator) ent.Mutator {
			return ent.MutateFunc(func(context.Context, ent.Mutation) (ent.Value, error) {
				return nil, failure
			})
		})

		_, err := h.service.CreateRequestExecution(
			h.requestContext(request.SourceAPI),
			&Channel{Channel: h.channel},
			"test",
			owner,
			httpclient.Request{JSONBody: chunkTxTestBody("execution failure")},
			llm.APIFormatOpenAIResponse,
			false,
		)
		require.ErrorIs(t, err, failure)
		require.Zero(t, h.client.RequestExecution.Query().CountX(h.ctx))
		require.Zero(t, h.client.RequestBodyChunk.Query().CountX(h.ctx))
		require.Zero(t, h.client.RequestBodyChunkRef.Query().CountX(h.ctx))
	})
}
