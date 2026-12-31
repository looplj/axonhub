// Pure query construction and response shaping. No DOM, bridge, or clock access.

export const LIST_FIELDS = `id createdAt updatedAt traceID status modelID stream source userAgent metricsLatencyMs metricsFirstTokenLatencyMs apiKey { id name status type }`;
const USAGE_FIELDS = `usageLogs(first: 5, orderBy: { field: CREATED_AT, direction: DESC }) { pageInfo { hasNextPage } edges { node { modelID totalCost totalTokens promptTokens completionTokens promptCachedTokens } } }`;
export const HISTORY_LIMIT = 200;
// The larger cache is reserved for path aggregation; the current UI still
// selects only the server-equivalent latest N members from it.
export const HISTORY_BUDGET = 2000;
export const HISTORY_RECONCILE_MS = 5 * 60 * 1000;
export const LOOKUP_BATCH_SIZE = 50;
export const TERMINAL_QUERY_BUDGET = 3;

export const WINDOW_OPTIONS = [
  { id: "5m", ms: 5 * 60 * 1000 },
  { id: "10m", ms: 10 * 60 * 1000 },
  { id: "15m", ms: 15 * 60 * 1000 },
  { id: "30m", ms: 30 * 60 * 1000 },
  { id: "1h", ms: 60 * 60 * 1000 },
  { id: "2h", ms: 2 * 60 * 60 * 1000 },
  { id: "today", ms: null },
  // Rolling 24 hours, unlike "today" which starts at local midnight.
  { id: "24h", ms: 24 * 60 * 60 * 1000 },
];

export const DEFAULT_WINDOW = "2h";
// "No limit" is stored as a large sentinel. The list can never exceed the
// history cache, so it effectively means "the whole loaded window" (at most
// HISTORY_BUDGET rows); effectiveLimit() makes that bound explicit.
export const UNLIMITED_LIMIT = 100000;
export const LIMITS = [25, 50, 100, 200, 500, 1000, UNLIMITED_LIMIT];
export const DEFAULT_LIMIT = 100;
// Rows per page of the request list. Paging is client-side over the rows the
// list already holds; it never issues extra queries.
export const PAGE_SIZES = [25, 50, 100];
export const DEFAULT_PAGE_SIZE = 50;
// Two refresh cadences: an idle page polls slowly, a page with work in flight
// may poll faster. "follow" reuses the idle cadence for the busy slot.
export const FOLLOW_REFRESH = "follow";
export const REFRESH_IDLE_SECONDS = [5, 10, 20, 30, 60];
export const REFRESH_BUSY_OPTIONS = [2, 5, 10, FOLLOW_REFRESH];
export const DEFAULT_REFRESH_IDLE = 60;
export const DEFAULT_REFRESH_BUSY = 2;
export const STATS_MIN_MS = 10 * 1000;
// Flow graph controls. graphMode picks what a line's width means; the recent
// threshold splits finished work into "recent" (colored dashes) and "older"
// (gray). All of them persist with the other parameters.
export const GRAPH_MODES = ["topo", "count", "cost"];
export const DEFAULT_GRAPH_MODE = "topo";
export const RECENT_MINUTES = [2, 5, 10, 30, 60];
export const DEFAULT_RECENT_MINUTES = 30;
// In-flight work is queried on its own so a full history page cannot hide a
// long request that started before the window.
export const INFLIGHT_LIMIT = 200;
// In-flight rows are cursor-paged with a hard budget. Above it the page says
// how many rows it loaded of how many exist instead of silently dropping them.
export const INFLIGHT_BUDGET = 1000;
// A request that vanished but cannot be confirmed either way stays visible as
// stale for this long, then leaves the active set.
export const STALE_TTL_MS = 60 * 1000;
// One overview lane per concurrent request. The page keeps at most this many
// live lanes and reports the rest as an explicit +N.
export const TRACK_CAP = 10;

export function isInFlightStatus(status) {
  return status === "pending" || status === "processing";
}

