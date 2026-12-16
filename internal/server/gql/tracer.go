package gql

import (
	"context"
	"strings"

	"github.com/99designs/gqlgen/graphql"
	"github.com/vektah/gqlparser/v2/ast"
	"go.uber.org/zap"

	"github.com/looplj/axonhub/internal/contexts"
	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/tracing"
)

// sensitiveVariableKeys are variable paths whose values must never reach the
// debug log. Matching is case-insensitive on the final key segment; nested
// maps and slices are walked.
var sensitiveVariableKeys = map[string]struct{}{
	"authcookie":   {},
	"apikey":       {},
	"apikeys":      {},
	"credentials":  {},
	"accesstoken":  {},
	"refreshtoken": {},
	"password":     {},
	"secret":       {},
}

const redactedVariable = "<redacted>"

func redactOperationVariables(op *ast.OperationDefinition, fragments ast.FragmentDefinitionList, vars map[string]any) any {
	if vars == nil {
		return nil
	}

	sensitiveUses := make(map[string]struct{})
	if op != nil {
		collectSensitiveVariableUses(op.SelectionSet, fragments, sensitiveUses)
		for _, def := range op.VariableDefinitions {
			if def.Type == nil {
				continue
			}
			switch def.Type.Name() {
			case "ChannelAPIKeyInput", "ChannelCredentialsInput":
				sensitiveUses[def.Variable] = struct{}{}
			}
		}
	}
	out := make(map[string]any, len(vars))
	for name, item := range vars {
		_, sensitiveName := sensitiveVariableKeys[strings.ToLower(name)]
		_, sensitiveUse := sensitiveUses[name]
		if sensitiveName || sensitiveUse {
			out[name] = redactedVariable
		} else {
			out[name] = redactSensitiveVariables(item)
		}
	}
	return out
}

func collectSensitiveVariableUses(selections ast.SelectionSet, fragments ast.FragmentDefinitionList, names map[string]struct{}) {
	visited := make(map[string]bool)
	var walk func(ast.SelectionSet)
	walk = func(selections ast.SelectionSet) {
		for _, selection := range selections {
			switch sel := selection.(type) {
			case *ast.Field:
				for _, arg := range sel.Arguments {
					collectSensitiveValueVariables(arg.Name, arg.Value, false, names)
				}
				walk(sel.SelectionSet)
			case *ast.InlineFragment:
				walk(sel.SelectionSet)
			case *ast.FragmentSpread:
				if visited[sel.Name] {
					continue
				}
				visited[sel.Name] = true
				if fragment := fragments.ForName(sel.Name); fragment != nil {
					walk(fragment.SelectionSet)
				}
			}
		}
	}
	walk(selections)
}

func collectSensitiveValueVariables(field string, value *ast.Value, inChannelAPIKey bool, names map[string]struct{}) {
	if value == nil {
		return
	}

	switch value.Kind {
	case ast.Variable:
		if inChannelAPIKey && field == "key" {
			names[value.Raw] = struct{}{}
		}
	case ast.ListValue:
		for _, child := range value.Children {
			collectSensitiveValueVariables(field, child.Value, inChannelAPIKey, names)
		}
	case ast.ObjectValue:
		isChannelAPIKey := field == "apiKeys" ||
			(value.Definition != nil && value.Definition.Name == "ChannelAPIKeyInput")
		for _, child := range value.Children {
			collectSensitiveValueVariables(child.Name, child.Value, isChannelAPIKey, names)
		}
	}
}

func redactSensitiveVariables(v any) any {
	switch val := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(val))
		for name, item := range val {
			if _, sensitive := sensitiveVariableKeys[strings.ToLower(name)]; sensitive {
				out[name] = redactedVariable
			} else {
				out[name] = redactSensitiveVariables(item)
			}
		}
		return out
	case []any:
		out := make([]any, len(val))
		for i, item := range val {
			out[i] = redactSensitiveVariables(item)
		}
		return out
	default:
		return v
	}
}

type loggingTracer struct{}

var _ interface {
	graphql.HandlerExtension
	graphql.ResponseInterceptor
} = &loggingTracer{}

func (t *loggingTracer) ExtensionName() string {
	return "logging_tracer"
}

func (t *loggingTracer) Validate(schema graphql.ExecutableSchema) error {
	return nil
}

func (t *loggingTracer) InterceptResponse(ctx context.Context, next graphql.ResponseHandler) *graphql.Response {
	if graphql.HasOperationContext(ctx) {
		opCtx := graphql.GetOperationContext(ctx)
		ctx = tracing.WithOperationName(ctx, opCtx.OperationName)

		if log.DebugEnabled(ctx) {
			// The raw query text is intentionally not logged: GraphQL clients
			// may inline sensitive literals (e.g. a channel quota cookie)
			// instead of passing them as variables, so only the operation name
			// and redacted variables are recorded.
			var fragments ast.FragmentDefinitionList
			if opCtx.Doc != nil {
				fragments = opCtx.Doc.Fragments
			}
			log.Debug(ctx, "received graphql request",
				zap.String("operation", opCtx.OperationName),
				zap.Any("variables", redactOperationVariables(opCtx.Operation, fragments, opCtx.Variables)),
			)
		}
	}

	resp := next(ctx)

	// Capture GraphQL errors to context for access logging
	if resp != nil && len(resp.Errors) > 0 {
		for _, gqlErr := range resp.Errors {
			contexts.AddError(ctx, gqlErr)
		}
	}

	return resp
}
