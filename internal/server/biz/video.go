package biz

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/channel"
	"github.com/looplj/axonhub/internal/ent/organizationreservation"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/ent/requestexecution"
	"github.com/looplj/axonhub/internal/pkg/xcontext"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/transformer"
	zenmuxtransformer "github.com/looplj/axonhub/llm/transformer/zenmux"
)

type VideoService struct {
	ChannelService *ChannelService
	RequestService *RequestService
}

// Interactions shares one inbound format across chat, images and video. Persist
// the task kind independently of request body retention. The wire ID stays the
// provider ID across creation, polling and deletion.
const interactionVideoPrefix = "video:"

func VideoTaskExternalID(format, providerID string) string {
	if format == llm.APIFormatGeminiInteractions.String() {
		return interactionVideoPrefix + providerID
	}
	return providerID
}

func videoProviderID(task *ent.Request) string {
	if task.Format == llm.APIFormatGeminiInteractions.String() {
		return strings.TrimPrefix(task.ExternalID, interactionVideoPrefix)
	}
	return task.ExternalID
}

func NewVideoService(channelService *ChannelService, requestService *RequestService) *VideoService {
	return &VideoService{
		ChannelService: channelService,
		RequestService: requestService,
	}
}

func (s *VideoService) GetTask(ctx context.Context, requestID int) (*llm.Response, error) {
	task, ch, outbound, err := s.loadTask(ctx, requestID)
	if err != nil {
		return nil, err
	}

	httpReq, err := outbound.BuildGetVideoTaskRequest(ctx, videoProviderID(task))
	if err != nil {
		return nil, err
	}

	httpResp, err := ch.HTTPClient.Do(ctx, httpReq)
	if err != nil {
		return nil, err
	}

	video, err := outbound.ParseGetVideoTaskResponse(ctx, httpResp)
	if err != nil {
		return nil, err
	}

	// Persist snapshot to request table for task tracking.
	status := mapVideoStatusToRequestStatus(video.Video.Status)

	// Always store the latest response snapshot.
	if err := s.RequestService.UpdateRequestStatusExternalIDAndResponseBody(ctx, task, status, task.ExternalID, video.Video, nil, httpResp.Headers); err != nil {
		// non-fatal: return data anyway
	}

	return video, nil
}

func findVideoTask(ctx context.Context, externalID string) (*ent.Request, error) {
	client := ent.FromContext(ctx)
	if client == nil {
		return nil, fmt.Errorf("%w: ent client not found in context", ErrInternal)
	}
	projectID, err := videoTaskProjectID(ctx)
	if err != nil {
		return nil, err
	}

	return client.Request.Query().
		Where(request.ProjectID(projectID), request.Or(
			request.And(request.FormatNEQ(llm.APIFormatGeminiInteractions.String()), request.ExternalID(externalID)),
			request.And(request.FormatEQ(llm.APIFormatGeminiInteractions.String()), request.ExternalID(interactionVideoPrefix+externalID)),
		)).
		Only(ctx)
}

// GetTaskByExternalID looks up a video task by the provider's task ID.
func (s *VideoService) GetTaskByExternalID(ctx context.Context, externalID string) (*llm.Response, error) {
	task, err := findVideoTask(ctx, externalID)
	if err != nil {
		return nil, err
	}

	return s.GetTask(ctx, task.ID)
}

// ErrVideoContentUnsupported indicates that the video task's channel outbound transformer
// does not implement a dedicated video content download endpoint.
var ErrVideoContentUnsupported = errors.New("video content download is not supported by this channel")

// VideoContentOptions configures a video content download request.
type VideoContentOptions struct {
	Method  string
	Variant string
	Headers http.Header
}

var videoContentPassThroughRequestHeaders = []string{
	"Range",
	"If-Range",
	"If-None-Match",
	"If-Modified-Since",
}

// GetContentByExternalID downloads the generated video content for a video task
// identified by its external (provider) task ID within the caller's project scope.
// Callers are responsible for closing the returned response body.
func (s *VideoService) GetContentByExternalID(ctx context.Context, externalID string, opts VideoContentOptions) (*http.Response, error) {
	task, err := findVideoTask(ctx, externalID)
	if err != nil {
		return nil, err
	}

	return s.GetContent(ctx, task.ID, opts)
}