export function windowMsFor(id) {
  const option = WINDOW_OPTIONS.find((entry) => entry.id === id);
  if (!option) return WINDOW_OPTIONS.find((entry) => entry.id === DEFAULT_WINDOW).ms;
  return option.ms;
}

export function clampWindow(value) {
  return WINDOW_OPTIONS.some((entry) => entry.id === value) ? value : DEFAULT_WINDOW;
}

export function sinceFor(id, now) {
  const date = now instanceof Date ? now : new Date(now);
  if (id === "today") {
    const start = new Date(date.getTime());
    start.setHours(0, 0, 0, 0);
    return start;
  }
  return new Date(date.getTime() - windowMsFor(id));
}

export function clampLimit(value) {
  const number = Number(value);
  return LIMITS.includes(number) ? number : DEFAULT_LIMIT;
}

// Rows the list can actually show for a limit: the history cache stops at
// HISTORY_BUDGET, so "no limit" and any larger choice share that ceiling.
export function effectiveLimit(value) {
  return Math.min(clampLimit(value), HISTORY_BUDGET);
}

export function clampPageSize(value) {
  const number = Number(value);
  return PAGE_SIZES.includes(number) ? number : DEFAULT_PAGE_SIZE;
}

export function clampRefreshIdle(value) {
  const number = Number(value);
  return REFRESH_IDLE_SECONDS.includes(number) ? number : DEFAULT_REFRESH_IDLE;
}

export function clampGraphMode(value) {
  return GRAPH_MODES.includes(value) ? value : DEFAULT_GRAPH_MODE;
}

export function clampRecentMinutes(value) {
  const number = Number(value);
  return RECENT_MINUTES.includes(number) ? number : DEFAULT_RECENT_MINUTES;
}

function clampFlag(value, fallback) {
  return typeof value === "boolean" ? value : fallback;
}

export function clampRefreshBusy(value) {
  if (value === FOLLOW_REFRESH) return FOLLOW_REFRESH;
  const number = Number(value);
  return REFRESH_BUSY_OPTIONS.includes(number) ? number : DEFAULT_REFRESH_BUSY;
}

// The busy cadence is never slower than the idle one: a page with work in
// flight must not refresh less often than an idle page.
export function effectiveRefresh(idle, busy, inFlight) {
  const idleSeconds = clampRefreshIdle(idle);
  const busySeconds = clampRefreshBusy(busy) === FOLLOW_REFRESH ? idleSeconds : clampRefreshBusy(busy);
  if (!inFlight) return idleSeconds;
  return Math.min(busySeconds, idleSeconds);
}

// Stats are allowed to lag: refresh at most once per STATS_MIN_MS.
export function statsDue(lastStatsAt, now) {
  const current = now instanceof Date ? now.getTime() : Number(now);
  const last = Number(lastStatsAt);
  if (!Number.isFinite(last) || last <= 0) return true;
  if (!Number.isFinite(current)) return true;
  return current - last >= STATS_MIN_MS;
}

export function gqlString(value) {
  return `"${String(value).replace(/\\/g, "\\\\").replace(/"/g, '\\"').replace(/\n/g, "\\n").replace(/\r/g, "\\r")}"`;
}

function channelField(withChannel) {
  // channelID stays in every selection so a failed name lookup never loses the
  // channel identity.
  return withChannel ? "channel { id name } channelID" : "channelID";
}

// Full snapshots are created-time ordered; deltas are updated-time ordered.
// Both stay inside the selected creation window and share a cursor budget.
export function historyQuery(withChannel, incremental = false) {
  return `query LiveHistory($since: Time!, $first: Int!, $after: Cursor${incremental ? ", $updatedSince: Time!" : ""}) {
    requests(
      first: $first
      after: $after
      orderBy: { field: ${incremental ? "UPDATED_AT" : "CREATED_AT"}, direction: DESC }
      where: { createdAtGTE: $since${incremental ? ", updatedAtGTE: $updatedSince" : ""} }
    ) {
      pageInfo { hasNextPage endCursor }
      edges { node { ${LIST_FIELDS} ${channelField(withChannel)} ${USAGE_FIELDS} } }
    }
  }`;
}

