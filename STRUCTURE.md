# Codebase Structure

## Directory Layout

```
axonhub/
├── cmd/
│   ├── axonhub/          # Server binary, CLI subcommands, signal/config reload
│   └── schema/           # Reflects conf.Config into JSON Schema
├── conf/                 # Viper loader, defaults, env overrides, Fx module
├── internal/             # Server-private code (root module)
│   ├── authz/            # Single-principal authorization & controlled privacy bypass
│   ├── build/            # Version and build metadata
│   ├── contexts/         # Typed request context (container, thread, trace, source)
│   ├── dumper/           # Error-time payload dumps (JSON/JSONL/binary)
│   ├── ent/              # Ent ORM: schema, generated clients, privacy, migrations
│   ├── log/              # Structured logging, filters, slog bridge
│   ├── metrics/          # OpenTelemetry metric instruments
│   ├── objects/          # Shared domain value objects (prices, quotas, routing, ...)
│   ├── pkg/              # Internal utility packages (xcache, xerrors, xjson, ...)
│   ├── scopes/           # Permission scope catalog and per-principal rules
│   ├── server/           # HTTP server, routes, middleware, api, biz, gql, orchestrator
│   └── tracing/          # Trace/thread/request header resolution
├── llm/                  # Independent Go module: provider-agnostic LLM core
│   ├── auth/             # API-key credential providers
│   ├── bedrock/          # AWS Bedrock event/auth integration
│   ├── httpclient/       # HTTP request/response/stream primitives and decoding
│   ├── internal/         # Module-private utilities (xjson, xurl, xmap, xtest)
│   ├── modelname/        # Provider-reported model-name extraction from protocol metadata
│   ├── oauth/            # OAuth device-flow, PKCE, token, credential helpers
│   ├── pipeline/         # Retry loop, middleware contract, streaming, executor
│   ├── simulator/        # Test/playback simulator
│   ├── streams/          # Stream combinators (map, filter, append, prepend, slice)
│   ├── tools/            # Tool-call helpers
│   ├── transformer/      # Per-provider inbound/outbound adapters
│   └── vertex/           # Google Vertex executor
├── frontend/             # React 19 SPA (admin console)
│   ├── src/
│   │   ├── components/   # Shared UI and domain-agnostic components
│   │   ├── config/       # Nav items, route permissions, fonts
│   │   ├── context/      # Theme, font, search React contexts
│   │   ├── features/     # Feature modules (channels, requests, traces, ...)
│   │   ├── gql/          # Typed GraphQL client and entity schemas
│   │   ├── hooks/        # Shared hooks (permissions, pagination, polling)
│   │   ├── icons/        # Icon wrappers
│   │   ├── lib/          # API client, auth session, i18n, validation, permissions
│   │   ├── locales/      # en / zh-CN translation resources
│   │   ├── routes/       # TanStack Router file-based routes
│   │   ├── stores/       # Zustand stores (auth, project, analytics, sidebar)
│   │   └── utils/        # Domain utilities (dates, formatting, errors)
│   ├── tests/            # Playwright E2E specs
│   ├── playwright.config.ts
│   └── vite.config.ts    # Dev proxy to the backend on :8090
├── integration_test/     # Black-box provider suites (anthropic, openai, gemini; separate modules)
├── docs/                 # User and developer documentation (en/, zh/)
├── deploy/helm/          # Helm chart and templates
├── examples/openapi/     # OpenAPI usage example (separate module)
├── scripts/              # Build/lint/e2e/migration/sync helpers
├── config.example.yml    # Annotated configuration reference
├── docker-compose.yml
├── Dockerfile
├── Makefile
├── go.mod                # Root module github.com/looplj/axonhub
└── llm/go.mod            # Module github.com/looplj/axonhub/llm
```

## Directory Purposes

**`cmd/axonhub/`:**
- Purpose: Process entry point and operator CLI.
- Contains: `main.go` (subcommand dispatch, Fx startup, PID file, metrics, cleanup), platform-specific config reload (`reload_unix.go`, `reload_windows.go`, `config_reload_*.go`).
- Key files: `cmd/axonhub/main.go`.