// GetContent downloads the generated video content for a video task by AxonHub request ID.
// Callers are responsible for closing the returned response body.
func (s *VideoService) GetContent(ctx context.Context, requestID int, opts VideoContentOptions) (*http.Response, error) {
	task, ch, outbound, err := s.loadTask(ctx, requestID)
	if err != nil {
		return nil, err
	}

	contentOutbound, ok := outbound.(transformer.VideoContentOutbound)
	if !ok {
		return nil, ErrVideoContentUnsupported
	}

	httpReq, err := contentOutbound.BuildGetVideoContentRequest(ctx, videoProviderID(task), opts.Variant)
	if err != nil {
		return nil, err
	}

	if opts.Method == http.MethodHead {
		httpReq.Method = http.MethodHead
	}

	if len(opts.Headers) > 0 {
		if httpReq.Headers == nil {
			httpReq.Headers = make(http.Header)
		}

		for _, key := range videoContentPassThroughRequestHeaders {
			if val := opts.Headers.Get(key); val != "" {
				httpReq.Headers.Set(key, val)
			}
		}
	}

	return ch.HTTPClient.DoRaw(ctx, httpReq)
}

// DeleteTaskByExternalID deletes a video task by the provider's task ID (external_id).
func (s *VideoService) DeleteTaskByExternalID(ctx context.Context, externalID string) error {
	task, err := findVideoTask(ctx, externalID)
	if err != nil {
		return err
	}

	return s.DeleteTask(ctx, task.ID)
}

func videoTaskProjectID(ctx context.Context) (int, error) {
	if apiKey, ok := contexts.GetAPIKey(ctx); ok && apiKey != nil {
		return apiKey.ProjectID, nil
	}

	projectID, ok := contexts.GetProjectID(ctx)
	if !ok {
		return 0, fmt.Errorf("%w: project id not found in context", ErrInternal)
	}

	return projectID, nil
}

func (s *VideoService) DeleteTask(ctx context.Context, requestID int) error {
	task, ch, outbound, err := s.loadTask(ctx, requestID)
	if err != nil {
		return err
	}

	httpReq, err := outbound.BuildDeleteVideoTaskRequest(ctx, videoProviderID(task))
	if err != nil {
		if errors.Is(err, zenmuxtransformer.ErrVideoTaskDeleteUnsupported) {
			// A local cancellation cannot stop the provider or prevent later polling.
			if s.RequestService.OrganizationService != nil {
				db := s.RequestService.entFromContext(ctx)
				pending, lookupErr := authz.RunAsHost(ctx, db, "video-reservation-check", func(host context.Context) (bool, error) {
					return db.OrganizationReservation.Query().Where(
						organizationreservation.ReservationIDEQ(fmt.Sprintf("gateway:request:%d", requestID)),
						organizationreservation.StatusEQ(organizationreservation.StatusPending),
					).Exist(host)
				})
				if lookupErr != nil {
					return lookupErr
				}
				if pending {
					return err
				}
			}
			if err := s.RequestService.UpdateRequestStatus(ctx, requestID, request.StatusCanceled); err != nil {
				return fmt.Errorf("failed to cancel video task locally: %w", err)
			}
			return nil
		}

		return err
	}

	_, err = ch.HTTPClient.Do(ctx, httpReq)
	if err != nil {
		return err
	}

	// The provider has already canceled the task. Finish the hold even if the caller disconnects.
	persistCtx, cancel := xcontext.DetachWithTimeout(ctx, 10*time.Second)
	defer cancel()
	return s.RequestService.MarkRequestCanceled(persistCtx, requestID)
}

