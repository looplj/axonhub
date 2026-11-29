# Architecture

## Pattern Overview

**Overall:** A provider-agnostic AI gateway layered as an Fx-wired service graph. Provider-compatible HTTP endpoints and an admin GraphQL API feed a single unified LLM request model; an ordered middleware pipeline applies policy, selects a channel, and a transformer serializes the request into a provider protocol. Responses are normalized back to the client protocol and persisted for tracing, cost, and quota. An embedded React SPA provides the admin console.

**Key Characteristics:**
- Nine Go modules: the repository root (server, business logic, Ent and frontend host), `llm/` (transport-agnostic transformer and pipeline library), `cmd/axonhub-desktop/` (desktop app), `cmd/schema/` and `cmd/pack-plugin/` (tools), `integration_test/anthropic/`, `integration_test/gemini/` and `integration_test/openai/` (integration suites), and `examples/openapi/` (example client). Run module-specific commands from the corresponding module directory.
- One unified model (`llm/model.go`, `llm/completion.go`, `llm/embedding.go`, `llm/image.go`, `llm/video.go`, `llm/rerank.go`) is the pivot: every inbound protocol parses into it, and every outbound provider serializes from it.
- Middleware is the extension point (`llm/pipeline/middleware.go`); the orchestrator assembles a fixed, ordered list once per request.
- Two independent retry axes: same-channel retry (`ChannelRetryable`) and cross-channel failover (`Retryable`), decided in `llm/pipeline/pipeline.go`.
- Ent privacy plus a single authorization principal per request (`internal/authz/`) enforce data scoping; the scope vocabulary lives in `internal/scopes/scopes.go`.
- GraphQL serves the admin console (`internal/server/gql/`) and the public OpenAPI API (`internal/server/gql/openapi/`); gqlgen/entgql generate both.
- Uber Fx wires everything; each subsystem exposes a `Module` (usually `fx_module.go`) that the root graph composes in `internal/server/server.go`.
- The React SPA is embedded into the binary and served for any unmatched route (`internal/server/static/embed.go`).

## Layers

**Bootstrap & Configuration:**
- Purpose: Parse the process entry point, load YAML/env configuration, construct the Fx graph, and manage lifecycle (PID file, metrics provider, config reload, stale-request cleanup).
- Location: `cmd/axonhub/main.go`, `conf/`, `internal/server/server.go`, `internal/build/`
- Contains: CLI subcommands (`reload`, `config preview|validate|get`, `version`, `help`, `build-info`), the Viper loader (`conf/conf.go`), the `conf.Config` aggregate, and `server.Run`/`server.New`.
- Depends on: all Fx modules (`dependencies`, `scheduler`, `biz`, `orchestrator`, `backup`, `video_storage`, `api`).
- Used by: the `cmd/axonhub` binary and CLI tooling.

**HTTP Transport & Routing:**
- Purpose: Terminate HTTP, apply cross-cutting middleware, and register every route group.
- Location: `internal/server/routes.go`, `internal/server/middleware/`
- Contains: Gin engine setup and trusted-proxy handling (`internal/server/server.go`), route groups (public, unsecured admin, JWT admin, admin GraphQL, OpenAPI GraphQL, provider APIs, Codex compatibility in `internal/server/codex_routes.go`), CORS, and middleware (recovery, access log, ent client, tracing, metrics, timeout, auth, strict API-key config, project, thread, trace, IP access control, IP blocklist, response headers, header handling).
- Depends on: `internal/server/api`, `internal/server/gql`, `internal/server/static`, `internal/server/biz` services.
- Used by: external clients and the embedded SPA.

