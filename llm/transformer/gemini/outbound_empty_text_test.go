package gemini

import (
	"encoding/json"
	"testing"

	"github.com/samber/lo"
	"github.com/stretchr/testify/require"

	"github.com/looplj/axonhub/llm"
)

// OpenAI clients send text parts with an empty string next to an image or a
// real prompt. An empty text part is serialized as `{}`, which Gemini rejects
// because a part must carry one data field, so it must not reach the upstream.
func TestOutboundTransformer_EmptyTextPartsAreDropped(t *testing.T) {
	outbound, err := NewOutboundTransformer("https://generativelanguage.googleapis.com", "test-key")
	require.NoError(t, err)

	result, err := outbound.TransformRequest(t.Context(), &llm.Request{
		Model: "gemini-2.5-flash",
		Messages: []llm.Message{
			{
				Role: "user",
				Content: llm.MessageContent{MultipleContent: []llm.MessageContentPart{
					{Type: "text", Text: lo.ToPtr("")},
					{Type: "text", Text: lo.ToPtr("hi")},
				}},
			},
		},
	})
	require.NoError(t, err)

	var req GenerateContentRequest
	require.NoError(t, json.Unmarshal(result.Body, &req))
	require.Len(t, req.Contents, 1)
	require.Len(t, req.Contents[0].Parts, 1)
	require.Equal(t, "hi", req.Contents[0].Parts[0].Text)
}
