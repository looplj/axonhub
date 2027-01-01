package openai

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"mime/multipart"
	"net/http"
	"strings"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/auth"
	"github.com/looplj/axonhub/llm/httpclient"
)

func TestTransformRequest_RoutesToImageGenerationAPI_WhenImageRequestPresent(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	if err != nil {
		t.Fatalf("failed to create transformer: %v", err)
	}

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model:       "gpt-4o-mini",
		RequestType: llm.RequestTypeImage,
		APIFormat:   llm.APIFormatOpenAIImageGeneration,
		Image: &llm.ImageRequest{
			Prompt:       "Generate a beautiful sunset over mountains",
			OutputFormat: "png",
			Size:         "1024x1024",
		},
	}

	hreq, err := ot.TransformRequest(context.Background(), req)
	assert.NoError(t, err)
	assert.Equal(t, "https://api.openai.com/v1/images/generations", hreq.URL)
}

func TestTransformRequest_RoutesToImageGenerationAPI_WhenModelIsImageCapable(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	if err != nil {
		t.Fatalf("failed to create transformer: %v", err)
	}

	ot := tr.(*OutboundTransformer)

	req := &llm.Request{
		Model:       "gpt-image-1",
		RequestType: llm.RequestTypeImage,
		APIFormat:   llm.APIFormatOpenAIImageGeneration,
		Image: &llm.ImageRequest{
			Prompt: "Create an image of a futuristic city",
		},
	}

	hreq, err := ot.TransformRequest(context.Background(), req)
	assert.NoError(t, err)
	assert.Equal(t, "https://api.openai.com/v1/images/generations", hreq.URL)
}

func TestTransformRequest_RoutesToChatCompletions_WhenTextOnly(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	if err != nil {
		t.Fatalf("failed to create transformer: %v", err)
	}

	ot := tr.(*OutboundTransformer)

	req := &llm.Request{
		Model: "gpt-4o-mini",
		Messages: []llm.Message{{
			Role:    "user",
			Content: llm.MessageContent{Content: lo.ToPtr("Hello")},
		}},
	}

	hreq, err := ot.TransformRequest(context.Background(), req)
	assert.NoError(t, err)
	assert.Equal(t, "https://api.openai.com/v1/chat/completions", hreq.URL)
}

// Test Image Generation API (images/generations)

func TestBuildImageGenerateRequest_BasicPrompt(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model: "dall-e-3",
		Image: &llm.ImageRequest{
			Prompt: "A cute baby sea otter",
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)
	require.NotNil(t, httpReq)

	// Verify URL
	assert.Equal(t, "https://api.openai.com/v1/images/generations", httpReq.URL)
	assert.Equal(t, http.MethodPost, httpReq.Method)

	// Verify headers
	assert.Equal(t, "application/json", httpReq.Headers.Get("Content-Type"))

	// Verify body
	var body map[string]any

	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)
	assert.Equal(t, "A cute baby sea otter", body["prompt"])
	assert.Equal(t, "dall-e-3", body["model"])
	assert.NotContains(t, body, "response_format")
}

func TestBuildImageGenerateRequest_WithParameters(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model:      "gpt-image-1",
		Modalities: []string{"image"},
		APIFormat:  llm.APIFormatOpenAIImageGeneration,
		Image: &llm.ImageRequest{
			Prompt:       "A futuristic city",
			User:         "end-user",
			OutputFormat: "png",
			Size:         "1024x1024",
			Quality:      "high",
			Background:   "transparent",
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)

	// Verify body
	var body map[string]any

	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)
	assert.Equal(t, "A futuristic city", body["prompt"])
	assert.Equal(t, "end-user", body["user"])
	assert.Equal(t, "gpt-image-1", body["model"])
	assert.Equal(t, "png", body["output_format"])
	assert.Equal(t, "1024x1024", body["size"])
	assert.Equal(t, "high", body["quality"])
	assert.Equal(t, "transparent", body["background"])
}