**API Surface:**
- Purpose: Adapt each client-facing protocol to the orchestrator and render responses.
- Location: `internal/server/api/` (REST/provider adapters), `internal/server/gql/` (admin GraphQL), `internal/server/gql/openapi/` (public OpenAPI GraphQL)
- Contains: OpenAI (`openai.go`), Anthropic (`anthropic.go`), Gemini (`gemini.go`), Doubao (`doubao.go`), AI SDK (`aisdk.go`), Jina (`jina.go`), TypeSafe/SystemOne (`typesafe.go`), Codex (`codex.go`), Codex compatibility (`codex_compatibility.go`), xAI (`xai.go`), Claude Code (`claudecode.go`), Antigravity (`antigravity.go`), Copilot (`copilot.go`), Playground (`playground.go`), System/Auth/Invitation/OIDC handlers, SSE encoding (`sse_encoder.go`, `sse_stream_reader.go`), Responses HTTP/WebSocket plumbing (`responses_websocket.go`, `responses_websocket_budget.go`, `responses_stream.go`), and error translation (`error.go`).
- Depends on: `internal/server/orchestrator`, `internal/server/biz`, the `llm/` package.
- Used by: `internal/server/routes.go`.

**Orchestration:**
- Purpose: Own the per-request pipeline: build state, select an inbound transformer, assemble middlewares, drive the pipeline, and persist outcomes.
- Location: `internal/server/orchestrator/`
- Contains: `orchestrator.go` (pipeline assembly), `inbound.go`/`outbound.go`/`transformer.go` (persistent transformers), `request.go`/`request_execution.go` (persistence), `retry.go`, `state.go`, `quota.go`, `model_access.go`, `model_mapper.go`, `override.go`, `prompt.go`/`prompt_protecter.go`, `performance.go`, `model_circuit_breaker.go`, Responses continuation/attempt/capture (`responses_session.go`, `responses_attempt.go`, `responses_capture.go`, `responses_effective_body.go`, `responses_health.go`, `raw_stream_queue.go`), request/rate-limit tracking, live streaming, and candidate-selector/load-balancer code.
- Depends on: `internal/server/biz`, `llm/pipeline`, `llm/transformer`, `llm/httpclient`.
- Used by: `internal/server/api` and `internal/server/gql`.

**Transformation & Pipeline (`llm/` module):**
- Purpose: Provide the protocol-independent execution core: unified model, transformer interfaces, executor, retry loop, streaming, and provider adapters.
- Location: `llm/`, `llm/pipeline/`, `llm/transformer/`, `llm/httpclient/`, `llm/streams/`
- Contains: the unified model (`llm/*.go`), `transformer.Inbound`/`transformer.Outbound` (`llm/transformer/interfaces.go`), the pipeline and middleware contracts (`llm/pipeline/pipeline.go`, `llm/pipeline/middleware.go`), the executor interface (`llm/pipeline/executor.go`), per-provider transformers (`llm/transformer/<provider>/`), the Responses HTTP/WebSocket protocol codec and pooled executor (`llm/transformer/openai/responses/protocol_codec.go`, `websocket_executor.go`), shared continuation/lane primitives (`llm/transformer/shared/responses_continuation.go`, `responses_lane.go`), the HTTP client and streaming decoder (`llm/httpclient/`), stream combinators (`llm/streams/`), and OAuth/credential helpers (`llm/oauth/`, `llm/auth/`).
- Depends on: the Go standard library and provider-specific SDK/auth helpers only; it does not import the root module.
- Used by: `internal/server/orchestrator`, `internal/server/biz/channel_llm.go`, and tests.

**Business Services:**
- Purpose: Hold domain logic and state shared by API handlers, GraphQL resolvers, and the orchestrator.
- Location: `internal/server/biz/`
- Contains: channel lifecycle, endpoint/transport normalization (`channel_endpoint*.go`), and pricing with model-library fallback (`channel*.go`, `channel_price.go`), model fetching/routability, API keys and profiles, auth, projects/users/roles/invitations, requests and executions, traces/threads, usage logs and cost calculation, quota and provider quota, prompts and prompt-protection rules, data storage, catalog, Codex compatibility settings and upstream catalog (`system_codex.go`, `codex_catalog.go`), OIDC, system settings, and webhook notification.
- Depends on: `internal/ent`, `internal/objects`, `internal/pkg/*`, `llm/`.
- Used by: `internal/server/api`, `internal/server/gql`, `internal/server/orchestrator`, `internal/server/backup`, `internal/server/gc`.

