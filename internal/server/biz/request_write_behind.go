// 职责: 本地持久化请求/执行终结与 usage 的写后异步队列，包含重试、死信和重启恢复。
// 关联文件:
//
//	internal/server/biz/request.go
//	internal/server/biz/fx_module.go
//	internal/server/biz/request_write_behind_test.go
//
// 遵循的 Rules:
//
//	.agents/rules/biz-services.md
//
// 注意事项:
//
//	spool 目录必须每实例独立；请求开始阶段的写入不经过此队列。
package biz

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xjson"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

// WriteBehindConfig controls the local durable queue that persists request
// finalization after the response has been handed to the client.
type WriteBehindConfig struct {
	Enabled      bool          `conf:"enabled" yaml:"enabled" json:"enabled"`
	Dir          string        `conf:"dir" yaml:"dir" json:"dir"`
	Workers      int           `conf:"workers" yaml:"workers" json:"workers"`
	RetryInitial time.Duration `conf:"retry_initial" yaml:"retry_initial" json:"retry_initial"`
	RetryMax     time.Duration `conf:"retry_max" yaml:"retry_max" json:"retry_max"`
	ScanInterval time.Duration `conf:"scan_interval" yaml:"scan_interval" json:"scan_interval"`
}

func (c WriteBehindConfig) withDefaults() WriteBehindConfig {
	if c.Dir == "" {
		c.Dir = "write-behind"
	}
	if c.Workers <= 0 {
		c.Workers = 4
	}
	if c.RetryInitial <= 0 {
		c.RetryInitial = time.Second
	}
	if c.RetryMax <= c.RetryInitial {
		c.RetryMax = time.Minute
	}
	if c.ScanInterval <= 0 {
		c.ScanInterval = time.Second
	}
	return c
}

const (
	writeBehindTaskVersion   = 1
	writeBehindProcessingDir = "processing"
	writeBehindDeadDir       = "dead"

	writeBehindKindFinalizeRequest      = "finalize_request"
	writeBehindKindFinalizeExecution    = "finalize_execution"
	writeBehindKindUsage                = "usage"
	writeBehindKindFinalizeRequestAudio = "finalize_request_audio"
)

var (
	errWriteBehindDisabled  = errors.New("request write-behind is disabled")
	errWriteBehindPermanent = errors.New("permanent write-behind failure")
	writeBehindSeq          = atomic.Uint64{}
)

func permanentWriteBehindError(err error) error {
	if err == nil {
		return errWriteBehindPermanent
	}
	return fmt.Errorf("%w: %v", errWriteBehindPermanent, err)
}

type writeBehindChunk struct {
	LastEventID                string      `json:"last_event_id,omitempty"`
	Type                       string      `json:"type"`
	Data                       []byte      `json:"data,omitempty"`
	CleanEOFCompletionEvidence bool        `json:"clean_eof_completion_evidence,omitempty"`
	Size                       int         `json:"size,omitempty"`
	Headers                    http.Header `json:"headers,omitempty"`
}

func encodeWriteBehindChunks(chunks []*httpclient.StreamEvent) []writeBehindChunk {
	if len(chunks) == 0 {
		return nil
	}
	out := make([]writeBehindChunk, 0, len(chunks))
	for _, chunk := range chunks {
		if chunk == nil {
			out = append(out, writeBehindChunk{})
			continue
		}
		out = append(out, writeBehindChunk{
			LastEventID:                chunk.LastEventID,
			Type:                       chunk.Type,
			Data:                       chunk.Data,
			CleanEOFCompletionEvidence: chunk.CleanEOFCompletionEvidence,
			Size:                       chunk.Size,
			Headers:                    chunk.Headers,
		})
	}
	return out
}

func decodeWriteBehindChunks(chunks []writeBehindChunk) []*httpclient.StreamEvent {
	if len(chunks) == 0 {
		return nil
	}
	out := make([]*httpclient.StreamEvent, 0, len(chunks))
	for _, chunk := range chunks {
		out = append(out, &httpclient.StreamEvent{
			LastEventID:                chunk.LastEventID,
			Type:                       chunk.Type,
			Data:                       chunk.Data,
			CleanEOFCompletionEvidence: chunk.CleanEOFCompletionEvidence,
			Size:                       chunk.Size,
			Headers:                    chunk.Headers,
		})
	}
	return out
}

