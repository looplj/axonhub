package gemini

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"math"
	"net/http"
	"strings"
	"time"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/transformer"
)

// buildImageGenerationRequest builds the HTTP request for Gemini image generation/editing.
// Gemini uses the generateContent endpoint with responseModalities: ["TEXT", "IMAGE"].
func (t *OutboundTransformer) buildImageGenerationRequest(ctx context.Context, llmReq *llm.Request, apiKey string) (*httpclient.Request, error) {
	if llmReq.Image == nil {
		return nil, fmt.Errorf("%w: image request is required", transformer.ErrInvalidRequest)
	}
	if err := transformer.ValidateImageBytes(llmReq.Image); err != nil {
		return nil, err
	}

	if llmReq.Image.Prompt == "" {
		return nil, fmt.Errorf("%w: prompt is required for image generation", transformer.ErrInvalidRequest)
	}

	if llmReq.Model == "" {
		return nil, fmt.Errorf("%w: model is required", transformer.ErrInvalidRequest)
	}

	// Build content parts
	var parts []*Part

	// Add input images first (for image editing scenario)
	for _, imgData := range llmReq.Image.Images {
		mimeType := detectImageMIMEType(imgData)
		base64Data := base64.StdEncoding.EncodeToString(imgData)

		parts = append(parts, &Part{
			InlineData: &Blob{
				MIMEType: mimeType,
				Data:     base64Data,
			},
		})
	}

	// Add text prompt
	parts = append(parts, &Part{Text: llmReq.Image.Prompt})

	// Build Gemini request
	geminiReq := &GenerateContentRequest{
		Contents: []*Content{
			{
				Role:  "user",
				Parts: parts,
			},
		},
		GenerationConfig: &GenerationConfig{
			ResponseModalities: []string{"TEXT", "IMAGE"},
			ImageConfig:        buildImageConfig(llmReq.Image),
		},
	}

	body, err := json.Marshal(geminiReq)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal gemini image request: %w", err)
	}

	// Prepare headers
	headers := make(http.Header)
	headers.Set("Content-Type", "application/json")
	headers.Set("Accept", "application/json")

	// Prepare authentication. The key is selected once per outbound attempt by
	// TransformRequest; looking it up again would consume a second round-robin slot.
	var auth *httpclient.AuthConfig

	if apiKey != "" {
		auth = &httpclient.AuthConfig{
			Type:      "api_key",
			APIKey:    apiKey,
			HeaderKey: "x-goog-api-key",
		}
	}

	// Build URL - image generation uses the same generateContent endpoint
	url := t.buildImageRequestURL(ctx, llmReq)

	rawReq := &httpclient.Request{
		Method:                http.MethodPost,
		URL:                   url,
		Headers:               headers,
		Body:                  body,
		Auth:                  auth,
		RequestType:           llm.RequestTypeImage.String(),
		SkipInboundQueryMerge: true,
	}

	// Save model to TransformerMetadata for response transformation
	rawReq.TransformerMetadata = map[string]any{"model": llmReq.Model}

	return rawReq, nil
}

// buildImageRequestURL constructs the URL for image generation requests for the
// credential selected by the API key provider, so a Vertex key resolves to its own
// project and region. Image generation uses generateContent (not streaming).
func (t *OutboundTransformer) buildImageRequestURL(ctx context.Context, llmReq *llm.Request) string {
	return t.buildModelActionURL(ctx, t.config.APIVersion, llmReq.Model, "generateContent")
}

// buildImageConfig builds the ImageConfig from ImageRequest parameters.
func buildImageConfig(img *llm.ImageRequest) *ImageConfig {
	if img == nil {
		return nil
	}

	config := &ImageConfig{}

	// Prefer the explicit aspect ratio, otherwise derive it from size
	if img.AspectRatio != "" {
		config.AspectRatio = img.AspectRatio
	} else if img.Size != "" {
		config.AspectRatio = mapSizeToAspectRatio(img.Size)
	}

	// Map size to imageSize if provided (e.g., "1024x1024" -> "1K", "2048x2048" -> "2K")
	if img.Size != "" {
		config.ImageSize = mapSizeToImageSize(img.Size)
	}

	return config
}

type aspectRatio struct {
	name  string
	value float64
}

// supportedAspectRatios are the aspect ratios commonly supported by Gemini image models.
var supportedAspectRatios = []aspectRatio{
	{"1:1", 1},
	{"2:3", 2.0 / 3},
	{"3:2", 3.0 / 2},
	{"3:4", 3.0 / 4},
	{"4:3", 4.0 / 3},
	{"4:5", 4.0 / 5},
	{"5:4", 5.0 / 4},
	{"9:16", 9.0 / 16},
	{"16:9", 16.0 / 9},
	{"21:9", 21.0 / 9},
}