function executionField(withChannel, first) {
  return `executions(first: ${first}, orderBy: { field: CREATED_AT, direction: DESC }) {
    totalCount edges { node { id createdAt status modelID responseStatusCode errorMessage metricsLatencyMs metricsFirstTokenLatencyMs channelAPIKeyIndex channelAPIKeySuffix ${channelField(withChannel)} } }
  }`;
}

export function inflightQuery(withChannel) {
  return `query LiveInFlight($first: Int!, $after: Cursor) {
    requests(
      first: $first
      after: $after
      orderBy: { field: CREATED_AT, direction: DESC }
      where: { statusIn: [pending, processing] }
    ) {
      pageInfo { hasNextPage endCursor }
      edges { node { ${LIST_FIELDS} ${channelField(withChannel)} ${USAGE_FIELDS} } }
    }
  }`;
}

// The caller chunks ids below the page/response limits. Row count must not
// multiply GraphQL field complexity through one alias per request.
function lookupQuery(name, ids, withChannel, full = false) {
  if (!ids.length || ids.length > LOOKUP_BATCH_SIZE) throw new RangeError("Invalid request lookup batch size.");
  const fields = full ? `${LIST_FIELDS} ${USAGE_FIELDS}` : "id status";
  return `query ${name} {
    requests(first: ${ids.length}, where: { idIn: [${ids.map(gqlString).join(", ")}] }) {
      pageInfo { hasNextPage endCursor }
      edges { node { ${fields} ${channelField(withChannel)} ${executionField(withChannel, 8)} } }
    }
  }`;
}

export function requestStateQuery(ids, withChannel) {
  return lookupQuery("LiveRequestState", ids, withChannel, true);
}

// Counts are their own request. AxonHub rejects first: 0, so every count uses
// a valid first: 1 page and reads only totalCount.
export function statsQuery() {
  return `query LiveStats($since: Time!) {
    window: requests(first: 1, where: { createdAtGTE: $since }) { totalCount }
    inFlight: requests(first: 1, where: { statusIn: [pending, processing] }) { totalCount }
    failed: requests(first: 1, where: { and: [ { status: failed }, { createdAtGTE: $since } ] }) { totalCount }
  }`;
}

// A request can retry more than eight times. Fetch the newest eight attempts,
// so the last one is the attempt that actually served the request, and keep
// totalCount to label the attempt number correctly.
export function executionsQuery(ids, withChannel) {
  return lookupQuery("LiveExecutions", ids, withChannel);
}

export function countOf(connection) {
  const value = connection && connection.totalCount;
  return Number.isInteger(value) && value >= 0 ? value : null;
}

export function readTotals(data) {
  const requests = countOf(data && data.window);
  const inFlight = countOf(data && data.inFlight);
  const failed = countOf(data && data.failed);
  if (requests == null || inFlight == null || failed == null) return null;
  return { requests, inFlight, failed };
}

export function nodesOf(connection) {
  const edges = connection && Array.isArray(connection.edges) ? connection.edges : [];
  const nodes = [];
  for (const edge of edges) {
    if (edge && edge.node) nodes.push(edge.node);
  }
  return nodes;
}

export function connectionOf(response) {
  return response && response.data && response.data.requests ? response.data.requests : null;
}

export function errorsOf(response) {
  return Array.isArray(response && response.errors) ? response.errors : [];
}

export function isComplexityError(error) {
  return String((error && error.extensions && error.extensions.code) || "").toUpperCase() === "COMPLEXITY_LIMIT_EXCEEDED";
}

export function isLookupSizeError(error) {
  const code = String((error && error.extensions && error.extensions.code) || "").toUpperCase();
  const message = String((error && error.message) || "");
  // Complexity depends on selection shape, so fewer ids cannot recover it.
  if (isComplexityError(error)) return false;
  return ["RESPONSE_TOO_LARGE", "RESPONSE_SIZE_LIMIT_EXCEEDED", "PAYLOAD_TOO_LARGE"].includes(code)
    || /response.*(too large|exceed|size limit)|maximum.*response|2\s*mi?b/i.test(message);
}