**Persistence:**
- Purpose: Define and access the data model.
- Location: `internal/ent/`
- Contains: schema definitions (`internal/ent/schema/*.go`), generated clients/queries/mutations per entity, privacy rules (`internal/ent/privacy/`), hooks/interceptors (`internal/ent/hook/`, `internal/ent/intercept/`), migrations (`internal/ent/migrate/`), and gqlgen integration (`internal/ent/gql_*.go`).
- Entities: `apikey`, `apikeyprofiletemplate`, `channel`, `channelmodelprice`, `channelmodelpriceversion`, `channeloverridetemplate`, `channelprobe`, `datastorage`, `invitation`, `model`, `oidcidentity`, `project`, `prompt`, `promptprotectionrule`, `providerquotastatus`, `request`, `requestexecution`, `role`, `system`, `thread`, `trace`, `usagelog`, `user`, `userproject`, `userrole`.
- Depends on: `internal/ent/schema/schematype`, `internal/objects`, `internal/scopes`.
- Used by: `internal/server/biz` and all persistence-aware layers.

**Authorization & Scopes:**
- Purpose: Enforce who may read or write which data, once per request.
- Location: `internal/authz/`, `internal/scopes/`, `internal/scopes/policy.go`
- Contains: principal types System/User/APIKey/Plugin and the internal Test principal, with set-once semantics (`internal/authz/principal.go`), controlled privacy bypass (`internal/authz/bypass.go`), scope decisions (`internal/authz/scope.go`), and the scope registry (`internal/scopes/scopes.go`). Plugin scope checks use installation grants and delegated user authority; a Plugin cannot use the ordinary system bypass.
- Depends on: `internal/ent/privacy`, context.
- Used by: middleware, services, GraphQL resolvers, and background workers.

**Cross-Cutting Infrastructure:**
- Purpose: Shared primitives used across layers.
- Location: `internal/log/`, `internal/metrics/`, `internal/tracing/`, `internal/dumper/`, `internal/contexts/`, `internal/pkg/`
- Contains: structured logging with a slog bridge (`internal/log/`), OpenTelemetry metrics (`internal/metrics/`), trace/thread header extraction (`internal/tracing/`), error-time data dumping (`internal/dumper/`), typed request context containers (`internal/contexts/`), and utilities (`internal/pkg/xcache`, `xcontext`, `xerrors`, `xjson`, `xredis`, `sqlite`, `watcher`, `chunkbuffer`, `ringbuffer`, `xtime`, `xurl`, `xmap`, `xregexp`, `xfile`).
- Depends on: third-party observability/storage libraries.
- Used by: every layer.

**Background Processing:**
- Purpose: Long-running and scheduled work outside the request path.
- Location: `internal/server/scheduler/`, `internal/server/gc/`, `internal/server/backup/`, `internal/server/video_storage/`
- Contains: a named-task cron scheduler (`internal/server/scheduler/scheduler.go`), GC of expired requests/executions/traces/threads/usage logs/probes/data storages (`internal/server/gc/gc.go`), manual and automatic backup/restore (`internal/server/backup/`), and async video task polling (`internal/server/video_storage/worker.go`).
- Depends on: `internal/server/biz` services, `internal/ent`.
- Used by: Fx lifecycle hooks and GraphQL mutations.

