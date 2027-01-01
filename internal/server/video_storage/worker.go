package video_storage

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"time"

	"go.uber.org/fx"

	"github.com/looplj/axonhub/internal/authz"
	"github.com/looplj/axonhub/internal/ent"
	"github.com/looplj/axonhub/internal/ent/datastorage"
	"github.com/looplj/axonhub/internal/ent/request"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/pkg/xtime"
	"github.com/looplj/axonhub/internal/server/biz"
	"github.com/looplj/axonhub/internal/server/scheduler"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
)

const maxVideoBytes = 512 * 1024 * 1024

var errVideoTooLarge = errors.New("video exceeds size limit")

type Params struct {
	fx.In

	Ent                *ent.Client
	SystemService      *biz.SystemService
	DataStorageService *biz.DataStorageService
	VideoService       *biz.VideoService
}

type Worker struct {
	ent                *ent.Client
	systemService      *biz.SystemService
	dataStorageService *biz.DataStorageService
	videoService       *biz.VideoService
}

func NewWorker(params Params) *Worker {
	w := &Worker{
		ent:                params.Ent,
		systemService:      params.SystemService,
		dataStorageService: params.DataStorageService,
		videoService:       params.VideoService,
	}

	return w
}

func (w *Worker) RegisterScheduledTasks(ctx context.Context, s *scheduler.Scheduler) error {
	ctx = authz.WithSystemBypass(ctx, "video-storage-register")
	settings, err := w.systemService.VideoStorageSettings(ctx)
	if err != nil {
		return fmt.Errorf("get video storage settings for registration: %w", err)
	}

	intervalMinutes := settings.ScanIntervalMinutes
	if intervalMinutes <= 0 {
		intervalMinutes = 1
	}

	return s.Register(ctx, scheduler.TaskSpec{
		Name:        "video-storage",
		Description: "Scan and save generated video requests to external storage",
		FixRate:     time.Duration(intervalMinutes) * time.Minute,
	}, w.runScanWithSystemContext)
}

// Reschedule cancels and re-creates the video storage scan task. Call after
// the scan interval setting changes.
func (w *Worker) Reschedule(ctx context.Context, s *scheduler.Scheduler) {
	ctx = authz.WithSystemBypass(ctx, "video-storage-reschedule")
	settings, err := w.systemService.VideoStorageSettings(ctx)
	if err != nil {
		log.Error(ctx, "Failed to get video storage settings for reschedule", log.Cause(err))
		return
	}

	intervalMinutes := settings.ScanIntervalMinutes
	if intervalMinutes <= 0 {
		intervalMinutes = 1
	}

	if err := s.Reschedule(ctx, "video-storage", scheduler.TaskSpec{
		Name:        "video-storage",
		Description: "Scan and save generated video requests to external storage",
		FixRate:     time.Duration(intervalMinutes) * time.Minute,
	}); err != nil {
		log.Error(ctx, "Failed to reschedule video storage worker", log.Cause(err))
	}
}

func (w *Worker) runScanWithSystemContext(ctx context.Context) {
	ctx = authz.WithSystemBypass(ctx, "video-storage-scan")
	ctx = ent.NewContext(ctx, w.ent)

	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()

	if err := w.scanAndSave(ctx); err != nil {
		log.Error(ctx, "Video storage worker failed", log.Cause(err))
	}
}

