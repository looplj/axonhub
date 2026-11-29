# OpenAI SDK Integration Tests

This independent Go module contains live-provider integration suites. Chat Completions cases are under `chat/`; Responses cases are under `responses/`. Configure a dedicated test instance and model before running tests, since requests may consume provider quota and persist request logs.

## Current layout

| Suite | Cases |
|---|---|
| [Chat](chat/) | [Q&A](chat/qa_simple/), [single tool](chat/tool_single/), [multiple tools](chat/tool_multiple/), [streaming](chat/streaming/), [conversation](chat/conversation/), [trace](chat/trace_multiple_requests/), [thread](chat/thread_multiple_traces/), [load balance](chat/load_balance/) |
| [Responses](responses/) | [Q&A](responses/qa_simple/), [single tool](responses/tool_single/), [streaming](responses/streaming/), [conversation](responses/conversation/), [trace](responses/trace_multiple_requests/), [thread](responses/thread_multiple_traces/) |

Run Go commands from this directory and follow its `go.mod` toolchain requirement. Choose the precise suite, for example `go test -v ./chat/qa_simple` or `go test -v ./responses/streaming`. Use `go test -v ./...` only when the entire configured live suite is intended.

## Configuration and tracing

Test helpers read endpoint, model and authentication configuration from the environment; inspect `internal/testutil/` for current defaults and required names. Keep API keys outside documentation, source changes and shared logs. Ensure the selected endpoint is the intended AxonHub test gateway rather than assuming an OpenAI default exercises AxonHub.

Trace/thread suites validate propagation of `AH-Trace-Id` and `AH-Thread-Id` across their configured calls. Individual case READMEs describe expected behavior; the presence of a suite does not establish a passing run against production. This documentation check did not run live-provider tests.
