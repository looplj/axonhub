import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import test from "node:test";

import {
  CLIENTS,
  LINGER_MS,
  REQUEST_HUES,
  SPARE_HUES,
  buildStage,
  channelStatusText,
  compareAttemptOrder,
  finalChannelOf,
  formatTime,
  logRows,
  pageWindow,
  requestFocus,
  clientLabel,
  identifyClient,
  laneOffsetFor,
  normalize,
  requestHue,
  rowMotion,
  statusLine,
  toggleSelection,
  visibleExecutionIds,
} from "./ui/live/format.js";
import {
  DEFAULT_CAPS,
  HARD_CAPS,
  PATH_BUDGET,
  NO_CHANNEL,
  NO_KEY,
  buildFlowNodes,
  buildPaths,
  focusPathSet,
  nodeIdOf,
  otherNodeId,
} from "./ui/live/pathmodel.js";
import {
  MAX_VOLUME_WIDTH,
  MIN_VOLUME_WIDTH,
  OLDER_HUE,
  TOPO_IDLE_WIDTH,
  TOPO_LIVE_WIDTH,
  authoritativeCopy,
  aggregatePathSegments,
  AGGREGATE_WIDTH,
  FLOW_DOT_REDUCE_THRESHOLD,
  FLOW_DOT_DISABLE_THRESHOLD,
  FLOW_DOT_REDUCED_PATH_CAP,
  selectBudgetPaths,
  aliveIds,
  columnCaps,
  displayNodeId,
  dotTiming,
  drawOrder,
  flowDots,
  focusRequestIds,
  formatValue,
  hubTotals,
  mergeBadge,
  insertColumnNodes,
  layoutRoutes,
  reorderColumns,
  weightedCrossings,
  modelFamily,
  modelHue,
  nodeHeights,
  pathInputs,
  pathLayers,
  pathMeasure,
  pathNodeIds,
  pathWidths,
  placeBadges,
  portOffsets,
  responsiveLayout,
  retryChannels,
  routePath,
  routePoints,
  segmentHead,
  shownIdsOf,
  strokeWidth,
  visiblePaths,
} from "./ui/live/flowview.js";
import { iconSvg } from "./ui/live/icons.js";
import {
  DEFAULT_LIMIT,
  DEFAULT_REFRESH_BUSY,
  DEFAULT_REFRESH_IDLE,
  DEFAULT_WINDOW,
  FOLLOW_REFRESH,
  GRAPH_MODES,
  RECENT_MINUTES,
  clampGraphMode,
  clampRecentMinutes,
  HISTORY_BUDGET,
  HISTORY_RECONCILE_MS,
  LOOKUP_BATCH_SIZE,
  INFLIGHT_BUDGET,
  INFLIGHT_LIMIT,
  REFRESH_BUSY_OPTIONS,
  REFRESH_IDLE_SECONDS,
  STATS_MIN_MS,
  STALE_TTL_MS,
  TRACK_CAP,
  WINDOW_OPTIONS,
  attachCachedExecutions,
  attachExecutions,
  backfillDecision,
  channelRetryPlan,
  channelRetrySucceeded,
  clampClientFilter,
  clampLimit,
  clampPageSize,
  DEFAULT_PAGE_SIZE,
  PAGE_SIZES,
  effectiveLimit,
  LIMITS,
  UNLIMITED_LIMIT,
  clampPrefs,
  clampRefreshBusy,
  clampRefreshIdle,
  clampWindow,
  commitIfCurrent,
  defaultPrefs,
  effectiveRefresh,
  executionIds,
  executionsQuery,
  hasForbidden,
  historyQuery,
  historySnapshotDue,
  historyWatermark,
  isComplexityError,
  inflightQuery,
  isForbiddenError,
  kvValueOf,
  mapRequest,
  meIdOf,
  meQuery,
  mergeHistory,
  mergeRequests,
  requestBatches,
  nextInflightCursor,
  pageInfoOf,
  parsePrefs,
  pluginKVQuery,
  prefsKeyFor,
  readStateNodes,
  readTotals,
  requestStateQuery,
  retiredLiveIds,
  serializePrefs,
  setPluginKVQuery,
  settle,
  shouldRetryWithoutChannel,
  sinceFor,
  statsAccept,
  statsDue,
  statsQuery,
  statsTotalsForWindow,
  statsVisible,
  statsWindowMatches,
  transportErrors,
  windowMsFor,
} from "./ui/live/query.js";

function isNearPureRed(hex) {
  const raw = String(hex).trim().toLowerCase();
  if (raw === "#f00" || raw === "#ff0000") return true;
  const body = raw.replace(/^#/, "");
  const full = body.length === 3 ? body.split("").map((char) => char + char).join("") : body;
  if (full === "ff0000") return true;
  const r = Number.parseInt(full.slice(0, 2), 16);
  const g = Number.parseInt(full.slice(2, 4), 16);
  const b = Number.parseInt(full.slice(4, 6), 16);
  const max = Math.max(r, g, b);
  const min = Math.min(r, g, b);
  const delta = max - min;
  if (!delta) return false;
  let hue;
  if (max === r) hue = ((g - b) / delta) % 6;
  else if (max === g) hue = (b - r) / delta + 2;
  else hue = (r - g) / delta + 4;
  hue *= 60;
  if (hue < 0) hue += 360;
  const light = (max + min) / 2;
  const sat = delta / (255 - Math.abs(2 * light - 255));
  return (hue <= 8 || hue >= 352) && sat > 0.85;
}

function stage(requests, extra) {
  return buildStage({
    requests,
    now: extra.now,
    window: extra.window,
    selectedId: extra.selectedId ?? extra.focusId ?? null,
    clientFilter: extra.clientFilter ?? "all",
    limit: extra.limit,
    totals: extra.totals,
    historyCount: extra.historyCount,
    lingering: extra.lingering,
    stale: extra.stale,
    inFlightTotal: extra.inFlightTotal,
    inFlightMore: extra.inFlightMore,
  });
}

function request(partial) {
  return {
    status: "completed",
    modelID: "m",
    stream: false,
    source: "api",
    userAgent: "cursor/1",
    apiKey: { id: "k", name: "key", status: "enabled", type: "user" },
    channel: { id: "c", name: "ch" },
    ...partial,
  };
}

test("identifyClient matches known agents, playground, and unknown products", () => {
  const claude = identifyClient("claude-cli/1.2.3", "api");
  assert.deepEqual(claude, { id: "claude", name: "Claude Code", hue: "#d97757" });
  assert.equal(identifyClient("claude-cli-extra/9", "api").id, "claude");

  const cursor = identifyClient("cursor/0.50", "api");
  assert.equal(cursor.id, "cursor");
  assert.equal(cursor.name, "Cursor");
  assert.equal(cursor.hue, "#14b8a6");

  const playground = identifyClient(
    "Mozilla/5.0 (Macintosh) AppleWebKit/537.36 Chrome/120.0.0.0 Safari/537.36",
    "playground",
  );
  assert.deepEqual(playground, { id: "playground", name: "Playground", hue: "#8b5cf6" });

  const unknown = identifyClient("", "api");
  assert.deepEqual(unknown, { id: "unknown", name: "未知客户端", hue: "#64748b" });
  assert.equal(identifyClient("   ", "api").id, "unknown");
  assert.equal(identifyClient("", "test").id, "test");

  const python = identifyClient("Python-urllib/3.11", "api");
  const again = identifyClient("Python-urllib/3.11", "api");
  assert.equal(python.id, "python-urllib");
  assert.equal(python.name, "Python-urllib");
  assert.ok(SPARE_HUES.includes(python.hue));
  assert.equal(python.hue, again.hue);
  assert.equal(isNearPureRed(python.hue), false);
});

test("unknown client name follows the locale and a suffix is not a failover", () => {
  const unknown = identifyClient("", "api");
  assert.equal(clientLabel(unknown, "en"), "Unknown client");
  assert.equal(clientLabel(unknown, "zh-CN"), "未知客户端");
  assert.equal(clientLabel(identifyClient("cursor/1", "api"), "zh-CN"), "Cursor");
  assert.equal(rowMotion("ch1:", "ch1:abcd"), "refine");
  assert.equal(rowMotion("", "ch1:abcd"), "assign");
  assert.equal(rowMotion("ch1:abcd", "ch2:abcd"), "switch");
  assert.equal(rowMotion("ch1:aaaa", "ch1:bbbb"), "switch");
  assert.equal(rowMotion("ch1:abcd", "ch1:abcd"), "same");
});

test("known and spare hues are not red", () => {
  for (const client of CLIENTS) assert.equal(isNearPureRed(client.hue), false, client.id);
  for (const hue of SPARE_HUES) assert.equal(isNearPureRed(hue), false, hue);
});

test("live window keeps old in-flight work and drops stale completed requests", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (minutes) => new Date(now.getTime() - minutes * 60 * 1000).toISOString();
  const view = stage([
    request({ id: "processing-old", createdAt: at(120), status: "processing" }),
    request({ id: "completed-stale", createdAt: at(16), status: "completed" }),
    request({ id: "completed-fresh", createdAt: at(10), status: "completed" }),
  ], { now, window: "live" });
  const ids = view.log.map((row) => row.id);
  assert.ok(ids.includes("processing-old"));
  assert.ok(ids.includes("completed-fresh"));
  assert.equal(ids.includes("completed-stale"), false);
});

test("today window uses the local day boundary", () => {
  const now = new Date(2026, 10, 8, 0, 10, 0);
  const start = new Date(2026, 10, 8, 0, 0, 0);
  const view = stage([
    request({ id: "yesterday-done", createdAt: new Date(2026, 10, 7, 23, 50, 0).toISOString(), status: "completed" }),
    request({ id: "yesterday-live", createdAt: new Date(2026, 10, 7, 22, 0, 0).toISOString(), status: "processing" }),
    request({ id: "before-midnight", createdAt: new Date(start.getTime() - 1).toISOString(), status: "completed" }),
    request({ id: "at-midnight", createdAt: start.toISOString(), status: "completed" }),
    request({ id: "today-done", createdAt: new Date(2026, 10, 8, 0, 1, 0).toISOString(), status: "completed" }),
  ], { now, window: "today" });
  const ids = view.log.map((row) => row.id);
  assert.deepEqual(ids.slice().sort(), ["at-midnight", "today-done", "yesterday-live"]);
});

test("client caps keep the selected client and report the hidden count", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (minutes) => new Date(now.getTime() - minutes * 60 * 1000).toISOString();
  const specs = [
    ["cursor", "cursor/1", 1, "processing"],
    ["claude", "claude-cli/1", 2, "processing"],
    ["codex", "codex/1", 3, "processing"],
    ["gemini", "geminicli/1", 4, "processing"],
    ["copilot", "copilot/1", 5, "processing"],
    ["opencode", "opencode/1", 6, "processing"],
    ["pi", "pi/1", 7, "processing"],
    ["crush", "crush/1", 8, "processing"],
    ["goose", "goose/1", 9, "completed"],
    ["cline", "cline/1", 10, "completed"],
  ];
  const requests = specs.map(([client, userAgent, minutes, status]) => request({
    id: `c-${client}`,
    userAgent,
    createdAt: at(minutes),
    status,
    channel: { id: `ch-${client}`, name: client },
  }));
  const overview = stage(requests, { now, window: "live" });
  assert.equal(overview.clients.length, 8);
  assert.equal(overview.nodeOverflow.clients, 2);
  assert.equal(overview.focusId, "");

  const selected = stage(requests, { now, window: "live", selectedId: "c-goose" });
  const ids = selected.clients.map((client) => client.id);
  assert.equal(ids.length, 9);
  assert.ok(ids.includes("goose"));
  assert.ok(ids.includes("cursor"));
  assert.equal(ids.includes("cline"), false);
  assert.equal(selected.nodeOverflow.clients, 1);
  assert.equal(selected.focusId, "c-goose");
});

test("channel rows split on suffix and keep the latest execution", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const split = stage([request({
    id: "split",
    createdAt: now.toISOString(),
    executions: [
      {
        id: "e1",
        createdAt: new Date(now.getTime() - 2000).toISOString(),
        status: "failed",
        modelID: "m",
        channel: { id: "c1", name: "Alpha" },
        channelAPIKeySuffix: "aaaa",
        errorMessage: "old",
        responseStatusCode: 500,
      },
      {
        id: "e2",
        createdAt: new Date(now.getTime() - 1000).toISOString(),
        status: "completed",
        modelID: "m",
        metricsLatencyMs: 321,
        channel: { id: "c1", name: "Alpha" },
        channelAPIKeySuffix: "bbbb",
      },
    ],
  })], { now, window: "live" });
  assert.equal(split.channels.length, 2);
  assert.deepEqual(split.channels.map((row) => row.suffix).sort(), ["aaaa", "bbbb"]);

  const merged = stage([request({
    id: "merged",
    createdAt: now.toISOString(),
    metricsLatencyMs: 999,
    executions: [
      {
        id: "e1",
        createdAt: new Date(now.getTime() - 2000).toISOString(),
        status: "failed",
        modelID: "m",
        metricsLatencyMs: 50,
        channel: { id: "c1", name: "Alpha" },
        channelAPIKeySuffix: "aaaa",
        errorMessage: "x".repeat(90),
        responseStatusCode: 500,
      },
      {
        id: "e2",
        createdAt: new Date(now.getTime() - 1000).toISOString(),
        status: "completed",
        modelID: "mapped",
        metricsLatencyMs: 321,
        channel: { id: "c1", name: "Alpha" },
        channelAPIKeySuffix: "aaaa",
      },
    ],
  })], { now, window: "live" });
  assert.equal(merged.channels.length, 1);
  assert.equal(merged.channels[0].kind, "completed");
  assert.equal(merged.channels[0].latencyMs, 321);
  assert.equal(merged.channels[0].errorMessage, "");
});

test("overview selects nothing and every processing lane answers its own request", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const requests = [
    request({
      id: "older",
      createdAt: new Date(now.getTime() - 60 * 1000).toISOString(),
      status: "processing",
      channel: { id: "ch-old", name: "Old" },
    }),
    request({
      id: "newer",
      createdAt: now.toISOString(),
      status: "processing",
      channel: { id: "ch-new", name: "New" },
    }),
  ];
  const overview = stage(requests, { now, window: "live" });
  assert.equal(overview.focusId, "");
  assert.equal(overview.focus, null);
  assert.equal(overview.counts.inFlight, 2);
  assert.equal(overview.tracks.length, 2);
  assert.equal(overview.channels.find((row) => row.channelId === "ch-new").kind, "answering");
  assert.equal(overview.channels.find((row) => row.channelId === "ch-old").kind, "answering");

  // A newer arrival never steals an explicit selection.
  const selected = stage([
    ...requests,
    request({
      id: "newest",
      createdAt: new Date(now.getTime() + 1000).toISOString(),
      status: "processing",
      channel: { id: "ch-newest", name: "Newest" },
    }),
  ], { now, window: "live", selectedId: "older" });
  assert.equal(selected.focusId, "older");
  assert.equal(selected.channels.find((row) => row.channelId === "ch-old").kind, "answering");
  assert.equal(selected.channels.find((row) => row.channelId === "ch-new").kind, "other");
});

test("a channel key shared by two in-flight requests shows the focused one", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const attempt = (id, offset) => ({
    id,
    createdAt: new Date(now.getTime() - offset).toISOString(),
    status: "processing",
    modelID: "m",
    channel: { id: "c1", name: "Alpha" },
    channelAPIKeySuffix: "c946",
  });
  const view = stage([
    request({
      id: "older",
      createdAt: new Date(now.getTime() - 30 * 1000).toISOString(),
      status: "processing",
      executions: [attempt("e-old", 500)],
    }),
    request({
      id: "newer",
      createdAt: now.toISOString(),
      status: "processing",
      executions: [attempt("e-new", 2000)],
    }),
  ], { now, window: "live" });
  assert.equal(view.focusId, "");
  assert.equal(view.tracks.length, 2);
  assert.equal(view.channels.length, 1);
  assert.equal(view.channels[0].kind, "answering");
  assert.equal(view.channels[0].tracks.length, 2);
  assert.deepEqual(view.channels[0].tracks.map((track) => track.index).sort(), [1, 2]);
  assert.equal(new Set(view.channels[0].tracks.map((track) => track.hue)).size, 2);
});

test("failed errors truncate at 80 characters", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const message = "e".repeat(81);
  const view = stage([request({
    id: "bad",
    createdAt: now.toISOString(),
    status: "failed",
    executions: [{
      id: "e",
      createdAt: now.toISOString(),
      status: "failed",
      modelID: "m",
      responseStatusCode: 429,
      errorMessage: message,
      channel: { id: "c9", name: "Nine" },
      channelAPIKeySuffix: "zzzz",
    }],
  })], { now, window: "live" });
  assert.equal(view.channels[0].kind, "failed");
  assert.equal(view.channels[0].errorMessage, `${"e".repeat(80)}…`);
  assert.equal(view.channels[0].responseStatusCode, 429);

  const exact = stage([request({
    id: "exact",
    createdAt: now.toISOString(),
    status: "canceled",
    executions: [{
      id: "e",
      createdAt: now.toISOString(),
      status: "canceled",
      modelID: "m",
      errorMessage: "e".repeat(80),
      channel: { id: "c8", name: "Eight" },
    }],
  })], { now, window: "live" });
  assert.equal(exact.channels[0].kind, "failed");
  assert.equal(exact.channels[0].errorMessage, "e".repeat(80));
});

test("channel status copy omits empty parts", () => {
  assert.equal(channelStatusText("answering", "zh-CN"), "回答中…");
  assert.equal(channelStatusText("other", "en"), "Answering another request…");
  assert.equal(channelStatusText("pending", "zh-Hant"), "等待中");
  assert.equal(channelStatusText("pending", "en-US"), "Waiting");
  assert.equal(channelStatusText("completed", "zh", { latencyMs: 1200 }), "已完成 · 1.2s");
  assert.equal(channelStatusText("failed", "en", { code: 500, message: "boom" }), "Failed · 500 · boom");
  assert.equal(channelStatusText("failed", "en", { code: 500, message: "" }), "Failed · 500");
  assert.equal(channelStatusText("failed", "zh-CN", { message: "boom" }), "失败 · boom");
  assert.equal(channelStatusText("failed", "en", {}), "Failed");
});

test("selection is explicit, survives new requests, and clears when it leaves the window", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (minutes) => new Date(now.getTime() - minutes * 60 * 1000).toISOString();
  const idle = stage([
    request({ id: "kept", createdAt: at(5), status: "completed", modelID: "old-model" }),
    request({ id: "live", createdAt: at(1), status: "processing", modelID: "new-model" }),
  ], { now, window: "live" });
  assert.equal(idle.focusId, "");
  assert.equal(idle.focus, null);
  assert.equal(idle.tracks.length, 1);
  assert.equal(idle.tracks[0].id, "live");

  const selected = stage([
    request({ id: "kept", createdAt: at(5), status: "completed", modelID: "old-model" }),
    request({ id: "live", createdAt: at(1), status: "processing", modelID: "new-model" }),
  ], { now, window: "live", selectedId: "kept" });
  assert.equal(selected.focusId, "kept");
  assert.equal(selected.focus.modelID, "old-model");

  const released = stage([
    request({ id: "gone", createdAt: at(120), status: "completed" }),
    request({ id: "stay", createdAt: at(1), status: "processing" }),
  ], { now, window: "live", selectedId: "gone" });
  assert.equal(released.focusId, "");
});

test("status line names the client and model without a routing reason", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const view = stage([request({
    id: "s1",
    createdAt: new Date(now.getTime() - 1000).toISOString(),
    status: "completed",
    modelID: "gpt-4o",
    stream: true,
    userAgent: "cursor/0.50",
    metricsLatencyMs: 1200,
    channel: { id: "c", name: "west" },
    executions: [
      {
        id: "e1",
        createdAt: new Date(now.getTime() - 900).toISOString(),
        status: "failed",
        modelID: "gpt-4o",
        channel: { id: "c", name: "west" },
        channelAPIKeySuffix: "aa",
      },
      {
        id: "e2",
        createdAt: new Date(now.getTime() - 500).toISOString(),
        status: "completed",
        modelID: "gpt-4o",
        metricsLatencyMs: 800,
        channel: { id: "c", name: "west" },
        channelAPIKeySuffix: "aa",
      },
    ],
  })], { now, window: "live", selectedId: "s1" });
  const line = statusLine(view, "en");
  assert.match(line, /Cursor/);
  assert.match(line, /gpt-4o/);
  assert.match(line, /attempt 2/);
  const chinese = statusLine(view, "zh-CN");
  assert.match(chinese, /第 2 次执行/);
  assert.match(chinese, /gpt-4o/);
  for (const sentence of [line, chinese]) {
    const folded = sentence.toLowerCase();
    for (const word of ["路由", "route", "because", "why"]) {
      assert.equal(folded.includes(word), false, word);
    }
  }
  assert.equal(formatTime(new Date(2026, 0, 2, 3, 4, 5), "zh-CN"), "03:04:05");
});

test("window totals replace the page counts while the list stays the latest page", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const requests = [0, 1, 2].map((index) => request({
    id: `r${index}`,
    createdAt: new Date(now.getTime() - index * 1000).toISOString(),
    status: index === 0 ? "failed" : "completed",
  }));
  const view = stage(requests, {
    now,
    window: "today",
    limit: 50,
    totals: { requests: 80, inFlight: 4, failed: 7 },
  });
  assert.equal(view.shown, 3);
  assert.equal(view.log.length, 3);
  assert.equal(view.counts.requests, 80);
  assert.equal(view.counts.inFlight, 4);
  assert.equal(view.counts.failed, 7);
  assert.deepEqual(view.note, { kind: "list", count: 3 });
});

test("a complete window uses the totals and does not add a sample note", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const view = stage([
    request({ id: "a", createdAt: now.toISOString(), status: "failed" }),
    request({ id: "b", createdAt: now.toISOString(), status: "processing" }),
  ], {
    now,
    window: "live",
    limit: 50,
    totals: { requests: 2, inFlight: 1, failed: 1 },
  });
  assert.equal(view.counts.requests, 2);
  assert.equal(view.counts.inFlight, 1);
  assert.equal(view.counts.failed, 1);
  assert.equal(view.note, null);
});

test("a client filter counts the fetched page when the window is larger", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const view = stage([
    request({ id: "cursor", userAgent: "cursor/1", createdAt: now.toISOString(), status: "failed" }),
    request({ id: "claude", userAgent: "claude-cli/1", createdAt: now.toISOString(), status: "processing" }),
  ], {
    now,
    window: "today",
    limit: 2,
    clientFilter: "cursor",
    totals: { requests: 40, inFlight: 3, failed: 9 },
  });
  assert.equal(view.shown, 1);
  assert.equal(view.counts.requests, 1);
  assert.equal(view.counts.inFlight, 0);
  assert.equal(view.counts.failed, 1);
  assert.deepEqual(view.note, { kind: "sample", count: 2 });
});

test("a client filter over a complete window is that client's real count", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const view = stage([
    request({ id: "cursor", userAgent: "cursor/1", createdAt: now.toISOString() }),
    request({ id: "claude", userAgent: "claude-cli/1", createdAt: now.toISOString() }),
  ], {
    now,
    window: "today",
    limit: 50,
    clientFilter: "cursor",
    totals: { requests: 2, inFlight: 0, failed: 0 },
  });
  assert.equal(view.counts.requests, 1);
  assert.equal(view.note, null);
});

test("without totals a full page is labeled as the latest rows", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const requests = [0, 1].map((index) => request({
    id: `r${index}`,
    createdAt: new Date(now.getTime() - index * 1000).toISOString(),
  }));
  const view = stage(requests, { now, window: "live", limit: 2 });
  assert.equal(view.counts.requests, 2);
  assert.deepEqual(view.note, { kind: "sample", count: 2 });
});

test("the list note counts the history page, not extra old in-flight rows", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (minutes) => new Date(now.getTime() - minutes * 60 * 1000).toISOString();
  const view = stage([
    request({ id: "long", createdAt: at(120), status: "processing" }),
    request({ id: "done", createdAt: at(1), status: "completed" }),
  ], {
    now,
    window: "live",
    limit: 50,
    totals: { requests: 80, inFlight: 1, failed: 4 },
    historyCount: 50,
  });
  assert.equal(view.windowCount, 2);
  assert.equal(view.pageCount, 50);
  assert.deepEqual(view.note, { kind: "list", count: 50 });
});

test("format and page sources stay inside the plugin boundary", () => {
  const formatSource = readFileSync(new URL("./ui/live/format.js", import.meta.url), "utf8");
  assert.equal(formatSource.includes("document"), false);
  assert.equal(formatSource.includes("axonhub"), false);
  assert.equal(formatSource.includes("Date.now"), false);
  assert.equal(/new Date\(\s*\)/.test(formatSource), false);

  for (const file of ["flowview.js", "pathmodel.js"]) {
    const source = readFileSync(new URL(`./ui/live/${file}`, import.meta.url), "utf8");
    // Property access only; the word "window" also names the time window.
    assert.equal(/\bdocument\.[a-z]/.test(source), false, file);
    assert.equal(/\bwindow\.[a-z]|globalThis/.test(source), false, file);
    assert.equal(source.includes("Date.now"), false, file);
    assert.equal(/new Date\(\s*\)/.test(source), false, file);
  }

  const querySource = readFileSync(new URL("./ui/live/query.js", import.meta.url), "utf8");
  assert.equal(querySource.includes("document"), false);
  assert.equal(querySource.includes("window.axonhub"), false);
  assert.equal(querySource.includes("Date.now"), false);
  assert.equal(/new Date\(\s*\)/.test(querySource), false);

  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  for (const word of ["requestBody", "responseBody", "requestHeaders", "responseHeaders", "responseChunks", "requestURL", "usageLogs"]) {
    assert.equal(appSource.includes(word), false, word);
  }
  assert.equal(appSource.includes("alert("), false);

  const claude = iconSvg("claude");
  assert.match(claude, /<svg/);
  assert.match(claude, /currentColor/);
  assert.equal(claude.includes("<script"), false);
  assert.equal(/\son[a-z]+=/i.test(claude), false);
  assert.match(iconSvg("python-urllib"), />P</);
});

test("query builders keep the window, the separate in-flight query, and first: 1 counts", () => {
  const history = historyQuery(true);
  assert.match(history, /first: \$first/);
  assert.match(history, /createdAtGTE: \$since/);
  assert.equal(history.includes("statusIn"), false);
  assert.match(history, /channel \{ id name \} channelID/);
  assert.equal(history.includes("totalCount"), false);

  const historyNoChannel = historyQuery(false);
  assert.equal(historyNoChannel.includes("channel { id name }"), false);
  assert.match(historyNoChannel, /channelID/);

  const inflight = inflightQuery(true);
  assert.match(inflight, /statusIn: \[pending, processing\]/);
  assert.equal(inflight.includes("createdAtGTE"), false);
  assert.match(inflight, /\$after: Cursor/);
  assert.match(inflight, /pageInfo \{ hasNextPage endCursor \}/);
  assert.equal(inflight.includes("executions("), false);
  assert.equal(inflight.includes("totalCount"), false);
  assert.match(inflight, /channel \{ id name \} channelID/);
  for (const query of [history, historyNoChannel, inflight]) {
    assert.match(query, /channelID/);
  }

  const stats = statsQuery();
  assert.equal((stats.match(/first: 1/g) || []).length, 3);
  for (const query of [history, inflight, stats, executionsQuery(["a"], false)]) {
    assert.equal(query.includes("first: 0"), false);
  }
  assert.equal(executionsQuery(["a"], false).includes("channel { id name }"), false);

  const executions = executionsQuery(["a", "b"], true);
  assert.match(executions, /executions\(first: 8, orderBy: \{ field: CREATED_AT, direction: DESC \}\)/);
  assert.match(executions, /totalCount/);
  assert.match(executions, /channel \{ id name \} channelID/);

  const state = requestStateQuery(["a", "b"], false);
  assert.match(state, /requests\(first: 2, where: \{ idIn: \["a", "b"\] \}\)/);
  assert.equal(state.includes("node(id:"), false);
  assert.match(state, /executions\(first: 8,/);
  assert.match(state, /channelID/);
  assert.equal(requestStateQuery(["a"], true).includes("channel { id name }"), true);
});

test("stats read only totalCount from a valid first page", () => {
  assert.deepEqual(readTotals({
    window: { totalCount: 80, edges: [{ node: { id: "a" } }] },
    inFlight: { totalCount: 4 },
    failed: { totalCount: 7 },
  }), { requests: 80, inFlight: 4, failed: 7 });
  assert.equal(readTotals({ window: { totalCount: 1 }, inFlight: null, failed: { totalCount: 0 } }), null);
  assert.equal(readTotals({ window: { edges: [] }, inFlight: { totalCount: 0 }, failed: { totalCount: 0 } }), null);
  assert.equal(readTotals({ window: { totalCount: -1 }, inFlight: { totalCount: 0 }, failed: { totalCount: 0 } }), null);
});

test("time windows, row limits, refresh options, and stats throttling have stable defaults", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  assert.equal(DEFAULT_WINDOW, "2h");
  assert.equal(windowMsFor("5m"), 5 * 60 * 1000);
  assert.equal(windowMsFor("10m"), 10 * 60 * 1000);
  assert.equal(windowMsFor("15m"), 15 * 60 * 1000);
  assert.equal(windowMsFor("30m"), 30 * 60 * 1000);
  assert.equal(windowMsFor("1h"), 60 * 60 * 1000);
  assert.equal(windowMsFor("2h"), 120 * 60 * 1000);
  assert.equal(windowMsFor("today"), null);
  assert.equal(windowMsFor("bad"), 120 * 60 * 1000);
  assert.equal(clampWindow("bad"), DEFAULT_WINDOW);
  assert.equal(WINDOW_OPTIONS.map((option) => option.id).join(","), "5m,10m,15m,30m,1h,2h,today,24h");

  assert.equal(sinceFor("30m", now).getTime(), now.getTime() - 30 * 60 * 1000);
  assert.equal(sinceFor("today", now).getTime(), new Date(2026, 5, 1, 0, 0, 0).getTime());

  assert.equal(DEFAULT_LIMIT, 100);
  assert.equal(clampLimit("200"), 200);
  assert.equal(clampLimit("7"), 100);
  assert.equal(clampLimit("0"), 100);
  assert.ok(INFLIGHT_LIMIT > 0);

  assert.equal(DEFAULT_REFRESH_IDLE, 60);
  assert.equal(DEFAULT_REFRESH_BUSY, 2);
  assert.deepEqual(REFRESH_IDLE_SECONDS, [5, 10, 20, 30, 60]);
  assert.deepEqual(REFRESH_BUSY_OPTIONS, [2, 5, 10, "follow"]);
  assert.equal(clampRefreshIdle("20"), 20);
  assert.equal(clampRefreshIdle("2"), 60);
  assert.equal(clampRefreshIdle("bad"), 60);
  assert.equal(clampRefreshBusy("5"), 5);
  assert.equal(clampRefreshBusy("follow"), FOLLOW_REFRESH);
  assert.equal(clampRefreshBusy("60"), 2);
  assert.equal(clampRefreshBusy("bad"), 2);

  assert.equal(statsDue(0, now), true);
  assert.equal(statsDue(now.getTime() - STATS_MIN_MS + 1, now), false);
  assert.equal(statsDue(now.getTime() - STATS_MIN_MS, now), true);
  assert.equal(STATS_MIN_MS, 10 * 1000);
});

test("the busy refresh cadence is used for in-flight work and never slower than idle", () => {
  assert.equal(effectiveRefresh(60, 2, false), 60);
  assert.equal(effectiveRefresh(60, 2, true), 2);
  assert.equal(effectiveRefresh("30", "5", true), 5);
  // follow reuses the idle cadence in both states.
  assert.equal(effectiveRefresh(20, FOLLOW_REFRESH, true), 20);
  assert.equal(effectiveRefresh(20, FOLLOW_REFRESH, false), 20);
  // min semantics: a busy value slower than idle is capped by idle.
  assert.equal(effectiveRefresh(5, 10, true), 5);
  assert.equal(effectiveRefresh(10, 10, true), 10);
  // illegal values fall back to their own defaults, then to min semantics.
  assert.equal(effectiveRefresh("bad", "bad", true), 2);
  assert.equal(effectiveRefresh("bad", "bad", false), 60);
  assert.equal(effectiveRefresh(5, "bad", true), 2);
});

test("saved parameters are keyed per user and every stored value is clamped", () => {
  assert.equal(prefsKeyFor("gid://axonhub/user/42"), "prefs.live.u42");
  assert.equal(prefsKeyFor("gid://axonhub/user/1"), "prefs.live.u1");
  assert.equal(prefsKeyFor(7), "prefs.live.u7");
  assert.equal(prefsKeyFor(null), "prefs.live");
  assert.equal(prefsKeyFor(undefined), "prefs.live");
  assert.equal(prefsKeyFor("gid://axonhub/user/"), "prefs.live");
  assert.equal(prefsKeyFor("nobody"), "prefs.live");
  assert.equal(prefsKeyFor(0), "prefs.live");

  assert.deepEqual(defaultPrefs(), {
    window: "2h",
    limit: 100,
    refreshIdle: 60,
    refreshBusy: 2,
    clientFilter: "all",
    graphMode: "topo",
    recentMinutes: 30,
    showCount: true,
    showCost: true,
    showFailures: true,
    liveOnly: false,
    pageSize: 50,
  });

  assert.deepEqual(parsePrefs(null), defaultPrefs());
  assert.deepEqual(parsePrefs(""), defaultPrefs());
  assert.deepEqual(parsePrefs("not json"), defaultPrefs());
  assert.deepEqual(parsePrefs("[]"), defaultPrefs());

  const stored = parsePrefs(JSON.stringify({
    window: "30m",
    limit: "200",
    refreshIdle: "10",
    refreshBusy: "follow",
    clientFilter: "claude",
    graphMode: "cost",
    recentMinutes: "5",
    showCount: false,
    showCost: true,
    showFailures: false,
    liveOnly: true,
    pageSize: 50,
  }));
  assert.deepEqual(stored, {
    window: "30m",
    limit: 200,
    refreshIdle: 10,
    refreshBusy: "follow",
    clientFilter: "claude",
    graphMode: "cost",
    recentMinutes: 5,
    showCount: false,
    showCost: true,
    showFailures: false,
    liveOnly: true,
    pageSize: 50,
  });

  // One bad field never resets the others.
  const mixed = parsePrefs(JSON.stringify({
    window: "bad",
    limit: 7,
    refreshIdle: 2,
    refreshBusy: 30,
    clientFilter: "has space",
    graphMode: "sankey",
    recentMinutes: 7,
    showCount: "no",
    showCost: 0,
    showFailures: "false",
    liveOnly: "sometimes",
    pageSize: 50,
  }));
  assert.deepEqual(mixed, {
    window: "2h",
    limit: 100,
    refreshIdle: 60,
    refreshBusy: 2,
    clientFilter: "all",
    graphMode: "topo",
    recentMinutes: 30,
    showCount: true,
    showCost: true,
    showFailures: true,
    liveOnly: false,
    pageSize: 50,
  });

  assert.equal(clampClientFilter("cursor"), "cursor");
  assert.equal(clampClientFilter("all"), "all");
  assert.equal(clampClientFilter(""), "all");
  assert.equal(clampClientFilter(12), "all");
  assert.equal(clampClientFilter('x" OR 1'), "all");
  assert.equal(clampClientFilter("a".repeat(65)), "all");
  assert.equal(clampClientFilter("python-urllib"), "python-urllib");

  assert.equal(serializePrefs({ window: "bad", limit: 50 }), JSON.stringify({
    window: "2h",
    limit: 50,
    refreshIdle: 60,
    refreshBusy: 2,
    clientFilter: "all",
    graphMode: "topo",
    recentMinutes: 30,
    showCount: true,
    showCost: true,
    showFailures: true,
    liveOnly: false,
    pageSize: 50,
  }));
  assert.deepEqual(clampPrefs(null), defaultPrefs());
});