type writeBehindTask struct {
	Version         int                `json:"version"`
	ID              string             `json:"id"`
	Kind            string             `json:"kind"`
	RequestID       int                `json:"request_id,omitempty"`
	ExecutionID     int                `json:"execution_id,omitempty"`
	ChannelID       int                `json:"channel_id,omitempty"`
	RequestStatus   string             `json:"request_status,omitempty"`
	ExecutionStatus string             `json:"execution_status,omitempty"`
	ExternalID      string             `json:"external_id,omitempty"`
	ErrorMessage    string             `json:"error_message,omitempty"`
	UpstreamModelID string             `json:"upstream_model_id,omitempty"`
	ResponseBody    json.RawMessage    `json:"response_body,omitempty"`
	Metrics         *LatencyMetrics    `json:"metrics,omitempty"`
	ResponseHeaders http.Header        `json:"response_headers,omitempty"`
	Chunks          []writeBehindChunk `json:"chunks,omitempty"`
	Usage           json.RawMessage    `json:"usage,omitempty"`
	Audio           []byte             `json:"audio,omitempty"`
	Filename        string             `json:"filename,omitempty"`
}

type requestWriteBehind struct {
	svc *RequestService
	cfg WriteBehindConfig

	startOnce sync.Once
	stopOnce  sync.Once
	dirOnce   sync.Once
	dirErr    error
	started   bool

	ctx    context.Context
	cancel context.CancelFunc
	wg     sync.WaitGroup
	wake   chan struct{}
	jobs   chan string

	mu          sync.Mutex
	inflight    map[string]struct{}
	attempts    map[string]int
	nextAttempt map[string]time.Time
}

func newRequestWriteBehind(svc *RequestService, cfg WriteBehindConfig) *requestWriteBehind {
	return &requestWriteBehind{
		svc:         svc,
		cfg:         cfg.withDefaults(),
		wake:        make(chan struct{}, 1),
		jobs:        make(chan string),
		inflight:    make(map[string]struct{}),
		attempts:    make(map[string]int),
		nextAttempt: make(map[string]time.Time),
	}
}

func (w *requestWriteBehind) Enabled() bool {
	return w != nil && w.cfg.Enabled
}

func (w *requestWriteBehind) EnsureDirs() error {
	w.dirOnce.Do(func() {
		for _, dir := range []string{w.cfg.Dir, w.processingDir(), w.deadDir()} {
			if err := os.MkdirAll(dir, 0o700); err != nil {
				w.dirErr = err
				return
			}
		}
	})
	return w.dirErr
}

func (w *requestWriteBehind) processingDir() string {
	return filepath.Join(w.cfg.Dir, writeBehindProcessingDir)
}

func (w *requestWriteBehind) deadDir() string {
	return filepath.Join(w.cfg.Dir, writeBehindDeadDir)
}

func (w *requestWriteBehind) Start(ctx context.Context) error {
	if !w.Enabled() {
		return nil
	}
	if err := w.EnsureDirs(); err != nil {
		return err
	}
	w.startOnce.Do(func() {
		w.started = true
		w.ctx, w.cancel = context.WithCancel(context.Background())
		if err := w.recoverProcessing(); err != nil {
			log.Warn(ctx, "request write-behind: failed to recover processing tasks", log.Cause(err))
		}
		w.jobs = make(chan string, w.cfg.Workers*4)
		for i := 0; i < w.cfg.Workers; i++ {
			w.wg.Add(1)
			go w.runLoop(w.workerLoop)
		}
		w.wg.Add(1)
		go w.runLoop(w.dispatchLoop)
		w.signal()
	})
	return nil
}

func (w *requestWriteBehind) Stop(ctx context.Context) {
	if !w.Enabled() || !w.started {
		return
	}
	w.stopOnce.Do(func() {
		// Give queued work a chance to drain while the database is still open.
		// If the shutdown deadline is reached the remaining spool files stay on
		// disk and are replayed by the next process.
		for {
			if w.pendingCount() == 0 && w.inflightCount() == 0 {
				break
			}
			select {
			case <-ctx.Done():
				goto shutdown
			case <-time.After(50 * time.Millisecond):
			}
		}
	shutdown:
		if w.cancel != nil {
			w.cancel()
		}
		done := make(chan struct{})
		go func() {
			defer func() {
				if r := recover(); r != nil {
					log.Error(context.Background(), "request write-behind: stop wait panicked", log.Any("panic", r))
				}
			}()
			w.wg.Wait()
			close(done)
		}()
		select {
		case <-done:
		case <-ctx.Done():
		}
	})
}

