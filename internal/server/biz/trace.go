package biz

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"time"

	"github.com/samber/lo"
	"go.uber.org/fx"
	"golang.org/x/sync/errgroup"

	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/trace"
	"github.com/looplj/axonhub/internal/ent/usagelog"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xcache"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
	"github.com/looplj/axonhub/llm/transformer/gemini"
	"github.com/looplj/axonhub/llm/transformer/interactions"
	"github.com/looplj/axonhub/llm/transformer/openai"
	decisions "github.com/looplj/axonhub/llm/transformer/openai/decisions"
	"github.com/looplj/axonhub/llm/transformer/openai/responses"
)

const (
	// MaxConcurrentBodyLoads 限制同时加载请求体的并发数量
	// 基于：每个请求体约1-5MB，限制为10个并发，峰值内存约50MB.
	MaxConcurrentBodyLoads = 10
)

type TraceServiceParams struct {
	fx.In

	CacheConfig    xcache.Config
	RequestService *RequestService
	Ent            *ent.Client
}

func NewTraceService(params TraceServiceParams) *TraceService {
	return &TraceService{
		AbstractService: &AbstractService{
			db: params.Ent,
		},
		requestService: params.RequestService,
		identities:     newRequestIdentityCache(params.Ent, params.CacheConfig),
	}
}

type TraceService struct {
	*AbstractService

	requestService *RequestService
	identities     *requestIdentityCache
}

// GetOrCreateTrace retrieves an existing trace by trace_id and project_id,
// or creates a new one if it doesn't exist.
func (s *TraceService) GetOrCreateTrace(ctx context.Context, projectID int, traceID string, threadID *int) (*ent.Trace, error) {
	client := s.entFromContext(ctx)
	if client == nil {
		return nil, fmt.Errorf("ent client not found in context")
	}

	// Try to find existing trace
	existingTrace, err := client.Trace.Query().
		Where(
			trace.TraceIDEQ(traceID),
			trace.ProjectIDEQ(projectID),
		).
		Only(ctx)
	if err == nil {
		// Trace found
		return existingTrace, nil
	}

	// If error is not "not found", return the error
	if !ent.IsNotFound(err) {
		return nil, fmt.Errorf("failed to query trace: %w", err)
	}

	// Trace not found, create new one
	newTrace, err := client.Trace.Create().
		SetTraceID(traceID).
		SetProjectID(projectID).
		SetNillableThreadID(threadID).
		Save(ctx)
	if err != nil {
		if ent.IsConstraintError(err) {
			return client.Trace.Query().
				Where(
					trace.TraceIDEQ(traceID),
					trace.ProjectIDEQ(projectID),
				).
				Only(ctx)
		}

		return nil, fmt.Errorf("failed to create trace: %w", err)
	}

	return newTrace, nil
}

// GetTraceByID retrieves a trace by its trace_id and project_id.
func (s *TraceService) GetTraceByID(ctx context.Context, traceID string, projectID int) (*ent.Trace, error) {
	client := s.entFromContext(ctx)
	if client == nil {
		return nil, fmt.Errorf("ent client not found in context")
	}

	trace, err := client.Trace.Query().
		Where(
			trace.TraceIDEQ(traceID),
			trace.ProjectIDEQ(projectID),
		).
		Only(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to get trace: %w", err)
	}

	return trace, nil
}

// GetThreadFirstTrace retrieves the first trace for a thread by thread ID.
func (s *TraceService) GetThreadFirstTrace(ctx context.Context, threadID int) (*ent.Trace, error) {
	client := s.entFromContext(ctx)
	if client == nil {
		return nil, fmt.Errorf("ent client not found in context")
	}

	trace, err := client.Trace.Query().
		Where(trace.ThreadIDEQ(threadID)).
		Order(ent.Asc(trace.FieldCreatedAt)).
		First(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return nil, nil
		}

		return nil, fmt.Errorf("failed to get first trace for thread: %w", err)
	}

	return trace, nil
}

func (s *TraceService) GetFirstSegment(ctx context.Context, traceID int) (*Segment, error) {
	return s.requestService.GetTraceFirstSegment(ctx, traceID)
}

func (s *TraceService) GetFirstUserQuery(ctx context.Context, traceID int) (*string, error) {
	segment, err := s.GetFirstSegment(ctx, traceID)
	if err != nil {
		return nil, err
	}

	if segment == nil {
		return nil, nil
	}

	return segment.FirstUserQuery(), nil
}

func (s *TraceService) GetFirstText(ctx context.Context, traceID int) (*string, error) {
	segment, err := s.GetFirstSegment(ctx, traceID)
	if err != nil {
		return nil, err
	}

	if segment == nil {
		return nil, nil
	}

	return segment.FirstText(), nil
}

// Archive sets the trace status to archived. Current status must be active.
func (s *TraceService) Archive(ctx context.Context, id int) error {
	client := s.entFromContext(ctx)
	_, err := client.Trace.UpdateOneID(id).
		Where(trace.StatusEQ(trace.StatusActive)).
		SetStatus(trace.StatusArchived).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("cannot archive trace: current status is not active or trace not found")
		}
		return fmt.Errorf("failed to archive trace: %w", err)
	}
	return nil
}

// Unarchive sets the trace status to active. Current status must be archived.
func (s *TraceService) Unarchive(ctx context.Context, id int) error {
	client := s.entFromContext(ctx)
	_, err := client.Trace.UpdateOneID(id).
		Where(trace.StatusEQ(trace.StatusArchived)).
		SetStatus(trace.StatusActive).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("cannot unarchive trace: current status is not archived or trace not found")
		}
		return fmt.Errorf("failed to unarchive trace: %w", err)
	}
	return nil
}

// Retain sets the trace status to retained. Current status must be active.
func (s *TraceService) Retain(ctx context.Context, id int) error {
	client := s.entFromContext(ctx)
	_, err := client.Trace.UpdateOneID(id).
		Where(trace.StatusEQ(trace.StatusActive)).
		SetStatus(trace.StatusRetained).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("cannot retain trace: current status is not active or trace not found")
		}
		return fmt.Errorf("failed to retain trace: %w", err)
	}
	return nil
}

// Unretain sets the trace status to active. Current status must be retained.
func (s *TraceService) Unretain(ctx context.Context, id int) error {
	client := s.entFromContext(ctx)
	_, err := client.Trace.UpdateOneID(id).
		Where(trace.StatusEQ(trace.StatusRetained)).
		SetStatus(trace.StatusActive).
		Save(ctx)
	if err != nil {
		if ent.IsNotFound(err) {
			return fmt.Errorf("cannot unretain trace: current status is not retained or trace not found")
		}
		return fmt.Errorf("failed to unretain trace: %w", err)
	}
	return nil
}

func (s *TraceService) UsageMetadata(ctx context.Context, traceID int) (*UsageMetadata, error) {
	client := s.entFromContext(ctx)
	if client == nil {
		return nil, fmt.Errorf("ent client not found in context")
	}

	q := client.UsageLog.Query().
		Where(usagelog.HasRequestWith(
			request.TraceIDEQ(traceID),
			request.StatusEQ(request.StatusCompleted),
		))

	return aggregateUsageMetadata(ctx, q)
}

