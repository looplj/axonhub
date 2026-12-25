package orchestrator

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"mime"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"text/template"

	"github.com/tidwall/gjson"
	"github.com/tidwall/sjson"

	"github.com/looplj/axonhub/internal/log"
	"github.com/looplj/axonhub/internal/objects"
	"github.com/looplj/axonhub/llm"
	"github.com/looplj/axonhub/llm/httpclient"
	"github.com/looplj/axonhub/llm/pipeline"
	"github.com/looplj/axonhub/llm/transformer/anthropic"
)

// RenderContext is the context used for rendering override templates.
type RenderContext struct {
	// RequestModel is the model used in the original request.
	RequestModel string `json:"request_model"`
	// Model is the model sent to the LLM service.
	Model string `json:"model"`
	// Metadata is the metadata used in the current request.
	Metadata map[string]string `json:"metadata"`
	// RequestHeader is the filtered request headers used in the current request.
	RequestHeader map[string]string `json:"request_header"`
	// PromptCacheKey is the prompt cache key provided by the original request.
	PromptCacheKey string `json:"prompt_cache_key"`
	// ReasoningEffort is the reasoning effort used in the current request.
	ReasoningEffort string `json:"reasoning_effort"`
}

var overrideTemplateFuncs = template.FuncMap{
	"toJSON": func(value any) (string, error) {
		data, err := json.Marshal(value)
		if err != nil {
			return "", err
		}
		return string(data), nil
	},
	// The matched value is the last argument so these functions also work in
	// pipelines, e.g. {{.Model | regexMatch "^claude-"}}.
	"contains": func(substr, value string) bool {
		return strings.Contains(value, substr)
	},
	"regexMatch": func(pattern, value string) (bool, error) {
		return regexp.MatchString(pattern, value)
	},
	"globMatch": globMatch,
}

func buildRequestHeaderMap(llmReq *llm.Request) map[string]string {
	requestHeaders := make(map[string]string)
	if llmReq == nil || llmReq.RawRequest == nil || llmReq.RawRequest.Headers == nil {
		return requestHeaders
	}

	for key, values := range llmReq.RawRequest.Headers {
		if len(values) == 0 {
			continue
		}

		if httpclient.IsSensitiveHeader(key) {
			continue
		}

		value := values[0]
		canonicalKey := http.CanonicalHeaderKey(key)
		requestHeaders[canonicalKey] = value
		requestHeaders[strings.ToLower(key)] = value
	}

	return requestHeaders
}

func buildRenderContext(llmReq *llm.Request, requestModel string) RenderContext {
	renderCtx := RenderContext{
		RequestModel:    requestModel,
		Model:           llmReq.Model,
		Metadata:        llmReq.Metadata,
		RequestHeader:   buildRequestHeaderMap(llmReq),
		ReasoningEffort: llmReq.ReasoningEffort,
	}
	if llmReq.PromptCacheKey != nil {
		renderCtx.PromptCacheKey = *llmReq.PromptCacheKey
	} else if llmReq.Compact != nil {
		renderCtx.PromptCacheKey = llmReq.Compact.PromptCacheKey
	}

	return renderCtx
}

// renderTemplate renders a Go template string against RenderContext. Returns the original value on error.
func renderTemplate(ctx context.Context, value string, renderCtx RenderContext) string {
	if !strings.Contains(value, "{{") || !strings.Contains(value, "}}") {
		return value
	}

	tmpl, err := template.New("override").Funcs(overrideTemplateFuncs).Parse(value)
	if err != nil {
		log.Warn(ctx, "failed to parse override template",
			log.String("template", value),
			log.Cause(err),
		)

		return value
	}

	var buf bytes.Buffer
	if err := tmpl.Execute(&buf, renderCtx); err != nil {
		log.Warn(ctx, "failed to execute override template", log.String("template", value), log.Cause(err))
		return value
	}

	return buf.String()
}