func (w *requestWriteBehind) pendingCount() int {
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		return 0
	}
	n := 0
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		n++
	}
	return n
}

func (w *requestWriteBehind) inflightCount() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return len(w.inflight)
}

func (w *requestWriteBehind) signal() {
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

func (w *requestWriteBehind) recoverProcessing() error {
	entries, err := os.ReadDir(w.processingDir())
	if err != nil {
		if os.IsNotExist(err) {
			return nil
		}
		return err
	}
	for _, entry := range entries {
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") {
			continue
		}
		src := filepath.Join(w.processingDir(), entry.Name())
		dst := filepath.Join(w.cfg.Dir, entry.Name())
		if _, err := os.Stat(dst); err == nil {
			_ = os.Remove(src)
			continue
		}
		if err := os.Rename(src, dst); err != nil {
			return err
		}
	}
	return nil
}

func (w *requestWriteBehind) runLoop(fn func()) {
	defer func() {
		if r := recover(); r != nil {
			log.Error(context.Background(), "request write-behind: worker panicked", log.Any("panic", r))
		}
	}()
	fn()
}

func (w *requestWriteBehind) dispatchLoop() {
	defer w.wg.Done()
	ticker := time.NewTicker(w.cfg.ScanInterval)
	defer ticker.Stop()
	for {
		w.dispatch()
		select {
		case <-w.ctx.Done():
			return
		case <-w.wake:
		case <-ticker.C:
		}
	}
}

func (w *requestWriteBehind) dispatch() {
	entries, err := os.ReadDir(w.cfg.Dir)
	if err != nil {
		return
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Name() < entries[j].Name() })
	now := time.Now()
	for _, entry := range entries {
		if w.ctx != nil && w.ctx.Err() != nil {
			return
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".json") || strings.HasPrefix(entry.Name(), ".") {
			continue
		}
		id := strings.TrimSuffix(entry.Name(), ".json")
		w.mu.Lock()
		if _, busy := w.inflight[id]; busy {
			w.mu.Unlock()
			continue
		}
		if at, ok := w.nextAttempt[id]; ok && now.Before(at) {
			w.mu.Unlock()
			continue
		}
		w.inflight[id] = struct{}{}
		w.mu.Unlock()

		src := filepath.Join(w.cfg.Dir, entry.Name())
		dst := filepath.Join(w.processingDir(), entry.Name())
		if err := os.Rename(src, dst); err != nil {
			w.clear(id)
			continue
		}
		select {
		case w.jobs <- id:
		default:
			_ = os.Rename(dst, src)
			w.clear(id)
		}
	}
}

func (w *requestWriteBehind) workerLoop() {
	defer w.wg.Done()
	for {
		select {
		case <-w.ctx.Done():
			return
		case id := <-w.jobs:
			w.process(id)
		}
	}
}

func (w *requestWriteBehind) process(id string) {
	path := filepath.Join(w.processingDir(), id+".json")
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			w.clear(id)
			return
		}
		w.retry(id, path, nil, err)
		return
	}

	var task writeBehindTask
	if err := json.Unmarshal(data, &task); err != nil {
		w.discard(id, path, fmt.Errorf("decode task: %w", err))
		return
	}
	if task.Version != writeBehindTaskVersion || task.Kind == "" {
		w.discard(id, path, fmt.Errorf("unsupported task version %d kind %q", task.Version, task.Kind))
		return
	}

	// The persistence methods apply their own bounded timeout; use a fresh
	// context here so a shutdown cancellation cannot cut a DB write in half.
	runCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	err = w.svc.processWriteBehindTask(runCtx, &task)
	if err == nil {
		_ = os.Remove(path)
		w.clear(id)
		return
	}
	if errors.Is(err, errWriteBehindPermanent) || ent.IsValidationError(err) {
		w.discard(id, path, err)
		return
	}
	w.retry(id, path, &task, err)
}