export function isForbiddenError(error) {
  if (!error || isComplexityError(error)) return false;
  const code = String((error.extensions && error.extensions.code) || "").toUpperCase();
  const message = String(error.message || "").toLowerCase();
  return code === "FORBIDDEN" || message.includes("forbidden") || message.includes("permission");
}

// A general FORBIDDEN may be caused by asking for channel objects. The caller is
// allowed one retry that selects channelID only.
export function hasForbidden(errors) {
  return Array.isArray(errors) && errors.some(isForbiddenError);
}

export function shouldRetryWithoutChannel(withChannel, errors) {
  return Boolean(withChannel) && hasForbidden(errors);
}

// Retry only the side whose own query hit the channel-object FORBIDDEN.
export function channelRetryPlan(withChannel, historyErrors, inflightErrors) {
  if (!withChannel) return { history: false, inflight: false };
  return {
    history: hasForbidden(historyErrors),
    inflight: hasForbidden(inflightErrors),
  };
}

export function transportErrors(outcome) {
  if (!outcome || outcome.ok) return [];
  return [{ message: (outcome.error && outcome.error.message) || "Request failed." }];
}

export function channelRetrySucceeded(historyReady, inflightReady, errors) {
  return Boolean(historyReady) && Boolean(inflightReady) && Array.isArray(errors) && errors.length === 0;
}

export function statsVisible(statsLoaded, shown) {
  return Boolean(statsLoaded) || (Number.isFinite(shown) && shown > 0);
}

export function pageInfoOf(connection) {
  const info = connection && connection.pageInfo;
  return {
    hasNext: Boolean(info && info.hasNextPage),
    endCursor: info && typeof info.endCursor === "string" && info.endCursor ? info.endCursor : null,
  };
}

// Returns the cursor for another in-flight page, or null when the data is done
// or the hard budget is reached.
export function nextInflightCursor(connection, loaded, budget = INFLIGHT_BUDGET) {
  if (!Number.isFinite(loaded) || !Number.isFinite(budget) || loaded >= budget) return null;
  const info = pageInfoOf(connection);
  if (!info.hasNext || !info.endCursor) return null;
  return info.endCursor;
}

// Backfill covers every previous live request, independently of lane caps.
export function retiredLiveIds(previous, current) {
  const currentIds = new Set((current || []).map((item) => item && item.id).filter(Boolean));
  const previousList = previous instanceof Map ? [...previous.values()] : (previous || []);
  return [...new Set(previousList.filter((item) => item && item.id && isInFlightStatus(item.status)
    && !currentIds.has(item.id)).map((item) => item.id))];
}

export function requestBatches(ids) {
  const unique = [...new Set((ids || []).filter(Boolean))];
  const batches = [];
  for (let index = 0; index < unique.length; index += LOOKUP_BATCH_SIZE) {
    batches.push(unique.slice(index, index + LOOKUP_BATCH_SIZE));
  }
  return batches;
}

export function statsAccept(token, currentToken, version, currentVersion) {
  return token === currentToken && version === currentVersion;
}

export function statsWindowMatches(statsMode, mode) {
  return Boolean(statsMode) && statsMode === mode;
}

// The stats request owns its window; list fetch state must not gate it.
export function statsTotalsForWindow(statsMode, mode, totals, loaded) {
  if (!statsWindowMatches(statsMode, mode) || !totals || !loaded) return null;
  return totals;
}

export function mapStateNodes(data, ids) {
  const wanted = new Set(ids);
  return nodesOf(data && data.requests).filter((node) => wanted.has(node.id)).map(mapRequest).filter(Boolean);
}

// An absent id means deleted only in a complete, error-free batch response.
export function readStateNodes(data, ids) {
  const connection = data && data.requests;
  const resolved = Boolean(connection && Array.isArray(connection.edges) && !pageInfoOf(connection).hasNext);
  const byId = new Map(mapStateNodes(data, ids).map((item) => [item.id, item]));
  return new Map(ids.map((id) => [id, { resolved, request: byId.get(id) || null }]));
}

