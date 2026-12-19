// 职责: 覆盖写后异步队列的持久化、恢复、幂等、死信和重试行为。
// 关联文件:
//
//	internal/server/biz/request_write_behind.go
//	internal/server/biz/request.go
package biz

import (
	"context"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/enttest"
	"github.com/looplj/axonhub/internal/ent/project"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

func setupWriteBehindRequestService(t *testing.T, dir string, cfg WriteBehindConfig) (*RequestService, *ent.Client, context.Context) {
	t.Helper()
	dsn := "file:" + filepath.Join(t.TempDir(), "write-behind.db") + "?cache=shared&_fk=0"
	client := enttest.NewEntClient(t, "sqlite3", dsn)
	t.Cleanup(func() { _ = client.Close() })
	ctx := authz.WithTestBypass(ent.NewContext(context.Background(), client))

	system := NewSystemService(SystemServiceParams{Ent: client, CacheConfig: xcache.Config{Mode: xcache.ModeMemory}})
	policy := defaultStoragePolicy
	policy.StoreChunks = true
	require.NoError(t, system.SetStoragePolicy(ctx, &policy))
	channelService := NewChannelServiceForTest(client)
	usageLogService := NewUsageLogService(client, system, channelService)
	dataStorage := NewDataStorageService(DataStorageServiceParams{
		Client:        client,
		SystemService: system,
		CacheConfig:   xcache.Config{Mode: xcache.ModeMemory},
	})
	cfg.Enabled = true
	cfg.Dir = dir
	if cfg.Workers == 0 {
		cfg.Workers = 2
	}
	if cfg.RetryInitial == 0 {
		cfg.RetryInitial = 5 * time.Millisecond
	}
	if cfg.RetryMax == 0 {
		cfg.RetryMax = 20 * time.Millisecond
	}
	if cfg.ScanInterval == 0 {
		cfg.ScanInterval = 5 * time.Millisecond
	}
	svc := NewRequestServiceWithWriteBehind(
		client, system.CacheConfig, system, usageLogService, dataStorage, NewLiveStreamRegistry(), cfg,
	)
	return svc, client, ctx
}

func createWriteBehindRequest(t *testing.T, ctx context.Context, client *ent.Client) (*ent.Request, *ent.RequestExecution) {
	t.Helper()
	proj, err := client.Project.Create().
		SetName(fmt.Sprintf("write-behind-%d", time.Now().UnixNano())).
		SetStatus(project.StatusActive).
		Save(ctx)
	require.NoError(t, err)
	req, err := client.Request.Create().
		SetProjectID(proj.ID).
		SetModelID("model").
		SetRequestBody([]byte(`{"model":"model"}`)).
		SetStatus(request.StatusProcessing).
		Save(ctx)
	require.NoError(t, err)
	execution, err := client.RequestExecution.Create().
		SetRequestID(req.ID).
		SetProjectID(proj.ID).
		SetModelID("model").
		SetRequestBody([]byte(`{"model":"model"}`)).
		SetStatus(requestexecution.StatusProcessing).
		Save(ctx)
	require.NoError(t, err)
	return req, execution
}

func countSpoolFiles(dir string) int {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			n++
		}
	}
	return n
}

func startWriteBehindForTest(t *testing.T, svc *RequestService) {
	t.Helper()
	require.NoError(t, svc.StartWriteBehind(context.Background()))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		svc.StopWriteBehind(ctx)
	})
}