**`conf/`:**
- Purpose: Load and validate configuration from YAML and `AXONHUB_*` environment variables.
- Contains: the aggregate `conf.Config`, defaults, custom decode hooks, the reloadable `conf.Loader`, and the Fx module.
- Key files: `conf/conf.go`, `conf/module.go`, `config.example.yml`.

**`internal/server/`:**
- Purpose: All HTTP-facing server code.
- Contains: server/engine setup (`server.go`, `config.go`, `routes.go`), `api/`, `biz/`, `gql/`, `gql/openapi/`, `gqlgen/`, `middleware/`, `orchestrator/`, `dependencies/`, `db/`, `backup/`, `gc/`, `scheduler/`, `video_storage/`, `static/`, `assets/`, `docs/`.
- Key files: `internal/server/server.go`, `internal/server/routes.go`, `internal/server/config.go`.

**`internal/server/api/`:**
- Purpose: Provider-compatible REST handlers that adapt wire protocols to the orchestrator.
- Contains: OpenAI, Anthropic, Gemini, Doubao, AI SDK, Jina, TypeSafe, Codex, xAI, Claude Code, Antigravity, Copilot, Playground, System, Auth, Invitation, OIDC, and request-content handlers; SSE/WebSocket plumbing; error translation; the Fx module.
- Key files: `internal/server/api/openai.go`, `internal/server/api/anthropic.go`, `internal/server/api/gemini.go`, `internal/server/api/sse_encoder.go`, `internal/server/api/error.go`, `internal/server/api/fx_module.go`.

**`internal/server/biz/`:**
- Purpose: Domain services shared by handlers, resolvers, and the orchestrator.
- Contains: channels (`channel.go`, `channel_llm.go`, `channel_price.go`, `channel_probe.go`, ...), models, API keys/profiles, auth, projects/users/roles/invitations, requests/executions, traces/threads, usage logs, cost calculation, quota and provider quota, prompts and prompt protection, data storage/object store, catalog, OIDC, system settings, version, webhook notifier.
- Key files: `internal/server/biz/fx_module.go`, `internal/server/biz/auth.go`, `internal/server/biz/system.go`, `internal/server/biz/channel.go`, `internal/server/biz/request.go`, `internal/server/biz/trace.go`, `internal/server/biz/usage_log.go`, `internal/server/biz/quota.go`.

**`internal/server/orchestrator/`:**
- Purpose: Per-request pipeline assembly, state, retry, candidate selection, load balancing, and policy middlewares.
- Contains: `orchestrator.go`, `inbound.go`, `outbound.go`, `transformer.go`, `state.go`, `retry.go`, `request.go`, `request_execution.go`, `quota.go`, `model_access.go`, `model_mapper.go`, `override.go`, `prompt.go`, `prompt_protecter.go`, `performance.go`, `model_circuit_breaker.go`, `candidates*.go`, `select_candidates.go`, `load_balancer.go`, `lb_strategy_*.go`, `channel_limiter*.go`, `rate_limit_*.go`, `pass_through*.go`, `live_streaming.go`, `fx_module.go`.
- Key files: `internal/server/orchestrator/orchestrator.go`, `internal/server/orchestrator/state.go`, `internal/server/orchestrator/transformer.go`, `internal/server/orchestrator/load_balancer.go`, `internal/server/orchestrator/README.md`.

**`internal/server/gql/`:**
- Purpose: Admin GraphQL schema and resolvers, generated by gqlgen/entgql.
- Contains: `.graphql` schemas (`axonhub`, `ent`, `analytics`, `dashboard`, `model`, `price`, `prompt`, `prompt_protection_rule`, `scopes`, `system`, `backup`, `channel_probe`, `cost`, `filter`, `me`), generated code (`generated.go`, `models_gen.go`), resolvers, and helpers; `qb/` query builders; `openapi/` public schema.
- Key files: `internal/server/gql/graphql.go`, `internal/server/gql/generate.go`, `internal/server/gql/gqlgen.yml`, `internal/server/gql/ent.graphql`, `internal/server/gql/openapi/openapi.graphql`.