// renderOverrideValue renders a template string using RenderContext derived from llm.Request.
// It also attempts to parse the result as JSON if it looks like a structured value (object, array) or a number/boolean/null.
func renderOverrideValue(ctx context.Context, value string, renderCtx RenderContext) any {
	rendered := renderTemplate(ctx, value, renderCtx)

	trimmed := strings.TrimSpace(rendered)
	if trimmed == "" {
		return rendered
	}

	firstChar := trimmed[0]
	if firstChar == '{' || firstChar == '[' || (firstChar >= '0' && firstChar <= '9') || firstChar == '-' ||
		trimmed == "true" || trimmed == "false" || trimmed == "null" {
		var jsonVal any
		if json.Unmarshal([]byte(trimmed), &jsonVal) == nil {
			return jsonVal
		}
	}

	return rendered
}

// evaluateCondition renders the condition template and returns true
// if the result (trimmed) equals "true". Empty condition means always execute.
func evaluateCondition(ctx context.Context, condition string, renderCtx RenderContext) bool {
	if condition == "" {
		return true
	}

	rendered := renderTemplate(ctx, condition, renderCtx)

	return strings.TrimSpace(rendered) == "true"
}

// applyOverrideRequestBody creates a middleware that applies channel override operations.
func applyOverrideRequestBody(outbound *PersistentOutboundTransformer) pipeline.Middleware {
	return pipeline.OnRawRequest("override-request-body", func(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
		channel := outbound.GetCurrentChannel()

		ops := channel.GetBodyOverrideOperations()
		if len(ops) == 0 {
			return request, nil
		}

		// Body override operations are implemented with sjson, which silently discards a
		// non-JSON document and rebuilds it as a fresh JSON object. Applying them to a
		// multipart body (image edit/variation, transcription, ...) would replace the whole
		// payload with a tiny JSON object while the Content-Type still advertises the
		// multipart boundary, so the upstream sees a truncated form.
		if !bodyOverrideSupported(request) {
			log.Warn(ctx, "skipping body override operations for non-JSON request body",
				log.String("channel", channel.Name),
				log.Int("channel_id", channel.ID),
				log.String("content_type", requestContentType(request)),
				log.String("api_format", request.APIFormat),
			)

			return request, nil
		}

		llmReq := outbound.state.LlmRequest
		renderCtx := buildRenderContext(llmReq, outbound.state.OriginalModel)
		body := request.Body

		// The outbound body is produced by format transformation, so a field the client
		// sent may not survive it. set_if_absent also consults the original inbound body
		// so such a field still counts as present (see bodyFieldAbsent).
		var originalBody []byte
		if llmReq.RawRequest != nil && gjson.ValidBytes(llmReq.RawRequest.Body) {
			originalBody = llmReq.RawRequest.Body
		}

		hasGeneratedBudget := anthropic.HasCommandCodeGeneratedBudget(request)
		for _, op := range ops {
			if strings.EqualFold(op.Path, "stream") {
				log.Warn(ctx, "stream override parameter ignored",
					log.String("channel", channel.Name),
					log.Int("channel_id", channel.ID),
				)

				continue
			}

			var err error
			var writtenPath string

			body, writtenPath, err = applyBodyOperation(ctx, body, op, renderCtx, originalBody)
			if err != nil {
				log.Warn(ctx, "failed to apply override operation",
					log.String("channel", channel.Name),
					log.String("op", op.Op),
					log.String("path", op.Path),
					log.Cause(err),
				)

				continue
			}

			if hasGeneratedBudget && writtenPath != "" && bodyWriteIncludesThinkingBudget(body, writtenPath) {
				anthropic.ForgetCommandCodeGeneratedBudget(request)
				hasGeneratedBudget = false
			}
		}

		if log.DebugEnabled(ctx) {
			log.Debug(ctx, "applied body override operations",
				log.String("channel", channel.Name),
				log.Int("channel_id", channel.ID),
				log.Any("operations", ops),
				log.String("old_body", string(request.Body)),
				log.String("new_body", string(body)),
			)
		}

		request.Body = body

		return request, nil
	})
}