func TestRequestWriteBehind_FinalizesRequestExecutionAndUsage(t *testing.T) {
	dir := t.TempDir()
	svc, client, ctx := setupWriteBehindRequestService(t, dir, WriteBehindConfig{})
	req, execution := createWriteBehindRequest(t, ctx, client)
	svc.AssignRequestChannel(ctx, req, 7)

	startWriteBehindForTest(t, svc)

	require.NoError(t, svc.RecordUsageLog(ctx, req, execution, &llm.Usage{
		PromptTokens: 5, CompletionTokens: 7, TotalTokens: 12,
	}))
	metrics := &LatencyMetrics{LatencyMs: ptrInt64(123)}
	headers := http.Header{"Content-Type": {"application/json"}, "Authorization": {"Bearer secret"}}
	chunks := []*httpclient.StreamEvent{{Type: "message", Data: []byte(`{"delta":"hi"}`)}}

	require.NoError(t, svc.UpdateRequestExecutionFinalized(
		ctx, execution, requestexecution.StatusCompleted, "", "ext-exec", map[string]any{"ok": true},
		metrics, "upstream-model", headers, chunks...,
	))
	require.NoError(t, svc.UpdateRequestFinalized(
		ctx, req, request.StatusCompleted, "ext-req", map[string]any{"ok": true},
		metrics, headers, chunks...,
	))

	require.Eventually(t, func() bool {
		gotReq := client.Request.GetX(ctx, req.ID)
		gotExec := client.RequestExecution.GetX(ctx, execution.ID)
		usageCount := client.UsageLog.Query().Where(usagelog.RequestIDEQ(req.ID)).CountX(ctx)
		return gotReq.Status == request.StatusCompleted &&
			gotReq.ExternalID == "ext-req" &&
			gotReq.ChannelID == 7 &&
			gotExec.Status == requestexecution.StatusCompleted &&
			gotExec.ExternalID == "ext-exec" &&
			usageCount == 1
	}, 3*time.Second, 10*time.Millisecond)

	gotReq := client.Request.GetX(ctx, req.ID)
	require.JSONEq(t, `{"ok":true}`, string(gotReq.ResponseBody))
	require.JSONEq(t, `{"Content-Type":["application/json"],"Authorization":["******"]}`, string(gotReq.ResponseHeaders))
	require.NotEmpty(t, gotReq.ResponseChunks)
	require.NotNil(t, gotReq.MetricsLatencyMs)
	require.EqualValues(t, 123, *gotReq.MetricsLatencyMs)

	gotExec := client.RequestExecution.GetX(ctx, execution.ID)
	require.JSONEq(t, `{"ok":true}`, string(gotExec.ResponseBody))
	require.Equal(t, "upstream-model", gotExec.UpstreamModelID)
	require.NotEmpty(t, gotExec.ResponseChunks)

	usage := client.UsageLog.Query().Where(usagelog.RequestIDEQ(req.ID)).OnlyX(ctx)
	require.EqualValues(t, 12, usage.TotalTokens)
	require.EqualValues(t, 5, usage.PromptTokens)
	require.EqualValues(t, 7, usage.CompletionTokens)
	require.Eventually(t, func() bool {
		return countSpoolFiles(dir) == 0
	}, 2*time.Second, 10*time.Millisecond)
}

func TestRequestWriteBehind_RecoversProcessingSpool(t *testing.T) {
	dir := t.TempDir()
	svc, client, ctx := setupWriteBehindRequestService(t, dir, WriteBehindConfig{})
	req, _ := createWriteBehindRequest(t, ctx, client)
	svc.AssignRequestChannel(ctx, req, 9)

	// Enqueue before Start, then move the spool file into processing/ to
	// simulate a process that died while a worker owned the task.
	require.NoError(t, svc.UpdateRequestFinalized(
		ctx, req, request.StatusCompleted, "ext-recovered", map[string]any{"ok": true}, nil, nil,
	))
	pending := countSpoolFiles(dir)
	require.GreaterOrEqual(t, pending, 1)
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	require.NoError(t, os.MkdirAll(filepath.Join(dir, writeBehindProcessingDir), 0o700))
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		require.NoError(t, os.Rename(
			filepath.Join(dir, entry.Name()),
			filepath.Join(dir, writeBehindProcessingDir, entry.Name()),
		))
	}

	startWriteBehindForTest(t, svc)

	require.Eventually(t, func() bool {
		got := client.Request.GetX(ctx, req.ID)
		return got.Status == request.StatusCompleted && got.ChannelID == 9
	}, 3*time.Second, 10*time.Millisecond)
	require.Equal(t, "ext-recovered", client.Request.GetX(ctx, req.ID).ExternalID)
	require.Eventually(t, func() bool { return countSpoolFiles(dir) == 0 }, 2*time.Second, 10*time.Millisecond)
}