// Backfill policy: only an explicit live answer keeps a request active. An
// explicit missing node exits tracking; unknown results go stale and expire.
export function backfillDecision(now, staleSince, request, resolved, ttl = STALE_TTL_MS) {
  if (request) return isInFlightStatus(request.status) ? "active" : "terminal";
  if (resolved) return "gone";
  const since = Number.isFinite(staleSince) ? staleSince : now;
  if (Number.isFinite(now) && Number.isFinite(ttl) && now - since >= ttl) return "expire";
  return "stale";
}

export function channelRef(node) {
  if (node && node.channel && node.channel.id) {
    return { id: node.channel.id, name: node.channel.name || node.channel.id };
  }
  if (node && node.channelID) return { id: node.channelID, name: node.channelID };
  return null;
}

export function traceIDOf(value) {
  return value && !/\/0$/.test(String(value)) ? value : null;
}

function priced(value) {
  return value != null && value !== "" && Number.isFinite(Number(value));
}

export function usageOf(request) {
  const connection = request && request.usageLogs;
  const allLogs = nodesOf(connection);
  const logs = allLogs.slice(0, 5);
  if (!logs.length) {
    if (!(request && request.usage)) return null;
    const usage = { ...request.usage, complete: request.usage.complete === true };
    // An already aggregated usage object keeps an explicit cost flag; older
    // snapshots without one fall back to "sampled and priced".
    usage.costComplete = typeof request.usage.costComplete === "boolean"
      ? request.usage.costComplete
      : usage.complete && priced(usage.totalCost);
    return usage;
  }
  const total = countOf(connection);
  // `complete` describes the sampled log connection. `costComplete` is a
  // separate question: the sample must be complete AND every sampled log must
  // carry a readable price, otherwise null costs are silently dropped and the
  // remaining sum is only a partial subtotal.
  const sampled = !pageInfoOf(connection).hasNext
    && (total == null || total <= 5) && allLogs.length <= 5;
  const usage = { modelID: logs[0].modelID || "", complete: sampled };
  for (const field of ["totalCost", "totalTokens", "promptTokens", "completionTokens", "promptCachedTokens"]) {
    const values = logs.map((log) => log[field]).filter(priced);
    usage[field] = values.length ? values.reduce((sum, value) => sum + Number(value), 0) : null;
  }
  usage.costComplete = sampled && logs.every((log) => priced(log && log.totalCost));
  return usage;
}

export function mapRequest(node) {
  if (!node || !node.id) return null;
  return {
    id: node.id,
    createdAt: node.createdAt,
    updatedAt: node.updatedAt,
    traceID: traceIDOf(node.traceID),
    ...(Object.prototype.hasOwnProperty.call(node, "usageLogs") ? { usage: usageOf(node) } : {}),
    ...(node.executions ? executionSnapshot(node.status, node.executions) : {}),
    status: String(node.status || "").toLowerCase(),
    modelID: node.modelID || "",
    stream: Boolean(node.stream),
    source: node.source || "",
    userAgent: node.userAgent || "",
    metricsLatencyMs: node.metricsLatencyMs,
    metricsFirstTokenLatencyMs: node.metricsFirstTokenLatencyMs,
    apiKey: node.apiKey && node.apiKey.id ? {
      id: node.apiKey.id,
      name: node.apiKey.name || "",
      status: String(node.apiKey.status || "").toLowerCase(),
      type: node.apiKey.type || "",
    } : null,
    channel: channelRef(node),
  };
}

export function mapExecution(node) {
  return {
    id: node.id,
    createdAt: node.createdAt,
    status: String(node.status || "").toLowerCase(),
    modelID: node.modelID || "",
    responseStatusCode: node.responseStatusCode,
    errorMessage: node.errorMessage || "",
    metricsLatencyMs: node.metricsLatencyMs,
    metricsFirstTokenLatencyMs: node.metricsFirstTokenLatencyMs,
    channelAPIKeyIndex: node.channelAPIKeyIndex,
    channelAPIKeySuffix: node.channelAPIKeySuffix || "",
    channel: channelRef(node),
  };
}