func TestBuildImageGenerateRequest_ForwardsProviderControls(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model:     "sensenova-u1.5-lite",
		APIFormat: llm.APIFormatOpenAIImageGeneration,
		Image: &llm.ImageRequest{
			Prompt:       "a pixel fox",
			Watermark:    lo.ToPtr(false),
			PromptExtend: lo.ToPtr(true),
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any

	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)
	assert.Equal(t, false, body["watermark"])
	assert.Equal(t, true, body["prompt_extend"])
}

func TestBuildImageGenerateRequest_OmitsProviderControlsWhenUnset(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model:     "gpt-image-1",
		APIFormat: llm.APIFormatOpenAIImageGeneration,
		Image: &llm.ImageRequest{
			Prompt: "a pixel fox",
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any

	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)
	assert.NotContains(t, body, "user")
	assert.NotContains(t, body, "watermark")
	assert.NotContains(t, body, "prompt_extend")
}

func TestBuildImageGenerateRequest_WithSingleImage(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)

	// 1x1 red pixel PNG
	imageData, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	req := &llm.Request{
		Model: "gpt-image-1",
		Image: &llm.ImageRequest{
			Prompt: "Make this image brighter",
			Images: [][]byte{imageData},
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any
	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)

	assert.Equal(t, "Make this image brighter", body["prompt"])
	assert.Equal(t, "gpt-image-1", body["model"])

	// image should be a single data URL string
	imageField, ok := body["image"].(string)
	require.True(t, ok, "image field should be a string for single image")
	assert.Contains(t, imageField, "data:image/png;base64,")
}

func TestBuildImageGenerateRequest_WithMultipleImages(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)

	imageData1, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	imageData2 := []byte{0x89, 0x50, 0x4E, 0x47, 0x0D, 0x0A, 0x1A, 0x0A}

	req := &llm.Request{
		Model: "gpt-image-1",
		Image: &llm.ImageRequest{
			Prompt: "Combine these images",
			Images: [][]byte{imageData1, imageData2},
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any
	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)

	// image should be an array for multiple images
	imageField, ok := body["image"].([]any)
	require.True(t, ok, "image field should be an array for multiple images")
	assert.Len(t, imageField, 2)

	for _, img := range imageField {
		str, ok := img.(string)
		require.True(t, ok)
		assert.Contains(t, str, "data:image/")
	}
}

func TestBuildImageGenerateRequest_WithoutImage(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)

	req := &llm.Request{
		Model: "dall-e-3",
		Image: &llm.ImageRequest{
			Prompt: "A beautiful sunset",
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any
	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)

	// image field should not be present when no input images
	_, hasImage := body["image"]
	assert.False(t, hasImage, "image field should not be present when no input images")
}

func TestBuildImageGenerateRequest_ForwardsExplicitResponseFormat(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model: "gpt-image-2",
		Image: &llm.ImageRequest{
			Prompt:         "A futuristic city",
			ResponseFormat: "b64_json",
		},
	}

	httpReq, err := ot.buildImageGenerateRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any
	err = json.Unmarshal(httpReq.Body, &body)
	require.NoError(t, err)
	assert.Equal(t, "b64_json", body["response_format"])
}

func TestBuildImageGenerateRequest_NoPrompt(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model: "dall-e-3",
		Image: &llm.ImageRequest{
			Prompt: "",
		},
	}

	_, err = ot.buildImageGenerateRequest(req, "test-key")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "prompt is required")
}

// Test Image Edit API (images/edits)