func TestRequestWriteBehind_UsageIsIdempotent(t *testing.T) {
	dir := t.TempDir()
	svc, client, ctx := setupWriteBehindRequestService(t, dir, WriteBehindConfig{})
	req, execution := createWriteBehindRequest(t, ctx, client)
	require.NoError(t, svc.RecordUsageLog(ctx, req, execution, &llm.Usage{TotalTokens: 3}))

	// Persist the same usage synchronously first, then let the queued copy run.
	_, err := svc.UsageLogService.CreateUsageLogFromRequest(ctx, req, execution, &llm.Usage{TotalTokens: 3})
	require.NoError(t, err)

	startWriteBehindForTest(t, svc)
	require.Eventually(t, func() bool {
		return countSpoolFiles(dir) == 0
	}, 3*time.Second, 10*time.Millisecond)
	require.EqualValues(t, 1, client.UsageLog.Query().Where(usagelog.RequestIDEQ(req.ID)).CountX(ctx))
}

func TestRequestWriteBehind_DiscardsInvalidTask(t *testing.T) {
	dir := t.TempDir()
	svc, client, ctx := setupWriteBehindRequestService(t, dir, WriteBehindConfig{
		Workers: 1, RetryInitial: 20 * time.Millisecond, RetryMax: 40 * time.Millisecond, ScanInterval: 5 * time.Millisecond,
	})
	req, _ := createWriteBehindRequest(t, ctx, client)

	// external_id is limited to 512 characters; Ent validation rejects this
	// update, which must be a permanent failure rather than an endless retry.
	require.NoError(t, svc.UpdateRequestFinalized(
		ctx, req, request.StatusCompleted, strings.Repeat("x", 600), map[string]any{"ok": true}, nil, nil,
	))
	startWriteBehindForTest(t, svc)
	require.Eventually(t, func() bool {
		entries, err := os.ReadDir(filepath.Join(dir, writeBehindDeadDir))
		return err == nil && len(entries) == 1
	}, 3*time.Second, 10*time.Millisecond)
	require.Equal(t, 0, countSpoolFiles(dir))
}

func TestRequestWriteBehind_RetryRequeuesAndBacksOff(t *testing.T) {
	dir := t.TempDir()
	w := newRequestWriteBehind(nil, WriteBehindConfig{
		Enabled: true, Dir: dir, Workers: 1, RetryInitial: 20 * time.Millisecond, RetryMax: 40 * time.Millisecond, ScanInterval: 5 * time.Millisecond,
	})
	require.NoError(t, w.EnsureDirs())
	id := "retry-test"
	path := filepath.Join(w.processingDir(), id+".json")
	require.NoError(t, os.WriteFile(path, []byte(`{"version":1,"id":"retry-test","kind":"finalize_request"}`), 0o600))

	w.retry(id, path, nil, fmt.Errorf("transient database error"))
	require.Equal(t, 1, countSpoolFiles(dir))
	w.mu.Lock()
	attempts := w.attempts[id]
	next := w.nextAttempt[id]
	w.mu.Unlock()
	require.Equal(t, 1, attempts)
	require.True(t, next.After(time.Now()))
}

func ptrInt64(v int64) *int64 { return &v }

func mustFirstJSON(t *testing.T, dir string) string {
	t.Helper()
	entries, err := os.ReadDir(dir)
	require.NoError(t, err)
	for _, entry := range entries {
		if !entry.IsDir() && strings.HasSuffix(entry.Name(), ".json") {
			return entry.Name()
		}
	}
	t.Fatal("no spool file found")
	return ""
}