test("the live-only switch migrates a stored keep-history preference", () => {
  // Older stores only had keepHistory, which was on by default; its value is
  // inverted once so an existing user keeps the view they had.
  assert.equal(clampPrefs({ keepHistory: true }).liveOnly, false);
  assert.equal(clampPrefs({ keepHistory: false }).liveOnly, true);
  assert.equal(parsePrefs(JSON.stringify({ keepHistory: false })).liveOnly, true);
  // No legacy value at all falls back to the default (off).
  assert.equal(clampPrefs({}).liveOnly, false);
  assert.equal(clampPrefs(null).liveOnly, false);
  // A stored liveOnly wins over the legacy key, and the next save drops it.
  assert.equal(clampPrefs({ liveOnly: true, keepHistory: true }).liveOnly, true);
  assert.equal(clampPrefs({ liveOnly: false, keepHistory: false }).liveOnly, false);
  const saved = serializePrefs({ liveOnly: true, keepHistory: true });
  assert.equal(saved.includes("keepHistory"), false);
  assert.equal(JSON.parse(saved).liveOnly, true);
  // A non-boolean legacy value is ignored rather than flipping the switch.
  assert.equal(clampPrefs({ keepHistory: "yes" }).liveOnly, false);
});

test("plugin KV queries use the bridge contract and stay inside the key charset", () => {
  const read = pluginKVQuery("prefs.live.u42");
  assert.match(read, /pluginKV\(key: "prefs\.live\.u42"\) \{ key value \}/);

  const write = setPluginKVQuery("prefs.live", '{"window":"2h"}');
  assert.match(write, /^mutation /);
  assert.ok(write.includes('setPluginKV(key: "prefs.live"'));
  assert.ok(write.includes('value: "{\\"window\\":\\"2h\\"}"'));
  assert.ok(write.includes("{ key }"));

  assert.match(meQuery(), /me \{ id \}/);

  assert.equal(meIdOf({ data: { me: { id: "gid://axonhub/user/3" } } }), "gid://axonhub/user/3");
  assert.equal(meIdOf({ data: { me: null } }), null);
  assert.equal(meIdOf({ data: null, errors: [{ message: "Forbidden" }] }), null);
  assert.equal(meIdOf(null), null);

  assert.equal(kvValueOf({ data: { pluginKV: { key: "prefs.live", value: "{}" } } }), "{}");
  assert.equal(kvValueOf({ data: { pluginKV: null } }), null);
  assert.equal(kvValueOf({ data: {} }), null);
});

test("the page keeps both refresh cadences and saves parameters through the bridge", () => {
  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.match(appSource, /#idle-refresh/);
  assert.match(appSource, /#busy-refresh/);
  assert.match(appSource, /effectiveRefresh\(refreshIdle, refreshBusy,/);
  assert.match(appSource, /setPluginKVQuery\(prefsKey, serializePrefs\(currentPrefs\(\)\)\)/);
  assert.match(appSource, /setTimeout\(writePrefs, PREFS_DEBOUNCE_MS\)/);
  assert.match(appSource, /if \(!canWriteKV\) return;/);
  assert.equal(/localStorage/.test(appSource), false);

  const html = readFileSync(new URL("./ui/live/index.html", import.meta.url), "utf8");
  assert.match(html, /id="idle-refresh"/);
  assert.match(html, /id="busy-refresh"/);
  assert.equal(html.includes('id="refresh"'), false);
  for (const id of ["filter-label", "window-label", "limit-label", "idle-refresh-label", "busy-refresh-label"]) {
    assert.match(html, new RegExp(`id="${id}" class="control-label"`));
  }
  assert.equal(/class="sr-only"/.test(html), false);

  const css = readFileSync(new URL("./ui/live/style.css", import.meta.url), "utf8");
  assert.match(css, /\.control-label \{[^}]*font-size:\s*11px/);
});

test("in-flight and history merge by request id and keep old long requests", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (minutes) => new Date(now.getTime() - minutes * 60 * 1000).toISOString();
  const longRequest = request({
    id: "long",
    createdAt: at(180),
    status: "processing",
    userAgent: "cursor/1",
  });
  const merged = mergeRequests(
    [longRequest, request({ id: "fresh-inflight", createdAt: at(2), status: "processing" })],
    [
      request({ id: "long", createdAt: at(180), status: "completed" }),
      request({ id: "old-done", createdAt: at(180), status: "completed" }),
      request({ id: "fresh-inflight", createdAt: at(2), status: "processing" }),
      request({ id: "fresh-done", createdAt: at(1), status: "completed" }),
    ],
  );
  assert.equal(merged.length, 4);
  assert.equal(merged.find((item) => item.id === "long").status, "processing");
  assert.equal(merged.find((item) => item.id === "fresh-inflight").status, "processing");

  const view = stage(merged, { now, window: "live", windowMs: windowMsFor("30m") });
  const ids = view.log.map((row) => row.id);
  assert.ok(ids.includes("long"));
  assert.ok(ids.includes("fresh-inflight"));
  assert.ok(ids.includes("fresh-done"));
  assert.equal(ids.includes("old-done"), false);
});

function concurrentSet(now, count, partial) {
  return Array.from({ length: count }, (_, index) => request({
    id: `r${index}`,
    createdAt: new Date(now.getTime() - index * 1000).toISOString(),
    status: "processing",
    userAgent: "cursor/1",
    apiKey: { id: "k", name: "key", status: "enabled", type: "user" },
    channel: { id: "c1", name: "Alpha" },
    executions: [{
      id: `e${index}`,
      createdAt: new Date(now.getTime() - index * 1000).toISOString(),
      status: "processing",
      modelID: "m",
      channel: { id: "c1", name: "Alpha" },
      channelAPIKeySuffix: "same",
    }],
    ...partial,
  }));
}

test("request colors are stable per id, unique enough, and never red", () => {
  assert.ok(REQUEST_HUES.length >= TRACK_CAP);
  for (const hue of REQUEST_HUES) assert.equal(isNearPureRed(hue), false, hue);
  const ids = ["r0", "r1", "r2", "long-request-id", "9f3b2a", "r0"];
  for (const id of ids) {
    assert.equal(requestHue(id), requestHue(id));
    assert.equal(isNearPureRed(requestHue(id)), false, id);
  }
  assert.equal(requestHue("failure-is-red"), requestHue("failure-is-red"));
});

test("five, ten, and twelve identical concurrent requests each get a visible lane", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  for (const count of [5, 10, 12]) {
    const view = stage(concurrentSet(now, count), { now, window: "live" });
    const expected = Math.min(count, TRACK_CAP);
    assert.equal(view.focusId, "", `no auto selection at ${count}`);
    assert.equal(view.tracks.length, expected, `lanes at ${count}`);
    assert.equal(view.trackOverflow, Math.max(0, count - TRACK_CAP), `overflow at ${count}`);
    assert.equal(new Set(view.tracks.map((track) => track.id)).size, expected);
    assert.deepEqual(view.tracks.map((track) => track.trackIndex), Array.from({ length: expected }, (_, index) => index + 1));
    for (const track of view.tracks) {
      assert.equal(track.rowId, "c1:same");
      assert.equal(track.clientId, "cursor");
      assert.equal(track.keyId, "k");
      assert.equal(track.live, true);
    }
    const offsets = Array.from({ length: expected }, (_, index) => laneOffsetFor(index, expected));
    assert.equal(new Set(offsets).size, expected, `distinct lane offsets at ${count}`);
    for (let index = 1; index < offsets.length; index += 1) assert.ok(offsets[index] > offsets[index - 1]);
    for (const offset of offsets) assert.ok(Math.abs(offset) <= 24);
    assert.equal(view.channels.length, 1);
    assert.equal(view.channels[0].tracks.length, expected);
    // The list still shows every request, including overflow lanes.
    assert.equal(view.log.length, count);
    assert.equal(view.counts.inFlight, count);
  }
});

test("multiple clients and channels keep their own lanes and nodes", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (seconds) => new Date(now.getTime() - seconds * 1000).toISOString();
  const view = stage([
    request({
      id: "cursor-a",
      userAgent: "cursor/1",
      createdAt: at(1),
      status: "processing",
      channel: { id: "c1", name: "Alpha" },
    }),
    request({
      id: "claude-b",
      userAgent: "claude-cli/1",
      createdAt: at(2),
      status: "processing",
      channel: { id: "c2", name: "Beta" },
    }),
    request({
      id: "cursor-c",
      userAgent: "cursor/1",
      createdAt: at(3),
      status: "processing",
      channel: { id: "c3", name: "Gamma" },
    }),
  ], { now, window: "live" });
  assert.equal(view.tracks.length, 3);
  assert.deepEqual(view.tracks.map((track) => track.id), ["cursor-c", "claude-b", "cursor-a"]);
  assert.deepEqual(
    view.tracks.map((track) => [track.clientId, track.rowId]),
    [["cursor", "c3:"], ["claude", "c2:"], ["cursor", "c1:"]],
  );
  assert.equal(view.clients.length, 2);
  assert.equal(view.channels.length, 3);
  assert.equal(view.focusId, "");
});

test("click toggles selection and Esc-style clearing returns to the overview", () => {
  assert.equal(toggleSelection("", "a"), "a");
  assert.equal(toggleSelection("a", "b"), "b");
  assert.equal(toggleSelection("a", "a"), "");
  assert.equal(toggleSelection("a", ""), "");
  assert.equal(toggleSelection("", ""), "");

  const now = new Date(2026, 5, 1, 12, 0, 0);
  const requests = concurrentSet(now, 3);
  const selected = stage(requests, { now, window: "live", selectedId: toggleSelection("", "r1") });
  assert.equal(selected.focusId, "r1");
  assert.equal(selected.focus.id, "r1");
  const cleared = stage(requests, { now, window: "live", selectedId: toggleSelection("r1", "r1") });
  assert.equal(cleared.focusId, "");
  assert.equal(cleared.focus, null);
});

test("a completed lane lingers for about three seconds and then falls back to static history", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const requests = [
    request({ id: "done", createdAt: new Date(now.getTime() - 8000).toISOString(), status: "completed" }),
    request({ id: "bad", createdAt: new Date(now.getTime() - 9000).toISOString(), status: "failed" }),
  ];
  const live = stage(requests, {
    now,
    window: "live",
    lingering: [
      { id: "done", doneAt: now.getTime() - 1000 },
      { id: "bad", doneAt: now.getTime() - 1000 },
    ],
  });
  assert.equal(live.tracks.length, 2);
  assert.equal(live.trackOverflow, 0);
  const done = live.tracks.find((track) => track.id === "done");
  const bad = live.tracks.find((track) => track.id === "bad");
  assert.equal(done.lingering, true);
  assert.equal(done.static, false);
  assert.equal(done.live, false);
  assert.equal(bad.failed, true);
  assert.equal(bad.hue, "#b42318");
  assert.equal(bad.lingering, true);
  assert.equal(live.staticOverview, false);

  const expired = stage(requests, {
    now,
    window: "live",
    lingering: [
      { id: "done", doneAt: now.getTime() - LINGER_MS },
      { id: "bad", doneAt: now.getTime() - LINGER_MS },
    ],
  });
  assert.equal(expired.tracks.every((track) => track.static), true);
  assert.equal(expired.tracks.every((track) => !track.lingering), true);
  assert.equal(expired.staticOverview, true);
});

test("no in-flight work shows a static recent-history overview, not one permanent focus", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (minutes) => new Date(now.getTime() - minutes * 60 * 1000).toISOString();
  const view = stage([
    request({ id: "one", createdAt: at(1), status: "completed" }),
    request({ id: "two", createdAt: at(2), status: "completed" }),
    request({ id: "three", createdAt: at(3), status: "failed" }),
  ], { now, window: "live" });
  assert.equal(view.counts.inFlight, 0);
  assert.equal(view.focusId, "");
  assert.equal(view.focus, null);
  assert.equal(view.tracks.length, 3);
  assert.equal(view.staticOverview, true);
  assert.equal(view.tracks.every((track) => track.static && !track.live), true);
  assert.equal(view.tracks.find((track) => track.id === "three").hue, "#b42318");
  assert.equal(view.log.length, 3);
});

test("twelve concurrent lanes keep a selected overflow request visible", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const requests = concurrentSet(now, 12);
  const view = stage(requests, { now, window: "live", selectedId: "r11" });
  assert.equal(view.tracks.length, TRACK_CAP);
  assert.equal(view.trackOverflow, 2);
  assert.ok(view.tracks.some((track) => track.id === "r11"));
  assert.equal(view.focusId, "r11");
  assert.equal(view.focus.trackIndex, view.tracks.find((track) => track.id === "r11").trackIndex);
});

test("an old long request keeps its lane while the window only shows recent history", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (minutes) => new Date(now.getTime() - minutes * 60 * 1000).toISOString();
  const view = stage([
    request({ id: "long", createdAt: at(180), status: "processing", userAgent: "cursor/1" }),
    request({ id: "fresh", createdAt: at(1), status: "completed" }),
  ], { now, window: "live" });
  assert.equal(view.tracks.length, 1);
  assert.equal(view.tracks[0].id, "long");
  assert.equal(view.tracks[0].live, true);
  assert.equal(view.staticOverview, false);
  assert.ok(view.log.some((row) => row.id === "long"));
});

test("more than eight attempts uses the newest eight and the final channel", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (seconds) => new Date(now.getTime() - seconds * 1000).toISOString();
  const edges = [];
  // The query returns newest first; attempts 5 through 12 are the page.
  for (let attempt = 12; attempt >= 5; attempt -= 1) {
    const final = attempt === 12;
    edges.push({ node: {
      id: `e${attempt}`,
      createdAt: at(13 - attempt),
      status: final ? "completed" : "failed",
      modelID: "m",
      metricsLatencyMs: final ? 700 : 20,
      channel: { id: final ? "c-final" : `c${attempt}`, name: final ? "Final" : `Old ${attempt}` },
      channelAPIKeySuffix: final ? "zzzz" : "aaaa",
      errorMessage: final ? "" : "retry",
      responseStatusCode: final ? 200 : 500,
    } });
  }
  const data = { requests: { edges: [{ node: { id: "long", executions: { totalCount: 12, edges } } }] } };
  const attached = attachExecutions([{ id: "long" }], ["long"], data);
  assert.equal(attached[0].executions.length, 8);
  assert.equal(attached[0].executionTotalCount, 12);
  const view = stage([request({
    id: "long",
    createdAt: at(30),
    status: "completed",
    executions: attached[0].executions,
    executionTotalCount: attached[0].executionTotalCount,
  })], { now, window: "live", selectedId: "long" });
  assert.equal(view.focus.executionIndex, 12);
  assert.equal(view.focus.channelName, "Final");
  assert.equal(view.focus.rowId, "c-final:zzzz");
  const finalRow = view.channels.find((row) => row.channelId === "c-final");
  assert.equal(finalRow.kind, "completed");
  assert.equal(finalRow.latencyMs, 700);
});

test("execution lookups cover ten concurrent requests and the selected request", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (seconds) => new Date(now.getTime() - seconds * 1000).toISOString();
  const requests = Array.from({ length: 12 }, (_, index) => request({
    id: `r${index}`,
    createdAt: at(index),
    status: "processing",
  }));
  const plain = executionIds(requests, "");
  assert.equal(plain.length, TRACK_CAP);
  assert.deepEqual(plain, ["r0", "r1", "r2", "r3", "r4", "r5", "r6", "r7", "r8", "r9"]);

  const liveSelected = executionIds(requests, "r11");
  assert.equal(liveSelected.length, TRACK_CAP);
  assert.ok(liveSelected.includes("r11"));
  assert.equal(liveSelected.includes("r9"), false);

  const completed = [...requests, request({ id: "done", createdAt: at(20), status: "completed" })];
  const completedSelected = executionIds(completed, "done");
  assert.equal(completedSelected.length, TRACK_CAP + 1);
  assert.ok(completedSelected.includes("done"));
});

test("a general FORBIDDEN allows one no-channel retry and keeps channelID", () => {
  assert.equal(isForbiddenError({ extensions: { code: "FORBIDDEN" } }), true);
  assert.equal(isForbiddenError({ message: "Forbidden" }), true);
  assert.equal(isForbiddenError({ message: "boom" }), false);
  assert.equal(hasForbidden([{ extensions: { code: "FORBIDDEN" } }]), true);
  assert.equal(shouldRetryWithoutChannel(true, [{ extensions: { code: "FORBIDDEN" } }]), true);
  assert.equal(shouldRetryWithoutChannel(false, [{ extensions: { code: "FORBIDDEN" } }]), false);
  assert.equal(shouldRetryWithoutChannel(true, [{ message: "other" }]), false);

  assert.equal(channelRetrySucceeded(true, true, []), true);
  assert.equal(channelRetrySucceeded(true, false, []), false);
  assert.equal(channelRetrySucceeded(true, true, [{ message: "still forbidden" }]), false);

  const forbidden = [{ extensions: { code: "FORBIDDEN" } }];
  assert.deepEqual(channelRetryPlan(true, forbidden, []), { history: true, inflight: false });
  assert.deepEqual(channelRetryPlan(true, [], forbidden), { history: false, inflight: true });
  assert.deepEqual(channelRetryPlan(false, forbidden, forbidden), { history: false, inflight: false });
  assert.deepEqual(transportErrors({ ok: false, error: { message: "down" } }), [{ message: "down" }]);
  assert.deepEqual(transportErrors({ ok: true, value: {} }), []);

  const withChannel = historyQuery(true);
  assert.match(withChannel, /channel \{ id name \} channelID/);
  const withoutChannel = historyQuery(false);
  assert.equal(withoutChannel.includes("channel { id name }"), false);
  assert.match(withoutChannel, /channelID/);
  assert.equal(mapRequest({ id: "a", channelID: "c9" }).channel.id, "c9");
  assert.equal(mapRequest({ id: "b", channelID: "c9", channel: { id: "c9", name: "Nine" } }).channel.name, "Nine");
});

test("stats keep a global throttle across window changes and reject only stale stats", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const last = now.getTime() - 4000;
  assert.equal(statsDue(last, now), false);
  assert.equal(statsDue(last, new Date(now.getTime() + STATS_MIN_MS)), true);

  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.equal((appSource.match(/statsAt = 0/g) || []).length, 1);
  assert.match(appSource, /statsVersion \+= 1/);

  assert.equal(statsAccept(1, 1, 1, 1), true);
  assert.equal(statsAccept(1, 2, 1, 1), false);
  assert.equal(statsAccept(1, 1, 1, 2), false);
  assert.equal(statsAccept(2, 2, 3, 3), true);
});

test("successful stats stay visible when the first list request returned no rows", () => {
  assert.equal(statsVisible(true, 0), true);
  assert.equal(statsVisible(false, 0), false);
  assert.equal(statsVisible(false, 3), true);

  const now = new Date(2026, 5, 1, 12, 0, 0);
  const view = stage([], {
    now,
    window: "live",
    totals: { requests: 7, inFlight: 3, failed: 2 },
  });
  assert.equal(view.shown, 0);
  assert.equal(view.tracks.length, 0);
  assert.deepEqual(view.counts, { requests: 7, inFlight: 3, failed: 2 });
  assert.equal(view.scope, "window");
});

test("stats own their window independently of the list fetch", () => {
  const totals = { requests: 9, inFlight: 3, failed: 1 };
  assert.equal(statsWindowMatches("10m", "10m"), true);
  assert.equal(statsWindowMatches("10m", "15m"), false);
  assert.equal(statsWindowMatches("", "10m"), false);
  assert.equal(statsTotalsForWindow("10m", "10m", totals, true), totals);
  assert.equal(statsTotalsForWindow("10m", "10m", totals, false), null);
  assert.equal(statsTotalsForWindow("10m", "15m", totals, true), null);

  const now = new Date(2026, 5, 1, 12, 0, 0);
  const view = stage([], { now, window: "10m", totals });
  assert.equal(view.scope, "window");
  assert.deepEqual(view.counts, totals);
});

test("a visible live request that disappears is retired by id, never assumed complete", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const previous = new Map([
    ["visible", request({ id: "visible", createdAt: new Date(now.getTime() - 1000).toISOString(), status: "processing" })],
    ["selected", request({ id: "selected", createdAt: new Date(now.getTime() - 2000).toISOString(), status: "processing" })],
    ["done", request({ id: "done", createdAt: new Date(now.getTime() - 3000).toISOString(), status: "completed" })],
  ]);
  const current = [request({ id: "done", createdAt: new Date(now.getTime() - 3000).toISOString(), status: "completed" })];
  assert.deepEqual(retiredLiveIds(previous, current, ["visible", "done"], "selected"), ["visible", "selected"]);
  assert.deepEqual(retiredLiveIds(previous, current, ["done"], "done"), ["visible", "selected"]);

  // A missing connection is unknown; a complete empty connection means gone.
  const unresolved = readStateNodes({}, ["visible"]).get("visible");
  assert.deepEqual(unresolved, { resolved: false, request: null });
  const gone = readStateNodes({ requests: { edges: [] } }, ["visible"]).get("visible");
  assert.deepEqual(gone, { resolved: true, request: null });
  const states = readStateNodes({ requests: { edges: [{ node: { id: "visible", status: "completed", channelID: "c9" } }] } }, ["visible"]);
  assert.equal(states.get("visible").request.channel.id, "c9");
});

test("eighty seconds of failed backfill never leaves a request permanently active", () => {
  const since = 0;
  for (let seconds = 0; seconds <= 80; seconds += 10) {
    const decision = backfillDecision(seconds * 1000, since, null, false);
    if (seconds * 1000 < STALE_TTL_MS) assert.equal(decision, "stale", `at ${seconds}s`);
    else assert.equal(decision, "expire", `at ${seconds}s`);
  }
  assert.equal(backfillDecision(80_000, 0, null, true), "gone");
  assert.equal(backfillDecision(80_000, 0, request({ id: "a", status: "processing" }), true), "active");
  assert.equal(backfillDecision(80_000, 0, request({ id: "a", status: "completed" }), true), "terminal");

  const now = new Date(2026, 5, 1, 12, 0, 0);
  const stale = request({
    id: "stale-old",
    createdAt: new Date(now.getTime() - 2 * 60 * 60 * 1000).toISOString(),
    status: "stale",
    channel: { id: "c-old", name: "Old" },
  });
  const view = stage([], { now, window: "live", stale: [stale] });
  assert.equal(view.tracks.length, 1);
  assert.equal(view.tracks[0].stale, true);
  assert.equal(view.tracks[0].live, false);
  assert.equal(view.tracks[0].static, false);
  assert.equal(view.staticOverview, false);
  assert.equal(view.staleCount, 1);
  assert.equal(channelStatusText("stale", "zh-CN"), "状态未知");
});

test("a terminal-state request outside the history window still gets a lane", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const old = request({
    id: "old-long",
    createdAt: new Date(now.getTime() - 3 * 60 * 60 * 1000).toISOString(),
    status: "completed",
    channel: { id: "c-old", name: "Old" },
  });
  const view = stage([], {
    now,
    window: "live",
    lingering: [{ id: "old-long", doneAt: now.getTime(), request: old }],
  });
  assert.equal(view.shown, 0);
  assert.equal(view.tracks.length, 1);
  assert.equal(view.tracks[0].id, "old-long");
  assert.equal(view.tracks[0].lingering, true);
  assert.equal(view.tracks[0].rowId, "c-old:");
  assert.equal(view.staticOverview, false);
  assert.deepEqual(visibleExecutionIds(view.tracks, ""), ["old-long"]);
});

test("a lingering terminal request keeps attempt 12 and the final channel", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const terminal = request({
    id: "old-retry",
    createdAt: new Date(now.getTime() - 4 * 60 * 60 * 1000).toISOString(),
    status: "completed",
    executionTotalCount: 12,
    executions: [{
      id: "e12",
      createdAt: new Date(now.getTime() - 3 * 60 * 60 * 1000).toISOString(),
      status: "completed",
      modelID: "m",
      metricsLatencyMs: 700,
      channel: { id: "c-final", name: "Final" },
      channelAPIKeySuffix: "zzzz",
    }],
  });
  const view = stage([], {
    now,
    window: "live",
    selectedId: "old-retry",
    lingering: [{ id: "old-retry", doneAt: now.getTime(), request: terminal }],
  });
  assert.equal(view.tracks.length, 1);
  assert.equal(view.focus.executionIndex, 12);
  assert.equal(view.focus.channelName, "Final");
  assert.equal(view.focus.rowId, "c-final:zzzz");
  assert.equal(view.channels[0].latencyMs, 700);
});

test("execution lookups follow the filtered visible lanes and then the selection", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (seconds) => new Date(now.getTime() - seconds * 1000).toISOString();
  const requests = [
    request({ id: "cursor-1", userAgent: "cursor/1", createdAt: at(1), status: "processing" }),
    request({ id: "cursor-2", userAgent: "cursor/1", createdAt: at(2), status: "processing" }),
    request({ id: "claude-1", userAgent: "claude-cli/1", createdAt: at(3), status: "processing" }),
    request({ id: "done", userAgent: "cursor/1", createdAt: at(4), status: "completed" }),
  ];
  const filtered = stage(requests, { now, window: "live", clientFilter: "cursor", selectedId: "done" });
  assert.deepEqual(filtered.tracks.filter((track) => track.live).map((track) => track.id).sort(), ["cursor-1", "cursor-2"]);
  assert.deepEqual(visibleExecutionIds(filtered.tracks, "done").sort(), ["cursor-1", "cursor-2", "done"]);

  const many = stage(concurrentSet(now, 12), { now, window: "live" });
  assert.equal(many.tracks.filter((track) => track.live).length, TRACK_CAP);
  assert.equal(visibleExecutionIds(many.tracks, "").length, TRACK_CAP);

  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.match(appSource, /filterEl\.addEventListener\("change"[\s\S]*?poll\(\);/);
});

test("in-flight cursor pages cover 201 rows and the budget reports loaded versus total", () => {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (seconds) => new Date(now.getTime() - seconds * 1000).toISOString();
  const firstPage = {
    totalCount: 201,
    pageInfo: { hasNextPage: true, endCursor: "c1" },
    edges: Array.from({ length: 200 }, (_, index) => ({ node: { id: `p${index}` } })),
  };
  const secondPage = {
    totalCount: 201,
    pageInfo: { hasNextPage: false, endCursor: "c2" },
    edges: [{ node: { id: "p200" } }],
  };
  assert.deepEqual(pageInfoOf(firstPage), { hasNext: true, endCursor: "c1" });
  assert.equal(nextInflightCursor(firstPage, 200), "c1");
  assert.equal(nextInflightCursor(secondPage, 201), null);
  assert.equal(nextInflightCursor(firstPage, INFLIGHT_BUDGET), null);

  const requests = Array.from({ length: 201 }, (_, index) => request({
    id: `r${index}`,
    createdAt: at(201 - index),
    status: "processing",
  }));
  const view = stage(requests, { now, window: "live", inFlightTotal: 201 });
  assert.equal(view.inFlightLoaded, 201);
  assert.equal(view.inFlightTotal, 201);
  assert.equal(view.inFlightTruncated, false);
  assert.equal(view.trackTotal, 201);
  assert.equal(view.trackOverflow, 191);

  const bounded = stage(requests, { now, window: "live", inFlightTotal: 1200 });
  assert.equal(bounded.inFlightTruncated, true);
  assert.equal(bounded.trackOverflow, 1190);
  assert.equal(bounded.inFlightLoaded, 201);

  const lowerBound = stage(requests, { now, window: "live", inFlightMore: true });
  assert.equal(lowerBound.inFlightTotal, null);
  assert.equal(lowerBound.inFlightMore, true);
  assert.equal(lowerBound.trackOverflow, 191);

  const thousand = Array.from({ length: INFLIGHT_BUDGET }, (_, index) => request({
    id: `t${index}`,
    createdAt: at(INFLIGHT_BUDGET - index),
    status: "processing",
  }));
  const atBudget = stage(thousand, { now, window: "live", inFlightMore: true });
  assert.equal(atBudget.inFlightLoaded, INFLIGHT_BUDGET);
  assert.equal(atBudget.inFlightMore, true);
  assert.equal(atBudget.inFlightTotal, null);
  assert.equal(atBudget.trackOverflow, INFLIGHT_BUDGET - TRACK_CAP);
  const fullPage = { pageInfo: { hasNextPage: true, endCursor: "c1000" }, edges: [] };
  assert.equal(pageInfoOf(fullPage).hasNext, true);
});