// requestContentType returns the effective outbound Content-Type, preferring the
// explicit field and falling back to the header.
func requestContentType(request *httpclient.Request) string {
	if request == nil {
		return ""
	}

	if request.ContentType != "" {
		return request.ContentType
	}

	return request.Headers.Get("Content-Type")
}

// bodyOverrideSupported reports whether channel body override operations can safely be
// applied to the outbound request body. Only JSON bodies are patchable: sjson treats any
// non-JSON input as an empty document and returns a freshly built object, which would
// destroy multipart and binary payloads.
func bodyOverrideSupported(request *httpclient.Request) bool {
	if request == nil || len(request.Body) == 0 {
		return false
	}

	contentType := requestContentType(request)
	if contentType != "" {
		mediaType, _, err := mime.ParseMediaType(contentType)
		if err == nil && !isJSONMediaType(mediaType) {
			return false
		}
	}

	return gjson.ValidBytes(request.Body)
}

func isJSONMediaType(mediaType string) bool {
	mediaType = strings.ToLower(mediaType)

	return mediaType == "application/json" ||
		mediaType == "text/json" ||
		strings.HasSuffix(mediaType, "+json")
}

// applyBodyOperation reports the destination of successful scalar or object
// writes even if the new JSON value equals the previous one.
func applyBodyOperation(
	ctx context.Context,
	body []byte,
	op objects.OverrideOperation,
	renderCtx RenderContext,
	originalBody []byte,
) (updated []byte, writtenPath string, err error) {
	if !evaluateCondition(ctx, op.Condition, renderCtx) {
		return body, "", nil
	}

	switch op.Op {
	case objects.OverrideOpSet, objects.OverrideOpSetIfAbsent:
		if op.Op == objects.OverrideOpSetIfAbsent && !bodyFieldAbsent(body, originalBody, op.Path) {
			return body, "", nil
		}
		updated, err = applyBodySet(ctx, body, op, renderCtx)
		writtenPath = op.Path
	case objects.OverrideOpRename, objects.OverrideOpCopy:
		value := gjson.GetBytes(body, op.From)
		if !value.Exists() {
			return body, "", nil
		}

		updated = body
		if op.Op == objects.OverrideOpRename {
			updated, err = sjson.DeleteBytes(body, op.From)
			if err != nil {
				return body, "", err
			}
		}
		updated, err = sjson.SetBytes(updated, op.To, value.Value())
		writtenPath = op.To
	case objects.OverrideOpDelete:
		updated, err = applyBodyDelete(body, op)
	case objects.OverrideOpArrayAppend:
		updated, err = applyBodyArrayInsert(ctx, body, op, renderCtx, arrayInsertAtEnd)
	case objects.OverrideOpArrayPrepend:
		updated, err = applyBodyArrayInsert(ctx, body, op, renderCtx, arrayInsertAtStart)
	case objects.OverrideOpArrayInsert:
		updated, err = applyBodyArrayInsert(ctx, body, op, renderCtx, arrayInsertAtIndex)
	case objects.OverrideOpArrayRemove:
		updated, err = applyBodyArrayRemove(body, op)
	default:
		log.Warn(ctx, "unknown override operation", log.String("op", op.Op))
		return body, "", nil
	}
	return updated, writtenPath, err
}

func bodyWriteIncludesThinkingBudget(body []byte, path string) bool {
	switch path {
	case "thinking", "thinking.budget_tokens":
		return true
	}

	// GJSON can resolve wildcard and escaped keys. Match the destination by
	// offset so a quoted key containing a literal dot cannot mark a budget.
	if !strings.ContainsAny(path, `\:|*?#@`) {
		return false
	}
	if strings.Contains(path, ":") && !isComplexSJSONPath(path) {
		segments := splitPathSegments(path)
		for i, segment := range segments {
			segments[i] = strings.TrimPrefix(segment, ":")
		}
		path = strings.Join(segments, ".")
	}
	target := gjson.GetBytes(body, path)
	if !target.Exists() || target.Index == 0 {
		return false
	}
	for _, key := range []string{"thinking", "thinking.budget_tokens"} {
		if gjson.GetBytes(body, key).Index == target.Index {
			return true
		}
	}
	return false
}