func (w *Worker) scanAndSave(ctx context.Context) error {
	settings, err := w.systemService.VideoStorageSettings(ctx)
	if err != nil {
		return err
	}

	if !settings.Enabled {
		return nil
	}

	if settings.DataStorageID == 0 {
		return fmt.Errorf("video storage enabled but data_storage_id is not set")
	}

	ds, err := w.dataStorageService.GetDataStorageByID(ctx, settings.DataStorageID)
	if err != nil {
		return fmt.Errorf("failed to get data storage: %w", err)
	}

	if ds.Primary || ds.Type == datastorage.TypeDatabase {
		return fmt.Errorf("video storage must be non-database storage")
	}

	limit := settings.ScanLimit
	if limit <= 0 {
		limit = 50
	}

	reqs, err := w.ent.Request.Query().
		Where(
			request.StatusIn(request.StatusProcessing, request.StatusCompleted),
			request.FormatIn(string(llm.APIFormatOpenAIVideo), string(llm.APIFormatSeedanceVideo)),
			request.ContentSaved(false),
		).
		Order(ent.Asc(request.FieldID)).
		Limit(limit).
		All(ctx)
	if err != nil {
		return fmt.Errorf("failed to query video requests: %w", err)
	}

	for _, req := range reqs {
		if err := w.processOne(ctx, ds, req); err != nil {
			log.Warn(ctx, "Failed to save video request", log.Cause(err), log.Int("request_id", req.ID))
			continue
		}
	}

	return nil
}

func (w *Worker) processOne(ctx context.Context, ds *ent.DataStorage, req *ent.Request) error {
	var videoURL string

	if v, err := extractVideoURLFromResponseBody(req.ResponseBody); err == nil && strings.TrimSpace(v) != "" {
		videoURL = v
	}

	if strings.TrimSpace(videoURL) == "" {
		resp, err := w.videoService.GetTask(ctx, req.ID)
		if err != nil {
			return err
		}

		if resp.Video == nil || strings.ToLower(strings.TrimSpace(resp.Video.Status)) != "succeeded" {
			return nil
		}

		videoURL = resp.Video.VideoURL
	}

	if strings.TrimSpace(videoURL) == "" {
		return nil
	}

	downloadCtx, cancel := context.WithTimeout(ctx, 5*time.Minute)
	defer cancel()

	allowedHosts, err := w.videoProviderHosts(ctx, req)
	if err != nil {
		return fmt.Errorf("failed to get video provider host: %w", err)
	}

	resp, filename, err := openVideoStream(downloadCtx, videoURL, allowedHosts...)
	if err != nil {
		return err
	}
	defer resp.Close()

	storageKey := GenerateVideoKey(req.ProjectID, req.ID, filename)

	_, n, err := w.dataStorageService.SaveDataFromReader(ctx, ds, storageKey, resp)
	if err != nil {
		// TypeFs writes atomically: on failure the writer keeps any existing
		// complete file untouched and cleans up its own temp file, so deleting
		// the formal key here would destroy a valid video. Other backends write
		// directly to the target key and still need cleanup of partial data.
		if ds.Type != datastorage.TypeFs {
			if cleanupErr := w.dataStorageService.DeleteData(ctx, ds, storageKey); cleanupErr != nil {
				log.Warn(ctx, "Failed to clean up partial video", log.Cause(cleanupErr), log.String("key", storageKey))
			}
		}

		return fmt.Errorf("failed to save video to storage: %w", err)
	}

	now := xtime.UTCNow()
	_, err = w.ent.Request.UpdateOneID(req.ID).
		SetContentSaved(true).
		SetContentStorageID(ds.ID).
		SetContentStorageKey(storageKey).
		SetContentSavedAt(now).
		Save(ctx)
	if err != nil {
		return fmt.Errorf("failed to update request video saved status: %w", err)
	}

	log.Info(ctx, "Saved video to storage",
		log.Int("request_id", req.ID),
		log.Int("data_storage_id", ds.ID),
		log.String("key", storageKey),
		log.Int64("size", n),
	)

	return nil
}

func (w *Worker) videoProviderHosts(ctx context.Context, req *ent.Request) ([]string, error) {
	if req.ChannelID == 0 {
		return nil, nil
	}

	ch, err := w.ent.Channel.Get(ctx, req.ChannelID)
	if ent.IsNotFound(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}

	return channelProviderHosts(ch), nil
}

