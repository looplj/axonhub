package openai

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func newVideoOutbound(t *testing.T) *OutboundTransformer {
	t.Helper()

	out, err := NewOutboundTransformerWithConfig(&Config{
		PlatformType:   PlatformOpenAI,
		BaseURL:        "https://apihub.agnes-ai.com",
		APIKeyProvider: auth.NewStaticKeyProvider("sk-test"),
	})
	require.NoError(t, err)

	return out.(*OutboundTransformer)
}

func TestOutbound_ParseGetVideoTaskResponse_AgnesSecondsString(t *testing.T) {
	out := newVideoOutbound(t)

	body := []byte(`{
		"id": "video_xxx",
		"object": "video",
		"model": "agnes-video-v2.0",
		"status": "completed",
		"progress": 100,
		"seconds": "3.4",
		"size": "1088x832",
		"created_at": 1781604979,
		"completed_at": 1781605076,
		"video_url": "https://platform-outputs.agnes-ai.space/videos/agnes-video-v2.0/2026/06/16/video_xxx.mp4"
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := out.ParseGetVideoTaskResponse(context.Background(), httpResp)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, resp.Video)

	assert.Equal(t, "video_xxx", resp.Video.ID)
	assert.Equal(t, "succeeded", resp.Video.Status)
	require.NotNil(t, resp.Video.Duration)
	assert.Equal(t, "3.4", *resp.Video.Duration)
	assert.Equal(t, "https://platform-outputs.agnes-ai.space/videos/agnes-video-v2.0/2026/06/16/video_xxx.mp4", resp.Video.VideoURL)
}

func TestOutbound_ParseGetVideoTaskResponse_SecondsStringInteger(t *testing.T) {
	out := newVideoOutbound(t)

	body := []byte(`{
		"id": "video_yyy",
		"object": "video",
		"status": "queued",
		"progress": 0,
		"seconds": "8",
		"size": "1280x720",
		"created_at": 1781607020,
		"video_url": "https://example.com/video.mp4"
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := out.ParseGetVideoTaskResponse(context.Background(), httpResp)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, resp.Video)

	assert.Equal(t, "video_yyy", resp.Video.ID)
	assert.Equal(t, "queued", resp.Video.Status)
	require.NotNil(t, resp.Video.Duration)
	assert.Equal(t, "8", *resp.Video.Duration)
	assert.Equal(t, "https://example.com/video.mp4", resp.Video.VideoURL)
}

func TestOutbound_BuildGetVideoTaskRequest(t *testing.T) {
	out := newVideoOutbound(t)

	req, err := out.BuildGetVideoTaskRequest(context.Background(), "task_123")
	require.NoError(t, err)
	assert.Equal(t, http.MethodGet, req.Method)
	assert.Equal(t, "https://apihub.agnes-ai.com/v1/videos/task_123", req.URL)
	assert.Equal(t, string(llm.RequestTypeVideo), req.RequestType)
	assert.Equal(t, string(llm.APIFormatOpenAIVideo), req.APIFormat)
}

func TestOutbound_BuildVideoGenerationRequest_MultipartPassthrough(t *testing.T) {
	inbound := NewVideoInboundTransformer()
	out := newVideoOutbound(t)

	inBuf := &bytes.Buffer{}
	writer := multipart.NewWriter(inBuf)
	require.NoError(t, writer.WriteField("model", "public-video-alias"))
	require.NoError(t, writer.WriteField("prompt", "cinematic drone shot"))
	require.NoError(t, writer.WriteField("seconds", "4"))
	require.NoError(t, writer.WriteField("size", "832x480"))
	require.NoError(t, writer.WriteField("negative_prompt", "blurry"))
	require.NoError(t, writer.WriteField("extra_params", `{"task":"fl2va","frame_indices":[0,-1]}`))
	addFilePartVideo(t, writer, "input_references", "first.png", "image/png", []byte("first-bytes"))
	addFilePartVideo(t, writer, "input_references", "last.png", "image/jpeg", []byte("last-bytes"))
	require.NoError(t, writer.Close())

	llmReq, err := inbound.TransformRequest(t.Context(), &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "http://localhost/v1/videos",
		Headers: http.Header{"Content-Type": []string{writer.FormDataContentType()}},
		Body:    inBuf.Bytes(),
	})
	require.NoError(t, err)

	// Simulate channel model mapping before outbound transform.
	llmReq.Model = "upstream-video-model"

	outReq, err := out.buildVideoGenerationAPIRequest(t.Context(), llmReq)
	require.NoError(t, err)

	mediaType, params, err := mime.ParseMediaType(outReq.Headers.Get("Content-Type"))
	require.NoError(t, err)
	assert.Equal(t, "multipart/form-data", mediaType)
	assert.Equal(t, outReq.Headers.Get("Content-Type"), outReq.ContentType)
	assert.True(t, json.Valid(outReq.JSONBody))

	reader := multipart.NewReader(bytes.NewReader(outReq.Body), params["boundary"])
	gotFields := map[string]string{}
	type gotFile struct {
		field, filename, contentType string
		data                         []byte
	}
	var gotFiles []gotFile

	for {
		part, nextErr := reader.NextPart()
		if errors.Is(nextErr, io.EOF) {
			break
		}
		require.NoError(t, nextErr)
		data, readErr := io.ReadAll(part)
		require.NoError(t, readErr)
		_ = part.Close()

		if part.FileName() == "" {
			gotFields[part.FormName()] = string(data)
		} else {
			gotFiles = append(gotFiles, gotFile{
				field:       part.FormName(),
				filename:    part.FileName(),
				contentType: part.Header.Get("Content-Type"),
				data:        data,
			})
		}
	}

	assert.Equal(t, "upstream-video-model", gotFields["model"])
	assert.Equal(t, "cinematic drone shot", gotFields["prompt"])
	assert.Equal(t, "4", gotFields["seconds"])
	assert.Equal(t, "832x480", gotFields["size"])
	assert.Equal(t, "blurry", gotFields["negative_prompt"])
	assert.Equal(t, `{"task":"fl2va","frame_indices":[0,-1]}`, gotFields["extra_params"])

	require.Len(t, gotFiles, 2)
	assert.Equal(t, gotFile{field: "input_references", filename: "first.png", contentType: "image/png", data: []byte("first-bytes")}, gotFiles[0])
	assert.Equal(t, gotFile{field: "input_references", filename: "last.png", contentType: "image/jpeg", data: []byte("last-bytes")}, gotFiles[1])
}