// SJSON treats a leading colon as an object-key prefix only on simple paths.
// Complex paths go to GJSON with the colon intact.
func isComplexSJSONPath(path string) bool {
	for i := 0; i < len(path); i++ {
		switch path[i] {
		case '\\':
			i++
		case '|', '#', '@', '*', '?':
			return true
		}
	}
	return false
}

func applyBodySet(
	ctx context.Context,
	body []byte,
	op objects.OverrideOperation,
	renderCtx RenderContext,
) ([]byte, error) {
	renderedValue := renderOverrideValue(ctx, op.Value, renderCtx)

	if renderedValue == "__AXONHUB_CLEAR__" {
		return sjson.DeleteBytes(body, op.Path)
	}

	// sjson only writes to the first element a query path such as
	// `messages.#.content.#(type=="image_url")` matches, so expand it first.
	targets := expandQueryPath(body, op.Path)

	updated, ok, err := spliceTargets(body, targets, renderedValue)
	if err != nil {
		return body, err
	}

	if !ok {
		// A target without a usable offset (for example a field that does not exist
		// yet) is written by sjson, one path at a time.
		updated = body

		for _, target := range targets {
			updated, err = sjson.SetBytes(updated, target.path, renderedValue)
			if err != nil {
				return body, err
			}
		}
	}

	// Guard against invalid output even when sjson reports a successful write.
	if !gjson.ValidBytes(updated) {
		return body, fmt.Errorf("set at path %q produced invalid JSON", op.Path)
	}

	return updated, nil
}

// pathTarget is a concrete path a set operation writes to, with the value currently
// stored there.
type pathTarget struct {
	path  string
	value gjson.Result
}

// expandQueryPath resolves the `#` and `#(query)` segments of a path against body and
// returns one target per matching element. A path without a `#(query)` segment is
// returned as is, as is a path using the `#(query)#` all-matches form, which sjson cannot
// set. A query path that matches nothing returns no targets.
func expandQueryPath(body []byte, path string) []pathTarget {
	segments := splitPathSegments(path)

	hasQuery := false

	for _, segment := range segments {
		if isQuerySegment(segment) {
			hasQuery = true
		}

		if strings.HasPrefix(segment, "#(") && strings.HasSuffix(segment, ")#") {
			return []pathTarget{{path: path}}
		}
	}

	if !hasQuery {
		return []pathTarget{{path: path}}
	}

	return resolvePathSegments(gjson.ParseBytes(body), nil, segments)
}

func isQuerySegment(segment string) bool {
	return strings.HasPrefix(segment, "#(") && strings.HasSuffix(segment, ")")
}

func resolvePathSegments(node gjson.Result, prefix, rest []string) []pathTarget {
	if len(rest) == 0 {
		return []pathTarget{{path: strings.Join(prefix, "."), value: node}}
	}

	segment := rest[0]
	if segment != "#" && !isQuerySegment(segment) {
		return resolvePathSegments(node.Get(segment), append(slices.Clip(prefix), segment), rest[1:])
	}

	if !node.IsArray() {
		return nil
	}

	var targets []pathTarget

	for index, element := range node.Array() {
		if segment != "#" && !gjson.Get("["+element.Raw+"]", segment).Exists() {
			continue
		}

		next := append(slices.Clip(prefix), strconv.Itoa(index))
		targets = append(targets, resolvePathSegments(element, next, rest[1:])...)
	}

	return targets
}