// Segment represents a segment in a trace.
// A trace contains multiple segments, and each segment contains multiple spans.
type Segment struct {
	ID            int              `json:"id"`
	ParentID      *int             `json:"parentId,omitempty"`
	Model         string           `json:"model"`
	Children      []*Segment       `json:"children,omitempty"`
	RequestSpans  []Span           `json:"requestSpans,omitempty"`
	ResponseSpans []Span           `json:"responseSpans,omitempty"`
	Metadata      *RequestMetadata `json:"metadata,omitempty"`
	StartTime     time.Time        `json:"startTime"`
	EndTime       time.Time        `json:"endTime"`
	Duration      int64            `json:"duration"` // Duration in milliseconds
}

func (s *Segment) FirstUserQuery() *string {
	if s == nil {
		return nil
	}

	// Search in request spans first
	for _, span := range s.RequestSpans {
		if span.Type == "user_query" && span.Value != nil && span.Value.UserQuery != nil {
			return lo.ToPtr(span.Value.UserQuery.Text)
		}
	}

	// If not found in current segment, search in children
	for _, child := range s.Children {
		if query := child.FirstUserQuery(); query != nil {
			return query
		}
	}

	return nil
}

func (s *Segment) FirstText() *string {
	if s == nil {
		return nil
	}

	// Search in request spans first
	for _, span := range s.ResponseSpans {
		if span.Type == "text" && span.Value != nil && span.Value.Text != nil {
			return lo.ToPtr(span.Value.Text.Text)
		}
	}

	// If not found in current segment, search in children
	for _, child := range s.Children {
		if text := child.FirstText(); text != nil {
			return text
		}
	}

	return nil
}

// Span represents a trace span with timing and metadata information.
type Span struct {
	ID string `json:"id"`
	// Type of the span.
	// "system_instruction": system instruction.
	// "user_query": the query from user.
	// "user_image_url": the image url from user.
	// "user_video_url": the video url from user.
	// "user_input_audio": the audio input from user.
	// "text": llm responsed text.
	// "thinking": llm responsed thinking.
	// "image_url": User image url
	// "video_url": User video url
	// "audio": llm responsed audio.
	// "tool_use": llm responsed tool use.
	// "tool_result": result of tool running.
	Type      string     `json:"type"`
	StartTime time.Time  `json:"startTime"`
	EndTime   time.Time  `json:"endTime"`
	Value     *SpanValue `json:"value,omitempty"`
}

type SpanValue struct {
	SystemInstruction *SpanSystemInstruction `json:"systemInstruction,omitempty"`
	UserQuery         *SpanUserQuery         `json:"userQuery,omitempty"`
	UserImageURL      *SpanUserImageURL      `json:"userImageUrl,omitempty"`
	UserVideoURL      *SpanUserVideoURL      `json:"userVideoUrl,omitempty"`
	UserInputAudio    *SpanUserInputAudio    `json:"userInputAudio,omitempty"`
	Text              *SpanText              `json:"text,omitempty"`
	Thinking          *SpanThinking          `json:"thinking,omitempty"`
	ImageURL          *SpanImageURL          `json:"imageUrl,omitempty"`
	VideoURL          *SpanVideoURL          `json:"videoUrl,omitempty"`
	Audio             *SpanAudio             `json:"audio,omitempty"`
	ToolUse           *SpanToolUse           `json:"toolUse,omitempty"`
	ToolResult        *SpanToolResult        `json:"toolResult,omitempty"`
	Compaction        *SpanCompaction        `json:"compaction,omitempty"`
}

type SpanSystemInstruction struct {
	Instruction string `json:"instruction,omitempty"`
}

type SpanUserQuery struct {
	Text string `json:"text,omitempty"`
}

type SpanUserImageURL struct {
	URL string `json:"url,omitempty"`
}

type SpanUserVideoURL struct {
	URL string `json:"url,omitempty"`
}

type SpanUserInputAudio struct {
	Format string `json:"format,omitempty"`
	Data   string `json:"data,omitempty"`
}

type SpanThinking struct {
	Thinking string `json:"thinking,omitempty"`
}

type SpanText struct {
	Text string `json:"text,omitempty"`
}

type SpanImageURL struct {
	URL string `json:"url,omitempty"`
}

type SpanVideoURL struct {
	URL string `json:"url,omitempty"`
}

type SpanAudio struct {
	ID         string `json:"id,omitempty"`
	Format     string `json:"format,omitempty"`
	Data       string `json:"data,omitempty"`
	Transcript string `json:"transcript,omitempty"`
}

type SpanToolUse struct {
	ID        string  `json:"id,omitempty"`
	Type      string  `json:"type,omitempty"`
	Name      string  `json:"name"`
	Arguments *string `json:"arguments,omitempty"`
}

type SpanToolResult struct {
	ToolCallID string `json:"id,omitempty"`
	IsError    bool   `json:"error,omitempty"`
	// Text or image_url
	// Type string  `json:"type,omitempty"`
	Text *string `json:"text,omitempty"`
}

type SpanCompaction struct {
	Summary string `json:"summary,omitempty"`
}

// RequestMetadata contains additional metadata for a segment.
type RequestMetadata struct {
	ItemCount    *int   `json:"itemCount,omitempty"`
	InputTokens  *int64 `json:"inputTokens,omitempty"`
	OutputTokens *int64 `json:"outputTokens,omitempty"`
	TotalTokens  *int64 `json:"totalTokens,omitempty"`
	CachedTokens *int64 `json:"cachedTokens,omitempty"`
}