func (w *requestWriteBehind) discard(id, path string, err error) {
	log.Error(context.Background(), "request write-behind: discarding task",
		log.String("id", id),
		log.Cause(err),
	)
	dst := filepath.Join(w.deadDir(), id+".json")
	if renameErr := os.Rename(path, dst); renameErr != nil {
		log.Warn(context.Background(), "request write-behind: failed to move task to dead letter",
			log.String("id", id),
			log.Cause(renameErr),
		)
	}
	w.clear(id)
}

func (w *requestWriteBehind) retry(id, path string, task *writeBehindTask, err error) {
	w.mu.Lock()
	attempt := w.attempts[id] + 1
	w.attempts[id] = attempt
	backoff := w.cfg.RetryInitial
	for i := 1; i < attempt && backoff < w.cfg.RetryMax; i++ {
		backoff *= 2
	}
	if backoff > w.cfg.RetryMax {
		backoff = w.cfg.RetryMax
	}
	w.nextAttempt[id] = time.Now().Add(backoff)
	w.mu.Unlock()

	dst := filepath.Join(w.cfg.Dir, id+".json")
	if renameErr := os.Rename(path, dst); renameErr != nil {
		log.Warn(context.Background(), "request write-behind: failed to requeue task",
			log.String("id", id),
			log.Cause(renameErr),
		)
		_ = os.Remove(path)
	}
	w.clearInflight(id)
	log.Warn(context.Background(), "request write-behind: task failed, will retry",
		log.String("id", id),
		log.Int("attempt", attempt),
		log.Duration("backoff", backoff),
		log.Cause(err),
	)
	if task != nil {
		// keep the parsed task out of logs; payloads may contain user content
		_ = task
	}
}

func (w *requestWriteBehind) clear(id string) {
	w.clearInflight(id)
	w.mu.Lock()
	delete(w.attempts, id)
	delete(w.nextAttempt, id)
	w.mu.Unlock()
}

func (w *requestWriteBehind) clearInflight(id string) {
	w.mu.Lock()
	delete(w.inflight, id)
	w.mu.Unlock()
}

func (w *requestWriteBehind) enqueue(task *writeBehindTask) error {
	if !w.Enabled() {
		return errWriteBehindDisabled
	}
	if err := w.EnsureDirs(); err != nil {
		return err
	}
	if task.ID == "" {
		task.ID = newWriteBehindID()
	}
	task.Version = writeBehindTaskVersion
	data, err := json.Marshal(task)
	if err != nil {
		return err
	}

	tmp := filepath.Join(w.cfg.Dir, "."+task.ID+".tmp")
	final := filepath.Join(w.cfg.Dir, task.ID+".json")
	f, err := os.OpenFile(tmp, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return err
	}
	writeErr := func() error {
		if _, err := f.Write(data); err != nil {
			return err
		}
		if err := f.Sync(); err != nil {
			return err
		}
		return f.Close()
	}()
	if writeErr != nil {
		_ = f.Close()
		_ = os.Remove(tmp)
		return writeErr
	}
	if err := os.Rename(tmp, final); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if dir, err := os.Open(w.cfg.Dir); err == nil {
		_ = dir.Sync()
		_ = dir.Close()
	}
	w.signal()
	return nil
}

func newWriteBehindID() string {
	var b [4]byte
	_, _ = rand.Read(b[:])
	return fmt.Sprintf("%020d-%08x-%s", time.Now().UnixNano(), writeBehindSeq.Add(1), hex.EncodeToString(b[:]))
}

func writeBehindHeaders(headers http.Header) http.Header {
	if len(headers) == 0 {
		return nil
	}
	return httpclient.MaskSensitiveHeaders(headers)
}

func rawResponseBody(body any) (json.RawMessage, error) {
	b, err := xjson.Marshal(body)
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		b = []byte("null")
	}
	if !json.Valid(b) {
		return nil, fmt.Errorf("response body is not valid JSON")
	}
	return json.RawMessage(b), nil
}

