# Request Processing Guide

This guide explains the main steps a request goes through in AxonHub. Its goal is to give you a simple and accurate mental model.

## One-Sentence Summary

AxonHub converts the request into a unified format, selects a channel based on configuration, and converts the result back into the format the client expects.

## Core Concept: Three Layers of Model Settings

AxonHub has three places that affect model names:

| Layer | Configuration Location | Purpose | Simple Analogy |
|-------|------------------------|---------|----------------|
| Layer 1 | API Key Profile | Rewrite the client's requested model name | "What to ask for" |
| Layer 2 | Model Association | Choose which channel handles the request | "Where to go" |
| Layer 3 | Channel Configuration | Rewrite the model name sent upstream | "What to call it" |

**Processing Order**: API Key Profile renames → Model Association selects channel → Channel renames → Send upstream

## End-to-End Flow

```mermaid
flowchart TD
    A[Client Request] --> B[1. Protocol Transform]
    B --> C[2. Permission Check]
    C --> D[3. Model Mapping]
    D --> E[4. Channel Selection]
    E --> F[5. Content Processing]
    F --> G[6. Load Balancing]
    G --> H[7. Request Rewrite]
    H --> I[8. Call Upstream]
    I --> J[9. Retry on Failure]
    J --> K[10. Response Transform]
    K --> L[Return to Client]
```

## Stage Overview

### Upstream timeouts

Configure these server settings in the YAML configuration (values are durations):

```yaml
server:
  llm_stream_idle_timeout: 600s
  llm_request_timeout: 600s
  llm_stream_request_timeout: 1800s
```

`llm_stream_idle_timeout` limits inactivity on streaming upstream requests. It starts when the upstream request begins and resets whenever upstream bytes arrive, including upstream heartbeats; gateway-generated pings do not reset it. The idle timer pauses while the gateway is not reading upstream data, so downstream processing and slow clients do not count as upstream inactivity. `llm_request_timeout` limits the total duration of non-streaming LLM requests. `llm_stream_request_timeout` separately limits the total duration of streaming LLM requests. The first applicable deadline to expire wins. Set any value to `0` to disable that limit; disabling the total timeout leaves the idle timeout active. With the total timeout disabled, individual downstream writes still have a 30-second deadline to release resources held by stalled clients. Restart AxonHub after changing these settings. Existing `llm_request_timeout` overrides now apply only to non-streaming requests; set `llm_stream_request_timeout` explicitly to customize streaming totals.

### Request body size limit

Configure the maximum inbound request body size for model API requests in YAML or via `AXONHUB_SERVER_MAX_REQUEST_BODY_SIZE`:

```yaml
server:
  max_request_body_size: "64M"
```

`max_request_body_size` defaults to `64M` (64 MiB) and accepts plain byte counts or `K`/`M`/`G` suffixes (case-insensitive, optional `B`, such as `128M`, `256MB`, `1G`, or `268435456`). The limit applies to both the raw incoming request body and the decompressed payload (`gzip`, `deflate`, `zstd`). Requests exceeding the limit are rejected with HTTP `413 Payload Too Large` so clients do not retry them as transient server errors. When configured above `128M`, Responses WebSocket connections also raise their per-message read limit and queue byte budget to match. Because AxonHub buffers the request body in memory before forwarding, raising this limit increases peak memory usage under concurrent large requests. Reverse proxies (such as Nginx, Caddy, or Cloudflare) and upstream model providers enforce their own request size limits independently. Restart AxonHub after changing this setting.

### 1. Protocol Transform

AxonHub supports multiple API formats, such as OpenAI, Anthropic, and Gemini. It first converts them into one internal format.

### 2. Permission Check

The system checks the basic limits of the API Key and the active Profile, such as:
- whether the API Key is valid
- whether quota is exceeded
- whether the requested model is allowed

If this step fails, the request stops here.

### 3. Model Mapping

This is the first layer of model-name rewriting, controlled by the API Key Profile.

Example:

```
Client request: gpt-4
    ↓
API Key Profile: gpt-4 → claude-3-opus
```

### 4. Channel Selection

The system uses Model Association to decide which channels can handle the request.

This step usually considers:
- model-level association rules
- developer rules from the same model developer, unless the model has **Do not inherit developer settings** enabled
- API Key Profile channel restrictions
- whether the channel is enabled

Developer rules select only a channel or channel tags. The concrete upstream model is matched from the current request's model ID, so one developer rule can serve multiple models from the same developer.

### 5. Content Processing

Before sending the request upstream, AxonHub may also apply:
- prompt injection
- prompt protection

### 6. Load Balancing

If there are multiple candidate channels, AxonHub decides which one to try first.

Common factors include:
- channel weight
- historical state
- current load

### 7. Request Rewrite

At the channel layer, AxonHub can further rewrite the upstream model name and request parameters.

### 8. Call Upstream

The system sends the request to the selected AI provider.

### 9. Retry on Failure

If the upstream call fails, AxonHub may retry or switch to the next candidate channel.

### 10. Response Transform

The system converts the upstream result back into the format the client expects and records the result.

## Responses WebSocket concurrency

For Responses WebSocket clients, keep one outstanding `response.create` per `stream_id`, including the default lane when the field is omitted. Wait for a terminal event or an error before sending the next create on that lane. Queue rejections can arrive before an earlier turn completes and identify only the lane. Use distinct stream IDs for concurrent turns.

## Which Document to Read Next

| If your question is | Read this |
|---------------------|-----------|
| How do I rename the requested model? | API Key Profile |
| How do I choose which channel handles the request? | Model Association |
| How do I change the upstream model name or request parameters? | Channel Management |

## Related Documentation

- [Channel Management Guide](../guides/channel-management.md)
- [Model Management Guide](../guides/model-management.md)
- [API Key Profile Guide](../guides/api-key-profiles.md)
- [Load Balancing Guide](../guides/load-balance.md)