function executionSnapshot(status, connection) {
  const terminal = ["completed", "failed", "canceled"].includes(String(status || "").toLowerCase());
  const mapped = nodesOf(connection).map(mapExecution);
  // All execution connections select newest first. If that latest attempt is
  // still live under a terminal parent, no older attempt may become the final
  // result: use the parent's status/channel instead, keeping the total count.
  const latestConflicts = terminal && mapped.length > 0 && isInFlightStatus(mapped[0].status);
  const executions = latestConflicts ? undefined : (terminal ? mapped.filter((item) => !isInFlightStatus(item.status)) : mapped);
  return { executions, executionTotalCount: countOf(connection) };
}

export function attachExecutions(requests, ids, data) {
  const byId = new Map(requests.map((item) => [item.id, { ...item }]));
  const wanted = new Set(ids);
  for (const node of nodesOf(data && data.requests)) {
    const current = byId.get(node.id);
    if (!current || !wanted.has(node.id) || !node.executions) continue;
    Object.assign(current, executionSnapshot(current.status, node.executions));
  }
  return [...byId.values()];
}

// Attempts for cached rows that are not in the current request list (a
// request selected from a focused log can be older than the latest N). The
// lookup result is attached only when the returned parent status still
// matches the cached snapshot; otherwise the snapshot is outdated and the
// next history delta replaces it before attempts can be trusted.
export function attachCachedExecutions(cache, ids, data) {
  const wanted = new Set(ids);
  const nodes = new Map(nodesOf(data && data.requests).filter((node) => wanted.has(node.id)).map((node) => [node.id, node]));
  if (!nodes.size) return cache;
  return (cache || []).map((item) => {
    const node = item && nodes.get(item.id);
    if (!node || !node.executions) return item;
    if (node.status != null && String(node.status).toLowerCase() !== item.status) return item;
    return { ...item, ...executionSnapshot(item.status, node.executions) };
  });
}

// In-flight rows win over the history copy of the same request id.
export function mergeRequests(inflight, history) {
  const byId = new Map();
  for (const item of Array.isArray(inflight) ? inflight : []) {
    if (item && item.id) byId.set(item.id, item);
  }
  for (const item of Array.isArray(history) ? history : []) {
    if (!item || !item.id) continue;
    const current = byId.get(item.id);
    if (!current) byId.set(item.id, item);
    else if (!current.usage && item.usage) byId.set(item.id, { ...current, usage: item.usage });
  }
  return [...byId.values()];
}

// Deltas replace by id, prune the moving creation window, and never grow past
// the cache budget. Explicitly missing lookup ids are removed, not kept live.
export function mergeHistory(previous, changes, { since, deletedIds = [], budget = HISTORY_BUDGET } = {}) {
  const byId = new Map((previous || []).filter(Boolean).map((item) => [item.id, item]));
  for (const item of changes || []) {
    if (!item || !item.id) continue;
    const before = byId.get(item.id);
    const beforeAt = new Date(before && before.updatedAt).getTime();
    const nextAt = new Date(item.updatedAt).getTime();
    if (Number.isFinite(beforeAt) && Number.isFinite(nextAt) && nextAt < beforeAt) continue;
    const merged = { ...before, ...item };
    const parentChanged = before && ((item.updatedAt != null && item.updatedAt !== before.updatedAt)
      || (item.status != null && item.status !== before.status)
      || (Object.prototype.hasOwnProperty.call(item, "channel")
        && (item.channel && item.channel.id) !== (before.channel && before.channel.id)));
    if (parentChanged && !Object.prototype.hasOwnProperty.call(item, "executions")) {
      // A new parent snapshot cannot vouch for attempts fetched last cycle.
      merged.executions = undefined;
      merged.executionTotalCount = null;
    }
    byId.set(item.id, merged);
  }
  for (const id of deletedIds) byId.delete(id);
  const start = new Date(since).getTime();
  return [...byId.values()].filter((item) => new Date(item.createdAt).getTime() >= start)
    .sort(historyNewestFirst).slice(0, budget);
}