**`internal/server/middleware/`:**
- Purpose: Gin middleware for cross-cutting HTTP concerns.
- Contains: recovery, access log, logging/tracing, metrics, timeout, JWT/API-key/Gemini auth, project, thread, trace, ent client, IP access control, IP blocklist, response headers, header handling, error handling.
- Key files: `internal/server/middleware/auth.go`, `internal/server/middleware/project.go`, `internal/server/middleware/thread.go`, `internal/server/middleware/trace.go`, `internal/server/middleware/ip_access_control.go`, `internal/server/middleware/ip_blocklist.go`.

**`internal/server/dependencies/`:**
- Purpose: Construct the low-level shared dependencies.
- Contains: the HTTP client provider, the scheduled executor, and the database client.
- Key files: `internal/server/dependencies/fx_module.go`, `internal/server/dependencies/executors.go`.

**`internal/server/db/`:**
- Purpose: Ent client construction, dialect handling, connection pooling, default query filters.
- Key files: `internal/server/db/ent.go`, `internal/server/db/config.go`, `internal/server/db/router.go`.

**`internal/server/backup/`, `gc/`, `scheduler/`, `video_storage/`:**
- Purpose: Background, lifecycle, and maintenance work.
- Contains: backup/restore ops and auto-backup (`backup/`), garbage collection of expired rows (`gc/`), a named-task cron scheduler (`scheduler/`), and async video task polling (`video_storage/`).
- Key files: `internal/server/scheduler/scheduler.go`, `internal/server/gc/gc.go`, `internal/server/backup/service.go`, `internal/server/backup/autobackup.go`, `internal/server/video_storage/worker.go`.

**`internal/server/static/`:**
- Purpose: Embed and serve the built frontend.
- Key files: `internal/server/static/embed.go`, `internal/server/static/dist/`.

**`internal/ent/`:**
- Purpose: Data model, generated ORM access, privacy, and migrations.
- Contains: `schema/` hand-written definitions, `schema/schematype/` mixins, generated entity packages, `privacy/`, `hook/`, `intercept/`, `migrate/`, entgql integration (`gql_*.go`), `entc.go` generator config.
- Key files: `internal/ent/schema/request.go`, `internal/ent/schema/channel.go`, `internal/ent/schema/project.go`, `internal/ent/entc.go`, `internal/ent/privacy/`.

**`internal/authz/` and `internal/scopes/`:**
- Purpose: Authorization and permission vocabulary.
- Contains: principal types and set-once semantics, controlled privacy bypass, scope decisions (`authz/`), and the scope catalog plus per-principal rules (`scopes/`).
- Key files: `internal/authz/README.md`, `internal/authz/principal.go`, `internal/authz/scope.go`, `internal/scopes/scopes.go`, `internal/scopes/policy.go`.

**`internal/pkg/`:**
- Purpose: Small reusable utilities with no business coupling.
- Contains: `xcache` (memory/Redis cache), `xredis`, `sqlite`, `xjson`, `xerrors`, `xcontext`, `xfile`, `xurl`, `xmap`, `xtime`, `xregexp`, `watcher`, `ringbuffer`, `chunkbuffer`, `xtest`.
- Key files: `internal/pkg/xcache/`, `internal/pkg/xerrors/`.

**`internal/objects/`:**
- Purpose: Shared value objects serialized to the database and GraphQL.
- Contains: channel/model/project/user objects, cost/price/quota/routing definitions, conditions, GUIDs, and request/response helpers.
- Key files: `internal/objects/channel.go`, `internal/objects/price.go`, `internal/objects/cost.go`, `internal/objects/objects.go`.

**`llm/`:**
- Purpose: Independent module containing the provider-agnostic core.
- Contains: unified model (`completion.go`, `embedding.go`, `image.go`, `video.go`, `rerank.go`, `audio.go`, `model.go`, `constants.go`, `decisions.go`), tool/reasoning helpers, the pipeline, transformers, HTTP client, streams, and auth/OAuth/Bedrock/Vertex integration.
- Key files: `llm/model.go`, `llm/constants.go`, `llm/transformer/interfaces.go`, `llm/pipeline/pipeline.go`, `llm/pipeline/middleware.go`, `llm/httpclient/client.go`, `llm/README.md`.