func TestBuildImageEditRequest_WithImage(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	// Simple 1x1 red pixel PNG in base64 (decoded to bytes)
	imageData, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")

	req := &llm.Request{
		Model:     "dall-e-2",
		APIFormat: llm.APIFormatOpenAIImageEdit,
		Image: &llm.ImageRequest{
			Prompt: "Make this image brighter",
			Images: [][]byte{imageData},
		},
	}

	httpReq, err := ot.buildImageEditRequest(req, "test-key")
	require.NoError(t, err)
	require.NotNil(t, httpReq)

	// Verify URL
	assert.Equal(t, "https://api.openai.com/v1/images/edits", httpReq.URL)
	assert.Equal(t, http.MethodPost, httpReq.Method)

	// Verify headers - should be multipart/form-data
	assert.Contains(t, httpReq.Headers.Get("Content-Type"), "multipart/form-data")

	var body map[string]any
	require.NoError(t, json.Unmarshal(httpReq.JSONBody, &body))
	assert.NotContains(t, body, "response_format")

	reader := multipart.NewReader(bytes.NewReader(httpReq.Body), strings.TrimPrefix(httpReq.Headers.Get("Content-Type"), "multipart/form-data; boundary="))
	form, err := reader.ReadForm(1024)
	require.NoError(t, err)
	defer form.RemoveAll()
	assert.NotContains(t, form.Value, "response_format")
}

func TestBuildImageEditRequest_ForwardsExplicitResponseFormat(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	imageData, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	req := &llm.Request{
		Model:     "gpt-image-2",
		APIFormat: llm.APIFormatOpenAIImageEdit,
		Image: &llm.ImageRequest{
			Prompt:         "Make this image brighter",
			Images:         [][]byte{imageData},
			ResponseFormat: "b64_json",
		},
	}

	httpReq, err := ot.buildImageEditRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any
	err = json.Unmarshal(httpReq.JSONBody, &body)
	require.NoError(t, err)
	assert.Equal(t, "b64_json", body["response_format"])

	reader := multipart.NewReader(bytes.NewReader(httpReq.Body), strings.TrimPrefix(httpReq.Headers.Get("Content-Type"), "multipart/form-data; boundary="))
	form, err := reader.ReadForm(1024)
	require.NoError(t, err)
	defer form.RemoveAll()
	assert.Equal(t, []string{"b64_json"}, form.Value["response_format"])
}

func TestBuildImageEditRequest_ForwardsProviderControls(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	imageData, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	req := &llm.Request{
		Model:     "sensenova-u1.5-lite",
		APIFormat: llm.APIFormatOpenAIImageEdit,
		Image: &llm.ImageRequest{
			Prompt:       "make it blue",
			Images:       [][]byte{imageData},
			Watermark:    lo.ToPtr(false),
			PromptExtend: lo.ToPtr(true),
		},
	}

	httpReq, err := ot.buildImageEditRequest(req, "test-key")
	require.NoError(t, err)

	body := map[string]any{}

	err = json.Unmarshal(httpReq.JSONBody, &body)
	require.NoError(t, err)
	assert.Equal(t, false, body["watermark"])
	assert.Equal(t, true, body["prompt_extend"])

	reader := multipart.NewReader(bytes.NewReader(httpReq.Body), strings.TrimPrefix(httpReq.Headers.Get("Content-Type"), "multipart/form-data; boundary="))
	form, err := reader.ReadForm(1024)
	require.NoError(t, err)
	defer form.RemoveAll()
	assert.Equal(t, []string{"false"}, form.Value["watermark"])
	assert.Equal(t, []string{"true"}, form.Value["prompt_extend"])
}

func TestBuildImageEditRequest_MultipleImagesUsesArrayField(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model:     "gpt-image-2",
		APIFormat: llm.APIFormatOpenAIImageEdit,
		Image: &llm.ImageRequest{
			Prompt: "Add the logo from the second image to the first image",
			Images: [][]byte{[]byte("image1"), []byte("image2")},
		},
	}

	httpReq, err := ot.buildImageEditRequest(req, "test-key")
	require.NoError(t, err)

	reader := multipart.NewReader(bytes.NewReader(httpReq.Body), strings.TrimPrefix(httpReq.Headers.Get("Content-Type"), "multipart/form-data; boundary="))
	form, err := reader.ReadForm(1024)
	require.NoError(t, err)

	assert.Empty(t, form.File["image"])
	assert.Len(t, form.File["image[]"], 2)
}

