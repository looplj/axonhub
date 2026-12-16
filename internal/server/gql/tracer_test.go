// 职责: 验证 GraphQL 调试日志对渠道凭证变量的脱敏规则。
// 关联文件:
//
//	internal/server/gql/tracer.go
//	internal/server/gql/axonhub.graphql

package gql

import (
	"testing"

	"github.com/stretchr/testify/require"
	"github.com/vektah/gqlparser/v2/ast"
	"github.com/vektah/gqlparser/v2/parser"
)

func TestRedactOperationVariables_ChannelCredentials(t *testing.T) {
	doc, err := parser.ParseQuery(&ast.Source{Input: `
		mutation Update(
			$customKey: ChannelAPIKeyInput!
			$list: [ChannelAPIKeyInput!]!
			$credentialsInput: ChannelCredentialsInput
			$update: UpdateChannelInput!
			$label: String
		) { __typename }
	`})
	require.NoError(t, err)
	vars := map[string]any{
		"customKey":        map[string]any{"key": "synthetic-direct"},
		"list":             []any{map[string]any{"key": "synthetic-list"}},
		"credentialsInput": map[string]any{"oauth": "synthetic-credentials"},
		"update": map[string]any{
			"name":            "renamed channel",
			"credentials":     map[string]any{"apiKeys": []any{map[string]any{"key": "synthetic-nested"}}},
			"apiKeys":         []any{map[string]any{"key": "synthetic-list"}},
			"overrideHeaders": []any{map[string]any{"key": "X-Custom", "value": "1"}},
		},
		"label": "visible label",
	}
	require.Equal(t, map[string]any{
		"customKey":        "<redacted>",
		"list":             "<redacted>",
		"credentialsInput": "<redacted>",
		"update": map[string]any{
			"name":            "renamed channel",
			"credentials":     "<redacted>",
			"apiKeys":         "<redacted>",
			"overrideHeaders": []any{map[string]any{"key": "X-Custom", "value": "1"}},
		},
		"label": "visible label",
	}, redactOperationVariables(doc.Operations[0], doc.Fragments, vars))
	require.Equal(t, map[string]any{"key": "synthetic-direct"}, vars["customKey"])

	useDoc, err := parser.ParseQuery(&ast.Source{Input: `
		mutation ($x: String!, $label: String!, $header: String!) { ...Update }
		fragment Update on Mutation {
			... on Mutation {
				createChannel(input: {
					credentials: { apiKeys: [{ key: $x, name: $label }] }
					settings: { overrideHeaders: [{ key: $header, value: "1" }] }
				}) { id }
			}
			...Update
		}
	`})
	require.NoError(t, err)
	useVars := map[string]any{"x": "synthetic-key", "label": "visible label", "header": "X-Custom"}
	require.Equal(t, map[string]any{"x": "<redacted>", "label": "visible label", "header": "X-Custom"},
		redactOperationVariables(useDoc.Operations[0], useDoc.Fragments, useVars))
	require.Equal(t, "synthetic-key", useVars["x"])
}
