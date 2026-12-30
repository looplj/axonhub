// 职责: 在 Anthropic document 块与统一内容部分之间双向转换。
// 关联文件:
//
//	llm/model.go
//	llm/transformer/anthropic/inbound_convert.go
//	llm/transformer/anthropic/outbound_convert.go
//	llm/transformer/anthropic/model.go
//
// 注意事项: 一个 document 块可能展开成多个部分。原始块只挂在第一个部分上，其余部分的元数据为 nil，出站还原时要跳过。
package anthropic

import (
	"encoding/base64"
	"fmt"
	"net/url"
	"strings"

	"github.com/samber/lo"

	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/internal/pkg/xurl"
	"github.com/looplj/axonhub/llm/transformer"
)

// TransformerMetadataKeyAnthropicDocument stores the original document block
// (*MessageContentBlock) on the content part made from it, so that title,
// context, citations and the source survive a round-trip. When a block is
// expanded into several parts, the following ones carry a nil block.
const TransformerMetadataKeyAnthropicDocument = "anthropic_document"

const (
	mediaTypePDF       = "application/pdf"
	mediaTypePlainText = "text/plain"
)

// convertDocumentBlockToLLMParts converts a document block to unified content
// parts. PDFs become document parts. Plain text and custom content have no
// file to send, so they become the text and images they are made of.
func convertDocumentBlockToLLMParts(block MessageContentBlock) ([]llm.MessageContentPart, error) {
	source := lo.FromPtr(block.Source)

	var parts []llm.MessageContentPart

	switch {
	case source.Type == "base64" && source.Data != "":
		mediaType := lo.CoalesceOrEmpty(source.MediaType, mediaTypePDF)
		parts = append(parts, llm.MessageContentPart{Type: "document", Document: &llm.DocumentURL{
			URL:      xurl.BuildDataURL(mediaType, source.Data, true),
			Filename: pdfFilename(block.Title),
			MIMEType: mediaType,
		}})
	case source.Type == "url" && source.URL != "":
		parts = append(parts, llm.MessageContentPart{Type: "document", Document: &llm.DocumentURL{
			URL:      source.URL,
			Filename: pdfFilename(block.Title),
			MIMEType: mediaTypePDF,
		}})
	case source.Type == "file" && source.FileID != "":
		parts = append(parts, llm.MessageContentPart{Type: "document", Document: &llm.DocumentURL{FileID: source.FileID}})
	case source.Type == "text" && source.Data != "":
		parts = appendTextPart(appendDocumentHeader(parts, block), source.Data)
	case source.Type == "content" && source.Content != nil:
		parts = appendDocumentHeader(parts, block)
		parts = appendTextPart(parts, lo.FromPtr(source.Content.Content))

		for _, item := range source.Content.MultipleContent {
			if item.Type == "text" {
				parts = appendTextPart(parts, lo.FromPtr(item.Text))
			} else if part, ok := convertImageSourceToLLMImageURLPart(item.Source, nil); ok && item.Type == "image" {
				parts = append(parts, part)
			}
		}
	}

	if len(parts) == 0 {
		return nil, fmt.Errorf("%w: document source of type %q is empty or not supported", transformer.ErrInvalidRequest, source.Type)
	}

	for i := range parts {
		original := &block
		if i > 0 {
			original = nil
		}

		parts[i].TransformerMetadata = map[string]any{TransformerMetadataKeyAnthropicDocument: original}
	}

	parts[len(parts)-1].CacheControl = convertToLLMCacheControl(block.CacheControl)

	return parts, nil
}

// appendDocumentHeader adds the title and context, which Anthropic shows to the
// model together with the document.
func appendDocumentHeader(parts []llm.MessageContentPart, block MessageContentBlock) []llm.MessageContentPart {
	return appendTextPart(appendTextPart(parts, block.Title), block.Context)
}

func appendTextPart(parts []llm.MessageContentPart, text string) []llm.MessageContentPart {
	if text == "" {
		return parts
	}

	return append(parts, llm.MessageContentPart{Type: "text", Text: &text})
}

// pdfFilename turns a document title into a file name. Other providers detect
// the file type from the extension, which a title usually lacks.
func pdfFilename(title string) string {
	if title == "" || strings.HasSuffix(strings.ToLower(title), ".pdf") {
		return title
	}

	return title + ".pdf"
}

// isDocumentPart reports whether a part is a document, or comes from an
// Anthropic document block that was expanded into text and images.
func isDocumentPart(part llm.MessageContentPart) bool {
	_, expanded := part.TransformerMetadata[TransformerMetadataKeyAnthropicDocument]

	return expanded || part.Type == "document"
}

// convertDocumentPartToAnthropicBlock returns the original block for parts that
// come from an Anthropic request, and builds one for documents of other
// protocols. It returns false for a part covered by the block of an earlier
// part, and for a document that Anthropic cannot take.
func convertDocumentPartToAnthropicBlock(part llm.MessageContentPart) (MessageContentBlock, bool) {
	if original, ok := part.TransformerMetadata[TransformerMetadataKeyAnthropicDocument].(*MessageContentBlock); ok {
		return lo.FromPtr(original), original != nil
	}

	if part.Document == nil {
		return MessageContentBlock{}, false
	}

	var source *ImageSource

	parsed := xurl.ParseDataURL(part.Document.URL)

	switch {
	case parsed == nil:
		if strings.HasPrefix(part.Document.URL, "https://") || strings.HasPrefix(part.Document.URL, "http://") {
			source = &ImageSource{Type: "url", URL: part.Document.URL}
		}
	case strings.EqualFold(parsed.MediaType, mediaTypePDF) && parsed.IsBase64:
		source = &ImageSource{Type: "base64", MediaType: mediaTypePDF, Data: parsed.Data}
	case strings.HasPrefix(strings.ToLower(parsed.MediaType), "text/"):
		if text, err := decodeDataURLText(parsed); err == nil && text != "" {
			source = &ImageSource{Type: "text", MediaType: mediaTypePlainText, Data: text}
		}
	}

	if source == nil {
		return MessageContentBlock{}, false
	}

	return MessageContentBlock{
		Type:         "document",
		Title:        part.Document.Filename,
		Source:       source,
		CacheControl: convertToAnthropicCacheControl(part.CacheControl),
	}, true
}

func decodeDataURLText(parsed *xurl.DataURL) (string, error) {
	if !parsed.IsBase64 {
		return url.PathUnescape(parsed.Data)
	}

	text, err := base64.StdEncoding.DecodeString(parsed.Data)

	return string(text), err
}

// validateDocumentPart rejects a document that convertDocumentPartToAnthropicBlock
// cannot represent, so that the model does not answer without the file.
func validateDocumentPart(part llm.MessageContentPart) error {
	if _, restored := part.TransformerMetadata[TransformerMetadataKeyAnthropicDocument]; restored {
		return nil
	}

	if _, ok := convertDocumentPartToAnthropicBlock(part); ok {
		return nil
	}

	document := lo.FromPtr(part.Document)

	kind := "document without data"
	if mediaType := lo.CoalesceOrEmpty(xurl.ExtractMediaTypeFromDataURL(document.URL), document.MIMEType); mediaType != "" {
		kind = "document of type " + mediaType
	} else if document.FileID != "" {
		kind = "file_id of another provider"
	}

	return fmt.Errorf("%w: %s is not supported by the Anthropic Messages API: send a PDF or text file as a data URL, or an http(s) URL", transformer.ErrInvalidRequest, kind)
}