// GetRootSegment retrieves the hierarchical segments for a trace ID.
//
// Design Assumption:
// This function loads ALL requests belonging to a trace into memory for segment building.
// We assume a single trace typically contains a reasonable number of requests (e.g., < 100).
// For most agent workflows, a single user message triggers limited agent calls (10-50 requests).
//
// If a trace contains an excessive number of requests (> 1000), this could lead to:
// - High memory consumption (each request body can be 1-5MB)
// - Increased GC pressure
// - Slower response times
//
// For traces with many requests, consider:
// 1. Splitting the workflow into multiple traces
// 2. Using pagination at the application level
// 3. Implementing streaming/progressive loading
//
// Performance characteristics:
// - Concurrent body loading is limited by MaxConcurrentBodyLoads
// - Typical use case: < 50 requests per trace, ~50MB peak memory
// - Edge case: 1000 requests could consume up to 1GB memory.
func (s *TraceService) GetRootSegment(ctx context.Context, traceID int) (*Segment, error) {
	client := s.entFromContext(ctx)
	if client == nil {
		return nil, fmt.Errorf("ent client not found in context")
	}

	// Note: No pagination limit - relies on the assumption that a trace contains
	// a reasonable number of requests. See function documentation above.
	requests, err := client.Request.Query().
		Where(request.TraceIDEQ(traceID), request.StatusEQ(request.StatusCompleted)).
		Order(ent.Asc(request.FieldCreatedAt)).
		All(ctx)
	if err != nil {
		return nil, fmt.Errorf("failed to query requests: %w", err)
	}

	if len(requests) == 0 {
		return nil, nil
	}

	eg, egCtx := errgroup.WithContext(ctx)
	eg.SetLimit(MaxConcurrentBodyLoads) // 限制并发数量，防止内存占用过高

	// Load previous trace spans concurrently with request bodies
	var prevSpans []Span

	eg.Go(func() error {
		prevSpans = s.getPreviousTraceSpans(egCtx, client, traceID)
		return nil
	})

	for _, req := range requests {
		eg.Go(func() (err error) {
			req.RequestBody, err = s.requestService.LoadRequestBody(egCtx, req)
			if err != nil {
				return fmt.Errorf("failed to load request body: %w", err)
			}

			req.ResponseBody, err = s.requestService.LoadResponseBody(egCtx, req)
			if err != nil {
				return fmt.Errorf("failed to load request response body: %w", err)
			}

			return err
		})
	}

	if err := eg.Wait(); err != nil {
		return nil, fmt.Errorf("failed to load request body: %w", err)
	}

	// Build segment info for tree construction.
	// Instead of a linear chain, we build a tree based on:
	// 1. tool_call_id linkage (consumed tool_result → produced tool_use)
	// 2. span content prefix matching
	// 3. fallback to the chronologically nearest previous segment
	buildInfos := make([]*segmentBuildInfo, len(requests))
	toolCallIndex := make(map[string]*segmentBuildInfo) // tool_call_id → producing segment

	for i, req := range requests {
		seg, segErr := requestToSegment(ctx, req)
		if segErr != nil {
			return nil, fmt.Errorf("failed to build segment: %w", segErr)
		}

		info := &segmentBuildInfo{
			segment:             seg,
			originSpans:         append(append([]Span{}, seg.RequestSpans...), seg.ResponseSpans...),
			originRequestSpans:  append([]Span{}, seg.RequestSpans...),
			producedToolCallIDs: extractProducedToolCallIDs(seg.ResponseSpans),
			consumedToolCallIDs: extractConsumedToolCallIDs(seg.RequestSpans),
		}
		buildInfos[i] = info

		if i == 0 {
			// Deduplicate the first segment's request spans against the previous trace
			// in the same thread. When a thread has multiple traces, the first request
			// of a new trace carries all context messages from previous traces as prefix,
			// which should be removed.
			// Note: originSpans and originRequestSpans are NOT updated here because
			// within-trace child dedup needs the full original spans to properly match
			// the prefix carried by subsequent requests in this trace.
			if len(prevSpans) > 0 {
				seg.RequestSpans = deduplicateSpansWithParent(seg.RequestSpans, prevSpans)
			}

			for id := range info.producedToolCallIDs {
				toolCallIndex[id] = info
			}

			continue
		}

		// Find the real parent using 3-tier strategy
		parent := findSegmentParent(info, buildInfos[:i], toolCallIndex)
		seg.ParentID = &parent.segment.ID
		parent.segment.Children = append(parent.segment.Children, seg)

		// Deduplicate request spans against the real parent's combined spans
		seg.RequestSpans = deduplicateSpansWithParent(seg.RequestSpans, parent.originSpans)

		for id := range info.producedToolCallIDs {
			toolCallIndex[id] = info
		}
	}

	return buildInfos[0].segment, nil
}

// getPreviousTraceSpans loads all spans from the previous trace in the same thread.
// This is used to deduplicate the first segment of a trace, which may carry context
// messages from previous traces as prefix in the same thread.
func (s *TraceService) getPreviousTraceSpans(ctx context.Context, client *ent.Client, traceID int) []Span {
	// Find the current trace to get its thread_id and created_at
	currentTrace, err := client.Trace.Get(ctx, traceID)
	if err != nil || currentTrace.ThreadID == 0 {
		return nil
	}

	// Find the previous trace in the same thread (ordered by created_at desc, before current)
	prevTrace, err := client.Trace.Query().
		Where(
			trace.ThreadIDEQ(currentTrace.ThreadID),
			trace.IDNEQ(traceID),
			trace.CreatedAtLT(currentTrace.CreatedAt),
		).
		Order(ent.Desc(trace.FieldCreatedAt)).
		First(ctx)
	if err != nil {
		return nil
	}

	// Load the last completed request of the previous trace
	lastReq, err := client.Request.Query().
		Where(
			request.TraceIDEQ(prevTrace.ID),
			request.StatusEQ(request.StatusCompleted),
		).
		Order(ent.Desc(request.FieldCreatedAt)).
		First(ctx)
	if err != nil {
		return nil
	}

	lastReq.RequestBody, err = s.requestService.LoadRequestBody(ctx, lastReq)
	if err != nil {
		return nil
	}

	lastReq.ResponseBody, err = s.requestService.LoadResponseBody(ctx, lastReq)
	if err != nil {
		return nil
	}

	seg, err := requestToSegment(ctx, lastReq)
	if err != nil || seg == nil {
		return nil
	}

	// Return combined request + response spans as the full context of the previous trace's last request
	return append(append([]Span{}, seg.RequestSpans...), seg.ResponseSpans...)
}

// FirstUserQuery is the resolver for the firstUserQuery field.
func (s *TraceService) FirstUserQuery(ctx context.Context, id int) (*string, error) {
	segment, err := s.GetFirstSegment(ctx, id)
	if err != nil {
		return nil, err
	}

	if segment == nil {
		return nil, nil
	}

	return segment.FirstUserQuery(), nil
}

// FirstText is the resolver for the firstText field.
func (s *TraceService) FirstText(ctx context.Context, id int) (*string, error) {
	segment, err := s.GetFirstSegment(ctx, id)
	if err != nil {
		return nil, err
	}

	if segment == nil {
		return nil, nil
	}

	return segment.FirstText(), nil
}