// spliceTargets replaces every target's current value in body with value in a single
// pass, instead of rewriting the whole body once per target. It reports false, without
// touching body, when a target has no verifiable offset or the targets overlap.
func spliceTargets(body []byte, targets []pathTarget, value any) ([]byte, bool, error) {
	if len(targets) == 0 {
		return body, true, nil
	}

	// Format the value exactly as sjson would, once.
	formatted, err := sjson.SetBytes([]byte("[null]"), "0", value)
	if err != nil {
		return nil, false, err
	}

	replacement := gjson.GetBytes(formatted, "0").Raw

	spans := make([][2]int, 0, len(targets))

	for _, target := range targets {
		start, raw := target.value.Index, target.value.Raw
		if start <= 0 || raw == "" || start+len(raw) > len(body) || string(body[start:start+len(raw)]) != raw {
			return nil, false, nil
		}

		spans = append(spans, [2]int{start, start + len(raw)})
	}

	slices.SortFunc(spans, func(a, b [2]int) int { return a[0] - b[0] })

	out := make([]byte, 0, len(body)+len(spans)*len(replacement))
	last := 0

	for _, span := range spans {
		if span[0] < last {
			return nil, false, nil
		}

		out = append(out, body[last:span[0]]...)
		out = append(out, replacement...)
		last = span[1]
	}

	return append(out, body[last:]...), true, nil
}

// splitPathSegments splits a gjson path at its unescaped dots, keeping dots, quotes and
// parentheses inside a `#(query)` segment intact.
func splitPathSegments(path string) []string {
	return splitPathSegmentsWithOptions(path, false)
}

// splitDeletePathSegments also protects legacy GJSON `#[query]` segments so
// delete normalization cannot rewrite wildcards or dots within the query.
func splitDeletePathSegments(path string) []string {
	return splitPathSegmentsWithOptions(path, true)
}

func splitPathSegmentsWithOptions(path string, legacyQueries bool) []string {
	var (
		segments     []string
		start        int
		depth        int
		bracketDepth int
		quoted       bool
	)

	for i := 0; i < len(path); i++ {
		switch c := path[i]; {
		case c == '\\':
			i++
		case c == '"' && (depth > 0 || bracketDepth > 0):
			quoted = !quoted
		case quoted:
		case c == '[' && legacyQueries && (bracketDepth > 0 || startsLegacyPathQuery(path, i)):
			bracketDepth++
		case c == ']' && bracketDepth > 0:
			bracketDepth--
		case c == '(':
			depth++
		case c == ')' && depth > 0:
			depth--
		case c == '.' && depth == 0 && bracketDepth == 0:
			segments = append(segments, path[start:i])
			start = i + 1
		}
	}

	return append(segments, path[start:])
}

func startsLegacyPathQuery(path string, bracket int) bool {
	if bracket == 0 || path[bracket-1] != '#' {
		return false
	}

	backslashes := 0
	for i := bracket - 2; i >= 0 && path[i] == '\\'; i-- {
		backslashes++
	}

	return backslashes%2 == 0
}

func bodyFieldAbsent(body, originalBody []byte, path string) bool {
	existing := gjson.GetBytes(body, path)
	if existing.Exists() || existing.Raw == "null" {
		return false
	}

	// An inbound field can disappear during conversion. It still counts as present.
	original := gjson.GetBytes(originalBody, path)
	return !original.Exists() && original.Raw != "null"
}

// normalizeDeleteArrayWildcards translates standalone dot-star path components
// to the bracket wildcard syntax used by body deletion. Escaped stars and stars
// inside queries remain literal.
func normalizeDeleteArrayWildcards(path string) string {
	segments := splitDeletePathSegments(path)
	if !slices.Contains(segments, "*") {
		return path
	}

	var normalized strings.Builder
	normalized.Grow(len(path) + 2)
	for index, segment := range segments {
		if segment == "*" {
			if index == 1 && segments[0] == "" {
				// Preserve a leading empty object key: .*.field is equivalent
				// to .[*].field, not to the root-array path [*].field.
				normalized.WriteByte('.')
			}
			normalized.WriteString("[*]")
			continue
		}
		if index > 0 {
			normalized.WriteByte('.')
		}
		normalized.WriteString(segment)
	}

	return normalized.String()
}

func applyBodyDelete(body []byte, op objects.OverrideOperation) ([]byte, error) {
	op.Path = normalizeDeleteArrayWildcards(op.Path)
	return applyBodyDeleteNormalized(body, op)
}