test("the SVG track click target keeps a 14px hot area", () => {
  const css = readFileSync(new URL("./ui/live/style.css", import.meta.url), "utf8");
  assert.match(css, /\.wires \.track-hit \{[^}]*stroke-width:\s*14/);
  assert.equal(/^\.track-hit\s*\{/m.test(css), false);
});

test("the real load path runs against a mock bridge without a runtime ReferenceError", async () => {
  const elements = new Map();
  const makeElement = () => {
    const el = {
      children: [],
      options: [],
      dataset: {},
      style: { setProperty() {}, animationDelay: "" },
      classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
      hidden: false,
      textContent: "",
      title: "",
      value: "",
      tabIndex: 0,
      type: "",
      innerHTML: "",
      scrollTop: 0,
      offsetWidth: 0,
      addEventListener() {},
      append(...nodes) {
        el.children.push(...nodes);
        el.options.push(...nodes);
      },
      replaceChildren(...nodes) {
        el.children = nodes;
        el.options = nodes.slice();
      },
      setAttribute() {},
      getAttribute() { return null; },
      remove() {},
      querySelectorAll() { return []; },
      getBoundingClientRect() { return { left: 0, top: 0, right: 100, bottom: 50, width: 100, height: 50 }; },
      closest() { return null; },
      click() {},
    };
    return el;
  };
  const querySelector = (selector) => {
    if (!elements.has(selector)) elements.set(selector, makeElement());
    return elements.get(selector);
  };
  const documentStub = {
    hidden: true,
    title: "",
    documentElement: { lang: "en", dataset: {} },
    querySelector,
    createElement: () => makeElement(),
    createElementNS: () => makeElement(),
    addEventListener() {},
  };
  const calls = [];
  const bridge = {
    ready: async () => ({ locale: "en" }),
    onTheme: () => () => {},
    graphql: async (query, vars) => {
      calls.push({ query, vars });
      if (query.includes("LiveStats")) {
        return { data: { window: { totalCount: 0 }, inFlight: { totalCount: 0 }, failed: { totalCount: 0 } } };
      }
      if (query.includes("channel { id name }")) {
        return { data: null, errors: [{ message: "Forbidden", extensions: { code: "FORBIDDEN" } }] };
      }
      if (query.includes("LiveHistory")) return { data: { requests: { edges: [] } } };
      if (query.includes("LiveInFlight")) {
        return { data: { requests: { pageInfo: { hasNextPage: false, endCursor: null }, edges: [] } } };
      }
      return { data: {} };
    },
  };
  globalThis.window = { axonhub: bridge, addEventListener() {} };
  globalThis.document = documentStub;
  try {
    const url = new URL("./ui/live/app.js", import.meta.url);
    url.search = `?smoke=${Date.now()}`;
    await import(url.href);
    for (let waited = 0; waited < 1000; waited += 5) {
      const retried = calls.some((call) => call.query.includes("LiveInFlight") && !call.query.includes("channel { id name }"));
      if (retried) break;
      await new Promise((resolve) => setTimeout(resolve, 5));
    }
    await new Promise((resolve) => setTimeout(resolve, 20));
    assert.ok(calls.some((call) => call.query.includes("LiveHistory")));
    assert.ok(calls.some((call) => call.query.includes("LiveInFlight") && !call.query.includes("channel { id name }")));
    assert.equal(elements.get("#hint").hidden, false);
    assert.equal(elements.get("#status").hidden, true);
    assert.equal(elements.get("#status").textContent.includes("TRACK_CAP"), false);
    assert.equal(elements.get("#status").textContent.toLowerCase().includes("permission"), false);
  } finally {
    delete globalThis.window;
    delete globalThis.document;
  }
});

test("saved parameters are restored before the first poll and written back through pluginKV", async () => {
  const elements = new Map();
  const makeElement = () => {
    const el = {
      children: [],
      options: [],
      listeners: {},
      dataset: {},
      style: { setProperty() {}, animationDelay: "" },
      classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
      hidden: false,
      textContent: "",
      title: "",
      value: "",
      tabIndex: 0,
      type: "",
      innerHTML: "",
      scrollTop: 0,
      offsetWidth: 0,
      addEventListener(type, handler) {
        (el.listeners[type] = el.listeners[type] || []).push(handler);
      },
      fire(type) {
        for (const handler of el.listeners[type] || []) handler({ target: el });
      },
      append(...nodes) {
        el.children.push(...nodes);
        el.options.push(...nodes);
      },
      replaceChildren(...nodes) {
        el.children = nodes;
        el.options = nodes.slice();
      },
      setAttribute() {},
      getAttribute() { return null; },
      remove() {},
      querySelectorAll() { return []; },
      getBoundingClientRect() { return { left: 0, top: 0, right: 100, bottom: 50, width: 100, height: 50 }; },
      closest() { return null; },
      click() {},
    };
    return el;
  };
  const querySelector = (selector) => {
    if (!elements.has(selector)) elements.set(selector, makeElement());
    return elements.get(selector);
  };
  const documentStub = {
    hidden: true,
    title: "",
    documentElement: { lang: "en", dataset: {} },
    querySelector,
    createElement: () => makeElement(),
    createElementNS: () => makeElement(),
    addEventListener() {},
  };
  const calls = [];
  // A store written by 0.4.0-local.1: it only has the old keepHistory flag.
  const stored = {
    window: "30m",
    limit: 200,
    refreshIdle: 10,
    refreshBusy: "follow",
    clientFilter: "claude",
    graphMode: "count",
    recentMinutes: 10,
    showCount: true,
    showCost: false,
    keepHistory: true,
  };
  const bridge = {
    ready: async () => ({ locale: "en", canWriteKV: true }),
    onTheme: () => () => {},
    graphql: async (query, vars) => {
      calls.push({ query, vars });
      if (query.includes("LiveMe")) return { data: { me: { id: "gid://axonhub/user/5" } } };
      if (query.includes("LivePluginKV")) return { data: { pluginKV: { key: "prefs.live.u5", value: JSON.stringify(stored) } } };
      if (query.includes("LiveSetPluginKV")) return { data: { setPluginKV: { key: "prefs.live.u5" } } };
      if (query.includes("LiveStats")) {
        return { data: { window: { totalCount: 0 }, inFlight: { totalCount: 0 }, failed: { totalCount: 0 } } };
      }
      if (query.includes("LiveHistory")) {
        return {
          data: {
            requests: {
              edges: [{
                node: {
                  id: "req-1",
                  createdAt: new Date().toISOString(),
                  status: "completed",
                  modelID: "m",
                  userAgent: "claude-cli/1.2",
                  apiKey: { id: "k1", name: "k", status: "enabled", type: "user" },
                  channelID: "c1",
                  channel: { id: "c1", name: "Chan" },
                },
              }],
            },
          },
        };
      }
      if (query.includes("LiveInFlight")) {
        return { data: { requests: { pageInfo: { hasNextPage: false, endCursor: null }, edges: [] } } };
      }
      return { data: {} };
    },
  };
  globalThis.window = { axonhub: bridge, addEventListener() {} };
  globalThis.document = documentStub;
  try {
    const url = new URL("./ui/live/app.js", import.meta.url);
    url.search = `?prefs=${Date.now()}`;
    await import(url.href);
    for (let waited = 0; waited < 1000; waited += 5) {
      if (calls.some((call) => call.query.includes("LiveHistory"))) break;
      await new Promise((resolve) => setTimeout(resolve, 5));
    }
    await new Promise((resolve) => setTimeout(resolve, 20));

    // The KV read used the per-user key and the stored values reached the
    // controls before the first history poll.
    assert.ok(calls.some((call) => call.query.includes('pluginKV(key: "prefs.live.u5")')));
    const historyIndex = calls.findIndex((call) => call.query.includes("LiveHistory"));
    const kvIndex = calls.findIndex((call) => call.query.includes("LivePluginKV"));
    assert.ok(kvIndex >= 0 && kvIndex < historyIndex);
    assert.equal(elements.get("#window").value, "30m");
    assert.equal(elements.get("#limit").value, "200");
    assert.equal(elements.get("#idle-refresh").value, "10");
    assert.equal(elements.get("#busy-refresh").value, "follow");
    // The saved client exists in the first page, so it is applied once the
    // option list exists instead of being reset.
    assert.equal(elements.get("#client-filter").value, "claude");

    // The legacy keepHistory survived as the new switch: on means "live only"
    // is off, and the control shows that before the user touches anything.
    assert.equal(elements.get("#live-only").checked, false);
    assert.equal(elements.get("#show-failures").checked, true);

    // A change is persisted once, debounced, to the same per-user key.
    elements.get("#idle-refresh").value = "20";
    elements.get("#idle-refresh").fire("change");
    elements.get("#show-failures").checked = false;
    elements.get("#show-failures").fire("change");
    await new Promise((resolve) => setTimeout(resolve, 1200));
    const writes = calls.filter((call) => call.query.includes("LiveSetPluginKV"));
    assert.equal(writes.length >= 1, true);
    const lastWrite = writes[writes.length - 1].query;
    assert.ok(lastWrite.includes('setPluginKV(key: "prefs.live.u5"'));
    const saved = JSON.parse(JSON.parse(`"${lastWrite.split('value: "')[1].split('") { key }')[0]}"`));
    assert.deepEqual(saved, {
      window: "30m",
      limit: 200,
      refreshIdle: 20,
      refreshBusy: "follow",
      clientFilter: "claude",
      graphMode: "count",
      recentMinutes: 10,
      showCount: true,
      showCost: false,
      showFailures: false,
      liveOnly: false,
      pageSize: 50,
    });
    assert.equal(lastWrite.includes("keepHistory"), false);
    assert.equal(elements.get("#recent").value, "10");
    assert.equal(elements.get("#show-cost").checked, false);
  } finally {
    delete globalThis.window;
    delete globalThis.document;
  }
});

test("one failed query settles while another continues, and stale cycles cannot commit", async () => {
  const [failed, passed] = await Promise.all([
    settle(async () => {
      throw new Error("stats down");
    }),
    settle(async () => "list ok"),
  ]);
  assert.equal(failed.ok, false);
  assert.equal(failed.error.message, "stats down");
  assert.deepEqual(passed, { ok: true, value: "list ok" });

  let committed = "";
  assert.equal(commitIfCurrent(1, 2, () => { committed = "old"; }), false);
  assert.equal(committed, "");
  assert.equal(commitIfCurrent(2, 2, () => { committed = "new"; }), true);
  assert.equal(committed, "new");

  const slow = (async () => {
    await new Promise((resolve) => setTimeout(resolve, 5));
    commitIfCurrent(3, 4, () => { committed = "stale"; });
  })();
  commitIfCurrent(4, 4, () => { committed = "current"; });
  await slow;
  assert.equal(committed, "current");
});

test("usage logs aggregate the latest rows and tolerate absent usage and zero trace ids", () => {
  for (const usageLogs of [undefined, null, {}, { edges: [] }, { edges: [null, { node: null }] }]) {
    assert.equal(normalize({ id: "a", traceID: null, usageLogs }).usage, null);
    assert.equal(normalize({ id: "a", usageLogs }).traceID, null);
  }
  const node = {
    id: "a", traceID: "gid://axonhub/Trace/0", modelID: "requested-model",
    usageLogs: { edges: [
      { node: { modelID: "actual-latest", totalCost: 0.2, totalTokens: 30, promptTokens: 20, completionTokens: 10, promptCachedTokens: 0 } },
      { node: { modelID: "actual-earlier", totalCost: 0.1, totalTokens: 15, promptTokens: 12, completionTokens: 3, promptCachedTokens: null } },
    ] },
  };
  const mapped = mapRequest(node);
  assert.equal(mapped.traceID, null);
  const normalized = normalize(mapped);
  assert.equal(normalized.modelID, "requested-model");
  assert.equal(normalized.usage.modelID, "actual-latest");
  assert.ok(Math.abs(normalized.usage.totalCost - 0.3) < 1e-12);
  assert.equal(normalized.usage.totalTokens, 45);
  assert.equal(normalized.usage.promptTokens, 32);
  assert.equal(normalized.usage.completionTokens, 13);
  assert.equal(normalized.usage.promptCachedTokens, 0);
  assert.equal(normalize(node).traceID, null);
  assert.equal(normalize({ traceID: "gid://axonhub/Trace/10" }).traceID, "gid://axonhub/Trace/10");
  assert.equal(mapRequest({ id: "a", usageLogs: { edges: [{ node: { modelID: "free", totalCost: null } }] } }).usage.totalCost, null);
  assert.match(historyQuery(true), /usageLogs\(first: 5, orderBy: \{ field: CREATED_AT, direction: DESC \}\)/);
  assert.match(inflightQuery(false), /traceID/);
});

test("idIn batches map unordered results by id and distinguish missing from unresolved", () => {
  const data = { requests: { edges: [
    { node: { id: "b", status: "completed", channelID: "cb", executions: { totalCount: 12, edges: [{ node: { id: "eb", channelID: "cb" } }] } } },
    { node: { id: "a", status: "processing", channelID: "ca", executions: { totalCount: 2, edges: [{ node: { id: "ea", channelID: "ca" } }] } } },
  ] } };
  const rows = readStateNodes(data, ["a", "b", "deleted"]);
  assert.equal(rows.get("a").request.channel.id, "ca");
  assert.equal(rows.get("b").request.executions[0].id, "eb");
  assert.deepEqual(rows.get("deleted"), { resolved: true, request: null });
  const attached = attachExecutions([{ id: "a" }, { id: "b" }, { id: "other" }], ["a", "b"], data);
  assert.equal(attached[0].executions[0].id, "ea");
  assert.equal(attached[1].executionTotalCount, 12);
  assert.equal(attached[2].executions, undefined);
  const partial = readStateNodes({ requests: { ...data.requests, pageInfo: { hasNextPage: true } } }, ["deleted"]);
  assert.equal(partial.get("deleted").resolved, false);
  assert.equal(readStateNodes({ requests: null }, ["a"]).get("a").resolved, false);
});

test("fifty request lookups use one constant selection shape instead of fifty aliases", () => {
  const ids = Array.from({ length: 50 }, (_, index) => `gid://axonhub/Request/${index + 1}`);
  const oldShape = ids.map((id, index) => `r${index}: node(id: "${id}") { id status }`).join(" ");
  assert.equal((oldShape.match(/r\d+: node/g) || []).length, 50);
  for (const build of [executionsQuery, requestStateQuery]) {
    const query = build(ids, true);
    assert.equal((query.match(/requests\(/g) || []).length, 1);
    assert.equal((query.match(/executions\(/g) || []).length, 1);
    assert.equal((query.match(/r\d+: node/g) || []).length, 0);
    assert.match(query, /first: 50, where: \{ idIn:/);
    assert.equal(query.replace(/first: 50/, "first: 1").replace(/idIn: \[[^\]]*\]/, 'idIn: ["one"]'), build(["one"], true));
  }
  const batches = requestBatches([...ids, ...Array.from({ length: 201 }, (_, i) => `extra-${i}`), ids[0]]);
  assert.deepEqual(batches.map((batch) => batch.length), [50, 50, 50, 50, 50, 1]);
  assert.equal(LOOKUP_BATCH_SIZE, 50);
  assert.throws(() => executionsQuery([], false), RangeError);
  assert.throws(() => requestStateQuery(Array(101).fill("a"), false), RangeError);
  const complexity = { message: "Complexity limit exceeded", extensions: { code: "COMPLEXITY_LIMIT_EXCEEDED" } };
  assert.equal(isComplexityError(complexity), true);
  assert.equal(isForbiddenError(complexity), false);
  assert.equal(shouldRetryWithoutChannel(true, [complexity]), false);
});

test("history deltas merge new and changed rows, prune expired rows, and remove deleted ids", () => {
  const now = new Date("2026-06-01T12:00:00Z");
  const at = (seconds) => new Date(now.getTime() - seconds * 1000).toISOString();
  const original = [
    { id: "expired", createdAt: at(301), updatedAt: at(1) },
    { id: "changed", createdAt: at(100), updatedAt: at(10), status: "processing", executions: [{ id: "attempt" }] },
    { id: "untouched", createdAt: at(200), updatedAt: at(20) },
    { id: "deleted", createdAt: at(50), updatedAt: at(20) },
  ];
  const merged = mergeHistory(original, [
    { id: "new", createdAt: at(1), updatedAt: at(1) },
    { id: "changed", createdAt: at(100), updatedAt: at(1), status: "completed" },
  ], { since: at(300), deletedIds: ["deleted"] });
  assert.deepEqual(merged.map((item) => item.id), ["new", "changed", "untouched"]);
  assert.equal(merged[1].status, "completed");
  assert.equal(merged[1].executions, undefined);
  assert.equal(merged[1].executionTotalCount, null);
  assert.equal(original[1].status, "processing");
  const older = mergeHistory(merged, [{ ...merged[1], updatedAt: at(20), status: "processing" }], { since: at(300) });
  assert.equal(older[1].status, "completed");
  assert.equal(mergeHistory(original, [], { since: at(300), budget: 2 }).length, 2);
  const query = historyQuery(false, true);
  assert.match(query, /updatedAtGTE: \$updatedSince/);
  assert.match(query, /field: UPDATED_AT/);
  assert.match(query, /after: \$after/);
  assert.match(query, /createdAtGTE: \$since/);
  const watermark = historyWatermark(merged, now);
  assert.equal(watermark, at(2));
  assert.equal(historyWatermark([], watermark), watermark);
  assert.equal(historySnapshotDue("5m|25|all", "5m|25|all", 1000, 2000, true), false);
  for (const key of ["10m|25|all", "5m|50|all", "5m|25|claude"]) {
    assert.equal(historySnapshotDue(key, "5m|25|all", 1000, 2000, true), true);
  }
  assert.equal(historySnapshotDue("a", "a", 1000, 2000, false), true);
  assert.equal(historySnapshotDue("a", "a", 1000, 1000 + HISTORY_RECONCILE_MS, true), true);
});

test("backfill candidates include all fifty prior live ids, not just ten rendered lanes", () => {
  const previous = Array.from({ length: 50 }, (_, index) => ({ id: `r${index}`, status: index % 2 ? "pending" : "processing" }));
  assert.equal(retiredLiveIds(previous, [], ["r0"], "r1").length, 50);
  assert.equal(retiredLiveIds(previous, previous.slice(0, 1)).length, 49);
});

function connectionResponse(nodes, hasNextPage = false, endCursor = null) {
  return { data: { requests: { edges: nodes.map((node) => ({ node })), pageInfo: { hasNextPage, endCursor } } } };
}

// Run the real module with an inert DOM and test-only accessors, not a second
// implementation of the polling algorithm. Production exports stay unchanged.
async function dataHarness(graphql) {
  const elements = new Map();
  const listen = (target) => {
    target.listeners = {};
    target.addEventListener = (type, handler) => { (target.listeners[type] = target.listeners[type] || []).push(handler); };
    target.fire = (type, event = {}) => {
      for (const handler of target.listeners[type] || []) handler({ preventDefault() {}, target: target, ...event });
    };
    return target;
  };
  const element = () => {
    const classes = new Set();
    const attrs = {};
    const el = listen({
      children: [], options: [], dataset: {}, style: { setProperty() {} },
      classList: {
        add: (...names) => names.forEach((name) => classes.add(name)),
        remove: (...names) => names.forEach((name) => classes.delete(name)),
        toggle: (name, force) => {
          const on = force === undefined ? !classes.has(name) : Boolean(force);
          if (on) classes.add(name); else classes.delete(name);
          return on;
        },
        contains: (name) => classes.has(name),
      },
      hidden: false, textContent: "", value: "", innerHTML: "", scrollTop: 0,
      setAttribute(name, value) { attrs[name] = String(value); },
      getAttribute(name) { return Object.prototype.hasOwnProperty.call(attrs, name) ? attrs[name] : null; },
      append(...nodes) { this.children.push(...nodes); this.options.push(...nodes); },
      replaceChildren(...nodes) { this.children = nodes; this.options = [...nodes]; },
      querySelectorAll() { return []; },
      contains() { return true; },
      closest(selector) {
        if (/\[data-node\]/.test(selector) && this.dataset.node) return this;
        if (/\[data-path\]/.test(selector) && attrs["data-path"]) return this;
        if (/\[data-retry\]/.test(selector) && attrs["data-retry"]) return this;
        return null;
      },
      focus() {
        globalThis.document.activeElement = this;
        elements.get("#stage").fire("focusin", { target: this });
      },
      getBoundingClientRect() { return { left: 0, top: 0, width: 100, height: 50 }; },
    });
    return el;
  };
  globalThis.document = listen({
    hidden: true, documentElement: { dataset: {} },
    querySelector(selector) {
      if (!elements.has(selector)) elements.set(selector, element());
      return elements.get(selector);
    },
    createElement: element, createElementNS: element,
  });
  globalThis.window = { axonhub: { graphql }, addEventListener() {} };
  let source = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  for (const file of ["format.js", "icons.js", "query.js", "flowview.js", "pathmodel.js"]) {
    source = source.replace(`"./${file}"`, JSON.stringify(new URL(`./ui/live/${file}`, import.meta.url).href));
  }
  source += `\nexport const testing = {
    wireFlowControls,
    cycle: () => load(++generation),
    fetchHistory, fetchTerminalStates, schedule, poll,
    renderNow: () => render(),
    state: () => ({ requests: latestRequests, cache: historyCache, historyComplete, historyUpdatedSince,
      historySnapshotAt, latestHistoryCount, view: buildView(new Date()), stale: staleItems(), lingering: lingeringItems(), namesDenied, fetching, listsUnavailable,
      terminalQueue: [...terminalQueue], terminalRetry: [...terminalRetry].map(([id, item]) => ({ id, ...item })), trackedIds: [...staleTracking.keys()],
      tracked: [...staleTracking].map(([id, item]) => ({ id, since: item.since })),
      flow: flowModel, flowFocus, flowOrder, selectedId }),
    highlight: () => { const set = flowModel ? highlightSet(flowModel) : null; return set ? [...set] : null; },
    preview: () => flowPreview,
    cards: () => flowCards,
    protectedIds: () => [...protectedIds],
    focusNode: (id) => focusFlowNode(id),
    focusPath: (key) => focusFlowPath(key),
    clearFocus: () => clearFocus(),
    set: (params) => {
      if (params.flowOrder) flowOrder = params.flowOrder;
      if (params.mode) mode = params.mode;
      if (params.limit) limit = params.limit;
      if (params.clientFilter) clientFilter = params.clientFilter;
      if (params.refreshIdle) refreshIdle = params.refreshIdle;
      if (params.refreshBusy) refreshBusy = params.refreshBusy;
      if (params.hasInFlight !== undefined) hasInFlight = params.hasInFlight;
      if (params.retryDue) {
        for (const [id, item] of terminalRetry) terminalRetry.set(id, { ...item, nextAttemptAt: 0 });
      }
      if (params.reconcile) historySnapshotAt = 0;
      if (params.selectedId !== undefined) { selectedId = params.selectedId; if (loadedOnce) render(); }
      if (params.staleSince != null) {
        for (const [id, item] of staleTracking) staleTracking.set(id, { ...item, since: params.staleSince });
      }
      if (params.graphMode) graphMode = params.graphMode;
      if (params.liveOnly !== undefined) liveOnly = params.liveOnly;
      if (params.recentMinutes) recentMinutes = params.recentMinutes;
      if (params.flowFocus !== undefined) { flowFocus = params.flowFocus; if (loadedOnce) render(); }
      if (params.expireLinger) {
        for (const [id, item] of lingering) lingering.set(id, { ...item, at: Date.now() - LINGER_MS - 1 });
        pruneLingering();
      }
    },
    cleanup: () => { clearTimeout(timer); clearTimeout(lingerTimer); }
  };\n// ${Math.random()}\n`;
  const { testing } = await import(`data:text/javascript;base64,${Buffer.from(source).toString("base64")}`);
  return {
    ...testing, elements, document: globalThis.document,
    cleanup() { testing.cleanup(); delete globalThis.window; delete globalThis.document; },
  };
}

test("real polling keeps a latest-N view over an incremental cache and reconciles deletion", async () => {
  const now = Date.now();
  const rows = Array.from({ length: 230 }, (_, index) => ({
    id: `r${index}`, createdAt: new Date(now - index * 1000).toISOString(),
    updatedAt: new Date(now - index * 1000).toISOString(), status: "completed", userAgent: "codex/1",
  }));
  const calls = [];
  let delta = [];
  let snapshot = rows;
  const harness = await dataHarness(async (query, vars) => {
    calls.push({ query, vars });
    if (query.includes("LiveHistory")) {
      const source = query.includes("updatedAtGTE") ? delta : snapshot;
      const offset = Number(vars.after || 0);
      const page = source.slice(offset, offset + vars.first);
      return connectionResponse(page, offset + page.length < source.length, String(offset + page.length));
    }
    return connectionResponse([]);
  });
  try {
    harness.set({ limit: 25 });
    await harness.cycle();
    assert.equal(harness.state().cache.length, 230);
    assert.equal(harness.state().view.log.length, 25);
    const firstCalls = calls.filter((call) => call.query.includes("LiveHistory"));
    assert.equal(firstCalls.length, 2);
    assert.equal(firstCalls[0].vars.after, null);
    delta = [{ id: "new", createdAt: new Date(now + 1).toISOString(), updatedAt: new Date(now + 1).toISOString(), status: "completed" },
      { ...rows[5], updatedAt: new Date(now + 1).toISOString(), status: "failed" }];
    await harness.cycle();
    const updated = harness.state();
    assert.equal(updated.cache.length, 231);
    assert.equal(updated.view.log.length, 25);
    assert.equal(updated.view.log[0].id, "new");
    assert.equal(updated.cache.find((row) => row.id === "r5").status, "failed");
    const deltaCall = calls.filter((call) => call.query.includes("LiveHistory")).at(-1);
    assert.match(deltaCall.query, /updatedAtGTE/);
    assert.equal(deltaCall.vars.after, null);
    delta = [];
    const watermark = updated.historyUpdatedSince;
    await harness.cycle();
    assert.equal(harness.state().historyUpdatedSince, watermark);
    assert.equal(harness.state().cache.length, 231);
    snapshot = snapshot.filter((row) => row.id !== "r4");
    harness.set({ reconcile: true });
    await harness.cycle();
    assert.equal(harness.state().cache.some((row) => row.id === "r4"), false);
    for (const params of [{ limit: 50 }, { mode: "5m" }, { clientFilter: "codex" }]) {
      harness.set(params);
      const start = calls.length;
      await harness.cycle();
      const query = calls.slice(start).find((call) => call.query.includes("LiveHistory"));
      assert.equal(query.query.includes("updatedAtGTE"), false);
      assert.equal(query.vars.after, null);
    }
  } finally { harness.cleanup(); }
});

test("real polling backfills all fifty live requests and preserves the eight-attempt final channel", async () => {
  const now = Date.now();
  const live = Array.from({ length: 50 }, (_, index) => ({
    id: `r${index}`, createdAt: new Date(now - 3 * 60 * 60 * 1000 - index).toISOString(), updatedAt: new Date(now).toISOString(),
    status: "processing", channelID: "c", executions: { totalCount: 12, edges: [{ node: { id: `e-${index}`, status: "processing", channelID: "c" } }] },
  }));
  let completed = false;
  const calls = [];
  const harness = await dataHarness(async (query) => {
    calls.push(query);
    if (query.includes("LiveInFlight")) return connectionResponse(completed ? [] : live.map(({ executions, ...item }) => item));
    if (query.includes("LiveRequestState") || query.includes("LiveExecutions")) {
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      return connectionResponse(ids.filter((id) => !completed || id !== "r49").reverse().map((id) => ({
        ...live.find((row) => row.id === id), status: completed ? "completed" : "processing",
        executions: { totalCount: 12, edges: Array.from({ length: 8 }, (_, i) => ({ node: {
          id: `${id}-e${12 - i}`, status: i ? "failed" : (completed ? "completed" : "processing"),
          createdAt: new Date(now - i * 1000).toISOString(), channelID: i ? "old" : "final",
        } })) },
      })));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    assert.equal(harness.state().requests.length, 50);
    assert.equal(harness.state().view.tracks.length, 10);
    assert.equal(harness.state().requests.find((row) => row.id === "r49").executions, undefined);
    completed = true;
    await harness.cycle();
    const stateQuery = calls.find((query) => query.includes("LiveRequestState"));
    assert.match(stateQuery, /requests\(first: 50/);
    assert.equal(harness.state().requests.some((row) => row.id === "r49"), false);
    const terminal = harness.state().requests[0];
    assert.equal(terminal.executions.length, 8);
    assert.equal(terminal.executionTotalCount, 12);
    assert.ok(harness.state().view.tracks.every((track) => !track.live && track.rowId === "final:"));
    assert.equal(harness.state().view.shown, 0);
  } finally { harness.cleanup(); }
});

test("history paging holds a fixed filter per scan, stops at 2000, and retries truncated deltas from a snapshot", async () => {
  const calls = [];
  let hasMore = true;
  const now = Date.now();
  const harness = await dataHarness(async (query, vars) => {
    calls.push({ query, vars });
    if (!query.includes("LiveHistory")) return connectionResponse([]);
    const offset = Number(vars.after || 0);
    const rows = hasMore ? Array.from({ length: vars.first }, (_, i) => ({
      id: `r${offset + i}`, createdAt: new Date(now - offset - i).toISOString(), updatedAt: new Date(now).toISOString(), status: "completed",
    })) : [];
    return connectionResponse(rows, hasMore, String(offset + rows.length));
  });
  try {
    harness.set({ limit: 200 });
    await harness.cycle();
    assert.equal(harness.state().cache.length, HISTORY_BUDGET);
    assert.equal(harness.state().view.shown, 200);
    assert.equal(harness.state().view.note.kind, "sample");
    assert.equal(calls.filter((call) => call.query.includes("LiveHistory")).length, 10);
    const start = calls.length;
    await harness.cycle();
    assert.equal(harness.state().historyComplete, false);
    const deltaCalls = calls.slice(start).filter((call) => call.query.includes("LiveHistory"));
    assert.equal(deltaCalls.length, 10);
    assert.equal(new Set(deltaCalls.map((call) => call.vars.updatedSince)).size, 1);
    assert.equal(new Set(deltaCalls.map((call) => call.vars.since)).size, 1);
    assert.equal(deltaCalls[0].vars.after, null);
    hasMore = false;
    await harness.cycle();
    assert.equal(calls.filter((call) => call.query.includes("LiveHistory")).at(-1).query.includes("updatedAtGTE"), false);
    assert.equal(harness.state().cache.length, 0);
  } finally { harness.cleanup(); }
});

test("trace and usage metadata do not change the four-column view model", () => {
  const now = new Date();
  const base = [request({ id: "a", createdAt: now.toISOString(), status: "completed" })];
  const enriched = base.map((item) => ({ ...item, traceID: "gid://axonhub/Trace/1",
    usage: { modelID: "actual", totalCost: 2, totalTokens: 80 } }));
  assert.deepEqual(stage(enriched, { now }), stage(base, { now }));
});

test("a partial history transport failure retains cached rows and the old checkpoint", async () => {
  const now = Date.now();
  const rows = Array.from({ length: 230 }, (_, i) => ({
    id: `r${i}`, createdAt: new Date(now - i * 1000).toISOString(), updatedAt: new Date(now).toISOString(), status: "completed",
  }));
  let fail = false;
  let historyCalls = 0;
  const harness = await dataHarness(async (query, vars) => {
    if (!query.includes("LiveHistory")) return connectionResponse([]);
    historyCalls += 1;
    if (fail && vars.after) throw new Error("HTTP 500: response exceeds 2MiB");
    const offset = Number(vars.after || 0);
    return connectionResponse(rows.slice(offset, offset + vars.first), offset + vars.first < rows.length, String(offset + vars.first));
  });
  try {
    await harness.cycle();
    const watermark = harness.state().historyUpdatedSince;
    assert.equal(harness.state().cache.length, 230);
    fail = true;
    await harness.cycle();
    assert.equal(harness.state().cache.length, 230);
    assert.equal(harness.state().historyUpdatedSince, watermark);
    assert.equal(harness.state().historyComplete, false);
    assert.match(harness.elements.get("#status").textContent, /HTTP 500/);
    await harness.cycle();
    assert.equal(harness.state().cache.length, 230);
    assert.equal(harness.state().historyComplete, false);
    assert.equal(historyCalls, 6);
  } finally { harness.cleanup(); }
});

test("changing parameters while history is pending cannot commit the old cycle", async () => {
  let release;
  let first = true;
  const pending = new Promise((resolve) => { release = resolve; });
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory") && first) {
      first = false;
      return pending;
    }
    return connectionResponse([]);
  });
  try {
    const cycle = harness.cycle();
    harness.set({ mode: "5m" });
    release(connectionResponse([{ id: "wrong-window", createdAt: new Date().toISOString(), status: "completed" }]));
    await cycle;
    assert.deepEqual(harness.state().cache, []);
    assert.deepEqual(harness.state().requests, []);
    await harness.cycle();
    assert.deepEqual(harness.state().cache, []);
    assert.equal(harness.state().historyComplete, false);
    assert.equal(harness.state().historyUpdatedSince, null);
  } finally { harness.cleanup(); }
});

test("fifty failed backfills stay visible as stale paths while execution lookups keep the ten-lane budget", async () => {
  const live = Array.from({ length: 50 }, (_, i) => ({
    id: `r${i}`, createdAt: new Date(Date.now() - 3 * 60 * 60 * 1000 - i).toISOString(), status: "processing",
  }));
  let phase = "live";
  const sizes = [];
  const executionSizes = [];
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? live : []);
    if (query.includes("LiveRequestState")) {
      sizes.push(Number(query.match(/requests\(first: (\d+)/)[1]));
      if (phase === "failed") return { errors: [{ message: "Forbidden", extensions: { code: "FORBIDDEN" } }] };
    }
    if (query.includes("LiveExecutions")) {
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      executionSizes.push(ids.length);
      return connectionResponse(live.filter((item) => ids.includes(item.id)));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    assert.equal(harness.state().flow.requests.length, 50);
    phase = "failed";
    await harness.cycle();
    // The graph drew all fifty live requests, so all fifty stay as stale
    // (gray, never animated) instead of only the ten old buildStage lanes.
    const stale = harness.state().flow.requests;
    assert.equal(stale.length, 50);
    assert.ok(stale.every((item) => item.status === "stale"));
    assert.ok(harness.state().flow.paths.every((path) => path.stale === path.live));
    assert.equal(harness.state().namesDenied, false);
    // Execution lookups never grew past the ten-lane budget.
    assert.ok(executionSizes.every((size) => size <= 10));
    phase = "gone";
    harness.set({ retryDue: true });
    await harness.cycle();
    assert.deepEqual(sizes, [50, 50, 50]);
    assert.equal(harness.state().view.tracks.length, 0);
    assert.equal(harness.state().flow.requests.length, 0);
  } finally { harness.cleanup(); }
});

test("terminal transitions replace old attempts before preview and never restore the old answering channel", async () => {
  for (const failFinal of [false, true]) {
    const at = new Date().toISOString();
    const live = { id: "gid://axonhub/Request/1", createdAt: at, updatedAt: at, status: "processing", channelID: "old" };
    const done = { ...live, updatedAt: new Date(Date.now() + 2000).toISOString(), status: "completed", channelID: "final" };
    let finished = false;
    const queries = [];
    const harness = await dataHarness(async (query) => {
      queries.push(query);
      if (query.includes("LiveHistory")) return connectionResponse([finished ? done : live]);
      if (query.includes("LiveInFlight")) return connectionResponse(finished ? [] : [live]);
      if (query.includes("LiveExecutions")) {
        if (finished && failFinal) throw new Error("Final execution fetch failed");
        return connectionResponse([{ ...(finished ? done : live), executions: { totalCount: finished ? 2 : 1, edges: [{ node: {
          id: finished ? "final-attempt" : "old-attempt", createdAt: at, status: finished ? "completed" : "processing",
          channelID: finished ? "final" : "old", channelAPIKeySuffix: finished ? "new" : "old",
        } }] } }]);
      }
      return connectionResponse([]);
    });
    try {
      await harness.cycle();
      assert.equal(harness.state().view.tracks[0].rowId, "old:old");
      finished = true;
      const start = queries.length;
      await harness.cycle();
      assert.ok(queries.slice(start).some((query) => query.includes("LiveExecutions") && query.includes(live.id)));
      const state = harness.state();
      assert.equal(state.view.tracks[0].lingering, true);
      assert.equal(state.view.tracks[0].rowId, failFinal ? "final:" : "final:new");
      assert.ok(state.view.channels.every((channel) => channel.kind !== "answering" && channel.channelId !== "old"));
      assert.equal(state.cache[0].executions && state.cache[0].executions[0].id, failFinal ? undefined : "final-attempt");
      harness.set({ expireLinger: true });
      assert.ok(harness.state().view.channels.every((channel) => channel.kind !== "answering" && channel.channelId !== "old"));
      await harness.cycle();
      assert.ok(harness.state().view.channels.every((channel) => channel.kind !== "answering" && channel.channelId !== "old"));
    } finally { harness.cleanup(); }
  }
});

test("visible and selected long requests linger even when their fresh terminal row is outside latest N", async () => {
  for (const selected of [false, true]) {
    const now = Date.now();
    const old = { id: "gid://axonhub/Request/1", createdAt: new Date(now - 60 * 60 * 1000).toISOString(),
      updatedAt: new Date(now - 1000).toISOString(), status: "processing", channelID: "old" };
    const done = { ...old, updatedAt: new Date(now).toISOString(), status: "completed", channelID: "final" };
    const recent = Array.from({ length: 25 }, (_, i) => ({ id: `gid://axonhub/Request/${124 - i}`,
      createdAt: new Date(now - i * 1000).toISOString(), updatedAt: new Date(now - i * 1000).toISOString(), status: "completed" }));
    const otherLive = selected ? recent.slice(0, 12).map((item) => ({ ...item, status: "processing" })) : [];
    let finished = false;
    const queries = [];
    const harness = await dataHarness(async (query) => {
      queries.push(query);
      if (query.includes("LiveHistory")) return connectionResponse(query.includes("updatedAtGTE") ? (finished ? [done] : []) : recent);
      if (query.includes("LiveInFlight")) return connectionResponse(finished ? otherLive : [...otherLive, old]);
      if (query.includes("LiveExecutions")) {
        const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
        return connectionResponse(ids.map((id) => ({ ...(id === old.id ? (finished ? done : old) : otherLive.find((item) => item.id === id)),
          executions: { totalCount: 2, edges: [{ node: { id: `e-${id}`, createdAt: new Date(now).toISOString(),
            status: id === old.id && finished ? "completed" : "processing", channelID: id === old.id && finished ? "final" : "old" } }] } })));
      }
      return connectionResponse([]);
    });
    try {
      harness.set({ limit: 25 });
      await harness.cycle();
      if (selected) {
        assert.equal(harness.state().view.tracks.some((track) => track.id === old.id), false);
        harness.set({ selectedId: old.id });
      }
      finished = true;
      const start = queries.length;
      await harness.cycle();
      assert.equal(harness.state().cache.slice(0, 25).some((item) => item.id === old.id), false);
      const track = harness.state().view.tracks.find((item) => item.id === old.id);
      assert.ok(track && track.lingering && !track.live);
      assert.equal(track.rowId, "final:");
      if (selected) assert.equal(harness.state().view.focusId, old.id);
      assert.equal(queries.slice(start).some((query) => query.includes("LiveRequestState")), false);
      assert.ok(queries.slice(start).some((query) => query.includes("LiveExecutions") && query.includes(old.id)));
      harness.set({ expireLinger: true });
      await harness.cycle();
      assert.equal(harness.state().view.tracks.some((item) => item.id === old.id), false);
    } finally { harness.cleanup(); }
  }
});

test("latest N membership follows numeric GUID order across digit widths and beyond safe integers", () => {
  const createdAt = "2026-06-01T12:00:00.123456Z";
  const rows = Array.from({ length: 40 }, (_, i) => ({ id: `gid://axonhub/Request/${71 + i}`, createdAt, status: "completed" }));
  const cached = mergeHistory([], rows, { since: "2026-06-01T00:00:00Z" });
  const expected = Array.from({ length: 25 }, (_, i) => `gid://axonhub/Request/${110 - i}`);
  assert.deepEqual(cached.slice(0, 25).map((item) => item.id), expected);
  const huge = ["9007199254740993", "9007199254740992", "10000000000000000", "9999999999999999"];
  const sorted = mergeHistory([], huge.map((id, i) => ({ id: `gid://axonhub/Request/${id}`,
    createdAt: `2026-06-01T12:00:0${i}.123456Z` })), { since: "2026-06-01T00:00:00Z" });
  assert.deepEqual(sorted.map((item) => item.id.split("/").at(-1)),
    ["10000000000000000", "9999999999999999", "9007199254740993", "9007199254740992"]);
});

test("inflight and history copies preserve usage even when the live copy has no logs", async () => {
  const now = new Date().toISOString();
  const usageLogs = { pageInfo: { hasNextPage: false }, edges: [{ node: { modelID: "actual", totalCost: 1, totalTokens: 10 } }] };
  const history = mapRequest({ id: "r", createdAt: now, status: "processing", usageLogs });
  for (const usage of [undefined, null]) {
    const merged = mergeRequests([{ id: "r", status: "processing", usage }], [history]);
    assert.equal(merged[0].usage.modelID, "actual");
    assert.equal(merged[0].usage.complete, true);
  }
  assert.match(inflightQuery(true), /usageLogs\(first: 5,/);
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse([{ id: "r", createdAt: now, updatedAt: now, status: "processing", usageLogs }]);
    if (query.includes("LiveInFlight")) return connectionResponse([{ id: "r", createdAt: now, updatedAt: now, status: "processing", usageLogs: { edges: [] } }]);
    if (query.includes("LiveExecutions")) throw new Error("attempts unavailable");
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    assert.equal(harness.state().requests[0].usage.totalTokens, 10);
    assert.equal(normalize(harness.state().requests[0]).usage.complete, true);
  } finally { harness.cleanup(); }
});

test("unresolved and expired backfills retain history cache rows without resurrecting live animation", async () => {
  const now = new Date().toISOString();
  const live = { id: "gid://axonhub/Request/1", createdAt: now, updatedAt: now, status: "processing", channelID: "old" };
  let phase = "live";
  let lookups = 0;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(query.includes("updatedAtGTE") ? [] : [live]);
    if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? [live] : []);
    if (query.includes("LiveRequestState")) {
      lookups += 1;
      if (phase === "unknown") throw new Error("Network unavailable");
      return connectionResponse([]);
    }
    if (query.includes("LiveExecutions")) return connectionResponse([live]);
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    phase = "unknown";
    await harness.cycle();
    assert.equal(harness.state().cache[0].id, live.id);
    assert.equal(harness.state().view.tracks[0].stale, true);
    harness.set({ staleSince: Date.now() - STALE_TTL_MS - 1 });
    await harness.cycle();
    assert.equal(harness.state().cache[0].id, live.id);
    assert.equal(harness.state().view.tracks.length, 0);
    assert.equal(harness.state().requests.length, 0);
    await harness.cycle();
    assert.equal(lookups, 1);
    assert.equal(harness.state().cache.length, 1);
    assert.equal(harness.state().view.tracks.length, 0);
    phase = "deleted";
    harness.set({ retryDue: true });
    await harness.cycle();
    assert.equal(harness.state().cache.length, 0);
    assert.equal(harness.state().trackedIds.length, 0);
  } finally { harness.cleanup(); }
});

test("only a failed terminal batch stays unresolved while other batches resolve or delete", async () => {
  const ids = Array.from({ length: 150 }, (_, i) => `r${i}`);
  let calls = 0;
  const harness = await dataHarness(async (query) => {
    calls += 1;
    const batch = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
    if (batch[0] === "r50") throw new Error("One batch timed out");
    return connectionResponse(batch.includes("r0") ? [{ id: "r0", status: "completed", channelID: "final" }] : []);
  });
  try {
    const result = await harness.fetchTerminalStates(ids, () => true);
    assert.equal(calls, 3);
    assert.equal(result.rows.get("r0").request.status, "completed");
    assert.deepEqual(result.rows.get("r49"), { resolved: true, request: null });
    assert.deepEqual(result.rows.get("r50"), { resolved: false, request: null });
    assert.deepEqual(result.rows.get("r149"), { resolved: true, request: null });
    assert.equal(result.errors.length, 1);
    assert.deepEqual(harness.state().terminalQueue, ids.slice(50, 100));
  } finally { harness.cleanup(); }
});

test("terminal query budget defers overflow ahead of failed ids and makes progress next cycle", async () => {
  const ids = Array.from({ length: 250 }, (_, i) => `r${i}`);
  const starts = [];
  const harness = await dataHarness(async (query) => {
    const batch = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
    starts.push(batch[0]);
    if (batch[0] === "r0") throw new Error("Unavailable batch");
    return connectionResponse([]);
  });
  try {
    const first = await harness.fetchTerminalStates(ids, () => true);
    assert.deepEqual(starts, ["r0", "r50", "r100"]);
    assert.equal([...first.rows.values()].filter((row) => row.resolved).length, 100);
    const pending = [...first.rows].filter(([, row]) => !row.resolved).map(([id]) => id);
    const second = await harness.fetchTerminalStates(pending, () => true);
    assert.deepEqual(starts.slice(3), ["r150", "r200"]);
    assert.equal(harness.state().terminalRetry[0].state, "failed");
    assert.equal([...second.rows.values()].filter((row) => row.resolved).length, 100);
    assert.deepEqual(harness.state().terminalQueue, ids.slice(0, 50));
  } finally { harness.cleanup(); }
});

test("oversized terminal batches halve once within the same hard bridge-call budget", async () => {
  for (const mode of ["response", "halves-also-fail"]) {
    const sizes = [];
    const harness = await dataHarness(async (query) => {
      const size = Number(query.match(/requests\(first: (\d+)/)[1]);
      sizes.push(size);
      if (size === 50 || mode === "halves-also-fail") {
        throw new Error("HTTP 500: response exceeds 2MiB");
      }
      return connectionResponse([]);
    });
    try {
      const result = await harness.fetchTerminalStates(Array.from({ length: 50 }, (_, i) => `r${i}`), () => true);
      assert.deepEqual(sizes, [50, 25, 25]);
      assert.equal(harness.state().namesDenied, false);
      assert.equal([...result.rows.values()].every((row) => row.resolved), mode !== "halves-also-fail");
      assert.equal(result.errors.length, mode === "halves-also-fail" ? 2 : 0);
    } finally { harness.cleanup(); }
  }
});

test("empty snapshots never establish a browser-clock checkpoint", async () => {
  assert.equal(historyWatermark([]), null);
  assert.equal(historyWatermark([], new Date()), null);
  const serverAt = new Date(Date.now() - 20 * 60 * 1000).toISOString();
  const calls = [];
  let empty = true;
  const harness = await dataHarness(async (query, vars) => {
    if (query.includes("LiveHistory")) {
      calls.push({ query, vars });
      return connectionResponse(empty ? [] : [{ id: "gid://axonhub/Request/1", createdAt: serverAt, updatedAt: serverAt, status: "completed" }]);
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    await harness.cycle();
    assert.equal(harness.state().historyUpdatedSince, null);
    assert.ok(calls.every((call) => !call.query.includes("updatedAtGTE")));
    empty = false;
    await harness.cycle();
    assert.equal(harness.state().requests.length, 1);
    const expected = new Date(new Date(serverAt).getTime() - 1000).toISOString();
    assert.equal(harness.state().historyUpdatedSince, expected);
    await harness.cycle();
    assert.equal(calls.at(-1).vars.updatedSince, expected);
    assert.match(calls.at(-1).query, /updatedAtGTE/);
  } finally { harness.cleanup(); }
});

test("inflight has no execution snapshot and independent lookup failures keep the original fallback", async () => {
  const now = new Date().toISOString();
  const live = { id: "gid://axonhub/Request/1", createdAt: now, updatedAt: now, status: "processing", channelID: "channel" };
  let fail = true;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) {
      assert.equal(query.includes("executions("), false);
      return connectionResponse([live]);
    }
    if (query.includes("LiveHistory")) return connectionResponse(query.includes("updatedAtGTE") ? [] : [live]);
    if (query.includes("LiveExecutions")) {
      if (fail) throw new Error("Execution lookup failed");
      return connectionResponse([{ ...live, executions: { totalCount: 12, edges: [{ node: {
        id: "e12", createdAt: now, status: "processing", channelID: "channel", channelAPIKeySuffix: "suffix",
      } }] } }]);
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    assert.equal(harness.state().view.tracks[0].executionIndex, 1);
    assert.equal(harness.state().view.tracks[0].rowId, "channel:");
    fail = false;
    await harness.cycle();
    assert.equal(harness.state().view.tracks[0].executionIndex, 12);
    assert.equal(harness.state().view.tracks[0].rowId, "channel:suffix");
    fail = true;
    await harness.cycle();
    assert.equal(harness.state().view.tracks[0].executionIndex, 1);
    assert.equal(harness.state().view.tracks[0].rowId, "channel:");
  } finally { harness.cleanup(); }
});

test("usage sample completeness follows pagination and survives normalization", () => {
  const logs = Array.from({ length: 5 }, (_, i) => ({ node: { modelID: `m${i}`, totalCost: 1, totalTokens: 10 } }));
  const raw = (connection) => ({ id: "r", usageLogs: connection });
  assert.equal(normalize(raw({ edges: logs, pageInfo: { hasNextPage: false } })).usage.complete, true);
  assert.equal(normalize(raw({ edges: logs, pageInfo: { hasNextPage: true } })).usage.complete, false);
  assert.equal(normalize(raw({ edges: logs, totalCount: 6 })).usage.complete, false);
  const mapped = mapRequest(raw({ edges: logs, pageInfo: { hasNextPage: true } }));
  assert.equal(normalize(mapped).usage.complete, false);
  assert.equal(normalize(mapped).usage.totalCost, 5);
  const bounded = normalize(raw({ edges: [...logs, { node: { totalCost: 100 } }] }));
  assert.equal(bounded.usage.totalCost, 5);
  assert.equal(bounded.usage.complete, false);
});

test("a changed parent invalidates cached attempts and a terminal parent rejects live snapshots", () => {
  const at = new Date().toISOString();
  const old = { id: "r", createdAt: at, updatedAt: at, status: "processing", channel: { id: "old" },
    executions: [{ id: "old-exec", status: "processing", channel: { id: "old" } }], executionTotalCount: 1 };
  const done = { id: "r", createdAt: at, updatedAt: new Date(Date.now() + 2000).toISOString(), status: "completed", channel: { id: "final" } };
  const cache = mergeHistory([old], [done], { since: new Date(Date.now() - 1000).toISOString() });
  assert.equal(cache[0].executions, undefined);
  assert.equal(cache[0].executionTotalCount, null);
  const attached = attachExecutions(cache, ["r"], connectionResponse([{ ...done, executions: { totalCount: 1, edges: [{ node: {
    id: "old-exec", status: "processing", channelID: "old",
  } }] } }]).data);
  assert.equal(attached[0].executions, undefined);
  assert.equal(stage(attached, { now: new Date() }).channels[0].kind, "completed");
});

test("the rendered latest-N member set matches the old server page before and after a delta", async () => {
  const at = new Date().toISOString().replace(/(\.\d{3})Z$/, (_, part) => `${part}456Z`);
  const rows = Array.from({ length: 40 }, (_, i) => ({ id: `gid://axonhub/Request/${110 - i}`,
    createdAt: at, updatedAt: at, status: "completed" }));
  let delta = null;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(query.includes("updatedAtGTE") ? (delta || []) : rows);
    return connectionResponse([]);
  });
  try {
    harness.set({ limit: 25 });
    await harness.cycle();
    assert.deepEqual(harness.state().view.log.map((item) => item.id).sort(), rows.slice(0, 25).map((item) => item.id).sort());
    delta = [{ ...rows[0], id: "gid://axonhub/Request/111" }, { ...rows[0], id: "gid://axonhub/Request/70" }];
    await harness.cycle();
    const oldServerPage = [delta[0], ...rows].slice(0, 25);
    assert.deepEqual(harness.state().view.log.map((item) => item.id).sort(), oldServerPage.map((item) => item.id).sort());
  } finally { harness.cleanup(); }
});

test("a visible stale long request still lingers when completion arrives by delta or state backfill", async () => {
  for (const source of ["delta", "state"]) {
    const now = Date.now();
    const old = { id: "gid://axonhub/Request/1", createdAt: new Date(now - 3600_000).toISOString(),
      updatedAt: new Date(now - 1000).toISOString(), status: "processing", channelID: "old" };
    const done = { ...old, updatedAt: new Date(now + 1000).toISOString(), status: "completed", channelID: "final" };
    const recent = Array.from({ length: 25 }, (_, i) => ({ id: `gid://axonhub/Request/${100 + i}`,
      createdAt: new Date(now - i * 1000).toISOString(), updatedAt: new Date(now).toISOString(), status: "completed" }));
    let phase = "live";
    const harness = await dataHarness(async (query) => {
      if (query.includes("LiveHistory")) return connectionResponse(query.includes("updatedAtGTE")
        ? (phase === "done" && source === "delta" ? [done] : []) : [...recent, old]);
      if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? [old] : []);
      if (query.includes("LiveRequestState")) {
        if (phase === "unknown") throw new Error("Temporarily unavailable");
        return connectionResponse([done]);
      }
      if (query.includes("LiveExecutions")) return connectionResponse([phase === "done" ? done : old]);
      return connectionResponse([]);
    });
    try {
      harness.set({ limit: 25 });
      await harness.cycle();
      phase = "unknown";
      await harness.cycle();
      assert.equal(harness.state().view.tracks[0].stale, true);
      phase = "done";
      harness.set({ retryDue: true });
      await harness.cycle();
      const track = harness.state().view.tracks.find((item) => item.id === old.id);
      assert.ok(track && track.lingering && !track.live);
      assert.equal(track.rowId, "final:");
    } finally { harness.cleanup(); }
  }
});