func TestBuildImageEditRequest_NoImage(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model:     "gpt-image-1",
		APIFormat: llm.APIFormatOpenAIImageEdit,
		Image: &llm.ImageRequest{
			Prompt: "Make this image brighter",
			Images: [][]byte{},
		},
	}

	_, err = ot.buildImageEditRequest(req, "test-key")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "at least one image is required")
}

func TestBuildImageEditRequest_NoPrompt(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	imageData, _ := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")

	req := &llm.Request{
		Model:     "gpt-image-1",
		APIFormat: llm.APIFormatOpenAIImageEdit,
		Image: &llm.ImageRequest{
			Prompt: "",
			Images: [][]byte{imageData},
		},
	}

	_, err = ot.buildImageEditRequest(req, "test-key")
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "prompt is required")
}

func TestBuildImageVariationRequest_ForwardsExplicitResponseFormat(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	imageData, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	req := &llm.Request{
		Model:     "gpt-image-2",
		APIFormat: llm.APIFormatOpenAIImageVariation,
		Image: &llm.ImageRequest{
			Images:         [][]byte{imageData},
			ResponseFormat: "b64_json",
			User:           "end-user",
		},
	}

	httpReq, err := ot.buildImageVariationRequest(req, "test-key")
	require.NoError(t, err)

	var body map[string]any
	require.NoError(t, json.Unmarshal(httpReq.JSONBody, &body))
	assert.Equal(t, "b64_json", body["response_format"])
	assert.Equal(t, "end-user", body["user"])

	reader := multipart.NewReader(bytes.NewReader(httpReq.Body), strings.TrimPrefix(httpReq.Headers.Get("Content-Type"), "multipart/form-data; boundary="))
	form, err := reader.ReadForm(1024)
	require.NoError(t, err)
	defer form.RemoveAll()
	assert.Equal(t, []string{"b64_json"}, form.Value["response_format"])
	assert.Equal(t, []string{"end-user"}, form.Value["user"])
}

func TestBuildImageVariationRequest_OmitsResponseFormatWhenUnset(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	for _, model := range []string{"dall-e-2", ""} {
		name := model
		if name == "" {
			name = "empty-model"
		}

		t.Run(name, func(t *testing.T) {
			req := &llm.Request{
				Model:     model,
				APIFormat: llm.APIFormatOpenAIImageVariation,
				Image: &llm.ImageRequest{
					Images: [][]byte{[]byte("image")},
				},
			}

			httpReq, err := ot.buildImageVariationRequest(req, "test-key")
			require.NoError(t, err)

			var body map[string]any
			require.NoError(t, json.Unmarshal(httpReq.JSONBody, &body))
			assert.NotContains(t, body, "response_format")
			assert.NotContains(t, body, "user")

			reader := multipart.NewReader(bytes.NewReader(httpReq.Body), strings.TrimPrefix(httpReq.Headers.Get("Content-Type"), "multipart/form-data; boundary="))
			form, err := reader.ReadForm(1024)
			require.NoError(t, err)
			defer form.RemoveAll()
			assert.NotContains(t, form.Value, "response_format")
			assert.NotContains(t, form.Value, "user")
		})
	}
}

// Test buildImageGenerationAPIRequest routing

func TestBuildImageGenerationAPIRequest_RoutesToGenerate(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model: "dall-e-3",
		Image: &llm.ImageRequest{
			Prompt: "A sunset",
		},
	}

	httpReq, err := ot.buildImageGenerationAPIRequest(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "https://api.openai.com/v1/images/generations", httpReq.URL)
	assert.Equal(t, string(llm.APIFormatOpenAIImageGeneration), httpReq.APIFormat)
	assert.Equal(t, "dall-e-3", httpReq.TransformerMetadata["model"])
}