func applyBodyDeleteNormalized(body []byte, op objects.OverrideOperation) ([]byte, error) {
	for i := 0; i < len(op.Path); i++ {
		if op.Path[i] == '\\' {
			i++
			continue
		}

		if !strings.HasPrefix(op.Path[i:], "[*]") {
			continue
		}

		rest := op.Path[i+3:]
		if rest != "" && rest[0] != '.' && !strings.HasPrefix(rest, "[*]") {
			continue
		}

		prefix := op.Path[:i]
		array := gjson.ParseBytes(body)
		if prefix != "" {
			array = gjson.GetBytes(body, prefix)
		}

		if !array.IsArray() {
			return body, nil
		}

		// Delete within each item's raw JSON, then replace the array once.
		// This avoids copying the full request body for every array element.
		rebuilt := make([]byte, 0, len(array.Raw))
		rebuilt = append(rebuilt, '[')
		changed := false
		if rest == "" {
			changed = len(array.Array()) > 0
		} else {
			relative := op
			// Keep a concrete index before the suffix so empty path segments
			// retain their meaning, including the distinction between .[*] and [*].
			relative.Path = "0" + rest

			for index, item := range array.Array() {
				raw := make([]byte, 0, len(item.Raw)+2)
				raw = append(raw, '[')
				raw = append(raw, item.Raw...)
				raw = append(raw, ']')
				updated, err := applyBodyDeleteNormalized(raw, relative)
				if err != nil {
					return body, err
				}

				changed = changed || !bytes.Equal(raw, updated)
				if index > 0 {
					rebuilt = append(rebuilt, ',')
				}
				rebuilt = append(rebuilt, gjson.GetBytes(updated, "0").Raw...)
			}
		}
		rebuilt = append(rebuilt, ']')

		if !changed {
			return body, nil
		}
		if prefix == "" {
			return rebuilt, nil
		}

		return sjson.SetRawBytes(body, prefix, rebuilt)
	}

	return sjson.DeleteBytes(body, op.Path)
}

type arrayInsertMode int

const (
	arrayInsertAtStart arrayInsertMode = iota
	arrayInsertAtEnd
	arrayInsertAtIndex
)

// applyBodyArrayInsert inserts one or more values into an array at the requested position.
// Behavior:
//   - If the rendered value is a JSON array and op.Splat is nil or true, its elements are
//     spread into the target array. Set Splat=false to insert the array as a single nested element.
//   - When the target path does not exist, a new array is created with the value(s).
//   - When the target path exists but is not an array, an error is returned.
//   - For arrayInsertAtIndex, op.Index is required and may be negative (counted from the end).
//     Out-of-range indexes are clamped to [0, len].
func applyBodyArrayInsert(
	ctx context.Context,
	body []byte,
	op objects.OverrideOperation,
	renderCtx RenderContext,
	mode arrayInsertMode,
) ([]byte, error) {
	if op.Path == "" {
		return body, fmt.Errorf("array op requires a path")
	}

	rendered := renderOverrideValue(ctx, op.Value, renderCtx)

	splat := true
	if op.Splat != nil {
		splat = *op.Splat
	}

	var toInsert []any

	if arr, ok := rendered.([]any); ok && splat {
		toInsert = arr
	} else {
		toInsert = []any{rendered}
	}

	existing := gjson.GetBytes(body, op.Path)
	if !existing.Exists() {
		// Create a new array at the path. For arrayInsertAtIndex with a non-zero index,
		// the position is effectively clamped to 0 since the array is empty.
		return sjson.SetBytes(body, op.Path, toInsert)
	}

	if !existing.IsArray() {
		return body, fmt.Errorf("path %q is not an array", op.Path)
	}

	var current []any
	if err := json.Unmarshal([]byte(existing.Raw), &current); err != nil {
		return body, fmt.Errorf("decode array at %q: %w", op.Path, err)
	}

	var pos int

	switch mode {
	case arrayInsertAtStart:
		pos = 0
	case arrayInsertAtEnd:
		pos = len(current)
	case arrayInsertAtIndex:
		if op.Index == nil {
			return body, fmt.Errorf("array_insert requires an index")
		}

		pos = *op.Index
		if pos < 0 {
			pos = len(current) + pos
		}

		if pos < 0 {
			pos = 0
		}

		if pos > len(current) {
			pos = len(current)
		}
	}

	merged := make([]any, 0, len(current)+len(toInsert))
	merged = append(merged, current[:pos]...)
	merged = append(merged, toInsert...)
	merged = append(merged, current[pos:]...)

	return sjson.SetBytes(body, op.Path, merged)
}