// requestToSegment converts a request entity to a Segment.
func requestToSegment(ctx context.Context, req *ent.Request) (*Segment, error) {
	segment := &Segment{
		ID:        req.ID,
		Model:     req.ModelID,
		StartTime: req.CreatedAt,
		EndTime:   req.UpdatedAt,
		Duration:  req.UpdatedAt.Sub(req.CreatedAt).Milliseconds(),
	}

	var (
		requestSpans  []Span
		responseSpans []Span
	)

	if len(req.RequestBody) > 0 {
		apiFormat := llm.APIFormat(req.Format)

		if apiFormat == llm.APIFormatOpenAIResponseCompact {
			requestSpans = append(requestSpans, extractSpansFromCompactRequestBody(req.RequestBody, fmt.Sprintf("request-%d", req.ID))...)
		} else if isImageFormat(apiFormat) {
			requestSpans = append(requestSpans, extractSpansFromImageRequestBody(req.RequestBody, fmt.Sprintf("request-%d", req.ID))...)
		} else if isModerationFormat(apiFormat) {
			requestSpans = append(requestSpans, extractSpansFromModerationRequestBody(req.RequestBody, fmt.Sprintf("request-%d", req.ID))...)
		} else if isAlphaSearchFormat(apiFormat) {
			// Alpha search is an opaque provider payload; it is not message-shaped.
		} else if apiFormat == llm.APIFormatOpenAIDecisions || apiFormat == llm.APIFormatGeminiDecisions {
			requestSpans = append(requestSpans, extractSpansFromDecisionsRequestBody(req.RequestBody, fmt.Sprintf("request-%d", req.ID))...)
		} else {
			httpReq := &httpclient.Request{
				Body: req.RequestBody,
				// Ensure the gemini path format.
				Path: fmt.Sprintf("%s:generateContent", req.ModelID),
				Headers: map[string][]string{
					"Content-Type": {"application/json"},
				},
				TransformerMetadata: map[string]any{},
			}

			inbound, err := getInboundTransformer(apiFormat)
			if err != nil {
				// Format has no message-shaped request body (e.g. embeddings);
				// skip it instead of failing the whole trace.
				log.Warn(ctx, "No inbound transformer for format, skipping request spans", log.Cause(err), log.Int("request_id", req.ID))
			} else {
				llmReq, err := inbound.TransformRequest(ctx, httpReq)
				if err != nil {
					log.Warn(ctx, "Failed to transform request body", log.Cause(err), log.Int("request_id", req.ID))
					return segment, nil
				}

				requestSpans = append(requestSpans, extractSpansFromMessages(llmReq.Messages, fmt.Sprintf("request-%d", req.ID))...)
			}
		}
	}

	if len(req.ResponseBody) > 0 {
		apiFormat := llm.APIFormat(req.Format)
		var decisionsUsage *llm.Usage

		if apiFormat == llm.APIFormatOpenAIResponseCompact {
			var (
				usage *llm.Usage
				err   error
			)

			responseSpans, usage, err = extractSpansFromCompactResponseBody(req.ResponseBody, fmt.Sprintf("response-%d", req.ID))
			if err != nil {
				log.Warn(ctx, "Failed to transform compact response body", log.Cause(err), log.Int("request_id", req.ID))
				return segment, nil
			}

			segment.Metadata = extractMetadataFromUsage(usage)
		} else if isModerationFormat(apiFormat) {
			responseSpans = append(responseSpans, extractSpansFromModerationResponseBody(req.ResponseBody, fmt.Sprintf("response-%d", req.ID))...)
		} else if isAlphaSearchFormat(apiFormat) {
			// Alpha search responses are provider-defined JSON and have no usage/messages.
		} else if apiFormat == llm.APIFormatOpenAIDecisions {
			responseSpans, decisionsUsage = extractSpansFromDecisionsResponseBody(req.ResponseBody, fmt.Sprintf("response-%d", req.ID))
			segment.Metadata = extractMetadataFromDecisionsUsage(decisionsUsage)
		} else {
			outbound, err := getOutboundTransformer(apiFormat)
			if err != nil {
				// Format has no message-shaped response body (e.g. embeddings);
				// skip it instead of failing the whole trace.
				log.Warn(ctx, "No outbound transformer for format, skipping response spans", log.Cause(err), log.Int("request_id", req.ID))
			} else {
				httpReq := &httpclient.Request{
					APIFormat: req.Format,
				}
				if isImageFormat(apiFormat) {
					httpReq.TransformerMetadata = map[string]any{
						"model": req.ModelID,
					}
				}

				httpResp := &httpclient.Response{
					Body:       req.ResponseBody,
					StatusCode: http.StatusOK,
					Headers: http.Header{
						"Content-Type": {"application/json"},
					},
					Request: httpReq,
				}

				unifiedResp, err := outbound.TransformResponse(ctx, httpResp)
				if err != nil {
					log.Warn(ctx, "Failed to transform response body", log.Cause(err), log.Int("request_id", req.ID))
					return segment, nil
				}

				segment.Metadata = extractMetadataFromResponse(unifiedResp)
				if apiFormat == llm.APIFormatGeminiDecisions && unifiedResp.Decisions != nil {
					answers, _ := json.Marshal(unifiedResp.Decisions.GeminiAnswers)
					now := time.Now()
					responseSpans = append(responseSpans, Span{
						ID: fmt.Sprintf("response-%d-answers", req.ID), Type: "text", StartTime: now, EndTime: now,
						Value: &SpanValue{Text: &SpanText{Text: string(answers)}},
					})
				} else if len(unifiedResp.Choices) > 0 && unifiedResp.Choices[0].Message != nil {
					responseSpans = append(responseSpans, extractSpansFromMessage(unifiedResp.Choices[0].Message, fmt.Sprintf("response-%d", req.ID))...)
				}
			}
		}
	}

	segment.RequestSpans = requestSpans
	segment.ResponseSpans = responseSpans

	return segment, nil
}

func extractSpansFromDecisionsRequestBody(body []byte, idPrefix string) []Span {
	var wire struct {
		Input json.RawMessage `json:"input"`
	}
	if json.Unmarshal(body, &wire) != nil {
		return nil
	}
	var spans []Span
	if len(wire.Input) > 0 && wire.Input[0] == '"' {
		var text string
		if json.Unmarshal(wire.Input, &text) == nil && text != "" {
			spans = append(spans, decisionsUserQuerySpan(idPrefix, text))
		}
	} else {
		type inputBlock struct {
			Type    string            `json:"type"`
			Text    string            `json:"text"`
			Content []json.RawMessage `json:"content"`
		}
		var items []inputBlock
		if len(wire.Input) > 0 && wire.Input[0] == '{' {
			items = make([]inputBlock, 1)
			if json.Unmarshal(wire.Input, &items[0]) != nil {
				return nil
			}
		} else if json.Unmarshal(wire.Input, &items) != nil {
			return nil
		}
		for _, item := range items {
			if item.Type == "image" {
				spans = append(spans, decisionsImageSpan(idPrefix))
			}
			for _, raw := range item.Content {
				var part struct {
					Type     string `json:"type"`
					Text     string `json:"text"`
					ImageURL string `json:"image_url"`
				}
				if json.Unmarshal(raw, &part) != nil {
					continue
				}
				switch part.Type {
				case "input_text":
					if part.Text != "" {
						spans = append(spans, decisionsUserQuerySpan(idPrefix, part.Text))
					}
				case "input_image":
					spans = append(spans, decisionsImageSpan(idPrefix))
				}
			}
			if item.Text != "" {
				spans = append(spans, decisionsUserQuerySpan(idPrefix, item.Text))
			}
		}
	}
	return spans
}

func extractSpansFromDecisionsResponseBody(body []byte, idPrefix string) ([]Span, *llm.Usage) {
	var wire struct {
		Answers []json.RawMessage   `json:"answers"`
		Usage   *llm.DecisionsUsage `json:"usage"`
	}
	if json.Unmarshal(body, &wire) != nil {
		return nil, nil
	}
	spans := make([]Span, 0, len(wire.Answers))
	for _, answer := range wire.Answers {
		var value map[string]json.RawMessage
		if json.Unmarshal(answer, &value) != nil {
			continue
		}
		encoded, _ := json.Marshal(value)
		spans = append(spans, Span{ID: fmt.Sprintf("%s-answer-%d", idPrefix, len(spans)), Type: "text", StartTime: time.Now(), EndTime: time.Now(), Value: &SpanValue{Text: &SpanText{Text: string(encoded)}}})
	}
	if wire.Usage == nil {
		return spans, nil
	}
	return spans, &llm.Usage{PromptTokens: wire.Usage.InputTokens}
}

func extractMetadataFromDecisionsUsage(usage *llm.Usage) *RequestMetadata {
	if usage == nil {
		return nil
	}
	return &RequestMetadata{InputTokens: &usage.PromptTokens}
}

func decisionsUserQuerySpan(idPrefix, text string) Span {
	now := time.Now()
	return Span{ID: fmt.Sprintf("%s-text-%d", idPrefix, now.UnixNano()), Type: "user_query", StartTime: now, EndTime: now, Value: &SpanValue{UserQuery: &SpanUserQuery{Text: text}}}
}