func TestImageRequests_UseCustomEndpointPath(t *testing.T) {
	imageData, err := base64.StdEncoding.DecodeString("iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg==")
	require.NoError(t, err)

	tests := []struct {
		name        string
		apiFormat   llm.APIFormat
		endpoint    string
		image       *llm.ImageRequest
		expectedURL string
	}{
		{
			name:      "generation",
			apiFormat: llm.APIFormatOpenAIImageGeneration,
			endpoint:  "/custom/images/generations",
			image: &llm.ImageRequest{
				Prompt: "Generate a skyline",
			},
			expectedURL: "https://custom.api.com/custom/images/generations",
		},
		{
			name:      "edit",
			apiFormat: llm.APIFormatOpenAIImageEdit,
			endpoint:  "/custom/images/edits",
			image: &llm.ImageRequest{
				Prompt: "Edit the image",
				Images: [][]byte{imageData},
			},
			expectedURL: "https://custom.api.com/custom/images/edits",
		},
		{
			name:      "variation",
			apiFormat: llm.APIFormatOpenAIImageVariation,
			endpoint:  "/custom/images/variations",
			image: &llm.ImageRequest{
				Images: [][]byte{imageData},
			},
			expectedURL: "https://custom.api.com/custom/images/variations",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			transformerInterface, err := NewOutboundTransformerWithConfig(&Config{
				PlatformType:   PlatformOpenAI,
				BaseURL:        "https://custom.api.com",
				APIKeyProvider: auth.NewStaticKeyProvider("test-key"),
				EndpointPath:   tt.endpoint,
			})
			require.NoError(t, err)

			transformer := transformerInterface.(*OutboundTransformer)
			httpReq, err := transformer.TransformRequest(context.Background(), &llm.Request{
				Model:       "gpt-image-1",
				RequestType: llm.RequestTypeImage,
				APIFormat:   tt.apiFormat,
				Image:       tt.image,
			})
			require.NoError(t, err)
			require.Equal(t, tt.expectedURL, httpReq.URL)
		})
	}
}

func TestBuildImageGenerationAPIRequest_RoutesToGeneration(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)

	req := &llm.Request{
		Model: "gpt-image-1",
		Image: &llm.ImageRequest{
			Prompt: "Generate an image of a cat",
		},
	}

	httpReq, err := ot.buildImageGenerationAPIRequest(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "https://api.openai.com/v1/images/generations", httpReq.URL)
	assert.Equal(t, string(llm.APIFormatOpenAIImageGeneration), httpReq.APIFormat)
	assert.Equal(t, "gpt-image-1", httpReq.TransformerMetadata["model"])
}

// Test response transformation

func TestTransformImageGenerationResponse_BasicResponse(t *testing.T) {
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
			}
		]
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := transformImageGenerationResponse(httpResp)
	require.NoError(t, err)
	require.NotNil(t, resp)

	assert.Equal(t, "img-1730000000", resp.ID)
	assert.Equal(t, "chat.completion", resp.Object)
	assert.Equal(t, int64(1730000000), resp.Created)
	// Image response should not have Choices
	assert.Empty(t, resp.Choices)
	// Image response should have Image field
	require.NotNil(t, resp.Image)
	assert.Len(t, resp.Image.Data, 1)
	assert.NotEmpty(t, resp.Image.Data[0].B64JSON)
}

func TestTransformImageGenerationResponse_WithUsage(t *testing.T) {
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
			}
		],
		"usage": {
			"input_tokens": 10,
			"output_tokens": 256,
			"total_tokens": 266,
			"input_tokens_details": {
				"image_tokens": 0,
				"text_tokens": 10
			}
		}
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := transformImageGenerationResponse(httpResp)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, resp.Usage)

	assert.Equal(t, int64(10), resp.Usage.PromptTokens)
	assert.Equal(t, int64(256), resp.Usage.CompletionTokens)
	assert.Equal(t, int64(266), resp.Usage.TotalTokens)
	require.NotNil(t, resp.Usage.PromptTokensDetails)
	assert.Equal(t, int64(0), resp.Usage.PromptTokensDetails.ImageTokens)
	assert.Equal(t, int64(10), resp.Usage.PromptTokensDetails.TextTokens)
}