func TestOutbound_BuildVideoGenerationRequest_JSONForwardsExtraBody(t *testing.T) {
	inbound := NewVideoInboundTransformer()
	out := newVideoOutbound(t)

	llmReq, err := inbound.TransformRequest(t.Context(), &httpclient.Request{
		Method:  http.MethodPost,
		URL:     "http://localhost/v1/videos",
		Headers: http.Header{"Content-Type": []string{"application/json"}},
		Body:    []byte(`{"model":"public-alias","prompt":"hello","extra_params":{"task":"t2va"},"seed":42}`),
	})
	require.NoError(t, err)

	llmReq.Model = "upstream-model"

	outReq, err := out.buildVideoGenerationAPIRequest(t.Context(), llmReq)
	require.NoError(t, err)
	assert.Equal(t, "application/json", outReq.Headers.Get("Content-Type"))

	var payload map[string]any
	require.NoError(t, json.Unmarshal(outReq.Body, &payload))
	assert.Equal(t, "upstream-model", payload["model"])
	assert.Equal(t, "hello", payload["prompt"])
	assert.Equal(t, float64(42), payload["seed"])
	assert.Equal(t, map[string]any{"task": "t2va"}, payload["extra_params"])
}

func TestOutbound_ParseGetVideoTaskResponse_NumericErrorCode(t *testing.T) {
	out := newVideoOutbound(t)

	resp, err := out.ParseGetVideoTaskResponse(t.Context(), &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       []byte(`{"id":"video_err","status":"failed","error":{"code":500,"message":"backend failure"}}`),
	})
	require.NoError(t, err)
	require.NotNil(t, resp.Video)
	require.NotNil(t, resp.Video.Error)
	assert.Equal(t, "500", resp.Video.Error.Code)
	assert.Equal(t, "backend failure", resp.Video.Error.Message)
}