test("permission and size retries share one hard terminal query budget", async () => {
  const calls = [];
  const harness = await dataHarness(async (query) => {
    const batch = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
    calls.push({ size: batch.length, withChannel: query.includes("channel { id name }") });
    if (query.includes("channel { id name }")) return { errors: [{ message: "Forbidden", extensions: { code: "FORBIDDEN" } }] };
    if (batch.length === 50) throw new Error("response too large");
    return connectionResponse([]);
  });
  try {
    const ids = Array.from({ length: 50 }, (_, i) => `r${i}`);
    const first = await harness.fetchTerminalStates(ids, () => true);
    assert.deepEqual(calls.map((call) => call.size), [50, 50, 25]);
    assert.equal([...first.rows.values()].filter((row) => row.resolved).length, 25);
    const pending = [...first.rows].filter(([, row]) => !row.resolved).map(([id]) => id);
    harness.set({ retryDue: true });
    const next = await harness.fetchTerminalStates(pending, () => true);
    assert.deepEqual(calls.map((call) => call.size), [50, 50, 25, 25]);
    assert.ok([...next.rows.values()].every((row) => row.resolved));
    assert.equal(harness.state().terminalQueue.length, 0);
  } finally { harness.cleanup(); }
});

for (const selected of [false, true]) {
  for (const failFinal of [false, true]) {
    test(`slow ${failFinal ? "failed" : "successful"} final lookup starts linger at commit for ${selected ? "selected" : "visible"} long requests`, async (t) => {
      const now = Date.now();
      const long = { id: "gid://axonhub/Request/1", createdAt: new Date(now - 3600_000).toISOString(),
        updatedAt: new Date(now - 1000).toISOString(), status: "processing", channelID: "old" };
      const done = { ...long, updatedAt: new Date(now).toISOString(), status: "completed", channelID: "final" };
      const recent = Array.from({ length: 25 }, (_, i) => ({ id: `gid://axonhub/Request/${200 - i}`,
        createdAt: new Date(now - i * 1000).toISOString(), updatedAt: new Date(now - i * 1000).toISOString(), status: "completed" }));
      const otherLive = selected ? recent.slice(0, 12).map((item) => ({ ...item, status: "processing" })) : [];
      let finished = false;
      let release;
      let entered;
      const waiting = new Promise((resolve) => { entered = resolve; });
      const pending = new Promise((resolve) => { release = resolve; });
      const harness = await dataHarness(async (query) => {
        if (query.includes("LiveHistory")) return connectionResponse(query.includes("updatedAtGTE") ? (finished ? [done] : []) : recent);
        if (query.includes("LiveInFlight")) return connectionResponse([...otherLive, ...(finished ? [] : [long])]);
        if (query.includes("LiveExecutions")) {
          const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
          if (finished && ids.includes(long.id)) {
            entered();
            await pending;
            if (failFinal) throw new Error("Final lookup failed after delay");
          }
          return connectionResponse(ids.map((id) => ({ ...(id === long.id ? (finished ? done : long) : otherLive.find((item) => item.id === id)),
            executions: { totalCount: 2, edges: [{ node: { id: `${id}-final`, createdAt: new Date(now).toISOString(),
              status: id === long.id && finished ? "completed" : "processing", channelID: id === long.id && finished ? "final" : "old" } }] } })));
        }
        return connectionResponse([]);
      });
      try {
        harness.set({ limit: 25 });
        await harness.cycle();
        if (selected) harness.set({ selectedId: long.id });
        assert.ok(harness.state().view.tracks.some((track) => track.id === long.id));
        t.mock.timers.enable({ apis: ["Date", "setTimeout"], now });
        finished = true;
        const cycle = harness.cycle();
        await waiting;
        assert.equal(harness.state().lingering.length, 0);
        t.mock.timers.tick(3250);
        harness.renderNow();
        assert.equal(harness.state().lingering.length, 0);
        release();
        await cycle;
        const committed = Date.now();
        const linger = harness.state().lingering.find((item) => item.id === long.id);
        assert.ok(linger);
        assert.equal(linger.doneAt, committed);
        assert.equal(harness.state().cache.slice(0, 25).some((item) => item.id === long.id), false);
        assert.ok(harness.state().view.tracks.find((track) => track.id === long.id).lingering);
        assert.equal(harness.state().view.tracks.find((track) => track.id === long.id).rowId, "final:");
        if (selected) assert.equal(harness.state().view.focusId, long.id);
        t.mock.timers.tick(2999);
        harness.renderNow();
        assert.ok(harness.state().view.tracks.find((track) => track.id === long.id).lingering);
        t.mock.timers.tick(152);
        assert.equal(harness.state().lingering.some((item) => item.id === long.id), false);
        assert.ok(harness.state().view.tracks.every((track) => track.id !== long.id || !track.lingering));
        await harness.cycle();
        assert.equal(harness.state().view.tracks.some((track) => track.id === long.id), false);
      } finally { harness.cleanup(); t.mock.timers.reset(); }
    });
  }
}

test("one thousand out-of-window completions drain through real load cycles across sixty-second gaps", async (t) => {
  const now = Date.now();
  const live = Array.from({ length: 1000 }, (_, i) => ({ id: `gid://axonhub/Request/${1000 - i}`,
    createdAt: new Date(now - 3 * 3600_000 - i).toISOString(), updatedAt: new Date(now).toISOString(), status: "processing", channelID: "c" }));
  let finished = false;
  let terminalCalls = 0;
  const queried = new Set();
  const harness = await dataHarness(async (query, vars) => {
    if (query.includes("LiveInFlight")) {
      if (finished) return connectionResponse([]);
      const offset = Number(vars.after || 0);
      return connectionResponse(live.slice(offset, offset + vars.first), offset + vars.first < live.length, String(offset + vars.first));
    }
    if (query.includes("LiveRequestState")) {
      terminalCalls += 1;
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      ids.forEach((id) => queried.add(id));
      return connectionResponse(ids.map((id) => ({ ...live.find((item) => item.id === id), status: "completed" })));
    }
    if (query.includes("LiveExecutions")) {
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      return connectionResponse(ids.map((id) => ({ ...live.find((item) => item.id === id), status: finished ? "completed" : "processing" })));
    }
    return connectionResponse([]);
  });
  try {
    t.mock.timers.enable({ apis: ["Date", "setTimeout"], now });
    await harness.cycle();
    assert.equal(harness.state().requests.length, 1000);
    finished = true;
    for (let cycle = 0; cycle < 8; cycle += 1) {
      if (cycle) t.mock.timers.tick(61000);
      const before = terminalCalls;
      await harness.cycle();
      assert.ok(terminalCalls - before <= 3);
      const state = harness.state();
      assert.ok(state.tracked.filter((item) => state.terminalQueue.includes(item.id)).every((item) => item.since === null));
      if (state.terminalQueue.length === 0) break;
    }
    assert.equal(queried.size, 1000);
    assert.ok(live.every((item) => queried.has(item.id)));
    assert.equal(terminalCalls, 20);
    assert.equal(harness.state().terminalQueue.length, 0);
    assert.equal(harness.state().trackedIds.length, 0);
    assert.ok(Date.now() - now > 60_000);
  } finally { harness.cleanup(); t.mock.timers.reset(); }
});

test("deferred backfill starts no stale TTL and pending queue schedules independently of idle sixty seconds", async (t) => {
  const now = Date.now();
  const live = Array.from({ length: 200 }, (_, i) => ({ id: `r${i}`, createdAt: new Date(now - 3 * 3600_000 - i).toISOString(), status: "processing" }));
  let finished = false;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(finished ? [] : live);
    if (query.includes("LiveRequestState")) return connectionResponse([]);
    if (query.includes("LiveExecutions")) {
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      return connectionResponse(live.filter((item) => ids.includes(item.id)));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    finished = true;
    await harness.cycle();
    assert.equal(harness.state().terminalQueue.length, 50);
    const scheduled = [];
    const timeout = globalThis.setTimeout;
    globalThis.setTimeout = (callback, delay) => { scheduled.push(delay); return timeout(callback, delay); };
    document.hidden = false;
    try { harness.schedule(); } finally { globalThis.setTimeout = timeout; document.hidden = true; }
    assert.equal(scheduled.at(-1), 2000);
    const deferred = await harness.fetchTerminalStates(Array.from({ length: 200 }, (_, i) => `new${i}`), () => true);
    assert.equal(deferred.deferred.size, 50);
    assert.ok([...deferred.deferred].every((id) => !deferred.rows.get(id).resolved));
  } finally { harness.cleanup(); }
});

test("a real 3.25-second final-attempt response cannot consume state-backfill linger before commit", async () => {
  const at = new Date().toISOString();
  const live = { id: "r", createdAt: new Date(Date.now() - 3 * 3600_000).toISOString(), status: "processing", channelID: "old" };
  const done = { ...live, status: "completed", channelID: "final" };
  let finished = false;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(finished ? [] : [live]);
    if (query.includes("LiveRequestState")) return connectionResponse([done]);
    if (query.includes("LiveExecutions")) {
      if (finished) await new Promise((resolve) => setTimeout(resolve, 3250));
      return connectionResponse([{ ...(finished ? done : live), executions: { totalCount: 2, edges: [{ node: {
        id: "e", createdAt: at, status: finished ? "completed" : "processing", channelID: finished ? "final" : "old",
      } }] } }]);
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    finished = true;
    const startedAt = Date.now();
    await harness.cycle();
    assert.ok(Date.now() - startedAt >= 3200);
    const linger = harness.state().lingering.find((item) => item.id === live.id);
    assert.ok(linger);
    assert.ok(Date.now() - linger.doneAt < 500);
    assert.ok(harness.state().view.tracks[0].lingering);
    assert.equal(harness.state().view.tracks[0].rowId, "final:");
  } finally { harness.cleanup(); }
});

test("an expired failed out-of-window row continues from the independent terminal queue", async (t) => {
  const now = Date.now();
  const live = { id: "r", createdAt: new Date(now - 3 * 3600_000).toISOString(), status: "processing" };
  let phase = "live";
  let queries = 0;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? [live] : []);
    if (query.includes("LiveExecutions")) return connectionResponse([live]);
    if (query.includes("LiveRequestState")) {
      queries += 1;
      if (phase === "failed") throw new Error("Temporary timeout");
      return connectionResponse([]);
    }
    return connectionResponse([]);
  });
  try {
    t.mock.timers.enable({ apis: ["Date", "setTimeout"], now });
    await harness.cycle();
    phase = "failed";
    await harness.cycle();
    t.mock.timers.tick(61000);
    await harness.cycle();
    assert.equal(harness.state().trackedIds.length, 0);
    assert.deepEqual(harness.state().terminalQueue, [live.id]);
    phase = "gone";
    t.mock.timers.tick(61000);
    await harness.cycle();
    assert.equal(queries, 3);
    assert.equal(harness.state().terminalQueue.length, 0);
  } finally { harness.cleanup(); t.mock.timers.reset(); }
});

test("execution mapping and attachment isolate conflicting live children but keep final attempts and counts", () => {
  const at = new Date().toISOString();
  const parent = { id: "r", createdAt: at, status: "completed", channelID: "final" };
  const executions = { totalCount: 12, edges: [
    { node: { id: "e12", createdAt: at, status: "completed", channelID: "final", channelAPIKeySuffix: "last" } },
    { node: { id: "e11", createdAt: at, status: "processing", channelID: "old" } },
  ] };
  const mapped = mapRequest({ ...parent, executions });
  const attached = attachExecutions([mapRequest(parent)], [parent.id], connectionResponse([{ ...parent, executions }]).data)[0];
  for (const item of [mapped, attached]) {
    assert.deepEqual(item.executions.map((execution) => execution.id), ["e12"]);
    assert.equal(item.executionTotalCount, 12);
    const view = stage([item], { now: new Date(), selectedId: parent.id });
    assert.equal(view.focus.executionIndex, 12);
    assert.equal(view.focus.rowId, "final:last");
    assert.ok(view.channels.every((row) => row.kind !== "answering" && row.channelId !== "old"));
  }
  const onlyLive = { totalCount: 12, edges: [executions.edges[1]] };
  for (const item of [mapRequest({ ...parent, executions: onlyLive }),
    attachExecutions([mapRequest(parent)], [parent.id], connectionResponse([{ ...parent, executions: onlyLive }]).data)[0]]) {
    assert.equal(item.executions, undefined);
    assert.equal(item.executionTotalCount, 12);
    assert.equal(stage([item], { now: new Date(), selectedId: parent.id }).focus.rowId, "final:");
  }
});

test("terminal-state embedded executions use the same consistency validation as final lookups", async () => {
  const now = Date.now();
  const live = { id: "r", createdAt: new Date(now - 3 * 3600_000).toISOString(), status: "processing", channelID: "old" };
  let finished = false;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(finished ? [] : [live]);
    if (query.includes("LiveRequestState")) return connectionResponse([{ ...live, status: "completed", channelID: "final",
      executions: { totalCount: 12, edges: [
        { node: { id: "e12", createdAt: new Date(now).toISOString(), status: "completed", channelID: "final" } },
        { node: { id: "e11", createdAt: new Date(now - 1).toISOString(), status: "processing", channelID: "old" } },
      ] } }]);
    if (query.includes("LiveExecutions")) {
      if (finished) throw new Error("Final lookup unavailable");
      return connectionResponse([live]);
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    finished = true;
    await harness.cycle();
    const request = harness.state().requests[0];
    assert.equal(request.executionTotalCount, 12);
    assert.deepEqual(request.executions.map((item) => item.id), ["e12"]);
    assert.equal(harness.state().view.tracks[0].rowId, "final:");
    assert.ok(harness.state().view.channels.every((item) => item.kind !== "answering"));
  } finally { harness.cleanup(); }
});

test("structural complexity errors never consume volume-halving retries", async () => {
  const sizes = [];
  const harness = await dataHarness(async (query) => {
    sizes.push(Number(query.match(/requests\(first: (\d+)/)[1]));
    return { errors: [{ message: "Complexity exceeds limit", extensions: { code: "COMPLEXITY_LIMIT_EXCEEDED" } }] };
  });
  try {
    const ids = Array.from({ length: 50 }, (_, i) => `r${i}`);
    const result = await harness.fetchTerminalStates(ids, () => true);
    assert.deepEqual(sizes, [50]);
    assert.equal(result.errors.length, 1);
    assert.equal(result.deferred.size, 0);
    assert.ok([...result.rows.values()].every((row) => !row.resolved));
    assert.equal(harness.state().namesDenied, false);
  } finally { harness.cleanup(); }
});

function scheduledDelay(harness) {
  const timeout = globalThis.setTimeout;
  const wasHidden = document.hidden;
  let delay;
  globalThis.setTimeout = (callback, ms) => { delay = ms; return 0; };
  document.hidden = false;
  try { harness.schedule(); } finally { globalThis.setTimeout = timeout; document.hidden = wasHidden; }
  return delay;
}

test("failed backfills back off for minutes without forcing two-second polling and drain after recovery", async (t) => {
  const now = Date.now();
  const live = { id: "r", createdAt: new Date(now - 3 * 3600_000).toISOString(), status: "processing" };
  let phase = "live";
  const attempts = [];
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? [live] : []);
    if (query.includes("LiveExecutions")) return connectionResponse([live]);
    if (query.includes("LiveRequestState")) {
      attempts.push(Date.now() - now);
      if (phase === "outage") throw new Error("Service unavailable");
      return connectionResponse([]);
    }
    return connectionResponse([]);
  });
  try {
    t.mock.timers.enable({ apis: ["Date"], now });
    harness.set({ refreshIdle: 5 });
    await harness.cycle();
    phase = "outage";
    for (let seconds = 0; seconds <= 360; seconds += 5) {
      if (seconds) t.mock.timers.tick(5000);
      await harness.cycle();
      assert.equal(scheduledDelay(harness), 5000);
      assert.equal(harness.state().terminalQueue.length, 1);
    }
    assert.deepEqual(attempts, [0, 10_000, 40_000, 160_000]);
    assert.deepEqual(harness.state().terminalRetry, [{ id: "r", state: "failed", attempts: 4,
      failedAt: now, nextAttemptAt: now + 760_000 }]);
    harness.set({ refreshIdle: 60 });
    assert.equal(scheduledDelay(harness), 60_000);
    harness.set({ refreshBusy: 10, hasInFlight: true });
    assert.equal(scheduledDelay(harness), 10_000);
    phase = "recovered";
    t.mock.timers.tick(400_000);
    await harness.cycle();
    assert.equal(attempts.at(-1), 760_000);
    assert.equal(harness.state().terminalQueue.length, 0);
    assert.equal(harness.state().terminalRetry.length, 0);
  } finally { harness.cleanup(); t.mock.timers.reset(); }
});

for (const mode of ["complexity", "permission"]) {
  test(`fatal ${mode} backfills only probe every sixty seconds and recover without losing work`, async (t) => {
    const now = Date.now();
    const live = { id: "r", createdAt: new Date(now - 3 * 3600_000).toISOString(), status: "processing" };
    let phase = "live";
    const attempts = [];
    const harness = await dataHarness(async (query) => {
      if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? [live] : []);
      if (query.includes("LiveExecutions")) return connectionResponse([live]);
      if (query.includes("LiveRequestState")) {
        attempts.push(Date.now() - now);
        if (phase === "fatal") return { errors: [{ message: mode === "complexity" ? "Too complex" : "Forbidden",
          extensions: { code: mode === "complexity" ? "COMPLEXITY_LIMIT_EXCEEDED" : "FORBIDDEN" } }] };
        return connectionResponse([]);
      }
      return connectionResponse([]);
    });
    try {
      t.mock.timers.enable({ apis: ["Date"], now });
      harness.set({ refreshIdle: 5 });
      await harness.cycle();
      phase = "fatal";
      for (let seconds = 0; seconds <= 180; seconds += 5) {
        if (seconds) t.mock.timers.tick(5000);
        await harness.cycle();
        assert.equal(scheduledDelay(harness), 5000);
        assert.equal(harness.state().terminalRetry[0].state, "fatal");
      }
      const expected = [0, 60_000, 120_000, 180_000];
      assert.deepEqual(attempts, mode === "complexity" ? expected : expected.flatMap((time) => [time, time]));
      phase = "recovered";
      t.mock.timers.tick(60_000);
      await harness.cycle();
      assert.equal(harness.state().terminalQueue.length, 0);
      assert.equal(harness.state().terminalRetry.length, 0);
    } finally { harness.cleanup(); t.mock.timers.reset(); }
  });
}

test("a transient failure after permission fallback is failed rather than fatal", async () => {
  const harness = await dataHarness(async (query) => {
    if (query.includes("channel { id name }")) return { errors: [{ message: "Forbidden", extensions: { code: "FORBIDDEN" } }] };
    throw new Error("Network timeout");
  });
  try {
    await harness.fetchTerminalStates(["r"], () => true);
    assert.equal(harness.state().terminalRetry[0].state, "failed");
    assert.equal(harness.state().terminalRetry[0].attempts, 1);
  } finally { harness.cleanup(); }
});