func decisionsImageSpan(idPrefix string) Span {
	now := time.Now()
	return Span{ID: fmt.Sprintf("%s-image-%d", idPrefix, now.UnixNano()), Type: "user_image_url", StartTime: now, EndTime: now, Value: &SpanValue{UserImageURL: &SpanUserImageURL{URL: "[image]"}}}
}

func isImageFormat(format llm.APIFormat) bool {
	//nolint:exhaustive // Checkec.
	switch format {
	case llm.APIFormatOpenAIImageGeneration,
		llm.APIFormatOpenAIImageEdit,
		llm.APIFormatOpenAIImageVariation:
		return true
	default:
		return false
	}
}

func isModerationFormat(format llm.APIFormat) bool {
	return format == llm.APIFormatOpenAIModeration
}

func isAlphaSearchFormat(format llm.APIFormat) bool {
	return format == llm.APIFormatOpenAIAlphaSearch
}

// extractSpansFromModerationRequestBody extracts display spans from a /v1/moderations request body.
// Moderations are not message-based, so they bypass getInboundTransformer.
func extractSpansFromModerationRequestBody(body []byte, idPrefix string) []Span {
	var parsed struct {
		Model string          `json:"model"`
		Input json.RawMessage `json:"input"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}

	summary := moderationInputSummary(parsed.Input)
	if summary == "" {
		return nil
	}

	if parsed.Model != "" {
		summary = parsed.Model + ": " + summary
	}

	now := time.Now()

	return []Span{{
		ID:        fmt.Sprintf("%s-moderation-input", idPrefix),
		Type:      "user_query",
		StartTime: now,
		EndTime:   now,
		Value: &SpanValue{
			UserQuery: &SpanUserQuery{Text: summary},
		},
	}}
}

// extractSpansFromModerationResponseBody extracts display spans from a /v1/moderations response body.
func extractSpansFromModerationResponseBody(body []byte, idPrefix string) []Span {
	var parsed struct {
		Model   string `json:"model"`
		Results []struct {
			Flagged    bool               `json:"flagged"`
			Categories map[string]bool    `json:"categories"`
			Scores     map[string]float64 `json:"category_scores"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}

	if len(parsed.Results) == 0 {
		return nil
	}

	parts := make([]string, 0, len(parsed.Results))
	for i, result := range parsed.Results {
		flaggedCats := make([]string, 0)
		for name, flagged := range result.Categories {
			if flagged {
				flaggedCats = append(flaggedCats, name)
			}
		}

		sort.Strings(flaggedCats)

		line := fmt.Sprintf("result[%d] flagged=%v", i, result.Flagged)
		if len(flaggedCats) > 0 {
			line += " categories=" + strings.Join(flaggedCats, ",")
		}

		parts = append(parts, line)
	}

	summary := strings.Join(parts, "; ")
	if parsed.Model != "" {
		summary = parsed.Model + ": " + summary
	}

	now := time.Now()

	return []Span{{
		ID:        fmt.Sprintf("%s-moderation-output", idPrefix),
		Type:      "text",
		StartTime: now,
		EndTime:   now,
		Value: &SpanValue{
			Text: &SpanText{Text: summary},
		},
	}}
}

func moderationInputSummary(raw json.RawMessage) string {
	if len(raw) == 0 {
		return ""
	}

	var text string
	if err := json.Unmarshal(raw, &text); err == nil {
		return text
	}

	var texts []string
	if err := json.Unmarshal(raw, &texts); err == nil {
		return strings.Join(texts, " | ")
	}

	var parts []struct {
		Type     string `json:"type"`
		Text     string `json:"text,omitempty"`
		ImageURL *struct {
			URL string `json:"url"`
		} `json:"image_url,omitempty"`
	}
	if err := json.Unmarshal(raw, &parts); err != nil {
		return ""
	}

	items := make([]string, 0, len(parts))
	for _, part := range parts {
		switch part.Type {
		case "text":
			if part.Text != "" {
				items = append(items, part.Text)
			}
		case "image_url":
			if part.ImageURL != nil && part.ImageURL.URL != "" {
				items = append(items, "image:"+part.ImageURL.URL)
			}
		}
	}

	return strings.Join(items, " | ")
}

// extractSpansFromImageRequestBody extracts spans from an image edit/variation JSON request body.
// The body is a JSON object produced by buildMultipartJSONBody with base64 data URLs.
func extractSpansFromImageRequestBody(body []byte, idPrefix string) []Span {
	var parsed map[string]any
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil
	}

	var spans []Span
	now := time.Now()
	idx := 0

	if prompt, ok := parsed["prompt"].(string); ok && prompt != "" {
		spans = append(spans, Span{
			ID:        fmt.Sprintf("%s-prompt-%d", idPrefix, idx),
			Type:      "user_query",
			StartTime: now,
			EndTime:   now,
			Value: &SpanValue{
				UserQuery: &SpanUserQuery{Text: prompt},
			},
		})
		idx++
	}

	appendImageSpan := func(url string) {
		spans = append(spans, Span{
			ID:        fmt.Sprintf("%s-image-%d", idPrefix, idx),
			Type:      "user_image_url",
			StartTime: now,
			EndTime:   now,
			Value: &SpanValue{
				UserImageURL: &SpanUserImageURL{URL: url},
			},
		})
		idx++
	}

	switch img := parsed["image"].(type) {
	case string:
		appendImageSpan(img)
	case []any:
		for _, v := range img {
			if s, ok := v.(string); ok {
				appendImageSpan(s)
			}
		}
	}

	if maskURL, ok := parsed["mask"].(string); ok && maskURL != "" {
		appendImageSpan(maskURL)
	}

	return spans
}

func extractSpansFromCompactRequestBody(body []byte, idPrefix string) []Span {
	var req responses.CompactAPIRequest
	if err := json.Unmarshal(body, &req); err != nil {
		return nil
	}

	now := time.Now()

	var spans []Span

	if summary := compactInputSummary(req.Input); summary != "" {
		spans = append(spans, Span{
			ID:        fmt.Sprintf("%s-compact-input", idPrefix),
			Type:      "user_query",
			StartTime: now,
			EndTime:   now,
			Value: &SpanValue{
				UserQuery:  &SpanUserQuery{Text: summary},
				Compaction: &SpanCompaction{Summary: summary},
			},
		})
	}

	if req.Instructions != "" {
		spans = append(spans, Span{
			ID:        fmt.Sprintf("%s-compact-instructions", idPrefix),
			Type:      "system_instruction",
			StartTime: now,
			EndTime:   now,
			Value: &SpanValue{
				SystemInstruction: &SpanSystemInstruction{Instruction: req.Instructions},
				Compaction:        &SpanCompaction{Summary: compactTextSummary(req.Instructions)},
			},
		})
	}

	return spans
}

func extractSpansFromCompactResponseBody(body []byte, idPrefix string) ([]Span, *llm.Usage, error) {
	var resp responses.CompactAPIResponse
	if err := json.Unmarshal(body, &resp); err != nil {
		return nil, nil, err
	}

	now := time.Now()

	summary := compactOutputSummary(resp.Output)
	if summary == "" {
		summary = "Compaction completed"
	}

	var usage *llm.Usage
	if resp.Usage != nil {
		usage = resp.Usage.ToUsage()
	}

	return []Span{{
		ID:        fmt.Sprintf("%s-compact-output", idPrefix),
		Type:      "text",
		StartTime: now,
		EndTime:   now,
		Value: &SpanValue{
			Text:       &SpanText{Text: summary},
			Compaction: &SpanCompaction{Summary: summary},
		},
	}}, usage, nil
}