**Frontend SPA:**
- Purpose: Admin console served from the Go binary.
- Location: `frontend/`
- Contains: file-based routes (`frontend/src/routes/`), feature modules (`frontend/src/features/`), shared components (`frontend/src/components/`), GraphQL client (`frontend/src/gql/`), Zustand stores (`frontend/src/stores/`), hooks (`frontend/src/hooks/`), i18n locales (`frontend/src/locales/`), and unit/E2E tests (`frontend/tests/`, `*.test.mjs`).
- Depends on: the admin REST and GraphQL APIs over `/admin`, `/openapi`, and `/v1` (proxied in dev by `frontend/vite.config.ts`).
- Used by: browser clients; the built output is embedded via `internal/server/static/embed.go`.

## Data Flow

**Unified LLM Request** (chat completions, responses, messages, Gemini, embeddings, images, video, audio, decisions, rerank):

1. Gin matches a provider route group and runs middleware (IP blocklist, API-key/JWT/Gemini-key auth, or the Codex compatibility gate with strict API-key auth, source, response headers, thread, trace) — `internal/server/routes.go`, `internal/server/codex_routes.go`, `internal/server/middleware/`.
2. The handler decodes the client payload into an `httpclient.Request`, tags the request source, and invokes the orchestrator — `internal/server/api/openai.go`, `internal/server/api/anthropic.go`, `internal/server/api/gemini.go`.
3. `ChatCompletionOrchestrator.Process` builds a `PersistenceState`, derives the routing/retry policy, creates `PersistentInboundTransformer`/`PersistentOutboundTransformer`, seeds the Responses continuation/lane context, and appends the ordered middleware list — `internal/server/orchestrator/orchestrator.go`, `internal/server/orchestrator/state.go`, `internal/server/orchestrator/transformer.go`, `internal/server/orchestrator/responses_session.go`.
4. `pipeline.Process` calls `Inbound.TransformRequest` to produce an `llm.Request`, then runs `OnInboundLlmRequest` middlewares forward — `llm/pipeline/pipeline.go`.
5. Inbound middlewares enforce quota, apply auto reasoning effort, check API-key model access, map the model name, select channel/model candidates (with provider-quota awareness), inject prompts, protect prompts, capture pass-through responses, and persist the request — `internal/server/orchestrator/orchestrator.go` plus `quota.go`, `model_access.go`, `model_mapper.go`, `select_candidates.go`, `prompt.go`, `prompt_protecter.go`, `pass_through*.go`, `request.go`.
6. For each attempt, `PersistentOutboundTransformer` supplies the selected channel; the channel's outbound transformer builds a provider `httpclient.Request`; raw-request middlewares apply pass-through, overrides, Responses transport/continuation body reconciliation, transport finalization, performance recording, circuit breaking, execution persistence, live preview, channel admission, RPM admission, and rate-limit tracking — `internal/server/orchestrator/outbound.go`, `override.go`, `responses_effective_body.go`, `responses_attempt.go`, `performance.go`, `model_circuit_breaker.go`, `request_execution.go`, `live_streaming.go`, `channel_limiter.go`, `rate_limit_admission.go`, `rate_limit_tracking.go`.
7. The `Executor` sends the HTTP request; the pipeline streams the response when requested, auto-aggregates when the client asked for non-streaming but the provider streams, or reads a plain non-streaming body — `internal/server/dependencies/executors.go`, `llm/httpclient/client.go`, `llm/pipeline/stream.go`, `llm/pipeline/non_streaming.go`. Responses WebSocket upstreams instead use the pooled connection executor in `llm/transformer/openai/responses/websocket_executor.go`.
8. On failure the pipeline classifies the error and retries: same-channel first via `ChannelRetryable.CanRetry`/`PrepareForRetry`, then cross-channel via `Retryable.HasMoreChannels`/`NextChannel` — `llm/pipeline/pipeline.go`, `internal/server/orchestrator/retry.go`.
9. Response middlewares run in reverse on the way out; the outbound transformer yields an `llm.Response`, the inbound transformer renders the client protocol (JSON or SSE), and usage/cost is written — `llm/pipeline/middleware.go`, `internal/server/api/sse_encoder.go`, `internal/server/biz/usage_log.go`, `internal/server/biz/cost_calc.go`.