func rawUsage(usage *llm.Usage) (json.RawMessage, error) {
	if usage == nil {
		return nil, nil
	}
	b, err := json.Marshal(usage)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func (w *requestWriteBehind) enqueueFinalizeRequest(
	req *ent.Request,
	status request.Status,
	externalID string,
	responseBody any,
	metrics *LatencyMetrics,
	responseHeaders http.Header,
	chunks []*httpclient.StreamEvent,
) error {
	if req == nil {
		return errWriteBehindDisabled
	}
	body, err := rawResponseBody(responseBody)
	if err != nil {
		return err
	}
	return w.enqueue(&writeBehindTask{
		Kind:            writeBehindKindFinalizeRequest,
		RequestID:       req.ID,
		ChannelID:       req.ChannelID,
		RequestStatus:   string(status),
		ExternalID:      externalID,
		ResponseBody:    body,
		Metrics:         metrics,
		ResponseHeaders: writeBehindHeaders(responseHeaders),
		Chunks:          encodeWriteBehindChunks(chunks),
	})
}

func (w *requestWriteBehind) enqueueFinalizeExecution(
	execution *ent.RequestExecution,
	status requestexecution.Status,
	errorMessage, externalID string,
	responseBody any,
	metrics *LatencyMetrics,
	upstreamModelID string,
	responseHeaders http.Header,
	chunks []*httpclient.StreamEvent,
) error {
	if execution == nil {
		return errWriteBehindDisabled
	}
	body, err := rawResponseBody(responseBody)
	if err != nil {
		return err
	}
	return w.enqueue(&writeBehindTask{
		Kind:            writeBehindKindFinalizeExecution,
		ExecutionID:     execution.ID,
		ExecutionStatus: string(status),
		ErrorMessage:    errorMessage,
		ExternalID:      externalID,
		ResponseBody:    body,
		Metrics:         metrics,
		UpstreamModelID: upstreamModelID,
		ResponseHeaders: writeBehindHeaders(responseHeaders),
		Chunks:          encodeWriteBehindChunks(chunks),
	})
}

func (w *requestWriteBehind) enqueueUsage(req *ent.Request, execution *ent.RequestExecution, usage *llm.Usage) error {
	if req == nil || execution == nil || usage == nil {
		return nil
	}
	raw, err := rawUsage(usage)
	if err != nil {
		return err
	}
	return w.enqueue(&writeBehindTask{
		Kind:        writeBehindKindUsage,
		RequestID:   req.ID,
		ExecutionID: execution.ID,
		Usage:       raw,
	})
}

func (w *requestWriteBehind) enqueueFinalizeRequestAudio(
	req *ent.Request,
	externalID string,
	responseBody any,
	audio []byte,
	filename string,
	metrics *LatencyMetrics,
	responseHeaders http.Header,
) error {
	if req == nil {
		return errWriteBehindDisabled
	}
	body, err := rawResponseBody(responseBody)
	if err != nil {
		return err
	}
	return w.enqueue(&writeBehindTask{
		Kind:            writeBehindKindFinalizeRequestAudio,
		RequestID:       req.ID,
		ChannelID:       req.ChannelID,
		ExternalID:      externalID,
		ResponseBody:    body,
		Audio:           audio,
		Filename:        filename,
		Metrics:         metrics,
		ResponseHeaders: writeBehindHeaders(responseHeaders),
	})
}

// StartWriteBehind starts the local durable finalization queue. It is a no-op
// unless write_behind.enabled is true.
func (s *RequestService) StartWriteBehind(ctx context.Context) error {
	if s.writeBehind == nil {
		return nil
	}
	return s.writeBehind.Start(ctx)
}

// StopWriteBehind drains in-flight finalization work and stops the queue.
// Remaining spool files are replayed on the next start.
func (s *RequestService) StopWriteBehind(ctx context.Context) {
	if s.writeBehind != nil {
		s.writeBehind.Stop(ctx)
	}
}

func (s *RequestService) writeBehindEnabled() bool {
	return s.writeBehind != nil && s.writeBehind.Enabled()
}

// RecordUsageLog is the write-behind-aware entry point for usage persistence.
// The synchronous UsageLogService method remains available for non-request
// callers and for when write-behind is disabled.
func (s *RequestService) RecordUsageLog(ctx context.Context, req *ent.Request, execution *ent.RequestExecution, usage *llm.Usage) error {
	if usage == nil || req == nil || execution == nil {
		return nil
	}
	if s.writeBehindEnabled() {
		if err := s.writeBehind.enqueueUsage(req, execution, usage); err == nil {
			return nil
		} else {
			log.Warn(ctx, "request write-behind: failed to enqueue usage log; falling back to synchronous write", log.Cause(err))
		}
	}
	if s.UsageLogService == nil {
		return nil
	}
	_, err := s.UsageLogService.CreateUsageLogFromRequest(ctx, req, execution, usage)
	return err
}

func (s *RequestService) processWriteBehindTask(ctx context.Context, task *writeBehindTask) error {
	return authz.RunWithSystemBypassVoid(ctx, "request-write-behind", func(ctx context.Context) error {
		taskCtx, cancel := context.WithTimeout(ctx, 30*time.Second)
		defer cancel()
		client := s.entFromContext(taskCtx)

		switch task.Kind {
		case writeBehindKindFinalizeRequest:
			req, err := client.Request.Query().Where(request.ID(task.RequestID)).Only(taskCtx)
			if err != nil {
				if ent.IsNotFound(err) {
					return permanentWriteBehindError(err)
				}
				return err
			}
			req.ChannelID = task.ChannelID
			return s.updateRequestFinalizedSync(
				taskCtx, req, request.Status(task.RequestStatus), task.ExternalID, task.ResponseBody,
				task.Metrics, task.ResponseHeaders, decodeWriteBehindChunks(task.Chunks)...,
			)
		case writeBehindKindFinalizeRequestAudio:
			req, err := client.Request.Query().Where(request.ID(task.RequestID)).Only(taskCtx)
			if err != nil {
				if ent.IsNotFound(err) {
					return permanentWriteBehindError(err)
				}
				return err
			}
			req.ChannelID = task.ChannelID
			return s.updateRequestCompletedWithAudioSync(
				taskCtx, req, task.ExternalID, task.ResponseBody, task.Audio, task.Filename,
				task.Metrics, task.ResponseHeaders,
			)
		case writeBehindKindFinalizeExecution:
			execution, err := client.RequestExecution.Query().Where(requestexecution.ID(task.ExecutionID)).Only(taskCtx)
			if err != nil {
				if ent.IsNotFound(err) {
					return permanentWriteBehindError(err)
				}
				return err
			}
			return s.updateRequestExecutionFinalizedSync(
				taskCtx, execution, requestexecution.Status(task.ExecutionStatus), task.ErrorMessage,
				task.ExternalID, task.ResponseBody, task.Metrics, task.UpstreamModelID,
				task.ResponseHeaders, decodeWriteBehindChunks(task.Chunks)...,
			)
		case writeBehindKindUsage:
			req, err := client.Request.Query().Where(request.ID(task.RequestID)).Only(taskCtx)
			if err != nil {
				if ent.IsNotFound(err) {
					return permanentWriteBehindError(err)
				}
				return err
			}
			execution, err := client.RequestExecution.Query().Where(requestexecution.ID(task.ExecutionID)).Only(taskCtx)
			if err != nil {
				if ent.IsNotFound(err) {
					return permanentWriteBehindError(err)
				}
				return err
			}
			exists, err := client.UsageLog.Query().Where(usagelog.RequestIDEQ(task.RequestID)).Exist(taskCtx)
			if err != nil {
				return err
			}
			if exists {
				return nil
			}
			if len(task.Usage) == 0 {
				return nil
			}
			var usage llm.Usage
			if err := json.Unmarshal(task.Usage, &usage); err != nil {
				return permanentWriteBehindError(err)
			}
			if s.UsageLogService == nil {
				return permanentWriteBehindError(errors.New("usage log service is not configured"))
			}
			if _, err := s.UsageLogService.CreateUsageLogFromRequest(taskCtx, req, execution, &usage); err != nil {
				if ent.IsConstraintError(err) {
					exists, checkErr := client.UsageLog.Query().Where(usagelog.RequestIDEQ(task.RequestID)).Exist(taskCtx)
					if checkErr == nil && exists {
						return nil
					}
				}
				return err
			}
			return nil
		default:
			return permanentWriteBehindError(fmt.Errorf("unknown write-behind task kind %q", task.Kind))
		}
	})
}