function historyNewestFirst(left, right) {
  const leftId = String(left.id || "").match(/^gid:\/\/axonhub\/Request\/(\d+)$/);
  const rightId = String(right.id || "").match(/^gid:\/\/axonhub\/Request\/(\d+)$/);
  // rc.5's CREATED_AT connection is ordered by numeric request id, not by the
  // millisecond precision of Date or the lexical representation of a GUID.
  if (leftId && rightId) {
    const a = BigInt(leftId[1]);
    const b = BigInt(rightId[1]);
    return a === b ? 0 : (a > b ? -1 : 1);
  }
  return newestFirst(left, right);
}

export function historyWatermark(requests, previous = null) {
  const times = (requests || []).map((item) => new Date(item.updatedAt).getTime()).filter(Number.isFinite);
  // Only server timestamps can establish a checkpoint. An empty delta keeps
  // its prior checkpoint; an empty snapshot must keep querying in full.
  const checkpoint = typeof previous === "string" && Number.isFinite(new Date(previous).getTime()) ? previous : null;
  return times.length ? new Date(Math.max(...times) - 1000).toISOString() : checkpoint;
}

export function historySnapshotDue(key, previousKey, at, now, complete) {
  return key !== previousKey || !complete || !at || now - at >= HISTORY_RECONCILE_MS;
}

function newestFirst(left, right) {
  const lt = new Date(left.createdAt).getTime();
  const rt = new Date(right.createdAt).getTime();
  const delta = (Number.isFinite(rt) ? rt : 0) - (Number.isFinite(lt) ? lt : 0);
  if (delta) return delta;
  return String(right.id || "").localeCompare(String(left.id || ""));
}

// Execution lookups mirror the visible lanes: the newest TRACK_CAP in-flight
// requests, plus the selected request if the user is looking at it.
export function executionIds(requests, selectedId) {
  const seen = new Set();
  const inflight = [];
  for (const item of [...(requests || [])].sort(newestFirst)) {
    if (!isInFlightStatus(item.status)) continue;
    if (seen.has(item.id)) continue;
    seen.add(item.id);
    inflight.push(item.id);
    if (inflight.length >= TRACK_CAP) break;
  }
  const ids = inflight;
  const selected = selectedId ? (requests || []).find((item) => item.id === selectedId) : null;
  if (selected && !ids.includes(selectedId)) {
    const selectedLive = isInFlightStatus(selected.status);
    if (selectedLive) {
      if (ids.length < TRACK_CAP) ids.push(selectedId);
      else ids[ids.length - 1] = selectedId;
    } else {
      // A completed selection is an extra detail lookup, not a live lane.
      ids.push(selectedId);
    }
  }
  return ids.filter(Boolean);
}

export function channelSelectionForbidden(errors) {
  if (!Array.isArray(errors)) return false;
  return errors.some((error) => {
    const message = String((error && error.message) || "").toLowerCase();
    const path = Array.isArray(error && error.path) ? error.path.map((part) => String(part).toLowerCase()) : [];
    const aboutChannel = path.includes("channel") || message.includes("channel") || message.includes("read_channels");
    const code = error && error.extensions && error.extensions.code;
    const forbidden = code === "FORBIDDEN" || message.includes("forbidden") || message.includes("permission") || message.includes("read_channels");
    return aboutChannel && forbidden;
  });
}

// try/catch as a value, so one failed query never rejects the whole cycle.
export async function settle(task) {
  try {
    return { ok: true, value: await task() };
  } catch (error) {
    return { ok: false, error };
  }
}

// A slower response from an older cycle must not overwrite a newer one.
export function commitIfCurrent(generation, current, apply) {
  if (generation !== current) return false;
  apply();
  return true;
}

// ---------------------------------------------------------------------------
// Saved parameters (pluginKV). Keys are per user: prefs.live.u<id>, or the
// shared prefs.live when the current user id is unknown.
// ---------------------------------------------------------------------------