**Admin GraphQL:**

1. `POST /admin/graphql` authenticates JWT or a service-account API key (read-only for service accounts) and sets the project — `internal/server/routes.go`, `internal/server/middleware/auth.go`.
2. gqlgen dispatches to resolvers; directives and ent privacy apply scope decisions — `internal/server/gql/graphql.go`, `internal/server/gql/*.resolvers.go`.
3. Resolvers call `internal/server/biz` services; entgql-generated types map entities to GraphQL — `internal/server/gql/generated.go`, `internal/server/gql/models_gen.go`.

**Public OpenAPI GraphQL:**

1. `POST /openapi/v1/graphql` authenticates an API key and enforces the IP blocklist — `internal/server/routes.go`.
2. The OpenAPI schema and resolvers expose client-facing operations — `internal/server/gql/openapi/openapi.graphql`, `internal/server/gql/openapi/openapi.resolvers.go`.

**Background Tasks:**

1. Fx lifecycle hooks register scheduled tasks at startup — `internal/server/server.go`, `internal/server/biz/fx_module.go`.
2. `scheduler.Scheduler` runs named cron tasks — `internal/server/scheduler/scheduler.go`.
3. Registered producers include channel performance/model sync/probing, data-storage maintenance, provider-quota refresh, prompt and catalog maintenance, GC, auto-backup, and video-task polling — `internal/server/gc/gc.go`, `internal/server/backup/autobackup.go`, `internal/server/video_storage/worker.go`, `internal/server/biz/channel*.go`.

## Key Abstractions

**Inbound / Outbound Transformer:**
- Purpose: Convert between a client/provider wire protocol and the unified LLM model in both directions.
- Location: `llm/transformer/interfaces.go`; implementations under `llm/transformer/<provider>/`
- Pattern: Adapter pair. `Inbound` implements `TransformRequest`, `TransformResponse`, `TransformStream`, `TransformError`, `AggregateStreamChunks`; `Outbound` adds `APIFormat()` and mirrors those methods. Optional capability interfaces extend behavior: `PassThroughBodyPolicy`, `TransportRequestFinalizer`, `VideoTaskOutbound`.

**Pipeline & Middleware:**
- Purpose: Execute a request across attempts with retry and ordered hooks.
- Location: `llm/pipeline/pipeline.go`, `llm/pipeline/middleware.go`
- Pattern: Chain of Responsibility with a retry loop. `Middleware` observes request/response/stream/error at inbound and outbound boundaries; `OnInboundLlmRequest` and `OnOutboundRawRequest` run forward, while response/stream/error hooks run in reverse. `OutboundLlmRequestMiddleware` optionally runs once per outbound attempt after the API format is chosen.

**Executor:**
- Purpose: Send a finalized `httpclient.Request` and return a response or stream.
- Location: `llm/pipeline/executor.go`, `internal/server/dependencies/executors.go`
- Pattern: Strategy. Channels may supply a decorator through `ChannelCustomizedExecutor.CustomizeExecutor` (for example Bedrock/Vertex auth and event handling in `llm/bedrock/`, `llm/vertex/`).

**Orchestrator & Persistent Transformers:**
- Purpose: Bind per-request state to the transformer interfaces so middleware can read/update the same request, channel, and consumer.
- Location: `internal/server/orchestrator/orchestrator.go`, `internal/server/orchestrator/inbound.go`, `internal/server/orchestrator/outbound.go`, `internal/server/orchestrator/transformer.go`
- Pattern: Decorator around the channel's transformers, backed by shared `PersistenceState`.

**PersistenceState:**
- Purpose: The single mutable state object threaded through the pipeline.
- Location: `internal/server/orchestrator/state.go`
- Holds: API key, request/execution records, selected channel/model candidates, performance metrics, candidate selector, load balancers, routing/retry policy, model mapper, proxy, and current candidate index.