**`llm/transformer/`:**
- Purpose: Per-provider adapters implementing the transformer interfaces.
- Contains: `openai/` (plus `responses/`, `codex/`, `copilot/`, `decisions/`), `anthropic/` (plus `claudecode/`), `gemini/` (plus `openai/`, `vertex/`), `aisdk/`, `jina/`, `deepseek/`, `doubao/`, `moonshot/`, `minimax/`, `modelscope/`, `bailian/`, `longcat/`, `nanogpt/`, `ollama/`, `openrouter/`, `xai/`, `zai/`, `zenmux/`, `cline/`, `opencode/`, `antigravity/`, `cerebras/`, `fireworks/`, `typesafe/`, `shared/`, plus shared `url.go` and `errors.go`.
- Key files: `llm/transformer/interfaces.go`, `llm/transformer/openai/`, `llm/transformer/anthropic/`, `llm/transformer/gemini/`, `llm/transformer/shared/`.

**`frontend/src/routes/`:**
- Purpose: TanStack Router file-based route tree.
- Contains: `__root.tsx`, auth routes `(auth)/`, error routes `(errors)/`, authenticated subtree `_authenticated/`, and OAuth callback `oauth/oidc/idp-callback.tsx`; `routeTree.gen.ts` is generated.
- Key files: `frontend/src/routes/__root.tsx`, `frontend/src/routes/_authenticated/route.tsx`, `frontend/src/routeTree.gen.ts`.

**`frontend/src/features/`:**
- Purpose: Feature-sliced UI, data, and state.
- Contains: one directory per domain (`channels`, `apikeys`, `auth`, `dashboard`, `analytics`, `models`, `projects`, `project-roles`, `roles`, `users`, `requests`, `traces`, `threads`, `chats`, `playground`, `prompts`, `prompt-protection-rules`, `data-storages`, `usage-statistics`, `system`, `settings`, `onboarding`, `errors`, `permission-demo`, `proejct-users`), each typically with `components/`, `data/`, `hooks/`, and `utils/`.
- Key files: `frontend/src/features/channels/data/channels.ts`, `frontend/src/features/channels/data/schema.ts`, `frontend/src/features/requests/data/`.

**`frontend/src/gql/` and `frontend/src/lib/`:**
- Purpose: API communication and shared frontend infrastructure.
- Contains: the GraphQL request helper and entity schemas (`gql/`), plus the REST client, auth session and redirect, i18n, permission utilities, validation, and clipboard helpers (`lib/`).
- Key files: `frontend/src/gql/graphql.ts`, `frontend/src/gql/models.ts`, `frontend/src/lib/api-client.ts`, `frontend/src/lib/auth-session.ts`, `frontend/src/lib/i18n.ts`, `frontend/src/lib/permission-utils.ts`.

**`frontend/src/stores/`, `hooks/`, `config/`:**
- Purpose: Client state, reusable hooks, and static configuration.
- Contains: Zustand stores for auth/project/analytics/sidebar (`stores/`), hooks for permissions, pagination, polling, and UI behavior (`hooks/`), and navigation/route-permission/font config (`config/`).
- Key files: `frontend/src/stores/authStore.ts`, `frontend/src/stores/projectStore.ts`, `frontend/src/hooks/usePermissions.ts`, `frontend/src/config/nav-items.ts`, `frontend/src/config/route-permission.ts`.

**`frontend/tests/`:**
- Purpose: Playwright E2E specs and shared fixtures.
- Key files: `frontend/tests/setup.spec.ts`, `frontend/tests/auth.utils.ts`, `frontend/playwright.config.ts`, `scripts/e2e/e2e-test.sh`.

**`integration_test/`:**
- Purpose: Black-box integration suites that exercise a running gateway, separated by provider dialect and each with its own module.
- Contains: `anthropic/`, `openai/`, `gemini/` suites with `internal/testutil` helpers.
- Key files: `integration_test/openai/internal/testutil/`, `integration_test/anthropic/internal/testutil/`.