export const PREFS_KEY = "prefs.live";
// pluginKV keys allow [A-Za-z0-9_.:-] only, so client ids are kept to the same
// shape before they are stored or restored.
const CLIENT_FILTER_PATTERN = /^[A-Za-z0-9_.:-]{1,64}$/;

export function prefsKeyFor(userId) {
  if (userId == null) return PREFS_KEY;
  if (Number.isSafeInteger(userId) && userId > 0) return `${PREFS_KEY}.u${userId}`;
  const match = String(userId).match(/(\d+)$/);
  if (!match) return PREFS_KEY;
  const number = Number(match[1]);
  return Number.isSafeInteger(number) && number > 0 ? `${PREFS_KEY}.u${number}` : PREFS_KEY;
}

export function defaultPrefs() {
  return {
    window: DEFAULT_WINDOW,
    limit: DEFAULT_LIMIT,
    refreshIdle: DEFAULT_REFRESH_IDLE,
    refreshBusy: DEFAULT_REFRESH_BUSY,
    clientFilter: "all",
    graphMode: DEFAULT_GRAPH_MODE,
    recentMinutes: DEFAULT_RECENT_MINUTES,
    showCount: true,
    showCost: true,
    showFailures: true,
    liveOnly: false,
    pageSize: DEFAULT_PAGE_SIZE,
  };
}

export function clampClientFilter(value) {
  if (typeof value !== "string") return "all";
  const candidate = value.trim();
  if (!candidate || candidate === "all") return "all";
  return CLIENT_FILTER_PATTERN.test(candidate) ? candidate : "all";
}

// "Live only" replaced the old "keep history" switch, which was checked by
// default. Stores written before 0.4.0-local.2 only have `keepHistory`, so its
// value is inverted once; the next save writes `liveOnly` and drops the old key.
function clampLiveOnly(raw) {
  if (typeof raw.liveOnly === "boolean") return raw.liveOnly;
  if (typeof raw.keepHistory === "boolean") return !raw.keepHistory;
  return false;
}

// Every value read from storage goes through this: one bad field never resets
// the others, and an unusable value falls back to its own default.
export function clampPrefs(raw) {
  const base = defaultPrefs();
  if (!raw || typeof raw !== "object" || Array.isArray(raw)) return base;
  return {
    window: clampWindow(raw.window),
    limit: clampLimit(raw.limit),
    refreshIdle: clampRefreshIdle(raw.refreshIdle),
    refreshBusy: clampRefreshBusy(raw.refreshBusy),
    clientFilter: clampClientFilter(raw.clientFilter),
    graphMode: clampGraphMode(raw.graphMode),
    recentMinutes: clampRecentMinutes(raw.recentMinutes),
    showCount: clampFlag(raw.showCount, base.showCount),
    showCost: clampFlag(raw.showCost, base.showCost),
    showFailures: clampFlag(raw.showFailures, base.showFailures),
    liveOnly: clampLiveOnly(raw),
    pageSize: clampPageSize(raw.pageSize),
  };
}

export function parsePrefs(value) {
  if (typeof value !== "string" || !value) return defaultPrefs();
  try {
    return clampPrefs(JSON.parse(value));
  } catch (error) {
    return defaultPrefs();
  }
}

export function serializePrefs(prefs) {
  return JSON.stringify(clampPrefs(prefs));
}

export function meQuery() {
  return "query LiveMe { me { id } }";
}

export function pluginKVQuery(key) {
  return `query LivePluginKV { pluginKV(key: ${gqlString(key)}) { key value } }`;
}

export function setPluginKVQuery(key, value) {
  return `mutation LiveSetPluginKV { setPluginKV(key: ${gqlString(key)}, value: ${gqlString(value)}) { key } }`;
}

export function meIdOf(response) {
  const me = response && response.data && response.data.me;
  const id = me && me.id;
  return typeof id === "string" && id ? id : null;
}

export function kvValueOf(response) {
  const entry = response && response.data && response.data.pluginKV;
  return entry && typeof entry.value === "string" ? entry.value : null;
}
