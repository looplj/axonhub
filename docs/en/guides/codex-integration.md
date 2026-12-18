# Codex Integration Guide

---

## Overview
AxonHub can act as a drop-in replacement for OpenAI endpoints, letting Codex connect through your own infrastructure. This guide explains how to configure Codex and how to combine it with AxonHub model profiles for flexible routing.

### Key Points
- AxonHub performs AI protocol/format transformation. You can configure multiple upstream channels (providers) and expose a single OpenAI-compatible interface for Codex.
- You can aggregate Codex requests from the same conversation by enabling `server.trace.codex_trace_enabled` (uses `Session_id`) or adding extra headers via `server.trace.extra_trace_headers`.

### Prerequisites and AxonHub setup
- AxonHub instance reachable from your development machine.
- Valid AxonHub API key with project access.
- Access to Codex (OpenAI compatible) application.
- An existing Codex channel in AxonHub. The channel supplies the upstream base URL, credentials, and HTTP transport.

Before configuring Codex, open the **Codex Compatibility** settings in AxonHub:

1. Enable the compatibility switch.
2. Select the Codex channel to use for the native model catalog.
3. Use the channel's **Test** action to verify that its `/models` endpoint is reachable. Testing does not save the setting, enable the channel, or change its status.

The switch is off by default. Saving an enabled configuration requires a selected existing Codex channel. The catalog test can be run while the switch is off, and a failed test does not prevent saving. Catalog results are filtered to the models visible to the caller; this does not authorize a manually selected model, which is still checked by the normal inference permission path.

### Choose the client version for model discovery

In the Codex channel's request header overrides, add an unconditional `set` for `Version` with a value such as `0.160.0` to pin the catalog to that version. Without a valid `Version` override, AxonHub uses the version from a recognized Codex `User-Agent` override, then the automatic version. A valid `client_version` supplied by a client to `/codex/models` takes precedence for that request.

AxonHub checks the `latest` metadata for `@openai/codex` at `registry.npmjs.org` on startup, even before any Codex channel exists. It checks again when you click **Fetch Models** for a channel that can query its catalog, or manually request a model sync for such a channel. The npm request only reads package metadata and carries no channel credentials. If npm is unreachable, AxonHub uses the last known stable version or the built-in version and can still query the upstream account catalog.

### Configure Codex authentication and routes
1. Create `${HOME}/.codex/auth.json` with the AxonHub API key in both supported fields. Keeping both fields provides an API-key fallback across Codex client versions:
   ```json
   {
     "personal_access_token": "ah-***",
     "OPENAI_API_KEY": "ah-***"
   }
   ```
2. Edit `${HOME}/.codex/config.toml` and point the provider and auth API at the same `/codex` compatibility surface:
   ```toml
   model = "gpt-6.1-sol"
   model_provider = "openai"
   openai_base_url = "https://your-axonhub-host/codex"
   chatgpt_base_url = "https://your-axonhub-host/codex"
   web_search = "live"

   [features]
   fast_mode = true
   context_management = true
   ```
3. Set the required auth API base in the same shell that starts Codex on macOS/Linux:
   ```bash
   export CODEX_AUTHAPI_BASE_URL=https://your-axonhub-host/codex
   ```
   On Windows, add `CODEX_AUTHAPI_BASE_URL=https://your-axonhub-host/codex` in **System Environment Variables**. Do not set a separate catalog URL; the `/codex` base is used for whoami, models, and Responses requests.
4. Restart Codex to apply the configuration.

The compatibility surface used by this guide is:

- `GET /codex/v1/user-auth-credential/whoami` — local API-key identity.
- `GET /codex/api/codex/accounts/check` — account metadata for Codex account selection.
- `GET /codex/models` — selected-channel native catalog, intersected with caller-visible model IDs.
- `POST /codex/images/generations` — native image generation through ordinary model/channel routing.
- `POST /codex/images/edits` — native image editing through ordinary model/channel routing.
- `POST /codex/responses` — Responses HTTP/SSE inference.
- `GET /codex/responses` — Responses WebSocket inference.

#### Trace aggregation by conversation (important)
Enable the built-in Codex trace extraction to reuse the `Session_id` header as the trace ID:

```yaml
server:
  trace:
    codex_trace_enabled: true
```

If Codex sends a different stable conversation identifier header (for example `Conversation_id`), you can configure AxonHub to use it as a fallback trace header in `config.yml`:

```yaml
server:
  trace:
    extra_trace_headers:
      - Conversation_id
```

**Note**: Enabling this also ensures that requests from the same trace are prioritized to be sent to the same upstream channel, significantly improving provider-side cache hit rates (e.g., Anthropic Prompt Caching).

#### Testing
- Start Codex and send a sample prompt; AxonHub's request logs should show `/codex/responses`.
- Confirm that the model list loads from `/codex/models` and that the selected channel remains available for inference.
- If your Codex client uses account discovery, confirm `/codex/api/codex/accounts/check` is reachable with the same API key.
- Image generation and editing use `/codex/images/generations` and `/codex/images/edits`; the routed inference channel—not necessarily the catalog channel—must expose the corresponding native image endpoint and model.
- Enable tracing in AxonHub to inspect prompts, responses, and latency.

The current version uses the ordinary Responses path for remote compaction-v2: a `compaction_trigger` is sent to `/codex/responses`, and the returned compaction item can be used in a later Responses request. It does not implement the history/notes APIs or a standalone `/codex/responses/compact` route; those unsupported paths return JSON 404. `context_management` enables Codex's Responses compaction flow, while history notes remain part of future compatibility work. `fast_mode` selects the Responses `service_tier` requested by the client; the upstream model catalog and response determine whether that tier is available. There is no separate `ultrafast` endpoint or local capability probe. Existing `/v1` routes are unchanged.