**`docs/`, `deploy/`, `examples/`, `scripts/`:**
- Purpose: Documentation, deployment, samples, and tooling.
- Contains: bilingual docs (`docs/en/`, `docs/zh/`) including `docs/en/development/development.md` and `docs/en/development/transformation-flow.md`; Helm chart (`deploy/helm/`); an OpenAPI example module (`examples/openapi/`); and build/lint/e2e/migration/sync scripts (`scripts/`).

## Key File Locations

**Entry Points:** `cmd/axonhub/main.go`: process start, subcommands, Fx wiring, shutdown; `internal/server/server.go`: engine construction and Fx graph; `internal/server/routes.go`: all route registration; `frontend/src/main.tsx`: SPA bootstrap.

**Configuration:** `conf/conf.go`: load/defaults/validation; `internal/server/config.go`: server config types; `config.example.yml`: annotated reference; `frontend/vite.config.ts`: dev server and proxy.

**Core Logic:** `internal/server/orchestrator/orchestrator.go`: pipeline assembly; `llm/pipeline/pipeline.go`: retry/execution loop; `llm/transformer/interfaces.go`: transformer contracts; `internal/server/biz/`: domain services; `internal/ent/schema/`: data model.

**API:** `internal/server/api/openai.go`, `internal/server/api/anthropic.go`, `internal/server/api/gemini.go`: provider handlers; `internal/server/gql/graphql.go`: admin GraphQL handler.

**Authorization:** `internal/authz/`: principal/bypass/scope; `internal/scopes/scopes.go`: scope catalog; `internal/scopes/rule_*.go`: per-principal rules.

**Tests:** Go unit tests are co-located as `*_test.go` beside their source (for example `internal/server/orchestrator/load_balancer_test.go`, `llm/pipeline/pipeline_test.go`); frontend unit tests are co-located as `*.test.mjs` (for example `frontend/src/features/channels-override-merge.test.mjs`); E2E tests are in `frontend/tests/`. The `llm/` module tests run from within `llm/`.

## Naming Conventions

**Go packages/files:** Lowercase single-word package directories. One concern per file, named after the concern: `channel_llm.go`, `rate_limit_admission.go`, `lb_strategy_rr.go`. Tests use `_test.go`; generated code is marked `Code generated ... DO NOT EDIT.`

**Go identifiers:** Exported constructors follow `NewXxxService` / `NewXxxHandlers` / `NewXxxStrategy`; interfaces are capability-named (`Inbound`, `Outbound`, `Retryable`, `ChannelRetryable`, `ChannelCustomizedExecutor`, `LoadBalanceStrategy`, `CandidateSelector`); middleware constructors are `WithXxx` (`WithProjectID`, `WithTrace`, `WithAdminGraphqlAuth`).

**Ent schemas:** One file per entity named after the entity in `internal/ent/schema/`; fields use `snake_case`, indexes use `StorageKey(" <table>_by_<cols>")`, mixins `TimeMixin` and `schematype.SoftDeleteMixin`.

**GraphQL:** Schema files are one per domain in `internal/server/gql/*.graphql`; generated resolvers are `<domain>.resolvers.go`; the public schema lives in `internal/server/gql/openapi/openapi.graphql`.

**Frontend files:** Components and hooks/components are `kebab-case.tsx` (for example `data-table-pagination.tsx`, `use-permissions.ts`), hooks use the `use-*.ts`/`useXxx` convention, Zustand stores are `camelCase` suffixed `Store` (`authStore.ts`), feature data modules are lowercase (`channels.ts`), and unit tests are `*.test.mjs`.

**Frontend routes:** TanStack Router path segments become directories/files under `frontend/src/routes/` (`_authenticated/project/requests/index.tsx`, `_authenticated/requests/$requestId.tsx`, `(auth)/sign-in.tsx`), with layout routes named `route.tsx`.

## Where to Add New Code