// mapSizeToAspectRatio maps OpenAI-style size (e.g., "1792x1024") to the closest aspect ratio Gemini supports.
func mapSizeToAspectRatio(size string) string {
	// Check if it's already an aspect ratio format
	if strings.Contains(size, ":") {
		return size
	}

	var width, height int
	if _, err := fmt.Sscanf(size, "%dx%d", &width, &height); err != nil || width <= 0 || height <= 0 {
		return "1:1" // default
	}

	// Compare on a log scale so that wide and tall sizes are treated the same way.
	ratio := float64(width) / float64(height)
	closest := lo.MinBy(supportedAspectRatios, func(a, b aspectRatio) bool {
		return math.Abs(math.Log(ratio/a.value)) < math.Abs(math.Log(ratio/b.value))
	})

	return closest.name
}

// mapSizeToImageSize maps OpenAI-style size to Gemini imageSize ("1K", "2K", "4K").
func mapSizeToImageSize(size string) string {
	switch size {
	case "256x256", "512x512", "1024x1024",
		"1024x1536", "1024x1792", "1024x768",
		"1536x1024", "768x1024", "1792x1024":
		return "1K"
	case "2048x2048", "2048x1536", "2048x1152", "1536x2048", "1152x2048":
		return "2K"
	case "4096x4096", "4096x3072", "4096x2304", "3072x4096", "2304x4096":
		return "4K"
	default:
		// Check if size contains dimensions and calculate approximate pixel count
		var width, height int
		if _, err := fmt.Sscanf(size, "%dx%d", &width, &height); err == nil {
			pixels := width * height
			switch {
			case pixels <= 1024*1024:
				return "1K"
			case pixels <= 2048*2048:
				return "2K"
			default:
				return "4K"
			}
		}

		return "1K" // default
	}
}

// detectImageMIMEType detects image format from magic bytes.
func detectImageMIMEType(data []byte) string {
	if len(data) < 4 {
		return "image/png" // default
	}

	// PNG: 89 50 4E 47
	if data[0] == 0x89 && data[1] == 0x50 && data[2] == 0x4E && data[3] == 0x47 {
		return "image/png"
	}

	// JPEG: FF D8 FF
	if data[0] == 0xFF && data[1] == 0xD8 && data[2] == 0xFF {
		return "image/jpeg"
	}

	// GIF: GIF87a or GIF89a
	if data[0] == 0x47 && data[1] == 0x49 && data[2] == 0x46 {
		return "image/gif"
	}

	// WebP: RIFF....WEBP
	if len(data) >= 12 && data[0] == 0x52 && data[1] == 0x49 && data[2] == 0x46 && data[3] == 0x46 {
		if data[8] == 0x57 && data[9] == 0x45 && data[10] == 0x42 && data[11] == 0x50 {
			return "image/webp"
		}
	}

	return "image/png" // default
}

// transformImageGenerationResponse transforms Gemini image generation response to llm.Response.
// Gemini returns images in candidates[].content.parts[].inlineData.
func transformImageGenerationResponse(httpResp *httpclient.Response) (*llm.Response, error) {
	if httpResp.StatusCode >= 400 {
		return nil, fmt.Errorf("HTTP error %d", httpResp.StatusCode)
	}

	if len(httpResp.Body) == 0 {
		return nil, fmt.Errorf("response body is empty")
	}

	var geminiResp GenerateContentResponse
	if err := json.Unmarshal(httpResp.Body, &geminiResp); err != nil {
		return nil, fmt.Errorf("failed to unmarshal gemini image response: %w", err)
	}

	// Read model from request TransformerMetadata
	model := "image-generation"

	if httpResp.Request != nil && httpResp.Request.TransformerMetadata != nil {
		if m, ok := httpResp.Request.TransformerMetadata["model"].(string); ok && m != "" {
			model = m
		}
	}

	// Build the base response
	created := time.Now().Unix()

	resp := &llm.Response{
		ID:          geminiResp.ResponseID,
		Object:      "chat.completion",
		Created:     created,
		Model:       model,
		RequestType: llm.RequestTypeImage,
	}

	// Convert usage information
	if geminiResp.UsageMetadata != nil {
		resp.Usage = convertToLLMUsage(geminiResp.UsageMetadata)
	}

	// Build ImageResponse from candidates
	imageResponse := &llm.ImageResponse{
		Created: created,
		Data:    make([]llm.ImageData, 0),
	}

	// Extract images from the response candidates
	for _, candidate := range geminiResp.Candidates {
		if candidate.Content == nil {
			continue
		}

		for _, part := range candidate.Content.Parts {
			if part.InlineData != nil && strings.HasPrefix(part.InlineData.MIMEType, "image/") {
				imageResponse.Data = append(imageResponse.Data, llm.ImageData{
					B64JSON: part.InlineData.Data,
				})
			}
		}
	}

	resp.Image = imageResponse

	return resp, nil
}