for (const path of ["state", "independent", "final-lookup-failed"]) {
  test(`latest live plus older failed attempt falls back to the terminal parent through ${path}`, async () => {
    const now = Date.now();
    const live = { id: "gid://axonhub/Request/1", createdAt: new Date(now - 3600_000).toISOString(),
      updatedAt: new Date(now - 1000).toISOString(), status: "processing", channelID: "final" };
    const done = { ...live, updatedAt: new Date(now + 1000).toISOString(), status: "completed", channelID: "final" };
    const executions = { totalCount: 12, edges: [
      { node: { id: "e12", createdAt: new Date(now).toISOString(), status: "processing", channelID: "final" } },
      { node: { id: "e11", createdAt: new Date(now - 1).toISOString(), status: "failed", channelID: "old" } },
    ] };
    let finished = false;
    const harness = await dataHarness(async (query) => {
      if (query.includes("LiveInFlight")) return connectionResponse(finished ? [] : [live]);
      if (query.includes("LiveHistory")) return connectionResponse(finished && path === "independent" ? [done] : []);
      if (query.includes("LiveRequestState")) return connectionResponse([{ ...done, executions }]);
      if (query.includes("LiveExecutions")) {
        if (finished && path === "final-lookup-failed") throw new Error("Final lookup failed");
        return connectionResponse([{ ...(finished ? done : live), executions }]);
      }
      return connectionResponse([]);
    });
    try {
      await harness.cycle();
      finished = true;
      await harness.cycle();
      const state = harness.state();
      assert.equal(state.requests[0].executionTotalCount, 12);
      assert.equal(state.requests[0].executions, undefined);
      assert.ok(state.view.tracks[0].lingering);
      assert.equal(state.view.tracks[0].executionIndex, 12);
      assert.equal(state.view.tracks[0].rowId, "final:");
      assert.ok(state.view.channels.every((row) => row.kind === "completed" && row.channelId === "final"));
      if (path === "independent") {
        harness.set({ expireLinger: true });
        await harness.cycle();
        assert.ok(harness.state().view.channels.every((row) => row.kind === "completed" && row.channelId === "final"));
      }
    } finally { harness.cleanup(); }
  });
}

test("automatic polling pauses deferred acceleration when both lists fail and drains after recovery", async (t) => {
  const now = Date.now();
  const live = Array.from({ length: 200 }, (_, i) => ({ id: `r${i}`,
    createdAt: new Date(now - 3 * 3600_000 - i).toISOString(), status: "processing" }));
  let phase = "live";
  const calls = [];
  const queried = new Set();
  const harness = await dataHarness(async (query) => {
    calls.push({ query, at: Date.now() - now });
    if (query.includes("LiveHistory") || query.includes("LiveInFlight")) {
      if (phase === "outage") throw new Error("Bridge offline");
      if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? live : []);
      return connectionResponse([]);
    }
    if (query.includes("LiveRequestState") || query.includes("LiveExecutions")) {
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      if (query.includes("LiveRequestState")) ids.forEach((id) => queried.add(id));
      return connectionResponse(ids.map((id) => ({ ...live.find((item) => item.id === id), status: phase === "live" ? "processing" : "completed" })));
    }
    return connectionResponse([]);
  });
  const settlePoll = async () => {
    for (let i = 0; i < 300 && harness.state().fetching; i += 1) await Promise.resolve();
    assert.equal(harness.state().fetching, false);
  };
  const advance = async (ms) => { t.mock.timers.tick(ms); await settlePoll(); };
  try {
    t.mock.timers.enable({ apis: ["Date", "setTimeout"], now });
    document.hidden = false;
    harness.poll();
    await settlePoll();
    assert.equal(harness.state().requests.length, 200);
    phase = "finished";
    await advance(2000);
    assert.equal(queried.size, 150);
    assert.equal(harness.state().terminalQueue.length, 50);
    const deferred = harness.state().terminalQueue;
    assert.equal(harness.state().terminalRetry.length, 0);
    phase = "outage";
    await advance(2000);
    assert.equal(harness.state().listsUnavailable, true);
    const atFailure = calls.length;
    await advance(20_000);
    assert.equal(calls.length, atFailure);
    assert.deepEqual(harness.state().terminalQueue, deferred);
    assert.equal(harness.state().terminalRetry.length, 0);
    await advance(40_000);
    const failures = calls.filter((call) => call.at >= 4000 && (call.query.includes("LiveHistory") || call.query.includes("LiveInFlight")));
    assert.deepEqual(failures.map((call) => call.at), [4000, 4000, 64_000, 64_000]);
    assert.equal(harness.state().terminalRetry.length, 0);
    phase = "recovered";
    await advance(60_000);
    assert.equal(harness.state().listsUnavailable, false);
    assert.equal(queried.size, 200);
    assert.equal(harness.state().terminalQueue.length, 0);
    assert.equal(harness.state().terminalRetry.length, 0);
    assert.equal(harness.state().trackedIds.length, 0);
  } finally { harness.cleanup(); t.mock.timers.reset(); }
});

test("execution-confirmed deletion clears fatal queue metadata along with display cache linger and stale tracking", async (t) => {
  const now = Date.now();
  const live = { id: "r", createdAt: new Date(now - 1000).toISOString(), updatedAt: new Date(now).toISOString(), status: "processing" };
  const done = { ...live, updatedAt: new Date(now + 1000).toISOString(), status: "completed" };
  let phase = "live";
  let stateCalls = 0;
  let sawTrackedDeletion = false;
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(phase === "live" ? [live] : (phase === "done" ? [done] : []));
    if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? [live] : []);
    if (query.includes("LiveRequestState")) {
      stateCalls += 1;
      return { errors: [{ message: "Too complex", extensions: { code: "COMPLEXITY_LIMIT_EXCEEDED" } }] };
    }
    if (query.includes("LiveExecutions")) {
      if (phase === "deleted") {
        sawTrackedDeletion = harness.state().trackedIds.includes(live.id);
        return connectionResponse([]);
      }
      return connectionResponse([phase === "live" ? live : done]);
    }
    return connectionResponse([]);
  });
  try {
    t.mock.timers.enable({ apis: ["Date", "setTimeout"], now });
    await harness.cycle();
    phase = "done";
    await harness.cycle();
    harness.set({ selectedId: live.id });
    assert.equal(harness.state().lingering.length, 1);
    await harness.fetchTerminalStates([live.id], () => true);
    assert.equal(harness.state().terminalRetry[0].state, "fatal");
    phase = "deleted";
    await harness.cycle();
    assert.equal(sawTrackedDeletion, true);
    const state = harness.state();
    for (const entries of [state.requests, state.cache, state.lingering, state.trackedIds, state.terminalQueue, state.terminalRetry]) {
      assert.equal(entries.length, 0);
    }
    t.mock.timers.tick(60_000);
    await harness.cycle();
    assert.equal(stateCalls, 1);
    assert.equal(harness.state().terminalQueue.length, 0);
  } finally { harness.cleanup(); t.mock.timers.reset(); }
});

test("terminal batches retry FORBIDDEN once and never infer deletion from failed responses", async () => {
  const queries = [];
  let fail = false;
  const harness = await dataHarness(async (query) => {
    queries.push(query);
    if (query.includes("channel { id name }") || fail) {
      return { data: { requests: { edges: [] } }, errors: [{ message: "Forbidden", extensions: { code: "FORBIDDEN" } }] };
    }
    return connectionResponse([]);
  });
  try {
    const ids = Array.from({ length: 250 }, (_, i) => `r${i}`);
    const result = await harness.fetchTerminalStates(ids, () => true);
    assert.equal(result.rows.size, 250);
    assert.equal(queries.length, 3);
    assert.equal(queries.filter((query) => query.includes("channel { id name }")).length, 1);
    assert.equal(harness.state().namesDenied, true);
    assert.deepEqual(result.rows.get("r249"), { resolved: false, request: null });
    const pending = [...result.rows].filter(([, row]) => !row.resolved).map(([id]) => id);
    assert.equal(pending.length, 150);
    const continued = await harness.fetchTerminalStates(pending, () => true);
    assert.ok([...continued.rows.values()].every((row) => row.resolved && !row.request));
    assert.equal(queries.length, 6);
    fail = true;
    const failure = await harness.fetchTerminalStates(["r0"], () => true);
    assert.deepEqual(failure.rows.get("r0"), { resolved: false, request: null });
    assert.equal(failure.errors.length, 1);
  } finally { harness.cleanup(); }
});

// ---------------------------------------------------------------------------
// Path model: complete client -> request model -> key -> hub -> channel ->
// executed model paths, aggregated for the six-column flow view.
// ---------------------------------------------------------------------------

function pathClock() {
  const now = new Date(2026, 5, 1, 12, 0, 0);
  const at = (offset) => new Date(now.getTime() + offset).toISOString();
  return { now, at };
}

test("paths aggregate identical routes and keep different routes apart", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "r1", createdAt: at(-60000), status: "processing", modelID: "glm" }),
    request({ id: "r2", createdAt: at(-50000), status: "pending", modelID: "glm" }),
    request({ id: "r3", createdAt: at(-40000), updatedAt: at(-20000), status: "completed", modelID: "glm" }),
    request({ id: "r4", createdAt: at(-30000), updatedAt: at(-10000), status: "completed", modelID: "other" }),
  ], { now });
  assert.equal(paths.length, 2);
  const glm = paths.find((path) => path.reqModel === "glm");
  assert.equal(glm.key, JSON.stringify(["cursor", "glm", "k", "c", "glm"]));
  assert.equal(glm.client, "cursor");
  assert.equal(glm.keyId, "k");
  assert.equal(glm.keyName, "key");
  assert.equal(glm.channel, "c");
  assert.equal(glm.channelName, "ch");
  assert.equal(glm.exeModel, "glm");
  assert.equal(glm.live, 2);
  assert.equal(glm.doneRecent, 1);
  assert.equal(glm.total, 3);
  assert.deepEqual(glm.requests, ["r1", "r2", "r3"]);
  assert.equal(paths.find((path) => path.reqModel === "other").total, 1);
});

test("executed model follows usage, then the last attempt, then the request model", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({
      id: "usage",
      createdAt: at(-3000),
      status: "processing",
      modelID: "requested",
      usage: { modelID: "executed", totalCost: 0.5, totalTokens: 10, complete: true },
      executions: [{
        id: "e1",
        createdAt: at(-1000),
        status: "processing",
        modelID: "attempted",
        channel: { id: "c9", name: "Nine" },
      }],
    }),
    request({
      id: "attempt",
      createdAt: at(-3000),
      status: "processing",
      modelID: "requested2",
      executions: [
        // Newest first on the wire; the model must still be the last attempt.
        { id: "e2", createdAt: at(-500), status: "processing", modelID: "mapped", channel: { id: "c8", name: "Eight" } },
        { id: "e1", createdAt: at(-1500), status: "failed", modelID: "first", channel: { id: "c7", name: "Seven" } },
      ],
    }),
    request({ id: "bare", createdAt: at(-3000), status: "processing", modelID: "plain" }),
  ], { now });
  const byRequest = new Map(paths.map((path) => [path.requests[0], path]));
  assert.equal(byRequest.get("usage").exeModel, "executed");
  assert.equal(byRequest.get("usage").channel, "c9");
  assert.equal(byRequest.get("attempt").exeModel, "mapped");
  assert.equal(byRequest.get("attempt").channel, "c8");
  assert.equal(byRequest.get("bare").exeModel, "plain");
  assert.equal(byRequest.get("bare").channel, "c");
});

test("fallback requests belong to the final channel and keep failed attempts", () => {
  const { now, at } = pathClock();
  const [path] = buildPaths([request({
    id: "fallback",
    createdAt: at(-60000),
    updatedAt: at(-10000),
    status: "completed",
    modelID: "m",
    channel: { id: "c-parent", name: "Parent" },
    executions: [
      { id: "e2", createdAt: at(-20000), status: "completed", modelID: "m-mapped", channel: { id: "c-final", name: "Final" } },
      { id: "e1", createdAt: at(-40000), status: "failed", modelID: "m", channel: { id: "c-bad", name: "Bad" } },
    ],
  })], { now });
  assert.equal(path.channel, "c-final");
  assert.equal(path.channelName, "Final");
  assert.equal(path.exeModel, "m-mapped");
  assert.equal(path.failedAttemptCount, 1);
  assert.deepEqual(path.failedAttempts, [
    { channel: "c-bad", channelName: "Bad", modelID: "m", status: "failed" },
  ]);
  assert.deepEqual(path.failedChannels, [{ channel: "c-bad", channelName: "Bad" }]);
  assert.equal(path.failed, 0);
});

test("aging buckets separate live, recent completions and older history", () => {
  const { now, at } = pathClock();
  const min = 60 * 1000;
  const paths = buildPaths([
    request({ id: "live", createdAt: at(-5 * 60 * min), updatedAt: at(-5 * 60 * min), status: "processing" }),
    request({ id: "stale", createdAt: at(-90 * min), status: "stale" }),
    request({ id: "recent", createdAt: at(-40 * min), updatedAt: at(-29.9 * min), status: "completed" }),
    request({ id: "old", createdAt: at(-3 * 60 * min), updatedAt: at(-30.1 * min), status: "completed" }),
  ], { now });
  const totals = { live: 0, doneRecent: 0, older: 0, stale: 0 };
  for (const path of paths) {
    totals.live += path.live;
    totals.doneRecent += path.doneRecent;
    totals.older += path.older;
    totals.stale += path.stale;
  }
  assert.equal(totals.live, 2);
  assert.equal(totals.stale, 1);
  assert.equal(totals.doneRecent, 1);
  assert.equal(totals.older, 1);

  const tight = buildPaths([
    request({ id: "recent", createdAt: at(-40 * min), updatedAt: at(-20 * min), status: "completed" }),
  ], { now, doneRecentMs: 10 * min });
  assert.equal(tight[0].doneRecent, 0);
  assert.equal(tight[0].older, 1);
});

test("trace ids group conversations without entering the aggregation key", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "a", createdAt: at(-3000), status: "processing", traceID: "gid://axonhub/Trace/1" }),
    request({ id: "b", createdAt: at(-2000), status: "processing", traceID: "gid://axonhub/Trace/2" }),
    request({ id: "c", createdAt: at(-1000), status: "processing", traceID: "gid://axonhub/Trace/1" }),
    request({ id: "d", createdAt: at(-500), status: "processing", traceID: null }),
    request({ id: "e", createdAt: at(-400), status: "processing", traceID: "gid://axonhub/Trace/0" }),
  ], { now });
  assert.equal(paths.length, 1);
  assert.equal(paths[0].traceCount, 2);
  assert.deepEqual(paths[0].traces, ["gid://axonhub/Trace/1", "gid://axonhub/Trace/2"]);
  assert.equal(paths[0].key.includes("Trace"), false);
  assert.equal(paths[0].requests.length, 5);
});

test("client nodes and the gateway count distinct conversations and ignore null traces", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    // cursor: two conversations spread over two paths, one of them repeated.
    request({ id: "a", createdAt: at(-5000), status: "processing", traceID: "t1" }),
    request({ id: "b", createdAt: at(-4000), status: "processing", traceID: "t2", modelID: "other" }),
    request({ id: "c", createdAt: at(-3000), status: "processing", traceID: "t1" }),
    // codex: a single conversation, repeated.
    request({ id: "d", createdAt: at(-2000), status: "processing", userAgent: "codex/1", traceID: "t9" }),
    request({ id: "e", createdAt: at(-1900), status: "processing", userAgent: "codex/1", traceID: "t9" }),
    // claude: no traces at all; null must not become a conversation.
    request({ id: "f", createdAt: at(-1800), status: "processing", userAgent: "claude-cli/1", traceID: null }),
    request({ id: "g", createdAt: at(-1700), status: "processing", userAgent: "claude-cli/1" }),
  ], { now });
  const flow = buildFlowNodes(paths);
  const clients = new Map(flow.columns.clients.map((node) => [node.rawId, node]));
  assert.equal(clients.get("cursor").traceCount, 2);
  assert.deepEqual(clients.get("cursor").traces, ["t1", "t2"]);
  assert.equal(clients.get("codex").traceCount, 1);
  assert.equal(clients.get("claude").traceCount, 0);
  // The gateway unions every path in the window.
  assert.equal(hubTotals(paths).traceCount, 3);
});

test("flow columns keep first-seen order and never resort by volume", () => {
  const { now, at } = pathClock();
  const base = [
    request({ id: "a1", createdAt: at(-60000), updatedAt: at(-50000), status: "completed", modelID: "alpha", userAgent: "cursor/1" }),
    request({ id: "b1", createdAt: at(-30000), updatedAt: at(-20000), status: "completed", modelID: "beta", userAgent: "codex/1" }),
  ];
  const first = buildFlowNodes(buildPaths(base, { now }));
  assert.deepEqual(first.columns.reqModels.map((node) => node.rawId), ["alpha", "beta"]);
  assert.deepEqual(first.columns.clients.map((node) => node.rawId), ["cursor", "codex"]);

  const burst = [...base];
  for (let index = 0; index < 20; index += 1) {
    burst.push(request({
      id: `alpha-${index}`,
      createdAt: at(-1000 + index),
      updatedAt: at(-900 + index),
      status: "completed",
      modelID: "alpha",
      userAgent: "cursor/1",
    }));
  }
  const second = buildFlowNodes(buildPaths(burst, { now }));
  assert.deepEqual(second.columns.reqModels.map((node) => node.rawId), ["alpha", "beta"]);
  assert.deepEqual(second.order.reqModels, [
    JSON.stringify(["reqModel", "alpha"]),
    JSON.stringify(["reqModel", "beta"]),
  ]);

  const cached = buildFlowNodes(buildPaths(base, { now }), {
    order: {
      reqModels: [
        JSON.stringify(["reqModel", "beta"]),
        JSON.stringify(["reqModel", "alpha"]),
      ],
    },
  });
  assert.deepEqual(cached.columns.reqModels.map((node) => node.rawId), ["beta", "alpha"]);
});

test("column caps trim history into a conserved other node", () => {
  const { now, at } = pathClock();
  const requests = [];
  for (let index = 0; index < 4; index += 1) {
    requests.push(request({
      id: `r${index}`,
      createdAt: at(-60000 + index),
      updatedAt: at(-30000 + index),
      status: "completed",
      modelID: `m${index}`,
      userAgent: `u${index}/1`,
      apiKey: { id: `k${index}`, name: `key${index}` },
      channel: { id: `c${index}`, name: `ch${index}` },
    }));
  }
  requests.push(request({
    id: "live",
    createdAt: at(-1000),
    status: "processing",
    modelID: "m4",
    userAgent: "u4/1",
    apiKey: { id: "k4", name: "key4" },
    channel: { id: "c4", name: "ch4" },
  }));
  const paths = buildPaths(requests, { now });
  const before = buildFlowNodes(paths);
  assert.equal(before.columns.channels.length, 5);
  assert.equal(DEFAULT_CAPS.channels, 10);

  const capped = buildFlowNodes(paths, { caps: { channels: 2 }, keepIds: ["channel:c0"] });
  const channels = capped.columns.channels;
  assert.deepEqual(channels.map((node) => node.rawId), ["c0", "c4", null]);
  const other = channels.find((node) => node.synthetic);
  assert.equal(other.id, JSON.stringify(["other", "channel"]));
  assert.equal(other.name, "其他 3 个");
  assert.equal(other.hiddenCount, 3);
  assert.equal(other.live, 0);
  assert.equal(other.requests, 3);
  assert.equal(capped.stats.trimmed.channels, 3);
  assert.equal(capped.stats.counts.channels, 5);

  const pairTotal = (flow, pair) => flow.edges
    .filter((edge) => edge.pair === pair)
    .reduce((sum, edge) => sum + edge.total, 0);
  for (const pair of ["hub-channel", "channel-exemodel"]) {
    assert.equal(pairTotal(capped, pair), pairTotal(before, pair), pair);
  }
  assert.equal(pairTotal(capped, "hub-channel"), 5);
  assert.equal(capped.stats.totalRequests, before.stats.totalRequests);
});

test("focus highlights complete paths and never links through a shared node", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "a", createdAt: at(-3000), status: "processing", modelID: "shared", userAgent: "cursor/1" }),
    request({ id: "b", createdAt: at(-2000), status: "processing", modelID: "shared", userAgent: "codex/1" }),
  ], { now });
  const cursorKey = paths.find((path) => path.client === "cursor").key;
  const codexKey = paths.find((path) => path.client === "codex").key;
  assert.notEqual(cursorKey, codexKey);

  const cursorSet = focusPathSet(paths, { column: "client", id: "cursor" });
  assert.deepEqual([...cursorSet], [cursorKey]);
  assert.equal(cursorSet.has(codexKey), false);

  const modelSet = focusPathSet(paths, { column: "reqModel", name: "shared" });
  assert.equal(modelSet.size, 2);
  assert.equal(focusPathSet(paths, "key:k").size, 2);
  assert.equal(focusPathSet(paths, { column: "channel", id: "missing" }).size, 0);
  assert.equal(focusPathSet(paths, null).size, 0);
});

test("path model tolerates missing usage, executions, key, channel and client", () => {
  const { now, at } = pathClock();
  const raw = (id, extra) => ({
    id,
    createdAt: at(-1000),
    status: "completed",
    modelID: "",
    ...extra,
  });
  const paths = buildPaths([
    raw("d1", { userAgent: "" }),
    raw("d2", { apiKey: null, channel: null, userAgent: "   " }),
    raw("d3", { executions: [] }),
    raw("d4", {}),
    raw("d5", { usage: null }),
  ], { now });
  assert.equal(paths.length, 1);
  const path = paths[0];
  assert.equal(path.keyId, NO_KEY);
  assert.equal(path.channel, NO_CHANNEL);
  assert.equal(path.client, "unknown");
  assert.equal(path.exeModel, "");
  assert.equal(path.total, 5);
  assert.equal(path.costComplete, false);

  const flow = buildFlowNodes(paths);
  assert.equal(flow.columns.keys[0].name, "未知密钥");
  assert.equal(flow.columns.channels[0].name, "未分配");
  assert.equal(flow.columns.reqModels[0].name, "未知模型");
  assert.equal(flow.columns.clients[0].name, "未知客户端");
  assert.equal(flow.stats.totalRequests, 5);
});

test("costs sum only known values and completeness propagates to nodes, edges and stats", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "c1", createdAt: at(-3000), status: "processing", usage: { modelID: "m", totalCost: 1.5, totalTokens: 100, complete: true } }),
    request({ id: "c2", createdAt: at(-2000), status: "processing", usage: { modelID: "m", totalCost: null, totalTokens: 50, complete: true } }),
    request({ id: "c3", createdAt: at(-1000), status: "processing", usage: null }),
  ], { now });
  assert.equal(paths.length, 1);
  assert.equal(paths[0].cost, 1.5);
  assert.equal(paths[0].tokens, 150);
  assert.equal(paths[0].costComplete, false);
  const partial = buildFlowNodes(paths);
  assert.equal(partial.columns.keys[0].cost, 1.5);
  assert.equal(partial.columns.keys[0].costComplete, false);
  assert.equal(partial.edges.find((edge) => edge.pair === "key-hub").costComplete, false);
  assert.equal(partial.stats.costComplete, false);

  const complete = buildPaths([
    request({ id: "d1", createdAt: at(-2000), status: "processing", usage: { modelID: "m", totalCost: 2, totalTokens: 10, complete: true } }),
    request({ id: "d2", createdAt: at(-1000), status: "processing", usage: { modelID: "m", totalCost: 3, totalTokens: 5, complete: true } }),
  ], { now });
  const full = buildFlowNodes(complete);
  assert.equal(full.stats.totalCost, 5);
  assert.equal(full.stats.costComplete, true);
  const edge = full.edges.find((item) => item.pair === "key-hub");
  assert.equal(edge.cost, 5);
  assert.equal(edge.costComplete, true);

  const sampled = buildPaths([
    request({ id: "s", createdAt: at(-1000), status: "processing", usage: { modelID: "m", totalCost: 4, complete: false } }),
  ], { now });
  assert.equal(sampled[0].cost, 4);
  assert.equal(sampled[0].costComplete, false);
});

test("flow edges cover five segments and color by the busiest request model", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "g1", createdAt: at(-4000), status: "processing", modelID: "glm" }),
    request({ id: "g2", createdAt: at(-3000), status: "processing", modelID: "glm" }),
    request({ id: "g3", createdAt: at(-2000), status: "processing", modelID: "glm" }),
    request({ id: "d1", createdAt: at(-1000), status: "processing", modelID: "deepseek", userAgent: "codex/1" }),
  ], { now });
  const flow = buildFlowNodes(paths);
  assert.deepEqual(flow.edges.map((edge) => edge.pair), [
    "client-reqmodel",
    "client-reqmodel",
    "reqmodel-key",
    "reqmodel-key",
    "key-hub",
    "hub-channel",
    "channel-exemodel",
    "channel-exemodel",
  ]);
  const trunk = flow.edges.find((edge) => edge.pair === "key-hub");
  assert.equal(trunk.from, JSON.stringify(["key", "k"]));
  assert.equal(trunk.to, "hub");
  assert.equal(trunk.total, 4);
  assert.equal(trunk.live, 4);
  assert.equal(trunk.paths.length, 2);
  assert.equal(trunk.dominantModel, "glm");
  assert.equal(flow.stats.totalRequests, 4);
  assert.equal(flow.stats.totalLive, 4);
});

test("attempt order keeps sub-millisecond precision and numeric GUID ties", () => {
  const { now } = pathClock();
  // ".123900" and ".123100" both truncate to .123 in JS Date; lexical GUID
  // order would also put "/10" before "/9". The failed attempt must stay the
  // older one and the completed channel must win.
  const [precision] = buildPaths([request({
    id: "precision",
    createdAt: "2026-06-01T13:00:00.000100Z",
    status: "processing",
    modelID: "m",
    executions: [
      { id: "gid://axonhub/RequestExecution/10", createdAt: "2026-06-01T13:00:00.123900Z", status: "completed", modelID: "m-new", channel: { id: "c-new", name: "New" } },
      { id: "gid://axonhub/RequestExecution/9", createdAt: "2026-06-01T13:00:00.123100Z", status: "failed", modelID: "m-old", channel: { id: "c-old", name: "Old" } },
    ],
  })], { now });
  assert.equal(precision.channel, "c-new");
  assert.equal(precision.channelName, "New");
  assert.equal(precision.exeModel, "m-new");
  assert.equal(precision.failedAttemptCount, 1);

  const [tied] = buildPaths([request({
    id: "tied",
    createdAt: "2026-06-01T13:00:00.000000Z",
    status: "processing",
    modelID: "m",
    executions: [
      { id: "gid://axonhub/RequestExecution/9", createdAt: "2026-06-01T13:00:00.500000Z", status: "failed", modelID: "m-old", channel: { id: "c-old", name: "Old" } },
      { id: "gid://axonhub/RequestExecution/10", createdAt: "2026-06-01T13:00:00.500000Z", status: "completed", modelID: "m-new", channel: { id: "c-new", name: "New" } },
    ],
  })], { now });
  assert.equal(tied.channel, "c-new");
  assert.equal(tied.exeModel, "m-new");
});

test("cost completeness is separate from usage sample completeness", () => {
  const mixed = mapRequest({
    id: "mixed",
    usageLogs: {
      pageInfo: { hasNextPage: false },
      edges: [
        { node: { modelID: "m", totalCost: 2, totalTokens: 10 } },
        { node: { modelID: "m", totalCost: null, totalTokens: 5 } },
      ],
    },
  });
  assert.equal(mixed.usage.complete, true);
  assert.equal(mixed.usage.costComplete, false);
  assert.equal(mixed.usage.totalCost, 2);
  assert.equal(normalize(mixed).usage.costComplete, false);

  const priced = mapRequest({
    id: "priced",
    usageLogs: { edges: [{ node: { modelID: "m", totalCost: 2 } }] },
  });
  assert.equal(priced.usage.costComplete, true);

  const paginated = mapRequest({
    id: "paged",
    usageLogs: {
      pageInfo: { hasNextPage: true },
      edges: [{ node: { modelID: "m", totalCost: 2 } }],
    },
  });
  assert.equal(paginated.usage.complete, false);
  assert.equal(paginated.usage.costComplete, false);

  const { now } = pathClock();
  const paths = buildPaths([mixed, priced], { now });
  assert.equal(paths.length, 1);
  assert.equal(paths[0].cost, 4);
  assert.equal(paths[0].costComplete, false);
  const flow = buildFlowNodes(paths);
  assert.equal(flow.stats.costComplete, false);
  assert.equal(flow.columns.keys[0].costComplete, false);
  assert.equal(flow.edges.find((edge) => edge.pair === "key-hub").costComplete, false);
});

test("tuple path keys and typed node ids cannot collide", () => {
  const { now, at } = pathClock();
  // Joined with "|" these two routes both collapse to
  // "a|b|c|none|none|x"; tuples must keep them apart.
  const paths = buildPaths([
    request({ id: "p1", createdAt: at(-2000), status: "processing", userAgent: "a|b/1", modelID: "c", usage: { modelID: "x", totalCost: 0, complete: true } }),
    request({ id: "p2", createdAt: at(-1000), status: "processing", userAgent: "a/1", modelID: "b|c", usage: { modelID: "x", totalCost: 0, complete: true } }),
  ], { now });
  assert.equal(paths.length, 2);
  assert.notEqual(paths[0].key, paths[1].key);
  const flow = buildFlowNodes(paths);
  assert.equal(flow.columns.clients.length, 2);
  const edges = flow.edges.filter((edge) => edge.pair === "client-reqmodel");
  assert.equal(edges.length, 2);
  assert.equal(edges.reduce((sum, edge) => sum + edge.total, 0), 2);
});

test("synthetic other node cannot collide with a real model id", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "real", createdAt: at(-3000), updatedAt: at(-3000), status: "completed", modelID: "other:reqModels" }),
    request({ id: "newer", createdAt: at(-2000), updatedAt: at(-2000), status: "completed", modelID: "beta" }),
    request({ id: "older", createdAt: at(-5000), updatedAt: at(-5000), status: "completed", modelID: "alpha" }),
  ], { now });
  const flow = buildFlowNodes(paths, { caps: { reqModels: 2 } });
  const models = flow.columns.reqModels;
  const ids = models.map((node) => node.id);
  assert.equal(new Set(ids).size, ids.length);
  assert.ok(models.some((node) => node.rawId === "other:reqModels"));
  const other = models.find((node) => node.synthetic);
  assert.equal(other.id, JSON.stringify(["other", "reqModel"]));
  assert.equal(other.hiddenCount, 1);
  assert.equal(other.pathKeys.length, 1);
});

test("path model accepts mapRequest DTOs only and dedupes request ids", () => {
  const { now, at } = pathClock();
  assert.throws(
    () => buildPaths([{ id: "raw", createdAt: at(-1000), usageLogs: { edges: [] } }], { now }),
    /mapRequest/,
  );
  assert.throws(
    () => buildPaths([{ id: "raw2", createdAt: at(-1000), executions: { edges: [] } }], { now }),
    /mapRequest/,
  );

  const paths = buildPaths([
    request({ id: "dup", createdAt: at(-2000), status: "processing" }),
    request({ id: "dup", createdAt: at(-2000), status: "processing", usage: { modelID: "m", totalCost: 3, complete: true } }),
  ], { now });
  assert.equal(paths.length, 1);
  assert.equal(paths[0].total, 1);
  assert.equal(paths[0].cost, 3);
  assert.deepEqual(paths[0].requests, ["dup"]);
});

test("synthetic and unknown-model nodes are focusable", () => {
  const { now, at } = pathClock();
  const requests = [];
  for (let index = 0; index < 3; index += 1) {
    requests.push(request({
      id: `c${index}`,
      createdAt: at(-3000 + index),
      updatedAt: at(-2000 + index),
      status: "completed",
      userAgent: `u${index}/1`,
      channel: { id: `ch${index}`, name: `C${index}` },
    }));
  }
  const paths = buildPaths(requests, { now });
  const flow = buildFlowNodes(paths, { caps: { channels: 1 } });
  const other = flow.columns.channels.find((node) => node.synthetic);
  assert.equal(other.hiddenCount, 2);
  const focused = focusPathSet(paths, other);
  assert.equal(focused.size, 2);
  for (const key of focused) assert.ok(other.pathKeys.includes(key));

  const unknown = buildPaths([
    request({ id: "u", createdAt: at(-1000), status: "completed", modelID: "" }),
  ], { now });
  assert.equal(focusPathSet(unknown, { column: "reqModel", id: "" }).size, 1);
  const unknownNode = buildFlowNodes(unknown).columns.reqModels[0];
  assert.equal(unknownNode.rawId, "");
  assert.equal(focusPathSet(unknown, unknownNode).size, 1);
  assert.equal(focusPathSet(unknown, unknownNode.id).size, 1);
});

test("channel-less failed attempts dedupe onto the same fallback", () => {
  const { now, at } = pathClock();
  const [path] = buildPaths([request({
    id: "nochannel",
    createdAt: at(-2000),
    status: "failed",
    executions: [
      { id: "e2", createdAt: at(-1000), status: "failed", modelID: "m", channel: null },
      { id: "e1", createdAt: at(-1500), status: "failed", modelID: "m", channel: null },
    ],
  })], { now });
  assert.equal(path.failedAttemptCount, 2);
  assert.deepEqual(path.failedChannels, [{ channel: NO_CHANNEL, channelName: "" }]);
});

test("late names win even when their requests started before prior attempts", () => {
  const { now, at } = pathClock();
  const [path] = buildPaths([
    request({
      id: "old",
      createdAt: at(-60000),
      status: "processing",
      channel: { id: "c", name: "Old" },
      executions: [{ id: "e1", createdAt: at(-1000), status: "processing", modelID: "m", channel: { id: "c", name: "Old" } }],
    }),
    request({ id: "new", createdAt: at(-30000), status: "processing", channel: { id: "c", name: "New" } }),
  ], { now });
  assert.equal(path.channelName, "New");
});

test("edges carry stale volume so unknown states never animate", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "s", createdAt: at(-1000), status: "stale" }),
  ], { now });
  const flow = buildFlowNodes(paths);
  assert.equal(flow.columns.clients[0].stale, 1);
  assert.equal(flow.stats.totalLive, 1);
  for (const edge of flow.edges) assert.equal(edge.stale, 1, edge.pair);
});

