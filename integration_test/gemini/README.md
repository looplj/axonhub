# Gemini Go SDK Integration Tests

This independent Go module uses `google.golang.org/genai`; its current Go requirement is 1.27.4. Tests call the configured endpoint and model and can consume real provider quota. They are not passive production checks.

## Suites

- [qa_simple](qa_simple/): GenerateContent, questions and conversation history.
- [tool_single](tool_single/): tool calls, built-in search and grounding metadata.

Run Go commands from this directory. `go test -v ./qa_simple` selects the Q&A suite; `go test -v ./tool_single` selects tool/search tests. Running `go test -v ./...` exercises all configured cases.

## Configuration

The helpers in `internal/testutil/` load the test API key, `TEST_GEMINI_BASE_URL`, `TEST_MODEL` and trace/thread settings. Select an enabled model supported by the intended test gateway; a historical model name in an example is not a current availability guarantee. Keep credentials out of source, shared logs and documentation.

Requests use `AH-Trace-Id` and `AH-Thread-Id` headers for AxonHub correlation. Validate that the configured base URL actually points to the intended gateway before treating a successful response as an AxonHub integration result.

## Current SDK usage

The Q&A suite calls `helper.Client.Models.GenerateContent(ctx, modelName, contents, config)`, with `[]*genai.Content` and `[]*genai.Part`. HTTP options are merged through the test helper. This SDK client does not require the older GenerativeModel/StartChat/Close pattern; copy examples from the current tests rather than from a different Gemini SDK.

Response checks and content extraction use local test helpers. Tool/search behavior depends on the selected model and channel. A suite's presence does not establish its current live result; this documentation check did not run these tests.