**Candidate Selection & Load Balancing:**
- Purpose: Choose which channel/model serves a request and in what order.
- Location: `internal/server/orchestrator/candidates*.go`, `internal/server/orchestrator/select_candidates.go`, `internal/server/orchestrator/load_balancer.go`, `internal/server/orchestrator/lb_strategy_*.go`
- Pattern: `CandidateSelector` decorators (selected-channel, sticky trace/thread via `LoadBalancedSelector`, API-key-profile filtering) produce a candidate list; `LoadBalanceStrategy` implementations (`Score`/`ScoreWithDebug`) are composed into named `LoadBalancer`s (adaptive, failover, circuit-breaker, round-robin).

**Business Service:**
- Purpose: Encapsulate one domain area behind a constructor-injected struct.
- Location: `internal/server/biz/*.go`
- Pattern: Plain struct with a `NewXxxService` constructor registered in `internal/server/biz/fx_module.go`; services may register scheduled tasks and lifecycle hooks.

**Ent Schema & Privacy:**
- Purpose: Declarative data model with row-level authorization.
- Location: `internal/ent/schema/`, `internal/ent/privacy/`, `internal/authz/`
- Pattern: Ent mixins (`TimeMixin`, `SoftDeleteMixin`) plus privacy rules; business code must not call `privacy.Allow` directly — it uses `authz.WithBypassPrivacy`/`RunWithBypass` and scope decisions.

**Object Storage:**
- Purpose: Persist request/response payloads to pluggable storage.
- Location: `internal/server/biz/data_storage.go`, `internal/server/biz/objectstore.go`, `internal/server/biz/objectstore_s3.go`
- Pattern: Backend-agnostic store selected per `DataStorage` entity.

## Entry Points

**Process CLI:**
- Location: `cmd/axonhub/main.go`
- Triggers: invoking the `axonhub` binary.
- Responsibilities: Dispatch subcommands (`reload`, `config <preview|validate|get>`, `version`, `help`, `build-info`) or start the server via `server.Run`; manage the PID file, metrics provider startup, stale-processing cleanup, and SIGHUP config reload.

**HTTP Server:**
- Location: `internal/server/server.go` (`New`, `Run`, `Shutdown`)
- Triggers: Fx `OnStart` hook in `cmd/axonhub/main.go`.
- Responsibilities: Configure Gin mode and trusted proxies, set multipart memory, install recovery, run the listener with read/write timeouts.

**Route Registration:**
- Location: `internal/server/routes.go` (`SetupRoutes`)
- Triggers: `fx.Invoke(SetupRoutes)` in `internal/server/server.go`.
- Responsibilities: Mount middleware and every route group, including the embedded frontend fallback (`server.NoRoute(static.Handler())`).

**Admin GraphQL Handler:**
- Location: `internal/server/gql/graphql.go`
- Triggers: `POST /admin/graphql`.
- Responsibilities: Build the gqlgen server, apply auth/scope directives, dispatch resolvers.

**Public OpenAPI GraphQL Handler:**
- Location: `internal/server/gql/openapi/graphql.go`
- Triggers: `POST /openapi/v1/graphql`, `GET /openapi/v1/playground`.
- Responsibilities: Serve the API-key-authenticated public schema.

**Frontend Application:**
- Location: `frontend/src/main.tsx`, `frontend/src/routes/`
- Triggers: browser load of the served SPA.
- Responsibilities: Bootstrap React Query, TanStack Router, theme/font/search providers, i18n, and stale-chunk recovery.

**Schema Tool:**
- Location: `cmd/schema/main.go`
- Triggers: `make generate-schema`.
- Responsibilities: Reflect `conf.Config` into JSON Schema.

## Error Handling

