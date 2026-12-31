// 职责: Verify that schema transforms reach every sub-schema, including additionalProperties.
// 关联文件:
//   llm/internal/pkg/xjson/schema.go
//   llm/transformer/gemini/inbound_convert.go

package xjson

import (
	"strings"
	"testing"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/stretchr/testify/require"
)

func TestTransform_AdditionalPropertiesSchema(t *testing.T) {
	schema := `{
		"type": "OBJECT",
		"properties": {
			"env": {"type": "OBJECT", "additionalProperties": {"type": "STRING"}},
			"strict": {"type": "OBJECT", "additionalProperties": false}
		}
	}`

	result, err := Transform([]byte(schema), func(s *jsonschema.Schema) {
		s.Type = strings.ToLower(s.Type)
	})
	require.NoError(t, err)
	require.JSONEq(t, `{
		"type": "object",
		"properties": {
			"env": {"type": "object", "additionalProperties": {"type": "string"}},
			"strict": {"type": "object", "additionalProperties": false}
		}
	}`, string(result))
}

func TestCleanSchema_AdditionalPropertiesSchema(t *testing.T) {
	schema := `{
		"type": "object",
		"additionalProperties": {
			"$schema": "https://json-schema.org/draft/2020-12/schema",
			"type": "string"
		}
	}`

	result, err := CleanSchema([]byte(schema), "$schema")
	require.NoError(t, err)
	require.JSONEq(t, `{"type": "object", "additionalProperties": {"type": "string"}}`, string(result))
}