func compactInputSummary(input responses.Input) string {
	if input.Text != nil {
		return compactTextSummary(*input.Text)
	}

	if len(input.Items) == 0 {
		return ""
	}

	items := input.Items

	texts := make([]string, 0, len(items))
	for _, item := range items {
		itemType := item.Type
		switch itemType {
		case "message":
			for _, part := range item.GetContentItems() {
				if part.Type == "input_text" || part.Type == "output_text" || part.Type == "text" {
					if part.Text != "" {
						texts = append(texts, part.Text)
					}
				}
			}
		case "function_call":
			if item.Name != "" {
				texts = append(texts, "Function call: "+item.Name)
			}
		case "function_call_output", "custom_tool_call_output":
			if item.Output != nil && item.Output.Text != nil && *item.Output.Text != "" {
				texts = append(texts, *item.Output.Text)
			}
		}
	}

	return compactJoinSummary(texts, len(items))
}

func compactOutputSummary(items []responses.Item) string {
	if len(items) == 0 {
		return ""
	}

	texts := make([]string, 0, len(items))
	for _, item := range items {
		itemType := item.Type
		switch itemType {
		case "message":
			for _, part := range item.GetContentItems() {
				if (part.Type == "output_text" || part.Type == "text") && part.Text != "" {
					texts = append(texts, part.Text)
				}
			}
		case "output_text", "summary_text":
			if item.Text != nil && *item.Text != "" {
				texts = append(texts, *item.Text)
			}
		}
	}

	return compactJoinSummary(texts, len(items))
}

func compactJoinSummary(texts []string, itemCount int) string {
	trimmed := lo.FilterMap(texts, func(text string, _ int) (string, bool) {
		summary := compactTextSummary(text)
		return summary, summary != ""
	})

	if len(trimmed) == 0 {
		if itemCount > 0 {
			return fmt.Sprintf("%d compact items", itemCount)
		}

		return ""
	}

	if len(trimmed) == 1 {
		return trimmed[0]
	}

	return fmt.Sprintf("%s (+%d more)", trimmed[0], len(trimmed)-1)
}

func compactTextSummary(text string) string {
	text = strings.TrimSpace(text)
	if text == "" {
		return ""
	}

	text = strings.Join(strings.Fields(text), " ")

	runes := []rune(text)
	if len(runes) <= 120 {
		return text
	}

	return string(runes[:117]) + "..."
}

func extractSpansFromMessages(messages []llm.Message, idPrefix string) []Span {
	var spans []Span

	for i, msg := range messages {
		msgSpans := extractSpansFromMessage(&msg, fmt.Sprintf("%s-%d", idPrefix, i))
		spans = append(spans, msgSpans...)
	}

	return spans
}

// extractSpansFromMessage converts a single message to spans.
func extractSpansFromMessage(msg *llm.Message, idPrefix string) []Span {
	var spans []Span

	now := time.Now()

	// Handle reasoning content
	if msg.ReasoningContent != nil && *msg.ReasoningContent != "" {
		spans = append(spans, Span{
			ID:        fmt.Sprintf("%s-reasoning-%d", idPrefix, len(spans)),
			Type:      "thinking",
			StartTime: now,
			EndTime:   now,
			Value: &SpanValue{
				Thinking: &SpanThinking{
					Thinking: *msg.ReasoningContent,
				},
			},
		})
	}

	if msg.Audio != nil {
		spans = append(spans, Span{
			ID:        fmt.Sprintf("%s-audio-%d", idPrefix, len(spans)),
			Type:      "audio",
			StartTime: now,
			EndTime:   now,
			Value: &SpanValue{
				Audio: &SpanAudio{
					ID:         msg.Audio.ID,
					Data:       msg.Audio.Data,
					Transcript: msg.Audio.Transcript,
				},
			},
		})
	}

	// Handle text content
	if msg.Content.Content != nil && *msg.Content.Content != "" {
		switch msg.Role {
		case "system":
			spans = append(spans, Span{
				ID:        fmt.Sprintf("%s-system_instruction-%d", idPrefix, len(spans)),
				Type:      "system_instruction",
				StartTime: now,
				EndTime:   now,
				Value: &SpanValue{
					SystemInstruction: &SpanSystemInstruction{
						Instruction: *msg.Content.Content,
					},
				},
			})
		case "user":
			spans = append(spans, Span{
				ID:        fmt.Sprintf("%s-text-%d", idPrefix, len(spans)),
				Type:      "user_query",
				StartTime: now,
				EndTime:   now,
				Value: &SpanValue{
					UserQuery: &SpanUserQuery{
						Text: *msg.Content.Content,
					},
				},
			})
		case "tool":
			spans = append(spans, Span{
				ID:        fmt.Sprintf("%s-text-%d", idPrefix, len(spans)),
				Type:      "tool_result",
				StartTime: now,
				EndTime:   now,
				Value: &SpanValue{
					ToolResult: &SpanToolResult{
						ToolCallID: lo.FromPtr(msg.ToolCallID),
						Text:       msg.Content.Content,
					},
				},
			})
		default:
			spans = append(spans, Span{
				ID:        fmt.Sprintf("%s-text-%d", idPrefix, len(spans)),
				Type:      "text",
				StartTime: now,
				EndTime:   now,
				Value: &SpanValue{
					Text: &SpanText{
						Text: *msg.Content.Content,
					},
				},
			})
		}
	}

	// Handle multiple content parts
	for _, part := range msg.Content.MultipleContent {
		switch part.Type {
		case "text":
			if part.Text == nil {
				continue
			}

			switch msg.Role {
			case "system":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-system_instruction-%d", idPrefix, len(spans)),
					Type:      "system_instruction",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						SystemInstruction: &SpanSystemInstruction{
							Instruction: *part.Text,
						},
					},
				})
			case "user":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-text-%d", idPrefix, len(spans)),
					Type:      "user_query",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						UserQuery: &SpanUserQuery{
							Text: *part.Text,
						},
					},
				})
			case "tool":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-tool_result-%d", idPrefix, len(spans)),
					Type:      "tool_result",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						ToolResult: &SpanToolResult{
							ToolCallID: lo.FromPtr(msg.ToolCallID),
							Text:       part.Text,
						},
					},
				})
			default:
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-text-%d", idPrefix, len(spans)),
					Type:      "text",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						Text: &SpanText{
							Text: *part.Text,
						},
					},
				})
			}
		case "compaction_summary":
			summary := ""
			if part.Compact != nil {
				summary = compactTextSummary(part.Compact.EncryptedContent)
				if summary == "" {
					summary = compactTextSummary(part.Compact.ID)
				}
			}

			if summary == "" {
				continue
			}

			spans = append(spans, Span{
				ID:        fmt.Sprintf("%s-compaction_summary-%d", idPrefix, len(spans)),
				Type:      "compaction_summary",
				StartTime: now,
				EndTime:   now,
				Value: &SpanValue{
					Text:       &SpanText{Text: summary},
					Compaction: &SpanCompaction{Summary: summary},
				},
			})
		case "compaction":
			if part.Compact == nil {
				continue
			}

			summary := compactTextSummary(part.Compact.EncryptedContent)
			if summary == "" {
				summary = compactTextSummary(part.Compact.ID)
			}

			if summary == "" {
				summary = "Compaction item"
			}

			spans = append(spans, Span{
				ID:        fmt.Sprintf("%s-compaction-%d", idPrefix, len(spans)),
				Type:      "compaction",
				StartTime: now,
				EndTime:   now,
				Value: &SpanValue{
					Text:       &SpanText{Text: summary},
					Compaction: &SpanCompaction{Summary: summary},
				},
			})
		case "image_url":
			if part.ImageURL == nil {
				continue
			}

			switch msg.Role {
			case "user":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-image_url-%d", idPrefix, len(spans)),
					Type:      "user_image_url",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						UserImageURL: &SpanUserImageURL{
							URL: part.ImageURL.URL,
						},
					},
				})
			case "tool":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-image_url-%d", idPrefix, len(spans)),
					Type:      "tool_result",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						ToolResult: &SpanToolResult{
							// Image URL in tool result - store as output
							Text: &part.ImageURL.URL,
						},
					},
				})
			default:
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-image_url-%d", idPrefix, len(spans)),
					Type:      "image_url",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						ImageURL: &SpanImageURL{
							URL: part.ImageURL.URL,
						},
					},
				})
			}

		case "video_url":
			if part.VideoURL == nil {
				continue
			}

			switch msg.Role {
			case "user":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-video_url-%d", idPrefix, len(spans)),
					Type:      "user_video_url",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						UserVideoURL: &SpanUserVideoURL{
							URL: part.VideoURL.URL,
						},
					},
				})
			case "tool":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-video_url-%d", idPrefix, len(spans)),
					Type:      "tool_result",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						ToolResult: &SpanToolResult{
							Text: &part.VideoURL.URL,
						},
					},
				})
			default:
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-video_url-%d", idPrefix, len(spans)),
					Type:      "video_url",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						VideoURL: &SpanVideoURL{
							URL: part.VideoURL.URL,
						},
					},
				})
			}

		case "input_audio":
			if part.InputAudio == nil {
				continue
			}

			switch msg.Role {
			case "user":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-input_audio-%d", idPrefix, len(spans)),
					Type:      "user_input_audio",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						UserInputAudio: &SpanUserInputAudio{
							Format: part.InputAudio.Format,
							Data:   part.InputAudio.Data,
						},
					},
				})
			case "tool":
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-input_audio-%d", idPrefix, len(spans)),
					Type:      "tool_result",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						ToolResult: &SpanToolResult{
							Text: new(fmt.Sprintf("[audio input: %s]", part.InputAudio.Format)),
						},
					},
				})
			default:
				spans = append(spans, Span{
					ID:        fmt.Sprintf("%s-input_audio-%d", idPrefix, len(spans)),
					Type:      "audio",
					StartTime: now,
					EndTime:   now,
					Value: &SpanValue{
						Audio: &SpanAudio{
							Format: part.InputAudio.Format,
							Data:   part.InputAudio.Data,
						},
					},
				})
			}

		default:
			// ignore for now.
		}
	}

	// Handle tool calls
	for _, toolCall := range msg.ToolCalls {
		toolID := toolCall.ID
		toolType := toolCall.Type
		toolName := toolCall.Function.Name
		toolArgs := toolCall.Function.Arguments

		if toolCall.ResponseCustomToolCall != nil {
			toolID = toolCall.ResponseCustomToolCall.CallID
			toolName = toolCall.ResponseCustomToolCall.Name
			toolArgs = toolCall.ResponseCustomToolCall.Input
		}

		args := toolArgs
		toolSpan := Span{
			ID:        fmt.Sprintf("%s-tool-%d", idPrefix, len(spans)),
			Type:      "tool_use",
			StartTime: now,
			EndTime:   now,
			Value: &SpanValue{
				ToolUse: &SpanToolUse{
					ID:        toolID,
					Type:      toolType,
					Name:      toolName,
					Arguments: &args,
				},
			},
		}
		spans = append(spans, toolSpan)
	}

	return spans
}