### Working with Model Profiles
AxonHub model profiles remap incoming model names to provider-specific equivalents:
- Create a profile in the AxonHub console and add mapping rules (exact name or regex).
- Assign the profile to your API key.
- Switch active profiles to alter Codex behavior without changing tool settings.

<table>
  <tr align="center">
    <td align="center">
      <a href="../../screenshots/axonhub-profiles.png">
        <img src="../../screenshots/axonhub-profiles.png" alt="Model Profiles" width="250"/>
      </a>
      <br/>
      Model Profiles
    </td>
  </tr>
</table>

#### Example
- Request `gpt-4` → mapped to `deepseek-reasoner` for getting more accurate responses.
- Request `gpt-3.5-turbo` → mapped to `deepseek-chat` for reducing costs.

### Troubleshooting
- **Codex reports authentication errors**: ensure `${HOME}/.codex/auth.json` contains a valid AxonHub API key in `personal_access_token`, and that `CODEX_AUTHAPI_BASE_URL` points to the same `/codex` base as `openai_base_url` and `chatgpt_base_url`.
- **The model list is empty or unavailable**: confirm that the compatibility switch is enabled, a Codex channel is selected, and the channel's `/models` endpoint passes the settings-page test. Catalog filtering is not a substitute for inference authorization.
- **Unexpected model responses**: review active profile mappings in the AxonHub console; disable or adjust rules if necessary.

---

## Provider Quota Tracking

AxonHub automatically tracks quota usage for Codex provider channels, displaying the current status with battery icons in the interface.

### How It Works

- **Automatic Polling**: AxonHub periodically polls your Codex account to check quota status
- **Storage**: Quota data is stored in the database and updated based on the configured check interval
- **Visual Indicators**: Battery icons show your remaining quota at a glance.

### Quota Windows

Codex uses multiple quota windows:
- **Primary window**: Main usage limit with a configurable duration (e.g., 5 hours, 1 day)
- **Secondary window**: Optional secondary usage limit with its own duration and reset schedule

The system shows both window percentages including the primary window duration and reset time.

### Configuration

Adjust the quota check interval in `config.yml`:

```yaml
provider_quota:
  check_interval: "5m"           # Check every 5 minutes (default)
```

Or via environment variable:

```bash
export AXONHUB_PROVIDER_QUOTA_CHECK_INTERVAL="30m"
```

Supported intervals: `1m`, `2m`, `3m`, `4m`, `5m`, `6m`, `10m`, `12m`, `15m`, `20m`, `30m`, `1h`, `2h`, etc.

**Recommendations:**
- **Development**: Use shorter intervals (e.g., `5m`) for quick feedback
- **Production**: Use `5m` (default) for timely quota detection; increase to `10m` or `20m` to reduce API calls

### Refreshing Quota Data

You can manually trigger a quota refresh by clicking the refresh icon in the quota status popover.

### Viewing Quota Status

1. Look for the battery icon next to the settings gear in the header
2. Click the battery icon to view detailed quota information including:
   - Primary window usage percentage and duration
   - Primary window reset time
   - Plan type (if available)
   - Secondary window usage (if configured)

### Using credits after the plan runs out

Edit a Codex channel authenticated through OAuth or `auth.json` and select **Credit usage policy** under **Quota Routing Mode**. Existing quota rules apply while the plan has capacity. New and duplicated channels and channels without a policy default to **Never use credits**.

| Policy | Automatic routing after detected plan exhaustion |
| --- | --- |
| Never use credits | Exclude the channel even if it has credits. |
| Fallback only | Try all other eligible routes first, including throttled and pay-as-you-go channels. The channel retry budget still applies. |
| Existing sessions only | Allow verified continuations on the original channel. Reject new sessions even if no other channel is available. |
| Use normally | Include the channel in regular load balancing. Requests may use credits while other accounts still have plan capacity. |

Ordinary continuations require a live trace or thread binding and a successful previous request on that channel from the same project and API key. Bindings last 30 minutes. Native WebSocket requests can also continue by matching `previous_response_id` to the last completed response on the same connection and stream.

The quota popover shows plan status, credit balance, and routing separately. Plan exhaustion still triggers existing notifications. Finite credits require both an availability flag and a positive unrounded balance. Unlimited credits require an explicit flag. A failed poll, conflicting data, an account change, or two elapsed base polling intervals (10 minutes by default) invalidates the previous credit observation.

After a restart, the last recorded plan status and credit balance remain visible. For an exhausted plan, the current instance must confirm and save a fresh observation of available credits before it can route requests using credits. Refresh the quota popover manually or wait for the next scheduled check.

When using credits, the outbound request must have exactly one `Authorization` value and one `Chatgpt-Account-Id` value. Both must identify the account whose credits AxonHub checked. AxonHub skips the channel if header overrides remove or duplicate either value or switch accounts. Token refreshes for the same account still work.

**Cost considerations**  Ignoring quota, including through the global default, or disabling quota collection bypasses this policy. Unknown plan status preserves existing routing. The plan can run out between polls. Manual channel tests, credential tests, and endpoint detection can also spend credits.

### Related Documentation
- [Tracing Guide](tracing.md)
- [OpenAI API](../api-reference/openai-api.md)
- README sections on [Usage Guide](../../../README.en-US.md#usage-guide)