**New provider transformer:** Create `llm/transformer/<provider>/` implementing `transformer.Inbound` and `transformer.Outbound` from `llm/transformer/interfaces.go`, and co-locate `*_test.go` and `testdata/`. Add the channel type to `field.Enum("type")` in `internal/ent/schema/channel.go`, run `make generate`, and register it in `internal/server/biz/channel_llm.go`. Do not edit generated constants in `internal/ent/channel/channel.go`. Update `llm/README.md` for the provider list.

**New channel/model capability:** Add or extend the biz service under `internal/server/biz/` (`channel*.go`, `model*.go`), thread it through `internal/server/biz/fx_module.go`, and expose it through the relevant API handler or GraphQL resolver.

**New business service:** Add `internal/server/biz/<domain>.go` with a `NewXxxService` constructor and register it in `internal/server/biz/fx_module.go`; register scheduled tasks there if the service needs periodic work (`internal/server/scheduler/scheduler.go`).

**New REST endpoint:** Add a handler in `internal/server/api/<provider>.go`, register the constructor in `internal/server/api/fx_module.go`, add the handler field to `Handlers` in `internal/server/routes.go`, and mount it in the appropriate route group with the matching middleware.

**New GraphQL operation (admin):** Add the type/query/mutation to the relevant `internal/server/gql/*.graphql`, implement in `<domain>.resolvers.go`, then run the gqlgen generation wired by `internal/server/gql/generate.go` and `internal/server/gqlgen/generate.go`.

**New GraphQL operation (public):** Extend `internal/server/gql/openapi/openapi.graphql` and `internal/server/gql/openapi/openapi.resolvers.go`, then regenerate through `internal/server/gql/openapi/generate.go`.

**New entity or field:** Add or edit the schema in `internal/ent/schema/<entity>.go` (using `TimeMixin`/`schematype.SoftDeleteMixin` and `StorageKey` indexes), then run the Ent generation wired by `internal/ent/entc.go` and the `//go:generate` directives in `internal/server/gql/generate.go`. Follow `internal/ent/schema/` index rules and `internal/ent/privacy/` for row-level access.

**New authorization scope:** Add the `ScopeSlug` constant and config in `internal/scopes/scopes.go`, add the per-principal rule under `internal/scopes/rule_*.go`, and enforce it with `authz.RequireScope`/`authz.WithScopeDecision` — never call `privacy.Allow` directly.

**New background task:** Implement a `RegisterScheduledTasks(ctx, *scheduler.Scheduler)` method on the owning service and call it from an Fx `OnStart` hook in the relevant `fx_module.go`; name tasks uniquely because `scheduler.Register` rejects duplicates.

**New frontend feature:** Create `frontend/src/features/<feature>/` with `components/`, `data/`, `hooks/`, and `utils/`; put GraphQL queries/mutations and zod schemas in `data/<entity>.ts`, reuse `frontend/src/gql/graphql.ts` and `frontend/src/lib/api-client.ts`, and add co-located `*.test.mjs` unit tests.

**New frontend route:** Add a file or directory under `frontend/src/routes/` (public), `frontend/src/routes/_authenticated/` (signed-in), or `frontend/src/routes/_authenticated/project/` (project-scoped); keep the route thin and delegate to `frontend/src/features/`. Guard permissions through `frontend/src/config/route-permission.ts` and `frontend/src/hooks/useRoutePermissions.ts`. Do not hand-edit `frontend/src/routeTree.gen.ts`; it is generated by the TanStack Router plugin configured in `frontend/vite.config.ts`.

**New shared UI:** Put generic primitives in `frontend/src/components/ui/` and shared composite components in `frontend/src/components/`; use `frontend/src/components/ai-elements/` for AI-native rendering (messages, reasoning, tools, plans).

**New E2E test:** Add a `*.spec.ts` under `frontend/tests/` and reuse `frontend/tests/auth.utils.ts`; run through `scripts/e2e/e2e-test.sh`.

**New integration suite:** Add a provider directory under `integration_test/<provider>/` with its own `go.mod` and `internal/testutil` helpers, following `integration_test/openai/` and `integration_test/anthropic/`.