// getInboundTransformer returns the appropriate inbound transformer based on format.
func getInboundTransformer(format llm.APIFormat) (transformer.Inbound, error) {
	//nolint:exhaustive // Checked
	switch format {
	case llm.APIFormatOpenAIChatCompletion:
		return openai.NewInboundTransformer(), nil
	case llm.APIFormatOpenAIResponse, llm.APIFormatOpenAIResponseWebSocket:
		return responses.NewInboundTransformer(), nil
	case llm.APIFormatAnthropicMessage:
		return anthropic.NewInboundTransformer(), nil
	case llm.APIFormatGeminiContents:
		return gemini.NewInboundTransformer(), nil
	case llm.APIFormatGeminiInteractions:
		return interactions.NewInboundTransformer(), nil
	case llm.APIFormatOpenAIDecisions:
		return decisions.NewInboundTransformer(), nil
	default:
		return nil, fmt.Errorf("unsupported format for inbound transformation: %s", format)
	}
}

func getOutboundTransformer(format llm.APIFormat) (transformer.Outbound, error) {
	//nolint:exhaustive // Checked
	switch format {
	case llm.APIFormatOpenAIChatCompletion,
		llm.APIFormatOpenAIImageGeneration,
		llm.APIFormatOpenAIImageEdit,
		llm.APIFormatOpenAIImageVariation:
		config := &openai.Config{
			PlatformType:   openai.PlatformOpenAI,
			BaseURL:        "https://api.openai.com/v1",
			APIKeyProvider: auth.NewStaticKeyProvider("dummy"),
		}

		return openai.NewOutboundTransformerWithConfig(config)
	case llm.APIFormatOpenAIResponse, llm.APIFormatOpenAIResponseWebSocket:
		return responses.NewOutboundTransformer("https://api.openai.com/v1", "dummy")
	case llm.APIFormatAnthropicMessage:
		config := &anthropic.Config{
			Type:           anthropic.PlatformDirect,
			BaseURL:        "https://api.anthropic.com",
			APIKeyProvider: auth.NewStaticKeyProvider("dummy"),
		}

		return anthropic.NewOutboundTransformerWithConfig(config)
	case llm.APIFormatGeminiContents:
		config := gemini.Config{
			BaseURL:        "https://generativelanguage.googleapis.com",
			APIKeyProvider: auth.NewStaticKeyProvider("dummy"),
		}

		return gemini.NewOutboundTransformerWithConfig(config)
	case llm.APIFormatGeminiInteractions:
		return interactions.NewOutboundTransformerWithConfig(interactions.Config{
			BaseURL: "https://generativelanguage.googleapis.com", APIKeyProvider: auth.NewStaticKeyProvider("dummy"),
		})
	case llm.APIFormatGeminiDecisions:
		return gemini.NewDecisionsOutbound("", "", auth.NewStaticKeyProvider("dummy")), nil
	case llm.APIFormatOpenAIDecisions:
		return decisions.NewOutboundTransformer("https://api.openai.com/v1", "dummy")
	default:
		return nil, fmt.Errorf("unsupported format for outbound transformation: %s", format)
	}
}

// extractMetadataFromResponse extracts metadata from the unified response.
func extractMetadataFromResponse(resp *llm.Response) *RequestMetadata {
	if resp == nil {
		return nil
	}

	return extractMetadataFromUsage(resp.Usage)
}