func TestTransformImageGenerationResponse_WithCachedTokens(t *testing.T) {
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
			}
		],
		"usage": {
			"input_tokens": 100,
			"output_tokens": 256,
			"total_tokens": 356,
			"input_tokens_details": {
				"image_tokens": 80,
				"text_tokens": 10,
				"cached_tokens": 10
			}
		}
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := transformImageGenerationResponse(httpResp)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, resp.Usage)

	assert.Equal(t, int64(100), resp.Usage.PromptTokens)
	assert.Equal(t, int64(256), resp.Usage.CompletionTokens)
	assert.Equal(t, int64(356), resp.Usage.TotalTokens)
	require.NotNil(t, resp.Usage.PromptTokensDetails)
	assert.Equal(t, int64(80), resp.Usage.PromptTokensDetails.ImageTokens)
	assert.Equal(t, int64(10), resp.Usage.PromptTokensDetails.TextTokens)
	assert.Equal(t, int64(10), resp.Usage.PromptTokensDetails.CachedTokens)
}

func TestTransformImageGenerationResponse_WithOutputTokensDetails(t *testing.T) {
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
			}
		],
		"usage": {
			"input_tokens": 100,
			"output_tokens": 256,
			"total_tokens": 356,
			"input_tokens_details": {
				"image_tokens": 80,
				"text_tokens": 20
			},
			"output_tokens_details": {
				"reasoning_tokens": 50
			}
		}
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := transformImageGenerationResponse(httpResp)
	require.NoError(t, err)
	require.NotNil(t, resp)
	require.NotNil(t, resp.Usage)

	assert.Equal(t, int64(100), resp.Usage.PromptTokens)
	assert.Equal(t, int64(256), resp.Usage.CompletionTokens)
	assert.Equal(t, int64(356), resp.Usage.TotalTokens)
	require.NotNil(t, resp.Usage.PromptTokensDetails)
	assert.Equal(t, int64(80), resp.Usage.PromptTokensDetails.ImageTokens)
	assert.Equal(t, int64(20), resp.Usage.PromptTokensDetails.TextTokens)
	require.NotNil(t, resp.Usage.CompletionTokensDetails)
	assert.Equal(t, int64(50), resp.Usage.CompletionTokensDetails.ReasoningTokens)
}

func TestTransformImageGenerationResponse_MultipleImages(t *testing.T) {
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "image1data"
			},
			{
				"b64_json": "image2data"
			}
		],
		"output_format": "webp"
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := transformImageGenerationResponse(httpResp)
	require.NoError(t, err)
	// Image response should not have Choices
	assert.Empty(t, resp.Choices)
	// Verify Image field
	require.NotNil(t, resp.Image)
	assert.Len(t, resp.Image.Data, 2)
	assert.Equal(t, "image1data", resp.Image.Data[0].B64JSON)
	assert.Equal(t, "image2data", resp.Image.Data[1].B64JSON)
}

func TestTransformImageGenerationResponse_WithModelInTransformerMetadata(t *testing.T) {
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
			}
		]
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
		Request: &httpclient.Request{
			TransformerMetadata: map[string]any{
				"model": "dall-e-3",
			},
		},
	}

	resp, err := transformImageGenerationResponse(httpResp)
	require.NoError(t, err)
	assert.Equal(t, "dall-e-3", resp.Model)
}

func TestTransformImageGenerationResponse_WithoutModelInTransformerMetadata(t *testing.T) {
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
			}
		]
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
	}

	resp, err := transformImageGenerationResponse(httpResp)
	require.NoError(t, err)
	assert.Equal(t, "image-generation", resp.Model)
}