test("keepIds accepts typed ids, column objects and full node objects", () => {
  const { now, at } = pathClock();
  const requests = [];
  for (let index = 0; index < 4; index += 1) {
    requests.push(request({
      id: `k${index}`,
      createdAt: at(-4000 + index),
      updatedAt: at(-3000 + index),
      status: "completed",
      userAgent: `u${index}/1`,
      channel: { id: `c${index}`, name: `C${index}` },
    }));
  }
  const paths = buildPaths(requests, { now });
  const full = buildFlowNodes(paths);
  const node = full.columns.channels.find((item) => item.rawId === "c0");
  const typedId = node.id;
  const variants = [
    [typedId],
    [{ column: "channel", id: "c0" }],
    [{ column: "channel", id: typedId }],
    [{ column: "channels", id: "c0" }],
    [node],
    ["channel:c0"],
    ["c0"],
  ];
  for (const keepIds of variants) {
    const capped = buildFlowNodes(paths, { caps: { channels: 2 }, keepIds });
    assert.ok(
      capped.columns.channels.some((item) => item.rawId === "c0"),
      `kept c0 for ${JSON.stringify(keepIds)}`,
    );
  }
  const trimmed = buildFlowNodes(paths, { caps: { channels: 2 } });
  assert.equal(trimmed.columns.channels.some((item) => item.rawId === "c0"), false);
});

// ---------------------------------------------------------------------------
// Six-column render model (flowview.js) and its wiring in app.js.
// ---------------------------------------------------------------------------

function hueOf(hex) {
  const value = String(hex).replace("#", "");
  const [r, g, b] = [0, 2, 4].map((at) => Number.parseInt(value.slice(at, at + 2), 16) / 255);
  const max = Math.max(r, g, b);
  const min = Math.min(r, g, b);
  const delta = max - min;
  if (!delta) return { h: 0, s: 0 };
  let h;
  if (max === r) h = ((g - b) / delta) % 6;
  else if (max === g) h = (b - r) / delta + 2;
  else h = (r - g) / delta + 4;
  h *= 60;
  if (h < 0) h += 360;
  const l = (max + min) / 2;
  return { h, s: delta / (1 - Math.abs(2 * l - 1)) };
}

test("model colors are stable per model, grouped by family and never red", () => {
  assert.equal(modelFamily("deepseek-v4-flash"), "deepseek");
  assert.equal(modelFamily("DS-Flash"), "deepseek");
  assert.equal(modelFamily("SWE-2.1"), "swe");
  assert.equal(modelFamily("kimi-k3.1"), "kimi");
  assert.equal(modelFamily("glm-5.3"), "glm");
  assert.equal(modelFamily("gpt-6.2-codex"), "gpt");
  assert.equal(modelFamily("claude-opus-4.7"), "claude");
  assert.equal(modelFamily("some-new-model"), "unknown");
  assert.equal(modelFamily(""), "unknown");

  assert.equal(modelHue("glm-5.3"), modelHue("glm-5.3"));
  assert.notEqual(modelHue("glm-5.3"), modelHue("glm-5.3-air"));
  // Family members stay inside the family band.
  const bands = { deepseek: 195, swe: 238, kimi: 32, glm: 330, gpt: 270, claude: 168 };
  const samples = {
    deepseek: ["deepseek-v4-flash", "deepseek-v4-pro", "DS-Flash"],
    swe: ["SWE-2.1", "swe-1.5", "devin-x"],
    kimi: ["kimi-k3.1", "kimi-k2-turbo"],
    glm: ["glm-5.3", "glm-4.6-air"],
    gpt: ["gpt-6.2", "gpt-6.2-codex", "o4-mini"],
    claude: ["claude-opus-4.7", "claude-sonnet-4.6"],
  };
  for (const [family, models] of Object.entries(samples)) {
    for (const model of models) {
      const { h } = hueOf(modelHue(model));
      const distance = Math.min(Math.abs(h - bands[family]), 360 - Math.abs(h - bands[family]));
      assert.ok(distance <= 12, `${model} hue ${h} outside ${family}`);
    }
  }
  // Unknown models are gray; nothing is red, which is reserved for failures.
  assert.ok(hueOf(modelHue("mystery")).s < 0.2);
  for (const model of ["a", "b", "glm-5.3", "kimi-k3.1", "SWE-2.1", "claude-opus-4.7", "gpt-6.2", "deepseek-v4-flash", "qwen3", "gemini-3"]) {
    assert.equal(isNearPureRed(modelHue(model)), false, model);
    const { h, s: sat } = hueOf(modelHue(model));
    assert.ok(sat < 0.2 || (h > 15 && h < 345), `${model} too close to red`);
  }
});

test("line widths follow the mode: fixed topology, sqrt-scaled count and cost", () => {
  assert.equal(strokeWidth("topo", 0, 0, { live: true }), TOPO_LIVE_WIDTH);
  assert.equal(strokeWidth("topo", 500, 10, { live: false }), TOPO_IDLE_WIDTH);
  assert.equal(strokeWidth("count", 0, 100), MIN_VOLUME_WIDTH);
  assert.equal(strokeWidth("count", 100, 100), MAX_VOLUME_WIDTH);
  const quarter = strokeWidth("count", 25, 100);
  assert.ok(Math.abs(quarter - (MIN_VOLUME_WIDTH + (MAX_VOLUME_WIDTH - MIN_VOLUME_WIDTH) * 0.5)) < 1e-9);
  assert.equal(strokeWidth("cost", 5, 0), MIN_VOLUME_WIDTH);
  assert.equal(strokeWidth("cost", Number.NaN, 4), MIN_VOLUME_WIDTH);

  const paths = [
    { key: "a", live: 2, stale: 0, doneRecent: 1, older: 7, total: 10, cost: 4 },
    { key: "b", live: 0, stale: 0, doneRecent: 0, older: 40, total: 40, cost: 1 },
  ];
  assert.equal(pathMeasure(paths[0], "count"), 10);
  assert.equal(pathMeasure(paths[0], "cost"), 4);
  assert.equal(pathMeasure(paths[0], "topo"), 2);
  const count = pathWidths(paths, "count");
  assert.equal(count.get("b"), MAX_VOLUME_WIDTH);
  assert.ok(count.get("a") < count.get("b"));
  const cost = pathWidths(paths, "cost");
  assert.equal(cost.get("a"), MAX_VOLUME_WIDTH);
  assert.ok(cost.get("b") < cost.get("a"));
  const topo = pathWidths(paths, "topo");
  assert.equal(topo.get("a"), TOPO_LIVE_WIDTH);
  assert.equal(topo.get("b"), TOPO_IDLE_WIDTH);
});

test("aging layers: live solid and flowing, recent dashed color, older gray, stale dotted and still", () => {
  const path = { key: "p", reqModel: "glm-5.3", live: 3, stale: 1, doneRecent: 2, older: 5, total: 10 };
  const layers = pathLayers(path, { mode: "topo" });
  assert.deepEqual(layers.map((layer) => layer.kind), ["older", "recent", "stale", "live"]);
  const byKind = Object.fromEntries(layers.map((layer) => [layer.kind, layer]));
  assert.equal(byKind.live.dash, "");
  assert.equal(byKind.live.flow, true);
  assert.equal(byKind.live.color, modelHue("glm-5.3"));
  assert.ok(byKind.recent.dash);
  assert.equal(byKind.recent.color, modelHue("glm-5.3"));
  assert.ok(byKind.recent.opacity < byKind.live.opacity);
  assert.equal(byKind.older.color, OLDER_HUE);
  assert.ok(byKind.older.width < byKind.live.width);
  assert.equal(byKind.stale.flow, false);

  // A stale-only path never animates, even though the path model counts it as live.
  const staleOnly = pathLayers({ key: "s", reqModel: "m", live: 1, stale: 1, doneRecent: 0, older: 0 }, { mode: "topo" });
  assert.deepEqual(staleOnly.map((layer) => layer.kind), ["stale"]);
  assert.equal(staleOnly.some((layer) => layer.flow), false);

  // Hidden history drops the finished layers; volume modes never fade by age.
  assert.deepEqual(pathLayers(path, { mode: "topo", liveOnly: true }).map((layer) => layer.kind), ["stale", "live"]);
  const volume = pathLayers(path, { mode: "count", width: 6 });
  assert.deepEqual(volume.map((layer) => layer.kind), ["band", "stale", "live"]);
  assert.equal(volume[0].width, 6);
  assert.equal(volume[0].dash, "");
  assert.equal(volume.some((layer) => layer.flow), false);
  const finished = pathLayers({ ...path, live: 0, stale: 0 }, { mode: "cost", width: 4 });
  assert.deepEqual(finished.map((layer) => layer.kind), ["band"]);
  assert.deepEqual(pathLayers(null), []);
});

test("port stacking spreads parallel lanes by width, keeps order and fits the card", () => {
  const offsets = portOffsets([
    { id: "a", width: 2, rank: 10 },
    { id: "b", width: 4, rank: 30 },
    { id: "c", width: 2, rank: 20 },
  ], { gap: 2 });
  // Ordered by the far end (a, c, b), centered on zero, no overlap.
  assert.ok(offsets.get("a") < offsets.get("c"));
  assert.ok(offsets.get("c") < offsets.get("b"));
  assert.ok(Math.abs(offsets.get("a") + 5) < 1e-9);
  assert.ok(Math.abs(offsets.get("c") - (-1)) < 1e-9);
  assert.ok(Math.abs(offsets.get("b") - 4) < 1e-9);
  assert.equal(portOffsets([{ id: "solo", width: 3, rank: 0 }]).get("solo"), 0);
  const squeezed = portOffsets(Array.from({ length: 20 }, (_, index) => ({ id: `x${index}`, width: 4, rank: index })), { gap: 2, span: 40 });
  const values = [...squeezed.values()];
  assert.ok(Math.max(...values) <= 20 && Math.min(...values) >= -20);
  for (let index = 1; index < values.length; index += 1) assert.ok(values[index] > values[index - 1]);
});

test("lane layout routes every path through its own ports without crossing at shared ends", () => {
  const rects = new Map([
    ["A", { left: 0, right: 100, cy: 50, height: 46 }],
    ["B", { left: 200, right: 300, cy: 20, height: 46 }],
    ["C", { left: 200, right: 300, cy: 80, height: 46 }],
    ["hub", { left: 400, right: 480, cy: 50, height: 60 }],
  ]);
  const routes = [
    { key: "p1", ids: ["A", "C", "hub"] },
    { key: "p2", ids: ["A", "B", "hub"] },
    { key: "p3", ids: ["A", "B", "hub"] },
    { key: "broken", ids: ["A", null, "hub"] },
  ];
  const widths = new Map([["p1", 2], ["p2", 2], ["p3", 4]]);
  const points = routePoints(routes, rects, widths);
  assert.equal(points.has("broken"), false);
  assert.equal(points.get("p1").length, 2);
  const [p1, p2, p3] = ["p1", "p2", "p3"].map((key) => points.get(key)[0][0][1]);
  // Leaving A: lanes going up (to B) sit above the lane going down (to C).
  assert.ok(p2 < p1 && p3 < p1);
  // p2 and p3 share both ends; their order is identical at A, B and the hub.
  assert.ok(p2 < p3);
  assert.ok(points.get("p2")[0][1][1] < points.get("p3")[0][1][1]);
  assert.ok(points.get("p2")[1][1][1] < points.get("p3")[1][1][1]);
  // Segments start at the right edge and end at the left edge of cards.
  assert.equal(points.get("p1")[0][0][0], 100);
  assert.equal(points.get("p1")[0][1][0], 200);
  const d = routePath(points.get("p1"));
  assert.match(d, /^M100 /);
  assert.equal((d.match(/C/g) || []).length, 2);
  assert.equal((d.match(/ L/g) || []).length, 1);

  const heights = nodeHeights(routes.slice(0, 3), widths, { base: 46, max: 150, caps: { hub: 40 } });
  assert.equal(heights.get("A"), 46);
  assert.equal(heights.get("hub"), 40);
  const many = Array.from({ length: 40 }, (_, index) => ({ key: `m${index}`, ids: ["A", "B"] }));
  const tall = nodeHeights(many, new Map(many.map((route) => [route.key, 3])), { max: 150 });
  assert.equal(tall.get("A"), 150);
});

test("path node ids follow trimmed columns, the compact layout and the hub", () => {
  const { now, at } = pathClock();
  const requests = [];
  for (let index = 0; index < 4; index += 1) {
    requests.push(request({ id: `n${index}`, createdAt: at(-5000 + index), updatedAt: at(-4000 + index), status: "completed", channel: { id: `ch${index}`, name: `C${index}` } }));
  }
  const paths = buildPaths(requests, { now });
  const flow = buildFlowNodes(paths, { caps: { channels: 2 } });
  const shown = shownIdsOf(flow.columns);
  const ids = paths.map((path) => pathNodeIds(path, shown, false));
  for (const list of ids) {
    assert.equal(list.length, 6);
    assert.equal(list[3], "hub");
    assert.equal(list[0], nodeIdOf("client", "cursor"));
  }
  const channelIds = ids.map((list) => list[4]);
  assert.ok(channelIds.includes(otherNodeId("channel")));
  assert.equal(channelIds.filter((id) => id === otherNodeId("channel")).length, 2);
  const compact = pathNodeIds(paths[0], shown, true);
  assert.equal(compact.length, 5);
  assert.equal(compact[1], nodeIdOf("key", "k"));

  // A column over its cap by exactly one shows every node instead of "1 other".
  assert.equal(columnCaps(paths, { channels: 3 }).channels, 4);
  assert.equal(columnCaps(paths, { channels: 2 }).channels, 2);
  assert.equal(buildFlowNodes(paths, { caps: columnCaps(paths, { channels: 3 }) }).columns.channels.some((node) => node.synthetic), false);
});

test("path inputs pick the authoritative copy by updatedAt before the path model dedupes", () => {
  const t = (seconds) => new Date(Date.UTC(2026, 5, 1, 12, 0, seconds)).toISOString();
  const live = { id: "r1", createdAt: t(0), updatedAt: t(5), status: "processing", usage: null, userAgent: "cursor/1" };
  const done = { id: "r1", createdAt: t(0), updatedAt: t(9), status: "completed", usage: null, userAgent: "cursor/1" };
  const oldPriced = { id: "r1", createdAt: t(0), updatedAt: t(5), status: "processing", usage: { totalCost: 1, costComplete: true }, userAgent: "cursor/1" };
  // The newer terminal snapshot wins even though an older copy carries usage;
  // the usage is carried over instead of letting the old status win.
  const [picked] = pathInputs({ latest: [done], cache: [oldPriced], sinceMs: 0 });
  assert.equal(picked.status, "completed");
  assert.equal(picked.usage.totalCost, 1);
  // On an updatedAt tie a terminal status beats a live one, whatever the source.
  const tie = pathInputs({ latest: [live], cache: [{ ...done, updatedAt: t(5) }], sinceMs: 0 });
  assert.equal(tie[0].status, "completed");
  // A stale copy beats the same-time list copy (it is derived from the newest).
  const stale = pathInputs({ latest: [live], stale: [{ ...live, status: "stale" }], sinceMs: 0 });
  assert.equal(stale[0].status, "stale");
  // A live row only the cache still holds is unconfirmed and is not drawn.
  assert.equal(pathInputs({ cache: [live], sinceMs: 0 }).length, 0);
  // Finished rows outside the creation window drop unless they are lingering.
  const old = { id: "old", createdAt: t(0), updatedAt: t(30), status: "completed", userAgent: "cursor/1" };
  assert.equal(pathInputs({ latest: [old], sinceMs: Date.parse(t(10)) }).length, 0);
  assert.equal(pathInputs({ latest: [old], sinceMs: Date.parse(t(10)), keep: new Set(["old"]) }).length, 1);
  // The client filter applies to the graph input as well.
  const codex = { id: "c", createdAt: t(20), updatedAt: t(20), status: "completed", userAgent: "codex/1" };
  assert.deepEqual(pathInputs({ latest: [old, codex], sinceMs: 0, clientFilter: "codex" }).map((item) => item.id), ["c"]);
  // Exactly one copy per id reaches buildPaths, so nothing is billed twice.
  const paths = buildPaths(pathInputs({ latest: [done], cache: [done, oldPriced], stale: [], sinceMs: 0 }), { now: new Date(t(20)) });
  assert.equal(paths[0].requests.length, 1);
});

test("live-only toggle, draw order, live dots and merge badges", () => {
  const paths = [
    { key: "older", live: 0, stale: 0, doneRecent: 0, older: 4, total: 4 },
    { key: "busy", live: 5, stale: 0, doneRecent: 0, older: 0, total: 5 },
    { key: "recent", live: 0, stale: 0, doneRecent: 2, older: 0, total: 2 },
    { key: "stale", live: 1, stale: 1, doneRecent: 0, older: 0, total: 1 },
    { key: "one", live: 1, stale: 0, doneRecent: 0, older: 0, total: 1 },
  ];
  assert.deepEqual(visiblePaths(paths, { liveOnly: true }).map((path) => path.key), ["busy", "stale", "one"]);
  assert.equal(visiblePaths(paths).length, 5);
  assert.deepEqual(drawOrder(paths).map((path) => path.key), ["older", "recent", "stale", "busy", "one"]);
  // Highlighted paths draw above everything else.
  assert.equal(drawOrder(paths, new Set(["older"])).at(-1).key, "older");
  assert.equal(mergeBadge(paths[1]), 5);
  assert.equal(mergeBadge(paths[4]), 0);
  assert.equal(mergeBadge(paths[3]), 0);
  const dots = flowDots(paths);
  assert.equal(dots.get("busy"), 2);
  assert.equal(dots.get("one"), 1);
  assert.equal(dots.has("stale"), false);
  const many = Array.from({ length: 50 }, (_, index) => ({ key: `p${index}`, live: 4, stale: 0 }));
  const capped = flowDots(many, { cap: 30 });
  // Dot phase depends on the path key only, so a repaint never restarts it.
  assert.deepEqual(dotTiming("busy", 0, 2), dotTiming("busy", 0, 2));
  const second = dotTiming("busy", 1, 2);
  const first = dotTiming("busy", 0, 2);
  assert.equal(first.duration, second.duration);
  // Two dots on one path run half a cycle apart.
  const gap = (((first.begin - second.begin) % first.duration) + first.duration) % first.duration;
  assert.ok(Math.abs(gap - first.duration / 2) < 1e-9);
  assert.ok(first.begin <= 0 && first.begin > -first.duration);
  assert.equal([...capped.values()].reduce((sum, value) => sum + value, 0), 30);
});

test("retry stubs, failure head and badge placement", () => {
  const path = {
    key: "p",
    channel: "final",
    failedChannels: [{ channel: "a", channelName: "A" }, { channel: "final", channelName: "F" }],
  };
  assert.deepEqual(retryChannels(path).map((item) => item.channel), ["a"]);
  assert.deepEqual(retryChannels({ channel: "x" }), []);
  const head = segmentHead([0, 0], [100, 40], 0.5);
  assert.match(head, /^M0 0 C/);
  const end = head.split(" ").slice(-2).map(Number);
  assert.equal(end[0], 50);
  assert.equal(end[1], 20);
  const segment = [[0, 0], [100, 0]];
  const spots = placeBadges([
    { key: "a", segments: [[[0, 0], [100, 0]], segment] },
    { key: "b", segments: [[[0, 100], [100, 100]], segment] },
  ]);
  const [a, b] = [spots.get("a"), spots.get("b")];
  assert.ok(Math.hypot(a[0] - b[0], a[1] - b[1]) >= 18);
});

test("focus filters the log to the requests on the focused complete paths", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "z1", createdAt: at(-9000), status: "processing", userAgent: "ZCode/1", modelID: "swe", apiKey: { id: "ka", name: "A" } }),
    request({ id: "z2", createdAt: at(-8000), updatedAt: at(-7000), status: "completed", userAgent: "ZCode/1", modelID: "glm", apiKey: { id: "ka", name: "A" } }),
    request({ id: "d1", createdAt: at(-6000), status: "processing", userAgent: "DSH/1", modelID: "swe", apiKey: { id: "kb", name: "B" } }),
  ], { now });
  const flow = buildFlowNodes(paths);
  const zcode = flow.columns.clients.find((node) => node.rawId === "zcode");
  const swe = flow.columns.reqModels.find((node) => node.rawId === "swe");
  assert.deepEqual([...focusRequestIds(paths, focusPathSet(paths, zcode))].sort(), ["z1", "z2"]);
  // SWE is shared by two clients; focusing it never implies ZCode used key B.
  const sweKeys = focusPathSet(paths, swe);
  assert.deepEqual([...focusRequestIds(paths, sweKeys)].sort(), ["d1", "z1"]);
  const zPaths = paths.filter((path) => focusPathSet(paths, zcode).has(path.key));
  assert.equal(zPaths.every((path) => path.keyId === "ka"), true);
});

test("weighted layout reduces a K2,2 plus chain to its known optimum and keeps ties stable", () => {
  const order = { clients: ["a", "b", "c"], reqModels: ["z", "x", "y"], keys: ["k3", "k2", "k1"] };
  const routes = [
    { ids: ["a", "x", "k1"], weight: 3 },
    { ids: ["a", "y", "k2"], weight: 1 },
    { ids: ["b", "x", "k1"], weight: 2 },
    { ids: ["b", "y", "k2"], weight: 3 },
    { ids: ["c", "z", "k3"], weight: 4 },
  ];
  const optimized = reorderColumns(order, routes);
  assert.ok(weightedCrossings(order, routes) > 2);
  // K2,2 forces one crossing; the two light links cost 1 * 2, the minimum.
  assert.equal(weightedCrossings(optimized, routes), 2);
  assert.deepEqual(reorderColumns(order, routes), optimized);
  assert.deepEqual(reorderColumns(optimized, routes), optimized);
  assert.deepEqual(order.reqModels, ["z", "x", "y"]);

  const equalLinks = routes.slice(0, 4).map(({ ids }) => ({ ids: ids.slice(0, 2), weight: 1 }));
  const tied = { clients: ["b", "a"], reqModels: ["y", "x"] };
  const result = reorderColumns(tied, equalLinks);
  assert.equal(weightedCrossings(result, equalLinks), 1);
  assert.deepEqual(result.clients, tied.clients);
  assert.deepEqual(result.reqModels, tied.reqModels);
});

test("layout pins synthetic tails and measures compact adjacency with weighted strokes", () => {
  const other = otherNodeId("client");
  const order = { clients: [other, "a", "b"], keys: ["top", "bottom"], reqModels: ["hidden"] };
  const routes = [{ ids: ["a", "bottom"], weight: 5 }, { ids: ["b", "top"], weight: 1 }];
  const result = reorderColumns(order, routes, { compact: true });
  assert.equal(weightedCrossings(order, routes, true), 5);
  assert.equal(weightedCrossings(result, routes, true), 0);
  assert.equal(result.clients.at(-1), other);
  assert.deepEqual(result.reqModels, ["hidden"]);

  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "hot", userAgent: "cursor/1", modelID: "a", createdAt: at(-200), status: "processing" }),
    request({ id: "cold", userAgent: "codex/1", modelID: "b", createdAt: at(-100), status: "completed" }),
  ], { now });
  const columns = buildFlowNodes(paths).columns;
  const options = { mode: "topo", compact: true };
  const [active, idle] = layoutRoutes(paths, paths, [], columns, options);
  const [, focused] = layoutRoutes(paths, paths, [], columns, { ...options, focusKeys: new Set([paths[1].key]) });
  assert.equal(active.ids.length, 5);
  assert.ok(active.weight > idle.weight);
  assert.ok(focused.weight > idle.weight);
});

test("new nodes enter near weighted neighbors without moving existing nodes relative to each other", () => {
  const path = (client, reqModel, live = 0) => ({ client, reqModel, key: `${client}-${reqModel}`, live, doneRecent: 1 });
  const existing = [path("a", "top"), path("b", "middle"), path("c", "bottom")];
  const previous = Object.fromEntries(Object.entries(aliveIds(existing)).map(([key, ids]) => [key, [...ids]]));
  const all = [...existing, path("new-top", "top", 1), path("new-top", "bottom"), path("new-bottom", "bottom")];
  const options = { mode: "topo", compact: false, focusKeys: new Set(["new-top-top"]) };
  const result = insertColumnNodes(previous, aliveIds(all), all, options);
  assert.deepEqual(result.clients, ["new-top", "a", "b", "c", "new-bottom"].map((id) => nodeIdOf("client", id)));
  for (const [key, old] of Object.entries(previous)) {
    assert.deepEqual(result[key].filter((id) => old.includes(id)), old);
  }
  assert.deepEqual(insertColumnNodes(result, aliveIds(all), all, options), result);
  const dropped = all.filter((item) => item.client !== "b");
  assert.deepEqual(insertColumnNodes(result, aliveIds(dropped), dropped, options).clients,
    result.clients.filter((id) => id !== nodeIdOf("client", "b")));
});

test("value copy never counts unpriced requests and marks partial sums", () => {
  assert.equal(formatValue(12.345, true), "$12.35");
  assert.equal(formatValue(12.345, false), "≥$12.35");
  assert.equal(formatValue(0, true), "$0");
  assert.equal(formatValue(0.004, true), "$0.004");
  assert.equal(formatValue(0.0043, false), "≥$0.004");
  assert.equal(formatValue(0.00004, false, { pricedPrefix: "已定价" }), "已定价 <$0.0001");
  assert.equal(formatValue(0.00004, true), "<$0.0001");
  assert.equal(/≥</.test(formatValue(0.003, false)), false);
  assert.equal(formatValue(Number.NaN, false), "≥$0");
  assert.equal(formatValue(12345, true), "$12,345");
  const totals = hubTotals([
    { live: 2, stale: 1, requests: ["a", "b", "c"], failed: 1, cost: 1.5, costComplete: true },
    { live: 0, stale: 0, requests: ["d"], failed: 0, cost: 0, costComplete: false },
  ]);
  assert.deepEqual(totals, { live: 1, stale: 1, requests: 4, failed: 1, cost: 1.5, costComplete: false, traceCount: 0 });
  assert.equal(hubTotals([]).costComplete, false);
  assert.equal(hubTotals([]).traceCount, 0);
  // Gateway sessions are distinct traceIDs across every path in the window;
  // the same trace landing on two paths is still one conversation.
  assert.equal(hubTotals([
    { live: 0, requests: ["a"], traces: ["t1", "t2"], costComplete: true },
    { live: 0, requests: ["b"], traces: ["t2", "t3"], costComplete: true },
  ]).traceCount, 3);
  assert.equal(responsiveLayout(1480), "full");
  assert.equal(responsiveLayout(999), "compact");
  assert.equal(responsiveLayout(0), "full");
});

test("graph prefs clamp to their options", () => {
  assert.deepEqual(GRAPH_MODES, ["topo", "count", "cost"]);
  assert.deepEqual(RECENT_MINUTES, [2, 5, 10, 30, 60]);
  assert.equal(clampGraphMode("cost"), "cost");
  assert.equal(clampGraphMode("sankey"), "topo");
  assert.equal(clampRecentMinutes("60"), 60);
  assert.equal(clampRecentMinutes(15), 30);
});

test("the page builds six columns from path inputs and focus drives the log", async () => {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const node = (id, partial) => ({
    id, createdAt: iso(-60000), updatedAt: iso(-30000), status: "completed", modelID: "glm-5.3", stream: true,
    source: "api", userAgent: "ZCode/1", apiKey: { id: "ka", name: "jw", status: "enabled", type: "user" },
    channelID: "c1", channel: { id: "c1", name: "Remark-A" }, ...partial,
  });
  const history = [
    node("h1"),
    node("h2", { modelID: "SWE-2.1", channel: { id: "c2", name: "Remark-B" }, channelID: "c2" }),
    node("h3", { userAgent: "DSH/1", apiKey: { id: "kb", name: "friend", status: "enabled", type: "user" } }),
  ];
  const inflight = [node("l1", { status: "processing", updatedAt: iso(-1000) }), node("l2", { status: "processing", updatedAt: iso(-1000) })];
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(history);
    if (query.includes("LiveInFlight")) return connectionResponse(inflight);
    if (query.includes("LiveExecutions") || query.includes("LiveRequestState")) {
      const ids = [...query.matchAll(/"([^"]+)"/g)].map((match) => match[1]);
      return connectionResponse([...inflight, ...history].filter((item) => ids.includes(item.id))
        .map((item) => ({ ...item, executions: { totalCount: 0, edges: [] } })));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    const { flow } = harness.state();
    assert.ok(flow);
    const columns = flow.flow.columns;
    assert.deepEqual(columns.clients.map((item) => item.rawId).sort(), ["dsh", "zcode"]);
    assert.deepEqual(columns.reqModels.map((item) => item.rawId).sort(), ["SWE-2.1", "glm-5.3"]);
    assert.deepEqual(columns.channels.map((item) => item.name).sort(), ["Remark-A", "Remark-B"]);
    assert.equal(flow.hub.live, 2);
    assert.equal(flow.hub.requests, 5);
    for (const key of ["clients", "reqmodels", "keys", "hub", "channels", "exemodels"]) {
      const [label, cards] = harness.elements.get(`#col-${key}`).children;
      assert.equal(label.className, "col-label");
      assert.equal(cards.className, "col-cards");
      assert.ok(cards.children.every((card) => card.dataset.node));
    }
    const merged = flow.paths.find((path) => path.live === 2);
    assert.ok(merged);
    assert.equal(mergeBadge(merged), 2);

    // Node focus: the log lists exactly the requests on the focused paths.
    const dsh = columns.clients.find((item) => item.rawId === "dsh");
    harness.focusNode(dsh.id);
    const focused = harness.state();
    assert.equal(focused.flowFocus.type, "node");
    assert.deepEqual([...focused.flow.focusSet].length, 1);
    const rows = harness.elements.get("#log-wrap").children[0].children[1].children;
    assert.deepEqual(rows.map((row) => row.dataset.id), ["h3"]);
    assert.equal(harness.elements.get("#focus-bar").hidden, false);
    // Clicking the same node again clears the focus; a path focus filters too.
    harness.focusNode(dsh.id);
    assert.equal(harness.state().flowFocus, null);
    harness.focusPath(merged.key);
    const pathRows = harness.elements.get("#log-wrap").children[0].children[1].children.map((row) => row.dataset.id).sort();
    assert.deepEqual(pathRows, ["h1", "l1", "l2"]);
    assert.equal(harness.clearFocus(), true);
    assert.equal(harness.state().flowFocus, null);

    // "Live only" keeps just the paths with work in flight; mode switches keep
    // the data.
    harness.set({ liveOnly: true });
    harness.renderNow();
    assert.deepEqual(harness.state().flow.paths.map((path) => path.key), [merged.key]);
    harness.set({ liveOnly: false, graphMode: "cost" });
    harness.renderNow();
    assert.equal(harness.state().flow.paths.length, 3);

    // A focused node whose paths leave the window clears itself.
    harness.focusNode(dsh.id);
    history.splice(2, 1);
    harness.set({ reconcile: true });
    await harness.cycle();
    assert.equal(harness.state().flowFocus, null);
  } finally { harness.cleanup(); }
});

test("the first completed load improves an initially crossed model-to-key layout", async () => {
  const now = Date.now();
  const rows = [["A", "X"], ["A", "Y"], ["B", "X"]].map(([modelID, key], index) => {
    const stamp = new Date(now - 1000 + index).toISOString();
    return { id: `first-${index}`, status: "completed", createdAt: stamp, updatedAt: stamp,
      modelID, apiKey: { id: key, name: key }, userAgent: "cursor/1" };
  });
  const harness = await dataHarness(async (query) => connectionResponse(query.includes("LiveHistory") ? rows : []));
  try {
    await harness.cycle();
    const model = harness.state().flow;
    const original = buildFlowNodes(model.paths).order;
    const routes = layoutRoutes(model.paths, model.drawnPaths, model.overflowPaths, model.flow.columns, { mode: "topo" });
    assert.ok(weightedCrossings(original, routes) > 0);
    assert.equal(weightedCrossings(model.flow.order, routes), 0);
  } finally { harness.cleanup(); }
});

test("the graph optimizes once per structural load, not on polls, and can be organized on demand", async () => {
  const now = Date.now();
  const row = (id, modelID, key, ms) => ({
    id, modelID, apiKey: { id: key, name: key }, userAgent: "cursor/1",
    createdAt: new Date(now + ms).toISOString(), updatedAt: new Date(now + ms).toISOString(), status: "processing",
  });
  const rows = [row("a1", "A", "X", -5), row("a2", "A", "Y", -4), row("b1", "B", "X", -3), row("b2", "B", "Y", -2)];
  let active = rows.slice();
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(active.filter((item) => item.status === "processing"));
    if (query.includes("LiveHistory") || query.includes("LiveRequestState") || query.includes("LiveExecutions")) return connectionResponse(active);
    return connectionResponse([]);
  });
  try {
    harness.wireFlowControls();
    await harness.cycle();
    const first = harness.state().flowOrder;
    // A-Y and B-X become costly. No card may move during ordinary polls.
    active = [rows[0], { ...rows[1], updatedAt: new Date(now + 1).toISOString() }, rows[2], { ...rows[3], status: "completed", updatedAt: new Date(now + 1).toISOString() },
      ...Array.from({ length: 8 }, (_, index) => row(`extra${index}`, index % 2 ? "A" : "B", index % 2 ? "Y" : "X", index + 2))];
    for (let index = 0; index < 3; index += 1) {
      await harness.cycle();
      assert.deepEqual(harness.state().flowOrder, first);
    }
    const cost = () => {
      const model = harness.state().flow;
      return weightedCrossings(model.flow.order, layoutRoutes(model.paths, model.drawnPaths, model.overflowPaths,
        model.flow.columns, { mode: "topo", compact: false }));
    };
    const oldCost = cost();
    harness.elements.get("#organize-layout").fire("click");
    const newCost = cost();
    assert.ok(newCost < oldCost);
    for (const params of [{ mode: "30m" }, { clientFilter: "cursor" }]) {
      harness.set({ ...params, flowOrder: first });
      harness.renderNow();
      assert.equal(cost(), oldCost);
      await harness.cycle();
      assert.equal(cost(), newCost);
    }
    harness.set({ flowOrder: first });
    const toggle = harness.elements.get("#live-only");
    toggle.checked = true;
    toggle.fire("change");
    assert.notDeepEqual(harness.state().flowOrder, first);
  } finally { harness.cleanup(); }
});