func (s *VideoService) loadTask(ctx context.Context, requestID int) (*ent.Request, *Channel, transformer.VideoTaskOutbound, error) {
	client := ent.FromContext(ctx)
	if client == nil {
		return nil, nil, nil, fmt.Errorf("%w: ent client not found in context", ErrInternal)
	}

	task, err := client.Request.Get(ctx, requestID)
	if err != nil {
		return nil, nil, nil, err
	}
	if _, ok := llm.CapableAPIFormats(llm.RequestTypeVideo)[task.Format]; !ok ||
		(task.Format == llm.APIFormatGeminiInteractions.String() && !strings.HasPrefix(task.ExternalID, interactionVideoPrefix)) {
		return nil, nil, nil, &ent.NotFoundError{}
	}

	if strings.TrimSpace(task.ExternalID) == "" {
		return nil, nil, nil, fmt.Errorf("%w: missing external_id for task", ErrInternal)
	}

	if task.ChannelID == 0 {
		return nil, nil, nil, fmt.Errorf("%w: missing channel_id for task", ErrInternal)
	}

	ch, err := s.ChannelService.GetChannel(ctx, task.ChannelID)
	if err != nil {
		return nil, nil, nil, err
	}

	videoKey := ""
	executions, err := client.RequestExecution.Query().
		Where(requestexecution.RequestID(requestID)).
		Order(ent.Desc(requestexecution.FieldID)).
		All(ctx)
	if err != nil {
		return nil, nil, nil, fmt.Errorf("failed to query request executions: %w", err)
	}

	for _, execution := range executions {
		if strings.TrimSpace(execution.Format) == "" || strings.TrimSpace(execution.ExternalID) == "" {
			continue
		}

		videoKey = execution.Format
		if videoKey == llm.APIFormatGeminiInteractions.String() {
			if execution.ChannelID != task.ChannelID || execution.ExternalID != videoProviderID(task) {
				return nil, nil, nil, fmt.Errorf("%w: interaction task execution does not match its owner", ErrInternal)
			}
			refs := ch.Credentials.GetAllCredentialRefs()
			ref, err := interactionTaskCredential(refs, execution)
			if err != nil {
				return nil, nil, nil, err
			}
			if len(refs) > 1 {
				ch, err = s.ChannelService.buildChannelWithOutbounds(ch.Channel, ref)
				if err != nil {
					return nil, nil, nil, err
				}
			}
		}
		break
	}

	if videoKey == "" {
		switch ch.Type {
		case channel.TypeDoubao:
			videoKey = llm.APIFormatSeedanceVideo.String()
		default:
			videoKey = llm.APIFormatOpenAIVideo.String()
		}
	} else if _, ok := llm.CapableAPIFormats(llm.RequestTypeVideo)[videoKey]; !ok {
		return nil, nil, nil, fmt.Errorf("%w: persisted execution format %q does not support video task operations", ErrInternal, videoKey)
	}

	var outbound transformer.VideoTaskOutbound

	if ch.Outbounds != nil {
		if out, ok := ch.Outbounds[videoKey]; ok {
			outbound, _ = out.(transformer.VideoTaskOutbound)
		}
	}

	if outbound == nil {
		return nil, nil, nil, fmt.Errorf("%w: channel does not support video task operations", ErrInternal)
	}

	return task, ch, outbound, nil
}

func interactionTaskCredential(refs []string, execution *ent.RequestExecution) (string, error) {
	index := 0
	if execution.ChannelAPIKeyIndex != nil {
		index = *execution.ChannelAPIKeyIndex - 1
	} else if len(refs) != 1 {
		return "", fmt.Errorf("%w: cannot identify original interaction credential", ErrInternal)
	}
	if execution.ChannelAPIKeySuffix == nil || *execution.ChannelAPIKeySuffix == "" {
		return "", fmt.Errorf("%w: original interaction credential no longer available", ErrInternal)
	}
	var selected string
	for i, ref := range refs {
		if !strings.HasSuffix(ref, *execution.ChannelAPIKeySuffix) {
			continue
		}
		if i != index {
			return "", fmt.Errorf("%w: ambiguous interaction credential suffix", ErrInternal)
		}
		selected = ref
	}
	if selected == "" {
		return "", fmt.Errorf("%w: original interaction credential no longer available", ErrInternal)
	}
	return selected, nil
}

func mapVideoStatusToRequestStatus(status string) request.Status {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case "succeeded", "completed":
		return request.StatusCompleted
	case "canceled", "cancelled":
		return request.StatusCanceled
	case "failed":
		return request.StatusFailed
	case "queued", "running":
		return request.StatusProcessing
	default:
		return request.StatusProcessing
	}
}