func extractMetadataFromUsage(usage *llm.Usage) *RequestMetadata {
	if usage == nil {
		return nil
	}

	metadata := &RequestMetadata{
		TotalTokens: &usage.TotalTokens,
	}

	if usage.PromptTokens > 0 {
		metadata.InputTokens = &usage.PromptTokens
	}

	if usage.CompletionTokens > 0 {
		metadata.OutputTokens = &usage.CompletionTokens
	}

	if usage.PromptTokensDetails != nil && usage.PromptTokensDetails.CachedTokens > 0 {
		metadata.CachedTokens = &usage.PromptTokensDetails.CachedTokens
	}

	return metadata
}

// segmentBuildInfo holds intermediate data for building the segment tree.
type segmentBuildInfo struct {
	segment             *Segment
	originSpans         []Span              // original request + response spans (for dedup and prefix target)
	originRequestSpans  []Span              // original request spans only (for prefix matching source)
	producedToolCallIDs map[string]struct{} // tool_call IDs produced in response (tool_use spans)
	consumedToolCallIDs map[string]struct{} // tool_call IDs consumed in request (tool_result spans)
}

// extractProducedToolCallIDs extracts tool_call IDs from tool_use spans in response.
func extractProducedToolCallIDs(responseSpans []Span) map[string]struct{} {
	ids := make(map[string]struct{})

	for _, span := range responseSpans {
		if span.Type == "tool_use" && span.Value != nil && span.Value.ToolUse != nil && span.Value.ToolUse.ID != "" {
			ids[span.Value.ToolUse.ID] = struct{}{}
		}
	}

	return ids
}

// extractConsumedToolCallIDs extracts tool_call IDs from tool_result spans in request.
func extractConsumedToolCallIDs(requestSpans []Span) map[string]struct{} {
	ids := make(map[string]struct{})

	for _, span := range requestSpans {
		if span.Type == "tool_result" && span.Value != nil && span.Value.ToolResult != nil && span.Value.ToolResult.ToolCallID != "" {
			ids[span.Value.ToolResult.ToolCallID] = struct{}{}
		}
	}

	return ids
}

// findSegmentParent determines the parent for a segment using a 3-tier strategy:
//  1. Tool call ID matching: find the latest segment whose response produced tool_call_ids consumed by this segment.
//  2. Span prefix matching: find the segment with the longest common request span prefix.
//  3. Fallback: use the chronologically nearest previous segment.
func findSegmentParent(current *segmentBuildInfo, predecessors []*segmentBuildInfo, toolCallIndex map[string]*segmentBuildInfo) *segmentBuildInfo {
	// Strategy 1: Tool call ID matching
	if len(current.consumedToolCallIDs) > 0 {
		var latestProducer *segmentBuildInfo

		for id := range current.consumedToolCallIDs {
			if producer, ok := toolCallIndex[id]; ok {
				if latestProducer == nil || producer.segment.StartTime.After(latestProducer.segment.StartTime) {
					latestProducer = producer
				}
			}
		}

		if latestProducer != nil {
			return latestProducer
		}
	}

	// Strategy 2: Span prefix matching — find the segment with the longest common prefix
	var bestMatch *segmentBuildInfo

	bestMatchLen := 0

	for _, pred := range predecessors {
		matchLen := countCommonSpanPrefix(current.originRequestSpans, pred.originSpans)
		if matchLen > bestMatchLen {
			bestMatchLen = matchLen
			bestMatch = pred
		}
	}

	if bestMatch != nil {
		return bestMatch
	}

	// Strategy 3: Fallback to the chronologically nearest previous segment
	return predecessors[len(predecessors)-1]
}

// countCommonSpanPrefix counts the number of matching spans from the start of two span slices.
func countCommonSpanPrefix(current, predecessor []Span) int {
	maxLen := min(len(current), len(predecessor))
	count := 0

	for i := range maxLen {
		if spanToKey(current[i]) != spanToKey(predecessor[i]) {
			break
		}

		count++
	}

	return count
}

// deduplicateSpansWithParent removes spans from current that already exist in parent.
// This is needed because subsequent requests in a trace carry previous context messages as prefix.
func deduplicateSpansWithParent(current, parent []Span) []Span {
	if len(current) == 0 {
		return current
	}

	if len(parent) == 0 {
		return current
	}

	capacity := max(len(current)-len(parent), 0)

	result := make([]Span, 0, capacity)

	for i, span := range current {
		if i >= len(parent) {
			result = append(result, span)
			continue
		}

		currentKey := spanToKey(span)

		parentKey := spanToKey(parent[i])
		if currentKey == parentKey {
			continue
		}

		result = append(result, span)
	}

	return result
}

// normalizeJSON re-parses and re-serializes JSON to produce a canonical form,
// eliminating whitespace differences between compact and pretty-printed JSON.
func normalizeJSON(s string) string {
	var v any
	if err := json.Unmarshal([]byte(s), &v); err != nil {
		return s
	}

	b, err := json.Marshal(v)
	if err != nil {
		return s
	}

	return string(b)
}

// spanToKey generates a unique key for a span based on its content.
func spanToKey(span Span) string {
	if span.Value == nil {
		return fmt.Sprintf("%s:", span.Type)
	}

	switch span.Type {
	case "system_instruction":
		if span.Value.SystemInstruction != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.SystemInstruction.Instruction)
		}
	case "user_query":
		if span.Value.UserQuery != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.UserQuery.Text)
		}
	case "user_image_url":
		if span.Value.UserImageURL != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.UserImageURL.URL)
		}
	case "user_video_url":
		if span.Value.UserVideoURL != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.UserVideoURL.URL)
		}
	case "user_input_audio":
		if span.Value.UserInputAudio != nil {
			return fmt.Sprintf("%s:%s:%s", span.Type, span.Value.UserInputAudio.Format, span.Value.UserInputAudio.Data)
		}
	case "text":
		if span.Value.Text != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.Text.Text)
		}
	case "thinking":
		if span.Value.Thinking != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.Thinking.Thinking)
		}
	case "image_url":
		if span.Value.ImageURL != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.ImageURL.URL)
		}
	case "video_url":
		if span.Value.VideoURL != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.VideoURL.URL)
		}
	case "audio":
		if span.Value.Audio != nil {
			return fmt.Sprintf("%s:%s:%s:%s", span.Type, span.Value.Audio.ID, span.Value.Audio.Format, span.Value.Audio.Transcript)
		}
	case "compaction", "compaction_summary":
		if span.Value.Compaction != nil {
			return fmt.Sprintf("%s:%s", span.Type, span.Value.Compaction.Summary)
		}
	case "tool_use":
		if span.Value.ToolUse != nil {
			args := ""
			if span.Value.ToolUse.Arguments != nil {
				args = normalizeJSON(*span.Value.ToolUse.Arguments)
			}

			return fmt.Sprintf("%s:%s:%s:%s", span.Type, span.Value.ToolUse.ID, span.Value.ToolUse.Name, args)
		}
	case "tool_result":
		if span.Value.ToolResult != nil {
			output := ""
			if span.Value.ToolResult.Text != nil {
				output = *span.Value.ToolResult.Text
			}

			return fmt.Sprintf("%s:%s:%v:%s", span.Type, span.Value.ToolResult.ToolCallID, span.Value.ToolResult.IsError, output)
		}
	}

	return fmt.Sprintf("%s:", span.Type)
}