test("channel cards and log rows never print a raw channel gid", async () => {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const rows = [{
    id: "r1", createdAt: iso(-60000), updatedAt: iso(-30000), status: "completed", modelID: "glm-5.3",
    userAgent: "ZCode/1", apiKey: { id: "ka", name: "jw", status: "enabled", type: "user" }, channelID: "gid://axonhub/Channel/97",
  }];
  const harness = await dataHarness(async (query) => {
    if (query.includes("channel { id name }")) return { data: null, errors: [{ message: "Forbidden", extensions: { code: "FORBIDDEN" } }] };
    if (query.includes("LiveHistory")) return connectionResponse(rows);
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    const channel = harness.state().flow.flow.columns.channels[0];
    assert.equal(channel.rawId, "gid://axonhub/Channel/97");
    const texts = [];
    const walk = (el) => {
      if (!el) return;
      if (typeof el.textContent === "string" && el.textContent) texts.push(el.textContent);
      for (const child of el.children || []) walk(child);
    };
    walk(harness.elements.get("#log-wrap"));
    assert.equal(texts.some((value) => value.includes("gid://")), false);
    assert.ok(texts.some((value) => /ch97/.test(value)));
    texts.length = 0;
    walk(harness.elements.get("#col-channels"));
    assert.ok(texts.length > 0);
    assert.equal(texts.some((value) => value.includes("gid://")), false);
    assert.ok(texts.some((value) => /ch97/.test(value)));
  } finally { harness.cleanup(); }
});

// ---------------------------------------------------------------------------
// Seam regressions (review round 1).
// ---------------------------------------------------------------------------

test("a live request confirmed by the in-flight list stays drawn when history holds a newer snapshot", async () => {
  const t = (seconds) => new Date(Date.UTC(2026, 5, 1, 12, 0, seconds)).toISOString();
  const older = { id: "r1", createdAt: t(0), updatedAt: t(5), status: "processing", userAgent: "cursor/1" };
  const newer = { ...older, updatedAt: t(9) };
  // Pure: the cache copy wins on updatedAt but the id is confirmed by latest.
  const inputs = pathInputs({ latest: [older], cache: [newer], sinceMs: 0 });
  assert.equal(inputs.length, 1);
  assert.equal(inputs[0].updatedAt, t(9));
  // Only an unconfirmed live row is dropped.
  assert.equal(pathInputs({ cache: [newer], sinceMs: 0 }).length, 0);

  // Real polling: history returns the newer processing copy, in-flight a
  // slightly older one in the same cycle.
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const base = { id: "live", createdAt: iso(-60000), status: "processing", modelID: "glm-5.3", userAgent: "ZCode/1" };
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse([{ ...base, updatedAt: iso(-1000) }]);
    if (query.includes("LiveInFlight")) return connectionResponse([{ ...base, updatedAt: iso(-5000) }]);
    // Echo looked-up ids: a complete lookup that omits an id means deleted.
    if (query.includes("LiveExecutions")) return connectionResponse([{ ...base, updatedAt: iso(-1000), executions: { totalCount: 0, edges: [] } }]);
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    const { flow } = harness.state();
    assert.equal(flow.paths.length, 1);
    assert.equal(flow.paths[0].live, 1);
    assert.equal(flow.hub.live, 1);
  } finally { harness.cleanup(); }
});

test("a cache-only request selected from a focused log gets its attempts in the graph and the detail", async () => {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const rows = Array.from({ length: 30 }, (_, index) => ({
    id: `gid://axonhub/Request/${200 - index}`, createdAt: iso(-index * 10000 - 1000), updatedAt: iso(-index * 10000),
    status: "completed", modelID: "glm-5.3", userAgent: "ZCode/1",
    apiKey: { id: "ka", name: "jw", status: "enabled", type: "user" }, channelID: "c1", channel: { id: "c1", name: "Parent" },
  }));
  const old = rows[29];
  const lookups = [];
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(rows);
    if (query.includes("LiveExecutions")) {
      const ids = [...query.matchAll(/"(gid:[^"]+)"/g)].map((match) => match[1]);
      lookups.push(ids);
      return connectionResponse(rows.filter((row) => ids.includes(row.id)).map((row) => ({
        ...row,
        executions: { totalCount: 2, edges: [
          { node: { id: "e2", createdAt: iso(-20), status: "completed", modelID: "glm-5.3", channelID: "c3", channel: { id: "c3", name: "Final-C" } } },
          { node: { id: "e1", createdAt: iso(-40), status: "failed", modelID: "glm-5.3", channelID: "c2", channel: { id: "c2", name: "Failed-B" } } },
        ] },
      })));
    }
    return connectionResponse([]);
  });
  try {
    harness.set({ limit: 25 });
    await harness.cycle();
    assert.equal(harness.state().requests.some((item) => item.id === old.id), false);
    harness.set({ selectedId: old.id });
    await harness.cycle();
    assert.ok(lookups.some((ids) => ids.includes(old.id)));
    const cached = harness.state().cache.find((item) => item.id === old.id);
    assert.equal(cached.executions.length, 2);
    const state = harness.state();
    const path = state.flow.paths.find((item) => item.requests.includes(old.id));
    assert.equal(path.channel, "c3");
    assert.equal(path.channelName, "Final-C");
    assert.deepEqual(path.failedChannels.map((item) => item.channel), ["c2"]);
    assert.equal(state.flow.selectedKey, path.key);
    assert.match(harness.elements.get("#summary").textContent, /Final-C/);
    assert.match(harness.elements.get("#summary").textContent, /attempt 2/);
    // A finished selection that already carries attempts is not re-queried.
    const before = lookups.length;
    await harness.cycle();
    assert.equal(lookups.slice(before).some((ids) => ids.includes(old.id)), false);
  } finally { harness.cleanup(); }

  // Cached attempts are only attached while the parent snapshot matches.
  const cache = [{ id: "x", status: "completed" }];
  const stale = attachCachedExecutions(cache, ["x"], { requests: { edges: [{ node: { id: "x", status: "processing", executions: { edges: [] } } }] } });
  assert.equal(stale[0].executions, undefined);
  const fresh = attachCachedExecutions(cache, ["x"], { requests: { edges: [{ node: { id: "x", status: "completed", executions: { totalCount: 0, edges: [] } } }] } });
  assert.deepEqual(fresh[0].executions, []);
});

test("twelve live paths with a failed backfill keep every path and the focused twelfth", async () => {
  const live = Array.from({ length: 12 }, (_, index) => ({
    id: `r${index}`, createdAt: new Date(Date.now() - 3 * 60 * 60 * 1000 - index * 1000).toISOString(),
    status: "processing", modelID: `model-${index}`, userAgent: "ZCode/1",
  }));
  let phase = "live";
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(phase === "live" ? live : []);
    if (query.includes("LiveRequestState") && phase === "failed") return { errors: [{ message: "upstream down" }] };
    if (query.includes("LiveExecutions") && phase === "live") {
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      return connectionResponse(live.filter((item) => ids.includes(item.id)).map((item) => ({ ...item, executions: { totalCount: 0, edges: [] } })));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    assert.equal(harness.state().flow.paths.length, 12);
    // The twelfth (oldest) is outside the ten buildStage lanes.
    assert.equal(harness.state().view.tracks.some((track) => track.id === "r11"), false);
    const target = harness.state().flow.paths.find((path) => path.requests.includes("r11"));
    harness.focusPath(target.key);
    assert.ok(harness.protectedIds().includes("r11"));
    phase = "failed";
    await harness.cycle();
    const state = harness.state();
    assert.equal(state.flow.paths.length, 12);
    assert.ok(state.flow.requests.every((item) => item.status === "stale"));
    assert.deepEqual(state.flowFocus, { type: "path", key: target.key });
    assert.deepEqual(harness.highlight(), [target.key]);
  } finally { harness.cleanup(); }
});

test("node focus, log selection, switching nodes and Esc keep graph, bar and log consistent", async () => {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const node = (id, partial) => ({
    id, createdAt: iso(-60000), updatedAt: iso(-30000), status: "completed", modelID: "glm-5.3",
    userAgent: "ZCode/1", apiKey: { id: "ka", name: "jw", status: "enabled", type: "user" },
    channelID: "c1", channel: { id: "c1", name: "Remark-A" }, ...partial,
  });
  const history = [
    node("z1"),
    node("z2", { modelID: "SWE-2.1" }),
    node("d1", { userAgent: "DSH/1" }),
  ];
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(history);
    return connectionResponse([]);
  });
  const logIds = () => harness.elements.get("#log-wrap").children[0].children[1].children.map((row) => row.dataset.id).sort();
  try {
    await harness.cycle();
    const columns = harness.state().flow.flow.columns;
    const zcode = columns.clients.find((item) => item.rawId === "zcode");
    const dsh = columns.clients.find((item) => item.rawId === "dsh");
    harness.focusNode(zcode.id);
    const zPaths = [...harness.state().flow.focusSet].sort();
    assert.equal(zPaths.length, 2);
    assert.deepEqual(logIds(), ["z1", "z2"]);

    // Picking a row narrows the graph to that request's path; the log keeps
    // the node filter and the bar says both.
    harness.set({ selectedId: "z2" });
    const selectedPath = harness.state().flow.paths.find((path) => path.requests.includes("z2")).key;
    assert.deepEqual(harness.highlight(), [selectedPath]);
    assert.deepEqual(logIds(), ["z1", "z2"]);
    assert.equal(harness.elements.get("#focus-bar").hidden, false);
    assert.match(harness.elements.get("#focus-tag").textContent, /Client/);
    assert.match(harness.elements.get("#focus-tag").textContent, /Selected/);
    assert.equal(harness.elements.get("#clear-selection").textContent, "Clear selection");

    // Esc peels one layer: the selection first, then the node focus.
    harness.document.fire("keydown", { key: "Escape" });
    assert.equal(harness.state().flowFocus.id, zcode.id);
    assert.deepEqual(harness.highlight().sort(), zPaths);
    harness.set({ selectedId: "z1" });

    // An explicit click on another node drops the old selection.
    harness.focusNode(dsh.id);
    const state = harness.state();
    assert.equal(state.flowFocus.id, dsh.id);
    assert.equal(harness.elements.get("#focus-tag").textContent.includes("Selected"), false);
    assert.deepEqual(logIds(), ["d1"]);
    assert.equal(harness.highlight().length, 1);
    harness.document.fire("keydown", { key: "Escape" });
    assert.equal(harness.state().flowFocus, null);
    assert.equal(harness.highlight(), null);
    assert.equal(harness.elements.get("#focus-bar").hidden, true);
    assert.deepEqual(logIds(), ["d1", "z1", "z2"]);
  } finally { harness.cleanup(); }
});

test("keyboard and hover previews never leave cards dimmed after Tab out, Esc or a repaint", async () => {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const history = [
    { id: "a", createdAt: iso(-9000), updatedAt: iso(-8000), status: "completed", modelID: "glm-5.3", userAgent: "ZCode/1" },
    { id: "b", createdAt: iso(-7000), updatedAt: iso(-6000), status: "completed", modelID: "SWE-2.1", userAgent: "DSH/1" },
  ];
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(history);
    return connectionResponse([]);
  });
  const dimmed = () => [...harness.cards().values()].filter((card) => card.classList.contains("dimmed")).length;
  const stage = harness.elements.get("#stage");
  const firstCard = () => [...harness.cards().entries()].find(([id]) => id.includes("zcode"))[1];
  try {
    await harness.cycle();
    assert.equal(dimmed(), 0);
    // Tab onto a card previews its paths; Tab out of the graph restores.
    firstCard().focus();
    assert.ok(harness.preview());
    assert.ok(dimmed() > 0);
    stage.fire("focusout", { relatedTarget: null });
    assert.equal(harness.preview(), null);
    assert.equal(dimmed(), 0);
    // Esc clears a hover preview even with nothing focused or selected.
    stage.fire("mouseover", { target: firstCard() });
    assert.ok(dimmed() > 0);
    harness.document.fire("keydown", { key: "Escape" });
    assert.equal(harness.preview(), null);
    assert.equal(dimmed(), 0);
    // A repaint restores keyboard position without reopening the preview.
    firstCard().focus();
    assert.ok(dimmed() > 0);
    harness.renderNow();
    assert.equal(harness.preview(), null);
    assert.equal(dimmed(), 0);
    assert.equal(harness.document.activeElement, firstCard());
  } finally { harness.cleanup(); }
});

test("sub-millisecond timestamps, out-of-order usage and the final channel agree everywhere", () => {
  const ms = "2026-06-01T12:00:00";
  // updatedAt .123900 beats .123100 although JS Date sees one millisecond,
  // and although the older copy comes from the fresher source.
  const winner = authoritativeCopy([
    { item: { id: "r", updatedAt: `${ms}.123900Z`, status: "completed" }, source: "cache" },
    { item: { id: "r", updatedAt: `${ms}.123100Z`, status: "processing" }, source: "latest" },
  ]);
  assert.equal(winner.item.status, "completed");
  // Usage survives whatever order the copies arrive in.
  const priced = { id: "r", createdAt: `${ms}.000Z`, updatedAt: `${ms}.100000Z`, status: "processing", usage: { totalCost: 2, costComplete: true, modelID: "glm-x" } };
  const newest = { id: "r", createdAt: `${ms}.000Z`, updatedAt: `${ms}.900000Z`, status: "completed", usage: null };
  for (const order of [[newest, priced], [priced, newest]]) {
    const [item] = pathInputs({ cache: [order[0]], latest: [order[1]], sinceMs: 0 });
    assert.equal(item.status, "completed");
    assert.equal(item.usage.totalCost, 2);
  }
  // Attempts on the newer snapshot are never borrowed from an older one.
  const withAttempts = { ...priced, executions: [{ id: "e", channel: { id: "old" } }] };
  const [noBorrow] = pathInputs({ cache: [withAttempts], latest: [newest], sinceMs: 0 });
  assert.equal(noBorrow.executions, undefined);

  // Same millisecond: microseconds decide, then the numeric id tail.
  assert.ok(compareAttemptOrder(`${ms}.123900Z`, "gid://x/1", `${ms}.123100Z`, "gid://x/2") > 0);
  assert.ok(compareAttemptOrder(`${ms}.123Z`, "gid://x/10", `${ms}.123Z`, "gid://x/9") > 0);
  const request = {
    id: "req", createdAt: `${ms}.000Z`, updatedAt: `${ms}.500Z`, status: "completed", modelID: "m", userAgent: "ZCode/1",
    channel: { id: "parent", name: "Parent" },
    executions: [
      { id: "gid://axonhub/RequestExecution/2", createdAt: `${ms}.123100Z`, status: "failed", modelID: "m", channel: { id: "a", name: "Old-A" } },
      { id: "gid://axonhub/RequestExecution/1", createdAt: `${ms}.123900Z`, status: "completed", modelID: "m", channel: { id: "b", name: "New-B" } },
      { id: "gid://axonhub/RequestExecution/9", createdAt: `${ms}.050000Z`, status: "failed", modelID: "m", channel: { id: "a", name: "Old-A" } },
    ],
  };
  const [path] = buildPaths([request], { now: new Date(`${ms}.900Z`) });
  assert.equal(path.channelName, "New-B");
  assert.equal(finalChannelOf(request).name, "New-B");
  assert.equal(logRows([request])[0].channelName, "New-B");
  assert.equal(requestFocus(request, new Date(`${ms}.900Z`)).channelName, "New-B");
  const view = stage([request], { now: new Date(`${ms}.900Z`), window: "today" });
  assert.equal(view.log[0].channelName, "New-B");
  // A last attempt without a channel falls back to the parent in both views.
  const parentOnly = { ...request, executions: [{ id: "e", createdAt: `${ms}.9Z`, status: "completed", channel: null }] };
  assert.equal(finalChannelOf(parentOnly).name, "Parent");
  assert.equal(buildPaths([parentOnly], { now: new Date(`${ms}.900Z`) })[0].channelName, "Parent");
});

test("a failed channel that never served a request is a stub, not the other node", () => {
  const { now, at } = pathClock();
  const requests = [];
  for (let index = 0; index < 4; index += 1) {
    requests.push(request({ id: `q${index}`, createdAt: at(-5000 + index), updatedAt: at(-4000 + index), status: "completed", channel: { id: `ch${index}`, name: `C${index}` } }));
  }
  requests.push(request({
    id: "retried", createdAt: at(-3000), updatedAt: at(-2000), status: "completed", channel: { id: "ch0", name: "C0" },
    executions: [
      { id: "e1", createdAt: at(-2900), status: "failed", modelID: "m", channel: { id: "ghost", name: "Ghost" } },
      { id: "e2", createdAt: at(-2800), status: "failed", modelID: "m", channel: { id: "ch3", name: "C3" } },
      { id: "e3", createdAt: at(-2700), status: "completed", modelID: "m", channel: { id: "ch0", name: "C0" } },
    ],
  }));
  const paths = buildPaths(requests, { now });
  const flow = buildFlowNodes(paths, { caps: { channels: 2 } });
  const shown = shownIdsOf(flow.columns);
  const alive = aliveIds(paths);
  assert.ok(flow.columns.channels.some((node) => node.synthetic));
  const retried = paths.find((path) => path.requests.includes("retried"));
  assert.deepEqual(retryChannels(retried).map((item) => item.channel).sort(), ["ch3", "ghost"]);
  // ghost was never a final channel: no target, so the renderer draws a stub.
  assert.equal(displayNodeId("channels", "ghost", shown, alive), null);
  // ch3 was a final channel and was trimmed: it really lives in "other".
  const ch3 = displayNodeId("channels", "ch3", shown, alive);
  assert.ok(ch3 === otherNodeId("channel") || ch3 === nodeIdOf("channel", "ch3"));
  assert.equal(displayNodeId("channels", "ch3", shown, alive), displayNodeId("channels", "ch3", shown));
  // Without the alive set the old behavior (map to other) is still available.
  assert.equal(displayNodeId("channels", "ghost", shown), otherNodeId("channel"));

  const css = readFileSync(new URL("./ui/live/style.css", import.meta.url), "utf8");
  assert.match(css, /\.wires \.retry-hit \{[^}]*pointer-events:\s*stroke/);
});

test("volume modes keep their meaning when live only is on, and stale-only paths stay gray", () => {
  const live = { key: "a", reqModel: "glm-5.3", live: 2, stale: 0, doneRecent: 1, older: 7, total: 10, cost: 4 };
  assert.equal(pathMeasure(live, "count"), 10);
  assert.equal(pathMeasure(live, "cost"), 4);
  // The toggle only selects the drawn set; widths are window totals of it.
  const drawn = visiblePaths([live, { key: "b", live: 0, stale: 0, total: 40, cost: 9 }], { liveOnly: true });
  assert.equal(pathWidths(drawn, "count").get("a"), MAX_VOLUME_WIDTH);
  assert.equal(pathWidths(drawn, "cost").get("a"), MAX_VOLUME_WIDTH);
  for (const mode of ["count", "cost", "topo"]) {
    const layers = pathLayers({ key: "s", reqModel: "glm-5.3", live: 1, stale: 1, doneRecent: 0, older: 0, total: 1 }, { mode, width: 6 });
    assert.deepEqual(layers.map((layer) => layer.kind), ["stale"], mode);
    assert.equal(layers[0].color, "#6b7280");
  }
});

test("the recent threshold is disabled outside live topology and the focused log pages every match", async () => {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const history = Array.from({ length: 230 }, (_, index) => ({
    id: `gid://axonhub/Request/${index + 1}`, createdAt: iso(-index * 1000 - 500), updatedAt: iso(-index * 1000),
    status: "completed", modelID: "glm-5.3", userAgent: "ZCode/1",
  }));
  const harness = await dataHarness(async (query, vars) => {
    if (query.includes("LiveHistory")) {
      const offset = Number(vars.after || 0);
      const page = history.slice(offset, offset + vars.first);
      return connectionResponse(page, offset + page.length < history.length, String(offset + page.length));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    assert.equal(harness.elements.get("#recent").disabled, false);
    harness.set({ graphMode: "cost" });
    harness.renderNow();
    assert.equal(harness.elements.get("#recent").disabled, true);
    assert.match(harness.elements.get("#recent-label").textContent, /Live topology only/);
    harness.set({ graphMode: "topo" });
    harness.renderNow();
    assert.equal(harness.elements.get("#recent").disabled, false);
    const client = harness.state().flow.flow.columns.clients[0];
    harness.focusNode(client.id);
    // Focus lists every match; the page bar keeps one page in the DOM.
    assert.match(harness.elements.get("#log-hint").textContent, /230 rows/);
    assert.equal(harness.elements.get("#log-wrap").children[0].children[1].children.length, 50);
    assert.equal(harness.elements.get("#pager-page").textContent, "Page 1 of 5");
  } finally { harness.cleanup(); }
});

// ---------------------------------------------------------------------------
// Two-layer invariant: a selection that moves to another path leaves the
// outer focus only when it no longer belongs to it.
// ---------------------------------------------------------------------------

function layerProbe(harness) {
  const state = harness.state();
  const rows = () => {
    const table = harness.elements.get("#log-wrap").children[0];
    return table ? table.children[1].children.map((row) => row.dataset.id) : [];
  };
  return {
    state,
    rows: rows(),
    highlight: harness.highlight(),
    tag: harness.elements.get("#focus-tag").textContent,
    button: harness.elements.get("#clear-selection").textContent,
    barHidden: harness.elements.get("#focus-bar").hidden,
    selectedPath: state.flow.paths.find((path) => path.requests.includes(state.selectedId)),
  };
}

test("a cache-only selection moved by its lookup leaves the path focus and keeps the selection", async () => {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const rows = Array.from({ length: 30 }, (_, index) => ({
    id: `gid://axonhub/Request/${300 - index}`, createdAt: iso(-index * 10000 - 1000), updatedAt: iso(-index * 10000),
    status: "completed", modelID: "glm-5.3", userAgent: "ZCode/1",
    apiKey: { id: "ka", name: "jw", status: "enabled", type: "user" }, channelID: "c1", channel: { id: "c1", name: "Shared" },
  }));
  const old = rows[29];
  const attempt = (id, channel) => ({ node: { id, createdAt: iso(-10), status: "completed", modelID: "glm-5.3", channelID: channel.id, channel } });
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(rows);
    if (query.includes("LiveExecutions")) {
      const ids = [...query.matchAll(/"(gid:[^"]+)"/g)].map((match) => match[1]);
      return connectionResponse(rows.filter((row) => ids.includes(row.id)).map((row) => ({
        ...row,
        executions: { totalCount: 1, edges: [row.id === old.id
          ? attempt(`e-${row.id}`, { id: "c9", name: "Moved" })
          : attempt(`e-${row.id}`, { id: "c1", name: "Shared" })] },
      })));
    }
    return connectionResponse([]);
  });
  try {
    harness.set({ limit: 25 });
    await harness.cycle();
    const shared = harness.state().flow.paths.find((path) => path.requests.length === 30);
    assert.ok(shared);
    harness.focusPath(shared.key);
    harness.set({ selectedId: old.id });
    let probe = layerProbe(harness);
    assert.equal(probe.state.flowFocus.key, shared.key);
    assert.match(probe.tag, /Focus · path · Selected/);
    assert.ok(probe.rows.includes(old.id));

    await harness.cycle();
    probe = layerProbe(harness);
    assert.equal(probe.selectedPath.channel, "c9");
    // The other 29 still sit on the shared path, so the path itself remains.
    assert.ok(probe.state.flow.paths.some((path) => path.key === shared.key && path.requests.length === 29));
    // The selection is kept; the focus it no longer belongs to is gone.
    assert.equal(probe.state.selectedId, old.id);
    assert.equal(probe.state.flowFocus, null);
    assert.equal(probe.state.flow.focusSet, null);
    assert.deepEqual(probe.highlight, [probe.selectedPath.key]);
    assert.equal(probe.tag, "Selected");
    assert.equal(probe.button, "Back to live");
    // The selected row stays in the (now unfiltered) log although it is older
    // than the latest 25.
    assert.ok(probe.rows.includes(old.id));
    assert.equal(probe.rows.length, 26);
  } finally { harness.cleanup(); }
});

// Live request l1 starts on channel c1 next to a finished request on c1; the
// next refresh moves l1 to channel c2 while its client stays ZCode.
async function migrationHarness() {
  const now = Date.now();
  const iso = (offset) => new Date(now + offset).toISOString();
  const common = {
    status: "completed", modelID: "glm-5.3", userAgent: "ZCode/1",
    apiKey: { id: "ka", name: "jw", status: "enabled", type: "user" },
  };
  const done = { ...common, id: "d1", createdAt: iso(-90000), updatedAt: iso(-80000), channelID: "c1", channel: { id: "c1", name: "Chan-1" } };
  const other = { ...common, id: "o1", userAgent: "DSH/1", createdAt: iso(-70000), updatedAt: iso(-60000), channelID: "c1", channel: { id: "c1", name: "Chan-1" } };
  let live = { ...common, id: "l1", status: "processing", createdAt: iso(-30000), updatedAt: iso(-20000), channelID: "c1", channel: { id: "c1", name: "Chan-1" } };
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse([done, other]);
    if (query.includes("LiveInFlight")) return connectionResponse([live]);
    if (query.includes("LiveExecutions")) {
      const ids = JSON.parse(`[${query.match(/idIn: \[([^\]]*)\]/)[1]}]`);
      return connectionResponse([live, done, other].filter((item) => ids.includes(item.id))
        .map((item) => ({ ...item, executions: { totalCount: 0, edges: [] } })));
    }
    return connectionResponse([]);
  });
  await harness.cycle();
  return {
    harness,
    migrate: () => { live = { ...live, updatedAt: iso(-1000), channelID: "c2", channel: { id: "c2", name: "Chan-2" } }; },
  };
}

test("a live selection that switches channel leaves the channel focus and keeps the selection", async () => {
  const { harness, migrate } = await migrationHarness();
  try {
    const channel = harness.state().flow.flow.columns.channels.find((node) => node.rawId === "c1");
    harness.focusNode(channel.id);
    harness.set({ selectedId: "l1" });
    assert.match(layerProbe(harness).tag, /Focus · Channel · Selected/);
    migrate();
    await harness.cycle();
    const probe = layerProbe(harness);
    assert.equal(probe.selectedPath.channel, "c2");
    assert.equal(probe.selectedPath.live, 1);
    // c1 still serves the finished requests, but l1 is no longer one of them.
    assert.ok(probe.state.flow.flow.columns.channels.some((node) => node.rawId === "c1"));
    assert.equal(probe.state.selectedId, "l1");
    assert.equal(probe.state.flowFocus, null);
    assert.deepEqual(probe.highlight, [probe.selectedPath.key]);
    assert.equal(probe.tag, "Selected");
    assert.ok(probe.rows.includes("l1"));
  } finally { harness.cleanup(); }
});

test("a channel switch inside a focused client keeps both layers", async () => {
  const { harness, migrate } = await migrationHarness();
  try {
    const client = harness.state().flow.flow.columns.clients.find((node) => node.rawId === "zcode");
    harness.focusNode(client.id);
    harness.set({ selectedId: "l1" });
    migrate();
    await harness.cycle();
    const probe = layerProbe(harness);
    assert.equal(probe.selectedPath.channel, "c2");
    assert.equal(probe.state.selectedId, "l1");
    assert.equal(probe.state.flowFocus.id, client.id);
    assert.ok(probe.state.flow.focusSet.has(probe.selectedPath.key));
    assert.deepEqual(probe.highlight, [probe.selectedPath.key]);
    assert.match(probe.tag, /Focus · Client · Selected/);
    assert.equal(probe.button, "Clear selection");
    // The log still follows the client focus and still holds the selected row.
    assert.deepEqual([...probe.rows].sort(), ["d1", "l1"]);
  } finally { harness.cleanup(); }
});

test("Esc removes exactly the layers that remain after a selection moves", async () => {
  // Focus left: one Esc clears the selection and nothing is left behind.
  {
    const { harness, migrate } = await migrationHarness();
    try {
      const channel = harness.state().flow.flow.columns.channels.find((node) => node.rawId === "c1");
      harness.focusNode(channel.id);
      harness.set({ selectedId: "l1" });
      migrate();
      await harness.cycle();
      harness.document.fire("keydown", { key: "Escape" });
      const probe = layerProbe(harness);
      assert.equal(probe.state.selectedId, "");
      assert.equal(probe.state.flowFocus, null);
      assert.equal(probe.highlight, null);
      assert.equal(probe.barHidden, true);
      assert.equal(harness.clearFocus(), false);
    } finally { harness.cleanup(); }
  }
  // Focus kept: the first Esc clears the selection, the second the focus.
  {
    const { harness, migrate } = await migrationHarness();
    try {
      const client = harness.state().flow.flow.columns.clients.find((node) => node.rawId === "zcode");
      harness.focusNode(client.id);
      harness.set({ selectedId: "l1" });
      migrate();
      await harness.cycle();
      harness.document.fire("keydown", { key: "Escape" });
      let probe = layerProbe(harness);
      assert.equal(probe.state.selectedId, "");
      assert.equal(probe.state.flowFocus.id, client.id);
      assert.equal(probe.highlight.length, probe.state.flow.focusSet.size);
      assert.equal(probe.highlight.length, 2);
      assert.match(probe.tag, /^Focus · Client$/);
      harness.document.fire("keydown", { key: "Escape" });
      probe = layerProbe(harness);
      assert.equal(probe.state.flowFocus, null);
      assert.equal(probe.highlight, null);
      assert.equal(probe.barHidden, true);
      assert.equal(harness.clearFocus(), false);
    } finally { harness.cleanup(); }
  }
});