// Test extractImageData

func TestExtractImageData_ValidDataURL(t *testing.T) {
	dataURL := "data:image/png;base64,iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mP8z8DwHwAFBQIAX8jx0gAAAABJRU5ErkJggg=="
	formFile, err := extractFile(dataURL)
	require.NoError(t, err)
	assert.NotEmpty(t, formFile.Data)
	assert.Equal(t, "png", formFile.Format)
	assert.Equal(t, "image/png", formFile.ContentType)
}

func TestExtractImageData_InvalidDataURL(t *testing.T) {
	dataURL := "data:image/png;base64"
	_, err := extractFile(dataURL)
	assert.Error(t, err)
	// This will fail because there's no comma separator
	assert.Contains(t, err.Error(), "invalid data URL format")
}

func TestExtractImageData_NonDataURL(t *testing.T) {
	url := "https://example.com/image.png"
	_, err := extractFile(url)
	assert.Error(t, err)
	assert.Contains(t, err.Error(), "only data URLs are supported")
}

func TestExtractImageData_JPEGFormat(t *testing.T) {
	dataURL := "data:image/jpeg;base64,/9j/4AAQSkZJRgABAQEAYABgAAD/2wBDAAEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQH/2wBDAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQEBAQH/wAARCAABAAEDASIAAhEBAxEB/8QAFQABAQAAAAAAAAAAAAAAAAAAAAv/xAAUEAEAAAAAAAAAAAAAAAAAAAAA/8QAFQEBAQAAAAAAAAAAAAAAAAAAAAX/xAAUEQEAAAAAAAAAAAAAAAAAAAAA/9oADAMBAAIRAxEAPwA/8A8A"
	formFile, err := extractFile(dataURL)
	require.NoError(t, err)
	assert.NotEmpty(t, formFile.Data)
	assert.Equal(t, "jpeg", formFile.Format)
	assert.Equal(t, "image/jpeg", formFile.ContentType)
}

// Integration test with TransformRequest

func TestTransformRequest_ImageGeneration_Integration(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	req := &llm.Request{
		Model:       "dall-e-3",
		RequestType: llm.RequestTypeImage,
		Image: &llm.ImageRequest{
			Prompt: "A beautiful landscape",
		},
	}

	httpReq, err := ot.TransformRequest(context.Background(), req)
	require.NoError(t, err)
	assert.Equal(t, "https://api.openai.com/v1/images/generations", httpReq.URL)
	assert.Equal(t, string(llm.APIFormatOpenAIImageGeneration), httpReq.APIFormat)
}

func TestTransformResponse_ImageGeneration_Integration(t *testing.T) {
	tr, err := NewOutboundTransformer("https://api.openai.com/v1", "test-key")
	require.NoError(t, err)

	ot := tr.(*OutboundTransformer)
	body := []byte(`{
		"created": 1730000000,
		"data": [
			{
				"b64_json": "iVBORw0KGgoAAAANSUhEUgAAAAEAAAABCAYAAAAfFcSJAAAADUlEQVR42mNkYPhfDwAChwGA60e6kgAAAABJRU5ErkJggg=="
			}
		]
	}`)

	httpResp := &httpclient.Response{
		StatusCode: http.StatusOK,
		Body:       body,
		Request: &httpclient.Request{
			APIFormat: string(llm.APIFormatOpenAIImageGeneration),
		},
	}

	resp, err := ot.TransformResponse(context.Background(), httpResp)
	require.NoError(t, err)
	require.NotNil(t, resp)
	// Image generation responses now use resp.Image instead of resp.Choices
	assert.Empty(t, resp.Choices)
	require.NotNil(t, resp.Image)
	require.Len(t, resp.Image.Data, 1)
	assert.NotEmpty(t, resp.Image.Data[0].B64JSON)
}