**Strategy:** Return wrapped Go errors up the call stack and classify them at the pipeline boundary; never panic in request paths (a recovery middleware guards HTTP).

- The pipeline recognizes sentinel errors to control retry and stop conditions: empty-response detection (`llm/pipeline/empty_response.go`), stream first-event and non-stream timeouts, upstream transport errors (`llm/pipeline/upstream_error.go`), pre-commit/oversized-event limits, and unsupported-conversion guards that abort without retry or failover when the inbound request cannot be represented in the selected outbound format (`transformer.ErrUnsupportedConversion`, raised in `internal/server/orchestrator/outbound.go`) — `llm/pipeline/pipeline.go`, `llm/transformer/errors.go`.
- Orchestration classifies provider errors for retry, auto-disable, and API-key rule evaluation (`internal/server/orchestrator/errors.go`, `retry.go`, `channel_auto_disable.go`).
- Handlers translate failures into client-format errors through the inbound transformer's `TransformError` and the shared error handler (`internal/server/api/error.go`).
- Ent privacy returns authorization errors rather than leaking rows; scope checks use `authz.RequireScope`/`HasScope` — `internal/authz/`, `internal/scopes/policy.go`.
- The frontend normalizes errors in `frontend/src/utils/handle-server-error.ts` and `frontend/src/lib/error-parser.ts`, and React Query suppresses retries for 401/403/422/500 — `frontend/src/main.tsx`.
- Error-time payload dumps are opt-in via `internal/dumper/`.

## Cross-Cutting Concerns

**Logging:** Use the structured logger in `internal/log/` (zap-based, with `WithLoggingTracing` middleware binding request context). `slog` is bridged through `internal/log/slog.go`, and OpenTelemetry's global logger is wired in `internal/server/server.go`. Request tracing uses `internal/tracing/` (trace/thread/request headers plus extra body fields) with context storage in `internal/contexts/`.

**Metrics:** OpenTelemetry instruments are defined in `internal/metrics/` (HTTP, GraphQL, chat counts/durations/tokens) and registered by `metrics.SetupMetrics` from `cmd/axonhub/main.go`. The `WithMetrics` middleware records request metrics, and channel/scheduler components emit their own counters and gauges.

**Caching:** Use `internal/pkg/xcache` for a memory/Redis cache; Redis configuration lives under `cache.redis` in `conf/conf.go`. In-memory ring/chunk buffers live in `internal/pkg/ringbuffer` and `internal/pkg/chunkbuffer`; SQLite specifics in `internal/pkg/sqlite`.

**Storage:** Ent is the primary datastore, configured by `db.*` (`sqlite3` default, plus Postgres/MySQL dialects) in `conf/conf.go`, with connection pooling and an optional read replica. Large payloads are offloaded through the data-storage abstraction (`internal/server/biz/data_storage.go`, `objectstore*.go`); backups are produced/restored by `internal/server/backup/`.

**Authorization:** Each authorized context carries one principal: System, User, APIKey, Plugin, or the internal Test principal. Middleware installs it with `authz.WithPrincipal`; plugin delegation preserves the installation grants and delegated user authority. Data access goes through scope decisions (`authz.WithScopeDecision`/`RunWithScopeDecision`); controlled bypass (`authz.WithBypassPrivacy`/`RunWithBypass`) accepts only System or Test principals. The scope catalog is `internal/scopes/scopes.go`, and rules live under `internal/scopes/rule_*.go`.

**Configuration:** `conf/conf.go` loads YAML plus `AXONHUB_*` environment variables with defaults, supports runtime reload through `conf.Loader`, and exposes the aggregate `conf.Config` composed of `db.Config`, `log.Config`, `server.Config`, `metrics.Config`, `gc.Config`, `xcache.Config`, provider-quota settings, OIDC providers, and auth toggles.

**Internationalization:** The frontend supports `en` and `zh-CN` through `frontend/src/lib/i18n.ts` and `frontend/src/locales/`.