test("the cadence note rides the stats line and the cards carry no trailing note", () => {
  const html = readFileSync(new URL("./ui/live/index.html", import.meta.url), "utf8");
  const block = html.slice(html.indexOf('id="stats-block"'), html.indexOf('id="focus-bar"'));
  assert.match(block, /<p id="sample-note" class="sample-note stats-note">/);
  assert.match(block, /<span id="sample-note-text"><\/span>/);
  assert.match(block, /<span id="stats-hint" class="stats-note-sub" hidden><\/span>/);
  // One line above the cards, the cards, and nothing after them.
  assert.equal((block.match(/<p /g) || []).length, 1);
  assert.equal(/id="stats-hint"[^>]*class="sample-note"/.test(block), false);
  assert.equal(block.slice(block.indexOf("<section")).includes("<p"), false);

  const css = readFileSync(new URL("./ui/live/style.css", import.meta.url), "utf8");
  assert.match(css, /\.stats-note \{[^}]*color:\s*var\(--foreground, #1c1f24\)/);
  assert.match(css, /\.stats-note-sub \{[^}]*font-size:\s*11px/);
  assert.match(css, /\.stats-note-sub \{[^}]*color:\s*var\(--faint-text/);
  assert.match(css, /\.stats-note-sub::before \{ content: "· "; \}/);

  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.match(appSource, /statsHint: "窗口统计每 10 秒更新，与刷新设置无关"/);
  assert.match(appSource, /statsHint: "Window stats update every 10s, independent of refresh settings"/);
  assert.match(appSource, /sampleNoteText\.textContent = unavailable \? text\.statsUnavailable : statsNote\(view\)/);
  assert.match(appSource, /statsHintEl\.hidden = unavailable \|\| view\.scope === "sample"/);
  // The sample note (client-filtered stats) keeps its own wording.
  assert.match(appSource, /statsSample: \(count\) => `客户端筛选后的样本统计/);
});

test("load and sample notes sit at the right end of the fixed flow toolbar row", () => {
  const html = readFileSync(new URL("./ui/live/index.html", import.meta.url), "utf8");
  const toolbar = html.slice(html.indexOf('class="flow-toolbar"'), html.indexOf('id="flow-note"'));
  assert.match(toolbar, /<p id="overview-note" class="overview-note" role="status" hidden><\/p>/);
  // Last child of the row, after the toggles.
  const tail = toolbar.slice(toolbar.indexOf('id="overview-note"'));
  assert.equal(tail.includes("<div"), false);
  assert.equal(tail.includes("<label"), false);
  assert.ok(toolbar.indexOf('class="flow-toggles"') < toolbar.indexOf('id="overview-note"'));
  // The old standalone line is gone.
  assert.equal(/class="sample-note overview-note"/.test(html), false);
  assert.equal(html.indexOf('id="overview-note"') > html.indexOf('id="stats-block"'), true);

  const css = readFileSync(new URL("./ui/live/style.css", import.meta.url), "utf8");
  assert.match(css, /\.flow-toolbar \[hidden\] \{ display: none; \}/);
  assert.match(css, /\.overview-note \{[^}]*flex:\s*1 1 0/);
  assert.match(css, /\.overview-note \{[^}]*text-align:\s*right/);
  assert.match(css, /\.overview-note \{[^}]*white-space:\s*nowrap/);
  assert.match(css, /\.overview-note \{[^}]*text-overflow:\s*ellipsis/);

  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  // Both notes merge into one line instead of stacking.
  assert.match(appSource, /overviewNote\.textContent = parts\.join\(" · "\)/);
});

test("rendered stats and load notes use the new single-line placements", async () => {
  const now = Date.now();
  const rows = Array.from({ length: 3 }, (_, index) => ({
    id: `s${index}`,
    createdAt: new Date(now - index * 1000).toISOString(),
    updatedAt: new Date(now - index * 1000).toISOString(),
    status: "completed",
    userAgent: "codex/1",
  }));
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveStats")) {
      return { data: { window: { totalCount: 40 }, inFlight: { totalCount: 0 }, failed: { totalCount: 0 } } };
    }
    if (query.includes("LiveHistory")) return connectionResponse(rows);
    if (query.includes("LiveInFlight")) return connectionResponse([]);
    return connectionResponse([]);
  });
  try {
    harness.set({ limit: 25 });
    await harness.cycle();
    await new Promise((resolve) => setTimeout(resolve, 0));
    harness.renderNow();
    const note = harness.elements.get("#sample-note-text");
    assert.match(note.textContent, /^40 in window · the list shows the latest 3 of them$/);
    const hint = harness.elements.get("#stats-hint");
    assert.equal(hint.hidden, false);
    assert.equal(hint.textContent, "Window stats update every 10s, independent of refresh settings");
    const overview = harness.elements.get("#overview-note");
    assert.equal(overview.hidden, false);
    // One line, not two stacked notes.
    assert.equal(overview.textContent, "The flow graph uses 3 loaded requests (40 in window).");

    // A client-filtered sample describes itself; the cadence note steps aside.
    harness.set({ clientFilter: "codex" });
    await harness.cycle();
    await new Promise((resolve) => setTimeout(resolve, 0));
    harness.renderNow();
    assert.match(harness.elements.get("#sample-note-text").textContent, /^Client-filtered sample \(latest 3 history rows \+ in-flight\)$/);
    assert.equal(harness.elements.get("#stats-hint").hidden, true);
  } finally { harness.cleanup(); }
});

// Path budget regressions. Selection only changes the display set; the full
// model and the request lifecycle remain authoritative.
test("path budget keeps focused paths, then live paths, then history by window volume", () => {
  assert.equal(PATH_BUDGET, 200);
  const paths = [
    { key: "large-history", live: 0, total: 1000 },
    { key: "small-history", live: 0, total: 20 },
    { key: "live", live: 1, total: 1 },
    { key: "focused", live: 0, total: 1 },
    { key: "medium-history", live: 0, total: 100 },
  ];
  const result = selectBudgetPaths(paths, { budget: 3, focusKeys: new Set(["focused"]) });
  assert.deepEqual(result.drawn.map((path) => path.key), ["large-history", "live", "focused"]);
  assert.deepEqual(result.overflow.map((path) => path.key), ["small-history", "medium-history"]);
  // A selection wins even when a broad focus exceeds the complete-path budget.
  assert.deepEqual(selectBudgetPaths(paths, {
    budget: 1, focusKeys: new Set(paths.map((path) => path.key)), selectedKey: "focused",
  }).drawn.map((path) => path.key), ["focused"]);
  assert.equal(selectBudgetPaths(paths, { budget: 0 }).overflow.length, paths.length);
});

test("budgeted count and cost widths keep an overflowing high-volume path as the scale reference", () => {
  const paths = Array.from({ length: PATH_BUDGET }, (_, index) => ({
    key: `active-${index}`, live: 1, stale: 0, total: 1, cost: 1,
  }));
  paths.push({ key: "large-history", live: 0, stale: 0, total: 10000, cost: 10000 });
  const { drawn, overflow } = selectBudgetPaths(paths);
  assert.equal(drawn.length, PATH_BUDGET);
  assert.deepEqual(overflow.map((path) => path.key), ["large-history"]);
  for (const mode of ["count", "cost"]) {
    const widths = pathWidths(drawn, mode, paths);
    const fullWidths = pathWidths(paths, mode);
    assert.equal(widths.size, PATH_BUDGET);
    assert.equal(widths.has("large-history"), false);
    for (const path of drawn) {
      assert.equal(widths.get(path.key), fullWidths.get(path.key));
      assert.ok(Math.abs(widths.get(path.key) - 1.476) < 1e-9);
    }
    // Focusing the historical path changes which widths are returned, not the
    // scale of the active paths that remain in the complete-path budget.
    const focused = selectBudgetPaths(paths, { focusKeys: new Set(["large-history"]) }).drawn;
    const focusedWidths = pathWidths(focused, mode, paths);
    assert.equal(focusedWidths.get("large-history"), MAX_VOLUME_WIDTH);
    assert.equal(focusedWidths.get("active-0"), widths.get("active-0"));
  }
  assert.deepEqual(pathWidths(drawn, "topo", paths), pathWidths(drawn, "topo"));
  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.match(appSource, /pathWidths\(drawnPaths, graphMode, model\.paths\)/);
});

test("path budget only grants active priority to confirmed pending or processing traffic", () => {
  const paths = [
    { key: "stale-only", live: 50, stale: 50, total: 50 },
    { key: "history", live: 0, stale: 0, total: 100 },
    { key: "processing", live: 1, stale: 0, total: 1 },
    { key: "mixed", live: 10, stale: 9, total: 10 },
  ];
  assert.deepEqual(selectBudgetPaths(paths, { budget: 2 }).drawn.map((path) => path.key), ["processing", "mixed"]);
  assert.deepEqual(selectBudgetPaths(paths, { budget: 3 }).overflow.map((path) => path.key), ["stale-only"]);
  assert.deepEqual(selectBudgetPaths(paths, { budget: 1, focusKeys: ["stale-only"] }).drawn.map((path) => path.key), ["stale-only"]);
});

test("path budget is a display no-op at and below the limit", () => {
  for (const count of [0, 12, PATH_BUDGET]) {
    const paths = Array.from({ length: count }, (_, index) => ({ key: `p${index}`, live: index % 2, total: count - index }));
    const before = structuredClone(paths);
    const result = selectBudgetPaths(paths, { focusKeys: new Set([`p${count - 1}`]) });
    assert.deepEqual(result.drawn, paths);
    assert.deepEqual(result.overflow, []);
    assert.deepEqual(paths, before);
    assert.deepEqual(aggregatePathSegments(result.overflow, new Map()), []);
  }
});

test("overflow aggregates only true adjacent-node pairs in full and compact layouts", () => {
  const { now, at } = pathClock();
  const paths = buildPaths([
    request({ id: "a", createdAt: at(-3000), userAgent: "client-a/1", modelID: "shared", apiKey: { id: "ka", name: "A" }, channel: { id: "ca", name: "A" }, usage: { modelID: "ea" } }),
    request({ id: "b", createdAt: at(-2000), userAgent: "client-b/1", modelID: "shared", apiKey: { id: "kb", name: "B" }, channel: { id: "cb", name: "B" }, usage: { modelID: "eb" } }),
    request({ id: "c", createdAt: at(-1000), userAgent: "client-a/1", modelID: "shared", apiKey: { id: "ka", name: "A" }, channel: { id: "ca", name: "A" }, usage: { modelID: "ea" } }),
  ], { now });
  const shown = shownIdsOf(buildFlowNodes(paths).columns);
  for (const compact of [false, true]) {
    const segments = aggregatePathSegments(paths, shown, compact);
    const expected = new Set(paths.flatMap((path) => {
      const ids = pathNodeIds(path, shown, compact);
      return ids.slice(0, -1).map((from, index) => JSON.stringify([index, from, ids[index + 1]]));
    }));
    assert.equal(segments.length, expected.size);
    for (const segment of segments) {
      assert.ok(expected.has(JSON.stringify([segment.segmentIndex, segment.from, segment.to])));
      assert.deepEqual(segment.ids, [segment.from, segment.to]);
      assert.equal(segment.ids.length, 2);
    }
    for (let index = 0; index < (compact ? 4 : 5); index += 1) {
      assert.equal(segments.filter((item) => item.segmentIndex === index).reduce((sum, item) => sum + item.total, 0), 3);
    }
    assert.equal(segments.some((item) => item.from === nodeIdOf("client", "client-a") && item.to === nodeIdOf("key", "kb")), false);
  }
});

test("overflow segments use the real displayed other-node endpoint and share lane stacking", () => {
  const { now, at } = pathClock();
  const paths = buildPaths(Array.from({ length: 5 }, (_, index) => request({
    id: `p${index}`, createdAt: at(-5000 + index), modelID: `m${index}`, channel: { id: `c${index}`, name: `Synthetic ${index}` },
  })), { now });
  const shown = shownIdsOf(buildFlowNodes(paths, { caps: { channels: 2 } }).columns);
  const segments = aggregatePathSegments(paths, shown);
  assert.ok(segments.some((item) => item.to === otherNodeId("channel")));
  const aggregate = segments.find((item) => item.from === "hub");
  const routes = [{ key: "complete", ids: [aggregate.from, aggregate.to] }, aggregate];
  const rects = new Map([
    [aggregate.from, { left: 0, right: 80, cy: 50, height: 46 }],
    [aggregate.to, { left: 180, right: 280, cy: 100, height: 46 }],
  ]);
  const points = routePoints(routes, rects, new Map([["complete", 3], [aggregate.key, AGGREGATE_WIDTH]]));
  assert.equal(points.get(aggregate.key).length, 1);
  assert.notEqual(points.get(aggregate.key)[0][0][1], points.get("complete")[0][0][1]);
  assert.equal(points.get(aggregate.key)[0][0][0], 80);
  assert.equal(points.get(aggregate.key)[0][1][0], 180);
  assert.equal((routePath(points.get(aggregate.key)).match(/C/g) || []).length, 1);
});

test("active-node exemption stops at every column hard ceiling and conserves statistics", () => {
  assert.deepEqual(HARD_CAPS, { clients: 12, reqModels: 16, keys: 16, channels: 20, exeModels: 16 });
  const { now, at } = pathClock();
  const rows = Array.from({ length: 40 }, (_, index) => request({
    id: `hard-${index}`, createdAt: at(-5000 + index), status: "processing", userAgent: `synthetic-${index}/1`, modelID: `m${index}`,
    apiKey: { id: `k${index}`, name: `Synthetic key ${index}` }, channel: { id: `c${index}`, name: `Synthetic channel ${index}` },
    usage: { modelID: `e${index}`, totalCost: 1, totalTokens: 10, costComplete: true },
  }));
  // The last node is busier, despite arriving after every low-volume node.
  for (let index = 0; index < 10; index += 1) rows.push({ ...rows[39], id: `hot-${index}` });
  const paths = buildPaths(rows, { now });
  const flow = buildFlowNodes(paths, { keepIds: [nodeIdOf("channel", "c0")] });
  for (const [key, cap] of Object.entries(HARD_CAPS)) {
    assert.equal(flow.columns[key].length, cap, key);
    assert.ok(flow.columns[key].some((node) => node.synthetic), key);
    assert.equal(flow.columns[key].reduce((sum, node) => sum + node.requests, 0), 50, key);
    assert.equal(flow.columns[key].reduce((sum, node) => sum + node.live, 0), 50, key);
    assert.equal(flow.columns[key].reduce((sum, node) => sum + node.cost, 0), 50, key);
  }
  assert.ok(flow.columns.channels.some((node) => node.rawId === "c39"));
  assert.ok(flow.columns.channels.some((node) => node.rawId === "c0"));
  // At the hard ceiling itself, all-live nodes fit without an "other" card.
  const exact = buildFlowNodes(paths.slice(0, HARD_CAPS.channels));
  assert.equal(exact.columns.channels.length, HARD_CAPS.channels);
  assert.equal(exact.columns.channels.some((node) => node.synthetic), false);
  // Raising a caller-supplied soft cap cannot bypass the hard ceiling.
  assert.equal(buildFlowNodes(paths, { caps: { channels: 100 } }).columns.channels.length, HARD_CAPS.channels);
});

test("flow-dot degradation obeys exact thresholds and ranks active rather than stale volume", () => {
  assert.equal(FLOW_DOT_REDUCE_THRESHOLD, 100);
  assert.equal(FLOW_DOT_DISABLE_THRESHOLD, 300);
  assert.equal(FLOW_DOT_REDUCED_PATH_CAP, 20);
  const paths = Array.from({ length: 301 }, (_, index) => ({ key: `d${index}`, live: 1, stale: 0, total: index }));
  assert.equal(flowDots(paths.slice(0, 100)).size, 30);
  assert.equal(flowDots(paths.slice(0, 101)).size, 20);
  assert.equal(flowDots(paths.slice(0, 300)).size, 20);
  assert.equal(flowDots(paths).size, 0);
  const drawn = paths.slice(0, 200);
  assert.equal(flowDots(drawn, { sourceCount: 301 }).size, 0);
  const busy = [{ key: "stale", live: 100, stale: 100 }, ...paths.slice(0, 99), { key: "hot", live: 2, stale: 0 }];
  const dots = flowDots(busy);
  assert.equal(dots.has("hot"), true);
  assert.equal(dots.has("stale"), false);
});

test("real flow budget preserves all node totals, full focus membership and the selected overflow request", async () => {
  const stamp = new Date().toISOString();
  const rows = Array.from({ length: 220 }, (_, index) => ({
    id: `budget-${index}`, createdAt: stamp, updatedAt: stamp, status: index % 3 ? "completed" : "processing", modelID: "shared",
    userAgent: "ZCode/1", apiKey: { id: `k${index}`, name: `Synthetic ${index}` }, channelID: "c", channel: { id: "c", name: "Synthetic" },
    usageLogs: { edges: [{ node: { totalCost: 0.25, totalTokens: 5, modelID: "served" } }] },
  }));
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(rows);
    if (query.includes("LiveInFlight")) return connectionResponse(rows.filter((row) => row.status === "processing"));
    if (query.includes("LiveExecutions")) {
      const ids = new Set([...query.matchAll(/"(budget-[^"]+)"/g)].map((match) => match[1]));
      return connectionResponse(rows.filter((row) => ids.has(row.id)).map((row) => ({ ...row, executions: { edges: [] } })));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    let flow = harness.state().flow;
    assert.equal(flow.paths.length, 220);
    assert.equal(flow.drawnPaths.length, 200);
    assert.equal(flow.overflowPaths.length, 20);
    assert.equal(flow.hub.requests, 220);
    assert.equal(flow.hub.cost, 55);
    const expected = buildFlowNodes(flow.paths, { caps: columnCaps(flow.paths, DEFAULT_CAPS) });
    assert.deepEqual(flow.flow.columns, expected.columns);
    for (const column of Object.values(flow.flow.columns)) {
      assert.equal(column.reduce((sum, node) => sum + node.requests, 0), 220);
      assert.equal(column.reduce((sum, node) => sum + node.cost, 0), 55);
      assert.equal(column.reduce((sum, node) => sum + node.live, 0), 74);
    }
    assert.match(harness.elements.get("#overview-note").textContent, /aggregating 20 paths/);
    const overflow = flow.overflowPaths[0];
    harness.focusNode(flow.flow.columns.clients[0].id);
    assert.equal(harness.state().flow.focusSet.size, 220);
    harness.set({ selectedId: overflow.requests[0] });
    flow = harness.state().flow;
    assert.ok(flow.drawnPaths.some((path) => path.key === overflow.key));
    assert.equal(flow.focusSet.size, 220);
    assert.equal(flow.flow.stats.totalRequests, 220);
    // Aggregation must not shrink the lifecycle protection to the SVG set.
    assert.equal(rows.filter((row) => row.status === "processing").every((row) => harness.protectedIds().includes(row.id)), true);
  } finally { harness.cleanup(); }
});

function measureTestCards(harness, onMeasure = () => {}) {
  harness.elements.get("#stage").querySelectorAll = (selector) => {
    if (selector !== "[data-node]") return [];
    const hub = harness.elements.get("#col-hub").children[1].children[0];
    return [...harness.cards().values(), hub].map((card, index) => {
      card.getBoundingClientRect = () => {
        onMeasure(card);
        return { left: index * 100, right: index * 100 + 80, top: index * 10, width: 80, height: 46 };
      };
      return card;
    });
  };
}

test("focused redraw starts with dimmed and lit cards and animates only the focused path", async () => {
  const stamp = new Date().toISOString();
  const rows = ["cursor", "codex"].map((client) => ({
    id: client, createdAt: stamp, updatedAt: stamp, status: "processing",
    modelID: client, userAgent: `${client}/1`,
  }));
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveInFlight")) return connectionResponse(rows);
    if (query.includes("LiveExecutions")) return connectionResponse(rows.map((row) => ({ ...row, executions: { edges: [] } })));
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    const focusedId = nodeIdOf("client", "cursor");
    const dimId = nodeIdOf("client", "codex");
    const measured = [];
    measureTestCards(harness, (card) => {
      if (card.dataset.node === focusedId || card.dataset.node === dimId) {
        measured.push([card.dataset.node, card.classList.contains("lit"), card.classList.contains("dimmed")]);
      }
    });
    harness.focusNode(focusedId);
    const wires = harness.elements.get("#wires");
    const motion = (client) => {
      const key = harness.state().flow.paths.find((path) => path.client === client).key;
      const group = wires.children.find((item) => item.getAttribute("data-path") === key);
      assert.ok(group);
      return group.children.filter((item) => item.getAttribute("class") === "flow-dot").map((dot) => {
        const [animation] = dot.children;
        return [animation.getAttribute("dur"), animation.getAttribute("begin")];
      });
    };
    const phase = motion("cursor");
    assert.equal(phase.length, 1);
    assert.deepEqual(motion("codex"), []);
    measured.length = 0;
    await harness.cycle();
    assert.deepEqual(new Map(measured.map(([id, lit, dimmed]) => [id, [lit, dimmed]])),
      new Map([[focusedId, [true, false]], [dimId, [false, true]]]));
    assert.deepEqual(motion("cursor"), phase);
    assert.deepEqual(motion("codex"), []);
    harness.clearFocus();
    assert.equal(motion("codex").length, 1);
  } finally { harness.cleanup(); }
});

test("show failures hides card counts and SVG overlays without filtering failed requests", async () => {
  const stamp = new Date().toISOString();
  const row = { id: "failure", createdAt: stamp, updatedAt: stamp, status: "failed", modelID: "example",
    channelID: "final", channel: { id: "final", name: "Final route" } };
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse([row]);
    if (query.includes("LiveExecutions")) return connectionResponse([{ ...row, executions: { edges: [
      { node: { id: "attempt/1", status: "failed", createdAt: stamp, channelID: "retry", channel: { id: "retry", name: "Retry route" } } },
      { node: { id: "attempt/2", status: "failed", createdAt: stamp, channelID: "final", channel: row.channel } },
    ] } }]);
    return connectionResponse([]);
  });
  try {
    harness.wireFlowControls();
    measureTestCards(harness);
    await harness.cycle();
    harness.set({ selectedId: row.id });
    await harness.cycle();
    const toggle = harness.elements.get("#show-failures");
    const wires = harness.elements.get("#wires");
    const classes = () => wires.children.find((group) => group.getAttribute("class") === "flow-path")
      .children.map((item) => item.getAttribute("class"));
    const subtitle = () => harness.cards().get(nodeIdOf("channel", "final")).children
      .find((el) => el.className === "node-sub").dataset.text;
    assert.equal(toggle.checked, true);
    assert.match(subtitle(), /1 failed|失败 1/);
    for (const name of ["lane fail", "lane retry", "retry-hit"]) assert.ok(classes().includes(name));
    toggle.checked = false;
    toggle.fire("change");
    assert.doesNotMatch(subtitle(), /1 failed|失败 1/);
    for (const name of ["lane fail", "lane retry", "retry-hit"]) assert.ok(!classes().includes(name));
    assert.equal(harness.state().flow.paths[0].failed, 1);
    assert.equal(harness.state().requests[0].status, "failed");
    toggle.checked = true;
    toggle.fire("change");
    assert.ok(classes().includes("lane retry"));
  } finally { harness.cleanup(); }
});

test("real SVG painter budgets complete paths and draws independent noninteractive gray segments", async () => {
  const stamp = new Date().toISOString();
  const rows = Array.from({ length: 320 }, (_, index) => ({
    id: `paint-${index}`, createdAt: stamp, updatedAt: stamp, status: "processing", modelID: `m${index % 8}`,
    userAgent: `synthetic-${index % 5}/1`, apiKey: { id: `k${index}`, name: `Synthetic ${index}` },
    channelID: `c${index % 10}`, channel: { id: `c${index % 10}`, name: `Synthetic ${index % 10}` },
  }));
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory") || query.includes("LiveInFlight")) return connectionResponse(rows);
    if (query.includes("LiveExecutions")) {
      const ids = new Set([...query.matchAll(/"(paint-[^"]+)"/g)].map((match) => match[1]));
      return connectionResponse(rows.filter((row) => ids.has(row.id)).map((row) => ({ ...row, executions: { edges: [] } })));
    }
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    measureTestCards(harness);
    harness.renderNow();
    const wires = harness.elements.get("#wires");
    const groups = wires.children.filter((item) => item.getAttribute("class") === "flow-path");
    assert.equal(groups.length, PATH_BUDGET);
    const aggregate = wires.children.find((item) => item.getAttribute("class") === "flow-aggregate");
    assert.ok(aggregate.children.length > 0);
    assert.equal(aggregate.getAttribute("aria-hidden"), "true");
    for (const segment of aggregate.children) {
      assert.equal(segment.getAttribute("stroke"), OLDER_HUE);
      assert.equal(segment.getAttribute("stroke-width"), String(AGGREGATE_WIDTH));
      assert.equal(segment.getAttribute("data-path"), null);
      assert.equal((segment.getAttribute("d").match(/C/g) || []).length, 1);
      assert.equal(segment.children.length, 0);
    }
    for (const group of groups) {
      assert.equal(group.children.some((child) => child.getAttribute("class") === "flow-dot"), false);
      assert.ok(group.children.some((child) => child.getAttribute("class") === "lane live"));
      assert.ok(group.children.some((child) => child.getAttribute("class") === "track-hit"));
    }
    const overflow = harness.state().flow.overflowPaths[0];
    harness.set({ selectedId: overflow.requests[0] });
    assert.ok(wires.children.some((item) => item.getAttribute("data-path") === overflow.key));
  } finally { harness.cleanup(); }
});

// ---------------------------------------------------------------------------
// 0.4.0-local.6 polish: wrapping subtitles, wider windows and row options,
// and a client-side page bar for the request list.
// ---------------------------------------------------------------------------

test("card subtitles wrap at separators, keep names single-line and give the hub one stat per line", async () => {
  const stamp = new Date().toISOString();
  const rows = Array.from({ length: 6 }, (_, index) => ({
    id: `wrap-${index}`, createdAt: stamp, updatedAt: stamp, status: index ? "completed" : "failed", modelID: "glm-5.3",
    userAgent: "ZCode/1", traceID: `gid://axonhub/Trace/${index + 1}`, apiKey: { id: "k", name: "MacZcode" },
    channelID: "c", channel: { id: "c", name: "A very long channel remark name" },
  }));
  const harness = await dataHarness(async (query) => {
    if (query.includes("LiveHistory")) return connectionResponse(rows);
    return connectionResponse([]);
  });
  try {
    await harness.cycle();
    harness.renderNow();
    const card = harness.cards().get(nodeIdOf("client", "zcode"));
    const sub = card.children.find((el) => el.className === "node-sub");
    const row = sub.children[0];
    assert.equal(row.className, "sub-row");
    // One element per stat, so a line can only break between them.
    assert.deepEqual(row.children.map((part) => part.className), ["sub-part", "sub-part", "sub-part"]);
    assert.equal(sub.dataset.text, row.children.map((part) => part.textContent).join(" · "));
    assert.match(sub.dataset.text, /6× · .* · 6 sessions/);
    // The full text is always reachable from the tooltip.
    assert.match(card.title, /6×/);
    assert.match(card.title, /6 sessions/);
    const hub = harness.elements.get("#col-hub").children[1].children[0];
    const hubSub = hub.children.find((el) => el.className === "node-sub");
    assert.equal(hubSub.children[0].children.length, 3);
    assert.match(hubSub.dataset.text, /6× · .* · 6 sessions/);
  } finally { harness.cleanup(); }

  const css = readFileSync(new URL("./ui/live/style.css", import.meta.url), "utf8");
  // Names stay truncated on one line; subtitles wrap, two lines at most.
  assert.match(css, /\.node-name \{[^}]*white-space:\s*nowrap/);
  assert.match(css, /\.node-sub \{[^}]*max-height:\s*30px/);
  assert.doesNotMatch(css.match(/\.node-sub \{[^}]*\}/)[0], /white-space:\s*nowrap/);
  assert.match(css, /\.sub-row \{[^}]*flex-wrap:\s*wrap/);
  assert.match(css, /\.sub-part \{[^}]*white-space:\s*nowrap/);
  assert.match(css, /\.sub-part \{[^}]*text-overflow:\s*ellipsis/);
  assert.match(css, /\.node\.hub \.node-sub \{[^}]*max-height:\s*none/);
  // Lane heights set min-height, never a fixed height that would clip text.
  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.equal(/card\.style\.height\s*=/.test(appSource), false);
  assert.match(appSource, /card\.style\.minHeight = `\$\{height\}px`/);
});

test("the rolling 24-hour window and the 500, 1000 and no-limit row options", async () => {
  const now = new Date(2026, 5, 1, 9, 30, 0);
  // "today" starts at local midnight; "24h" reaches back a full day.
  assert.equal(windowMsFor("24h"), 24 * 60 * 60 * 1000);
  assert.equal(sinceFor("24h", now).getTime(), now.getTime() - 24 * 60 * 60 * 1000);
  assert.equal(sinceFor("today", now).getTime(), new Date(2026, 5, 1, 0, 0, 0).getTime());
  assert.equal(clampWindow("24h"), "24h");
  assert.equal(DEFAULT_WINDOW, "2h");

  assert.deepEqual(LIMITS, [25, 50, 100, 200, 500, 1000, UNLIMITED_LIMIT]);
  assert.equal(DEFAULT_LIMIT, 100);
  for (const value of [500, 1000, UNLIMITED_LIMIT]) {
    assert.equal(clampLimit(String(value)), value);
  }
  assert.equal(clampLimit(300), DEFAULT_LIMIT);
  // The list can never exceed the loaded cache.
  assert.equal(effectiveLimit(UNLIMITED_LIMIT), HISTORY_BUDGET);
  assert.equal(effectiveLimit(1000), 1000);
  assert.equal(effectiveLimit(100), 100);
  assert.equal(effectiveLimit("bad"), DEFAULT_LIMIT);

  // Stored prefs accept the new values and keep them through a round trip.
  const stored = parsePrefs(JSON.stringify({ window: "24h", limit: UNLIMITED_LIMIT }));
  assert.equal(stored.window, "24h");
  assert.equal(stored.limit, UNLIMITED_LIMIT);
  assert.equal(JSON.parse(serializePrefs(stored)).limit, UNLIMITED_LIMIT);
  assert.equal(parsePrefs(JSON.stringify({ limit: 1000 })).limit, 1000);

  // No limit: the list holds the whole loaded window, capped at the budget,
  // and the window selection queries with a rolling 24-hour boundary.
  const stamp = Date.now();
  const rows = Array.from({ length: 2300 }, (_, index) => ({
    id: `gid://axonhub/Request/${5000 - index}`, createdAt: new Date(stamp - index * 1000).toISOString(),
    updatedAt: new Date(stamp - index * 1000).toISOString(), status: "completed", userAgent: "codex/1",
  }));
  const calls = [];
  const harness = await dataHarness(async (query, vars) => {
    calls.push({ query, vars });
    if (query.includes("LiveHistory")) {
      const offset = Number(vars.after || 0);
      const page = rows.slice(offset, offset + vars.first);
      return connectionResponse(page, offset + page.length < rows.length, String(offset + page.length));
    }
    return connectionResponse([]);
  });
  try {
    harness.set({ limit: UNLIMITED_LIMIT, mode: "24h" });
    const before = Date.now();
    await harness.cycle();
    const since = Date.parse(calls.find((call) => call.query.includes("LiveHistory")).vars.since);
    assert.ok(Math.abs(before - 24 * 60 * 60 * 1000 - since) < 5000);
    assert.equal(harness.state().cache.length, HISTORY_BUDGET);
    assert.equal(harness.state().latestHistoryCount, HISTORY_BUDGET);
    assert.equal(harness.state().view.log.length, HISTORY_BUDGET);
    harness.set({ limit: 500 });
    await harness.cycle();
    assert.equal(harness.state().view.log.length, 500);
    // The flow graph still reads the whole loaded window.
    assert.equal(harness.state().flow.requests.length, HISTORY_BUDGET);
  } finally { harness.cleanup(); }

  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.match(appSource, /"24h": "过去 24 小时"/);
  assert.match(appSource, /count === UNLIMITED_LIMIT \? "不限"/);
  assert.match(appSource, /count === UNLIMITED_LIMIT \? "No limit"/);
});

test("the request list pages 250 loaded rows client-side and follows the selection", async () => {
  assert.deepEqual(PAGE_SIZES, [25, 50, 100]);
  assert.equal(DEFAULT_PAGE_SIZE, 50);
  assert.equal(clampPageSize("25"), 25);
  assert.equal(clampPageSize(40), 50);
  assert.equal(parsePrefs(JSON.stringify({ pageSize: 100 })).pageSize, 100);
  assert.equal(parsePrefs(JSON.stringify({ pageSize: "x" })).pageSize, 50);

  assert.deepEqual(pageWindow(250, { pageSize: 50 }), { pageIndex: 0, pageCount: 5, pageSize: 50, start: 0, end: 50, total: 250 });
  assert.equal(pageWindow(250, { pageSize: 50, pageIndex: 9 }).pageIndex, 4);
  assert.equal(pageWindow(250, { pageSize: 50, pageIndex: 9 }).end, 250);
  assert.equal(pageWindow(250, { pageSize: 50, pageIndex: -3 }).pageIndex, 0);
  assert.equal(pageWindow(250, { pageSize: 50, pageIndex: 0, anchorIndex: 173 }).pageIndex, 3);
  assert.equal(pageWindow(250, { pageSize: 25, anchorIndex: 249 }).pageIndex, 9);
  assert.equal(pageWindow(0, { pageSize: 50 }).pageCount, 1);
  assert.equal(pageWindow(0, { pageSize: 50 }).end, 0);

  const stamp = Date.now();
  const rows = Array.from({ length: 250 }, (_, index) => ({
    id: `gid://axonhub/Request/${1000 - index}`, createdAt: new Date(stamp - index * 1000).toISOString(),
    updatedAt: new Date(stamp - index * 1000).toISOString(), status: "completed", modelID: "glm-5.3",
    userAgent: index % 2 ? "codex/1" : "ZCode/1",
  }));
  const calls = [];
  const harness = await dataHarness(async (query, vars) => {
    calls.push(query);
    if (query.includes("LiveHistory")) {
      const offset = Number(vars.after || 0);
      const page = rows.slice(offset, offset + vars.first);
      return connectionResponse(page, offset + page.length < rows.length, String(offset + page.length));
    }
    if (query.includes("LiveExecutions") || query.includes("LiveRequestState")) {
      // Answer lookups so a selected row is not mistaken for a deleted one.
      const ids = new Set([...query.matchAll(/"(gid:\/\/axonhub\/Request\/\d+)"/g)].map((match) => match[1]));
      return connectionResponse(rows.filter((row) => ids.has(row.id)).map((row) => ({ ...row, executions: { edges: [] } })));
    }
    return connectionResponse([]);
  });
  const el = (id) => harness.elements.get(id);
  const listed = () => el("#log-wrap").children[0].children[1].children.map((row) => row.dataset.id);
  const click = (id) => el(id).fire("click");
  try {
    harness.set({ limit: 500 });
    await harness.cycle();
    assert.equal(harness.state().view.log.length, 250);
    // First page, newest first.
    assert.equal(el("#log-pager").hidden, false);
    assert.equal(el("#pager-page").textContent, "Page 1 of 5");
    assert.equal(el("#pager-info").textContent, "Showing 1-50 of 250");
    assert.deepEqual(listed(), rows.slice(0, 50).map((row) => row.id));
    assert.equal(el("#page-prev").disabled, true);
    assert.equal(el("#page-first").disabled, true);
    assert.equal(el("#page-next").disabled, false);

    click("#page-next");
    assert.equal(el("#pager-page").textContent, "Page 2 of 5");
    assert.deepEqual(listed(), rows.slice(50, 100).map((row) => row.id));
    click("#page-last");
    assert.equal(el("#pager-page").textContent, "Page 5 of 5");
    assert.equal(el("#pager-info").textContent, "Showing 201-250 of 250");
    assert.equal(listed().length, 50);
    assert.equal(el("#page-next").disabled, true);
    assert.equal(el("#page-last").disabled, true);
    click("#page-prev");
    assert.equal(el("#pager-page").textContent, "Page 4 of 5");
    // A poll keeps the current page.
    await harness.cycle();
    assert.equal(el("#pager-page").textContent, "Page 4 of 5");
    click("#page-first");
    assert.equal(el("#pager-page").textContent, "Page 1 of 5");

    // Page size: the first visible row stays on screen.
    click("#page-next");
    click("#page-next");
    el("#page-size").value = "25";
    el("#page-size").fire("change");
    assert.equal(el("#pager-page").textContent, "Page 5 of 10");
    assert.deepEqual(listed(), rows.slice(100, 125).map((row) => row.id));
    el("#page-size").value = "100";
    el("#page-size").fire("change");
    assert.equal(el("#pager-page").textContent, "Page 2 of 3");
    assert.equal(listed().length, 100);
    el("#page-size").value = "50";
    el("#page-size").fire("change");

    // Selecting a row on another page jumps to it.
    click("#page-first");
    harness.set({ selectedId: rows[173].id });
    assert.equal(el("#pager-page").textContent, "Page 4 of 5");
    assert.ok(listed().includes(rows[173].id));
    // Turning the page by hand detaches from the selection until it changes.
    click("#page-prev");
    assert.equal(el("#pager-page").textContent, "Page 3 of 5");
    await harness.cycle();
    assert.equal(el("#pager-page").textContent, "Page 3 of 5");
    harness.set({ selectedId: rows[230].id });
    assert.equal(el("#pager-page").textContent, "Page 5 of 5");
    harness.set({ selectedId: "" });

    // A focus filters first, then pages, and starts again on page 1.
    click("#page-first");
    click("#page-next");
    const client = harness.state().flow.flow.columns.clients.find((node) => node.rawId === "codex");
    harness.focusNode(client.id);
    assert.match(el("#log-hint").textContent, /125 rows/);
    assert.equal(el("#pager-page").textContent, "Page 1 of 3");
    assert.equal(el("#pager-info").textContent, "Showing 1-50 of 125");
    const codexRows = rows.filter((row) => row.userAgent === "codex/1");
    assert.deepEqual(listed(), codexRows.slice(0, 50).map((row) => row.id));
    // A selection inside the focus jumps to its page of the filtered list.
    harness.set({ selectedId: codexRows[110].id });
    assert.equal(el("#pager-page").textContent, "Page 3 of 3");
    assert.ok(listed().includes(codexRows[110].id));
    harness.clearFocus();
    harness.clearFocus();
    assert.equal(el("#pager-page").textContent, "Page 1 of 5");
  } finally { harness.cleanup(); }

  const html = readFileSync(new URL("./ui/live/index.html", import.meta.url), "utf8");
  const panel = html.slice(html.indexOf('id="log-panel"'), html.indexOf('id="empty"'));
  assert.ok(panel.indexOf('id="log-wrap"') < panel.indexOf('id="log-pager"'));
  for (const id of ["page-size", "page-first", "page-prev", "page-next", "page-last", "pager-page", "pager-info"]) {
    assert.ok(panel.includes(`id="${id}"`), id);
  }
  const appSource = readFileSync(new URL("./ui/live/app.js", import.meta.url), "utf8");
  assert.match(appSource, /pageOf: \(current, total\) => `第 \$\{current\} \/ \$\{total\} 页`/);
  assert.match(appSource, /pageSize: "每页"/);
});