// applyBodyArrayRemove removes array items whose relative match path equals the configured value.
func applyBodyArrayRemove(body []byte, op objects.OverrideOperation) ([]byte, error) {
	if op.Path == "" {
		return body, fmt.Errorf("array_remove requires a path")
	}

	if op.Match == nil {
		return body, fmt.Errorf("array_remove requires a match")
	}

	if strings.TrimSpace(op.Match.Path) == "" {
		return body, fmt.Errorf("array_remove requires a match path")
	}

	if strings.TrimSpace(op.Match.Eq) == "" {
		return body, fmt.Errorf("array_remove requires a match eq value")
	}

	existing := gjson.GetBytes(body, op.Path)
	if !existing.Exists() {
		return body, nil
	}

	if !existing.IsArray() {
		return body, fmt.Errorf("path %q is not an array", op.Path)
	}

	matchEq := strings.TrimSpace(op.Match.Eq)
	items := existing.Array()
	kept := make([]json.RawMessage, 0, len(items))
	for _, item := range items {
		result := gjson.GetBytes([]byte(item.Raw), op.Match.Path)
		if result.Exists() && result.String() == matchEq {
			continue
		}

		kept = append(kept, json.RawMessage([]byte(item.Raw)))
	}

	return sjson.SetBytes(body, op.Path, kept)
}

func applyOverrideOperationToHeaders(
	ctx context.Context,
	headers http.Header,
	op objects.OverrideOperation,
	renderCtx RenderContext,
) {
	if !evaluateCondition(ctx, op.Condition, renderCtx) {
		return
	}

	switch op.Op {
	case objects.OverrideOpSet:
		renderedValue := renderTemplate(ctx, op.Value, renderCtx)
		// For backward compatibility, we still support "__AXONHUB_CLEAR__" to clear the header.
		if renderedValue == "__AXONHUB_CLEAR__" {
			headers.Del(op.Path)
			return
		}

		headers.Set(op.Path, renderedValue)
	case objects.OverrideOpDelete:
		headers.Del(op.Path)
	case objects.OverrideOpRename:
		values := headers.Values(op.From)
		if len(values) == 0 {
			return
		}

		headers.Del(op.From)

		for _, v := range values {
			headers.Add(op.To, v)
		}
	case objects.OverrideOpCopy:
		values := headers.Values(op.From)
		for _, v := range values {
			headers.Add(op.To, v)
		}
	default:
		log.Warn(ctx, "unknown header override operation",
			log.String("op", op.Op),
		)
	}
}

// applyOverrideRequestHeaders creates a middleware that applies channel override headers.
func applyOverrideRequestHeaders(outbound *PersistentOutboundTransformer) pipeline.Middleware {
	return pipeline.OnRawRequest("override-request-headers", func(ctx context.Context, request *httpclient.Request) (*httpclient.Request, error) {
		channel := outbound.GetCurrentChannel()
		if channel == nil {
			return request, nil
		}

		overrideHeaders := channel.GetHeaderOverrideOperations()
		if len(overrideHeaders) == 0 {
			return request, nil
		}

		if request.Headers == nil {
			request.Headers = make(http.Header)
		}

		llmReq := outbound.state.LlmRequest
		renderCtx := buildRenderContext(llmReq, outbound.state.OriginalModel)

		for _, op := range overrideHeaders {
			applyOverrideOperationToHeaders(ctx, request.Headers, op, renderCtx)
		}

		return request, nil
	})
}