func channelProviderHosts(ch *ent.Channel) []string {
	if ch == nil {
		return nil
	}

	hosts := make([]string, 0, len(ch.Endpoints)+1)
	seen := make(map[string]struct{}, cap(hosts))
	add := func(rawURL string) {
		rawURL = strings.TrimSpace(rawURL)
		if rawURL == "" {
			return
		}
		if _, ok := seen[rawURL]; ok {
			return
		}

		seen[rawURL] = struct{}{}
		hosts = append(hosts, rawURL)
	}

	add(ch.BaseURL)
	for _, endpoint := range ch.Endpoints {
		add(endpoint.BaseURL)
	}

	return hosts
}

func GenerateVideoKey(projectID, requestID int, filename string) string {
	name := strings.TrimSpace(filename)
	if name == "" {
		name = "video.mp4"
	}
	name = filepath.Base(name)
	return fmt.Sprintf("/%d/requests/%d/video/%s", projectID, requestID, name)
}

func extractVideoURLFromResponseBody(raw []byte) (string, error) {
	if len(raw) == 0 {
		return "", nil
	}

	var v llm.VideoResponse
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", err
	}

	return v.VideoURL, nil
}

func openVideoStream(ctx context.Context, videoURL string, allowedHosts ...string) (io.ReadCloser, string, error) {
	if _, err := httpclient.ValidatePublicURL(ctx, videoURL, allowedHosts...); err != nil {
		return nil, "", fmt.Errorf("unsafe video URL: %w", err)
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, videoURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("failed to create request: %w", err)
	}

	client := httpclient.NewSSRFSafeClient(allowedHosts...)
	resp, err := client.Do(req)
	if err != nil {
		client.CloseIdleConnections()
		return nil, "", fmt.Errorf("failed to download video: %w", err)
	}

	if resp.StatusCode != http.StatusOK {
		_ = resp.Body.Close()
		client.CloseIdleConnections()
		return nil, "", fmt.Errorf("failed to download video: HTTP %d", resp.StatusCode)
	}

	if resp.ContentLength > maxVideoBytes {
		_ = resp.Body.Close()
		client.CloseIdleConnections()
		return nil, "", fmt.Errorf("video exceeds %d bytes", maxVideoBytes)
	}

	filename := filenameFromResponse(resp, videoURL)
	body := &closeIdleReadCloser{ReadCloser: resp.Body, client: client}

	return &maxBytesReadCloser{ReadCloser: body, remaining: maxVideoBytes}, filename, nil
}

type closeIdleReadCloser struct {
	io.ReadCloser

	client *http.Client
}

func (r *closeIdleReadCloser) Close() error {
	err := r.ReadCloser.Close()
	r.client.CloseIdleConnections()

	return err
}

type maxBytesReadCloser struct {
	io.ReadCloser

	remaining int
}

func (r *maxBytesReadCloser) Read(p []byte) (int, error) {
	if len(p) == 0 {
		return 0, nil
	}

	if r.remaining > 0 {
		if len(p) > r.remaining {
			p = p[:r.remaining]
		}

		n, err := r.ReadCloser.Read(p)
		r.remaining -= n

		return n, err
	}

	var probe [1]byte
	for {
		n, err := r.ReadCloser.Read(probe[:])
		if n > 0 {
			return 0, errVideoTooLarge
		}
		if err != nil {
			return 0, err
		}
	}
}

func filenameFromResponse(resp *http.Response, fallbackURL string) string {
	if resp != nil {
		if cd := resp.Header.Get("Content-Disposition"); cd != "" {
			if _, after, ok := strings.Cut(cd, "filename="); ok {
				after = strings.TrimSpace(after)
				after = strings.Trim(after, "\"")
				if after != "" {
					return after
				}
			}
		}
	}

	u := fallbackURL
	if idx := strings.Index(u, "?"); idx >= 0 {
		u = u[:idx]
	}
	base := filepath.Base(u)
	if base == "." || base == "/" || base == "" {
		return fmt.Sprintf("video-%d.mp4", time.Now().Unix())
	}
	return base
}
