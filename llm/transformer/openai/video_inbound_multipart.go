package openai

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/internal/pkg/xurl"
	"github.com/looplj/axonhub/llm/transformer"
)

const (
	maxVideoBodySize         = 64 * 1024 * 1024
	maxVideoReferenceSize    = 20 * 1024 * 1024
	maxVideoFieldValueSize   = 4 * 1024 * 1024
	maxVideoMultipartFiles   = 32
	videoReferenceFieldName  = "input_reference"
	videoReferencesFieldName = "input_references"
)

func parseVideoMultipartRequest(httpReq *httpclient.Request) (*VideoCreateRequest, error) {
	if len(httpReq.Body) > maxVideoBodySize {
		return nil, fmt.Errorf("%w: request body too large", transformer.ErrInvalidRequest)
	}

	contentType := httpReq.Headers.Get("Content-Type")

	mediaType, params, err := mime.ParseMediaType(contentType)
	if err != nil {
		return nil, fmt.Errorf("%w: invalid content-type", transformer.ErrInvalidRequest)
	}

	if !strings.HasPrefix(strings.ToLower(mediaType), "multipart/") {
		return nil, fmt.Errorf("%w: expected multipart/form-data", transformer.ErrInvalidRequest)
	}

	boundary := params["boundary"]
	if boundary == "" {
		return nil, fmt.Errorf("%w: missing boundary in content-type", transformer.ErrInvalidRequest)
	}

	reader := multipart.NewReader(bytes.NewReader(httpReq.Body), boundary)
	fields := map[string]string{}

	var (
		multipartFields []llm.VideoMultipartField
		multipartFiles  []llm.VideoMultipartFile
		referenceFile   *multipartFile
		inputRefs       []string
	)

	for {
		part, err := reader.NextPart()
		if errors.Is(err, io.EOF) {
			break
		}

		if err != nil {
			return nil, fmt.Errorf("%w: failed to read multipart", transformer.ErrInvalidRequest)
		}

		fieldName := part.FormName()
		filename := part.FileName()

		if filename == "" {
			value, readErr := io.ReadAll(io.LimitReader(part, maxVideoFieldValueSize+1))
			_ = part.Close()
			if readErr != nil {
				return nil, fmt.Errorf("%w: failed to read multipart field", transformer.ErrInvalidRequest)
			}

			if len(value) > maxVideoFieldValueSize {
				return nil, fmt.Errorf("%w: multipart field too large", transformer.ErrInvalidRequest)
			}

			strVal := string(value)
			fields[fieldName] = strVal
			multipartFields = append(multipartFields, llm.VideoMultipartField{
				Name:  fieldName,
				Value: strVal,
			})
			continue
		}

		if len(multipartFiles) >= maxVideoMultipartFiles {
			_ = part.Close()
			return nil, fmt.Errorf("%w: too many multipart files", transformer.ErrInvalidRequest)
		}

		if fieldName == videoReferenceFieldName && referenceFile != nil {
			_ = part.Close()
			return nil, fmt.Errorf("%w: multiple input_reference files are not supported", transformer.ErrInvalidRequest)
		}

		partContentType := strings.TrimSpace(part.Header.Get("Content-Type"))
		data, readErr := io.ReadAll(io.LimitReader(part, maxVideoReferenceSize+1))
		_ = part.Close()
		if readErr != nil {
			return nil, fmt.Errorf("%w: failed to read multipart file", transformer.ErrInvalidRequest)
		}

		if len(data) > maxVideoReferenceSize {
			return nil, fmt.Errorf("%w: file too large", transformer.ErrInvalidRequest)
		}

		if partContentType == "" {
			sample := data
			if len(sample) > 512 {
				sample = sample[:512]
			}
			partContentType = http.DetectContentType(sample)
		}

		if fieldName == videoReferenceFieldName {
			if !isAllowedImageType(partContentType) {
				return nil, fmt.Errorf("%w: unsupported image type", transformer.ErrInvalidRequest)
			}

			referenceFile = &multipartFile{ContentType: partContentType, Data: data}
		} else if fieldName == videoReferencesFieldName && isAllowedImageType(partContentType) {
			inputRefs = append(inputRefs, buildImageDataURL(partContentType, data))
		}

		multipartFiles = append(multipartFiles, llm.VideoMultipartFile{
			FieldName:   fieldName,
			Filename:    filename,
			ContentType: partContentType,
			Data:        data,
		})
	}

	model := strings.TrimSpace(fields["model"])
	prompt := strings.TrimSpace(fields["prompt"])
	size := strings.TrimSpace(fields["size"])

	var seconds *string
	if s := strings.TrimSpace(fields["seconds"]); s != "" {
		seconds = &s
	}

	inputReference := strings.TrimSpace(fields[videoReferenceFieldName])
	if referenceFile != nil {
		inputReference = buildImageDataURL(referenceFile.ContentType, referenceFile.Data)
	}

	request := &VideoCreateRequest{
		Model:           model,
		Prompt:          prompt,
		InputReference:  inputReference,
		InputReferences: inputRefs,
		Seconds:         seconds,
		Size:            size,
		MultipartForm:   true,
		MultipartFields: multipartFields,
		MultipartFiles:  multipartFiles,
	}
	if err := applyVideoMultipartExtensions(request, fields); err != nil {
		return nil, err
	}

	if jsonBody, err := buildVideoMultipartJSONBody(model, multipartFields, multipartFiles); err == nil {
		httpReq.JSONBody = jsonBody
	}

	return request, nil
}

func buildVideoMultipartJSONBody(model string, fields []llm.VideoMultipartField, files []llm.VideoMultipartFile) ([]byte, error) {
	summary := make(map[string]any, len(fields)+2)
	if model != "" {
		summary["model"] = model
	}

	for _, f := range fields {
		if f.Name == "model" {
			continue
		}

		summary[f.Name] = f.Value
	}

	if len(files) > 0 {
		fileSummaries := make([]map[string]any, 0, len(files))
		for _, f := range files {
			ct := strings.TrimSpace(f.ContentType)
			if ct == "" {
				ct = "application/octet-stream"
			}

			fileSummaries = append(fileSummaries, map[string]any{
				"field":        f.FieldName,
				"filename":     f.Filename,
				"content_type": ct,
				"size":         len(f.Data),
			})
		}

		summary["files"] = fileSummaries
	}

	return json.Marshal(summary)
}

func buildImageDataURL(contentType string, data []byte) string {
	// Use xurl.BuildDataURL (single exact-size concat) instead of fmt.Sprintf to
	// avoid the printer's doubling-growth buffer churn on large base64 data.
	return xurl.BuildDataURL(contentType, base64.StdEncoding.EncodeToString(data), true)
}
