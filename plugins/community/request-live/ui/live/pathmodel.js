// Pure path model for the six-column live view:
// client -> request model -> API key -> AxonHub -> channel -> executed model.
// Every request becomes one complete path; requests sharing a path aggregate
// into one record. The layer is additive: the four-column stage in format.js
// keeps working until the render layer switches over.
//
// Input contract (six-column render layer):
// - `requests` must be mapRequest DTOs from query.js, not raw GraphQL nodes:
//   `usage` is an aggregated object or null and `executions` is an array.
//   Raw nodes are rejected because normalize() cannot turn an executions
//   connection into attempts.
// - **Callers must dedupe by id before calling.** The defensive dedupe below
//   prefers the copy that carries usage, so it can replace a newer terminal
//   snapshot with an older one. Merge latestRequests + historyCache by id and
//   pick the authoritative copy by updatedAt first, then pass exactly one copy
//   per id; the internal guard only prevents double billing.
// - `updatedAt` is not an immutable completion timestamp: a streaming request
//   can be marked terminal before its chunks are saved, so later polls may
//   refresh it. Buckets therefore describe "most recent activity", not an
//   exact completion instant (updatedAt, then last attempt, then createdAt).
// - `failedAttempts` is a loaded sample, not a failure total: executions only
//   exist for looked-up requests and cover at most the newest eight attempts.
//
// Identity rules (why keys are tuples, not joined strings):
// - Path keys and edge keys are JSON tuple encodings, so a value containing
//   "|" can never collide with a different tuple.
// - Node ids are typed identities: `["<column>", "<rawId>"]` for real nodes and
//   `["other", "<column>"]` for the synthetic aggregate, so a real model named
//   "other:reqModels" cannot collide with the "other" node.
//
// No DOM, no bridge, no clock access. Callers pass `now` explicitly.

import { compareAttemptOrder, finalChannelOf, normalize } from "./format.js";

export const DONE_RECENT_MS = 30 * 60 * 1000;

// Soft caps keep the normal view compact. Active nodes are exempt from these
// caps, but not from the hard ceiling below: a busy window must not grow one
// card per path forever. When the ceiling is reached, the busiest active nodes
// win and the rest join the synthetic "other" node.
export const DEFAULT_CAPS = Object.freeze({
  clients: 6,
  reqModels: 8,
  keys: 8,
  channels: 10,
  exeModels: 8,
});

export const HARD_CAPS = Object.freeze({
  clients: 12,
  reqModels: 16,
  keys: 16,
  channels: 20,
  exeModels: 16,
});

export const PATH_BUDGET = 200;

export const NO_KEY = "none";
export const NO_CHANNEL = "none";
export const HUB = "hub";

export const FLOW_PAIRS = [
  "client-reqmodel",
  "reqmodel-key",
  "key-hub",
  "hub-channel",
  "channel-exemodel",
];

// Column descriptors shared by node building, edge remapping and focus.
// `path` is the field on a path record, `namePath` the display name field.
export const FLOW_COLUMNS = [
  { key: "clients", column: "client", path: "client", namePath: "clientName", huePath: "clientHue" },
  { key: "reqModels", column: "reqModel", path: "reqModel", namePath: "reqModel" },
  { key: "keys", column: "key", path: "keyId", namePath: "keyName" },
  { key: "channels", column: "channel", path: "channel", namePath: "channelName" },
  { key: "exeModels", column: "exeModel", path: "exeModel", namePath: "exeModel" },
];

const PAIR_ENDS = {
  "client-reqmodel": ["clients", "reqModels"],
  "reqmodel-key": ["reqModels", "keys"],
  "key-hub": ["keys", "hub"],
  "hub-channel": ["hub", "channels"],
  "channel-exemodel": ["channels", "exeModels"],
};

const FALLBACK_NAMES = {
  client: "未知客户端",
  reqModel: "未知模型",
  key: "未知密钥",
  channel: "未分配",
  exeModel: "未知模型",
};

const OTHER_LABEL = (count) => `其他 ${count} 个`;

// A node id is a typed tuple: ["client", "cursor"] or ["other", "channels"].
export function nodeIdOf(column, rawId) {
  return JSON.stringify([column, String(rawId == null ? "" : rawId)]);
}

export function otherNodeId(column) {
  return JSON.stringify(["other", column]);
}

function toTime(value) {
  if (value instanceof Date) return value.getTime();
  if (typeof value === "number") return value;
  if (value == null || value === "") return NaN;
  return new Date(value).getTime();
}

function numberOrNull(value) {
  if (value == null || value === "") return null;
  const number = Number(value);
  return Number.isFinite(number) ? number : null;
}

// The path key is identity only: client, request model, key id, channel id and
// executed model id. traceID deliberately stays out of it so separate
// conversations on the same route still aggregate into one path.
function pathKeyOf(parts) {
  return JSON.stringify([parts.client, parts.reqModel, parts.keyId, parts.channel, parts.exeModel]
    .map((value) => String(value == null ? "" : value)));
}

function attemptsOf(entry) {
  const list = Array.isArray(entry.executions) ? entry.executions.filter(Boolean) : [];
  return list.map((execution) => {
    const channelId = (execution.channel && execution.channel.id) || execution.channelID || "";
    const channelName = (execution.channel && execution.channel.name)
      || execution.channelName
      || channelId;
    return {
      id: execution.id,
      createdAt: execution.createdAt,
      time: toTime(execution.createdAt),
      status: String(execution.status || "").toLowerCase(),
      modelID: execution.modelID || "",
      channelId,
      channelName,
    };
  }).sort((left, right) => compareAttemptOrder(
    left.createdAt,
    left.id,
    right.createdAt,
    right.id,
  ));
}

// A finished request buckets by its most recent activity. updatedAt is the
// best available signal; the newest attempt and the creation time are
// fallbacks when it is absent.
function doneTimeOf(entry, updatedAt, attempts) {
  if (Number.isFinite(updatedAt)) return updatedAt;
  if (attempts.length && Number.isFinite(attempts[attempts.length - 1].time)) {
    return attempts[attempts.length - 1].time;
  }
  return entry.time;
}

function bucketOf(status, doneTime, nowMs, doneRecentMs) {
  if (status === "pending" || status === "processing" || status === "stale") return "live";
  const age = Number.isFinite(nowMs) && Number.isFinite(doneTime) ? nowMs - doneTime : NaN;
  return Number.isFinite(age) && age < doneRecentMs ? "doneRecent" : "older";
}

function isRequestDto(request) {
  if (Object.prototype.hasOwnProperty.call(request, "usageLogs")) return false;
  if (request.executions != null && !Array.isArray(request.executions)) return false;
  return true;
}

function assertRequestDto(request) {
  if (isRequestDto(request)) return;
  const id = request && request.id ? request.id : "(no id)";
  throw new TypeError(`buildPaths expects mapRequest DTOs; request ${id} is a raw GraphQL node`);
}

// Duplicate ids would double-count cost, so keep one copy per id. A copy that
// carries usage wins over one that does not.
function dedupeRequests(requests) {
  const byId = new Map();
  for (const request of Array.isArray(requests) ? requests : []) {
    if (!request || !request.id) continue;
    assertRequestDto(request);
    const previous = byId.get(request.id);
    if (!previous || (!previous.usage && request.usage)) byId.set(request.id, request);
  }
  return [...byId.values()];
}

function blankPath(key, facts) {
  return {
    key,
    client: facts.client,
    clientName: facts.clientName,
    clientHue: facts.clientHue,
    reqModel: facts.reqModel,
    keyId: facts.keyId,
    keyName: facts.keyName,
    channel: facts.channel,
    channelName: facts.channelName,
    exeModel: facts.exeModel,
    live: 0,
    doneRecent: 0,
    older: 0,
    stale: 0,
    failed: 0,
    total: 0,
    cost: 0,
    tokens: 0,
    costComplete: true,
    failedAttempts: [],
    failedAttemptCount: 0,
    failedChannels: [],
    traces: [],
    traceCount: 0,
    requests: [],
    firstSeenAt: Infinity,
    lastSeenAt: -Infinity,
  };
}

function addFailedAttempt(path, attempt) {
  const channelId = attempt.channelId || NO_CHANNEL;
  path.failedAttempts.push({
    channel: channelId,
    channelName: attempt.channelName || "",
    modelID: attempt.modelID,
    status: attempt.status,
  });
  path.failedAttemptCount = path.failedAttempts.length;
  if (!path.failedChannels.some((item) => item.channel === channelId)) {
    path.failedChannels.push({
      channel: channelId,
      channelName: attempt.channelName || "",
    });
  }
}

export function buildPaths(requests, options = {}) {
  const nowMs = toTime(options.now);
  const doneRecentMs = Number.isFinite(options.doneRecentMs) && options.doneRecentMs >= 0
    ? options.doneRecentMs
    : DONE_RECENT_MS;
  const paths = new Map();
  // Name completion is observed separately from request activity: a newer
  // request may arrive with an earlier createdAt than a previous attempt.
  const keyNameAt = new WeakMap();
  const channelNameAt = new WeakMap();

  for (const request of dedupeRequests(requests)) {
    const entry = normalize(request);
    const updatedAt = toTime(request.updatedAt);
    const attempts = attemptsOf(entry);
    const latest = attempts.length ? attempts[attempts.length - 1] : null;

    // Executed model: usage wins, then the last attempt, then the request.
    const usage = entry.usage || null;
    const usageModel = usage && usage.modelID ? usage.modelID : "";
    const exeModel = usageModel || (latest && latest.modelID) || entry.modelID || "";

    // Final channel follows the last attempt; a request with no executions
    // (or a last attempt without a channel) keeps the parent channel. The
    // same function names the channel in the log rows.
    const final = finalChannelOf(entry);
    const channel = final ? final.id : NO_CHANNEL;
    const channelName = final ? final.name : "";

    const keyId = entry.apiKey && entry.apiKey.id ? entry.apiKey.id : NO_KEY;
    const keyName = entry.apiKey ? (entry.apiKey.name || "") : "";

    const facts = {
      client: entry.client.id,
      clientName: entry.client.name,
      clientHue: entry.client.hue,
      reqModel: entry.modelID || "",
      keyId,
      keyName,
      channel,
      channelName,
      exeModel,
    };
    const key = pathKeyOf(facts);
    let path = paths.get(key);
    if (!path) {
      path = blankPath(key, facts);
      paths.set(key, path);
    }

    // Later observations may carry names that were missing earlier.
    const observedAt = Number.isFinite(entry.time) ? entry.time : path.lastSeenAt;
    if (keyName) {
      const at = keyNameAt.get(path);
      if (at === undefined || observedAt >= at) {
        path.keyName = keyName;
        keyNameAt.set(path, observedAt);
      }
    }
    if (channelName) {
      const at = channelNameAt.get(path);
      if (at === undefined || observedAt >= at) {
        path.channelName = channelName;
        channelNameAt.set(path, observedAt);
      }
    }

    const bucket = bucketOf(entry.status, doneTimeOf(entry, updatedAt, attempts), nowMs, doneRecentMs);
    path[bucket] += 1;
    if (entry.status === "stale") path.stale += 1;
    if (entry.status === "failed" || entry.status === "canceled") path.failed += 1;

    const cost = usage ? numberOrNull(usage.totalCost) : null;
    const tokens = usage ? numberOrNull(usage.totalTokens) : null;
    if (cost != null) path.cost += cost;
    if (tokens != null) path.tokens += tokens;
    // Cost completeness is its own signal: it requires a complete sample and
    // a readable price on every sampled log. It must not be inferred from
    // `usage.complete`, which only describes log sampling.
    if (!usage || usage.costComplete !== true || cost == null) path.costComplete = false;

    for (const attempt of attempts) {
      if (attempt.status === "failed" || attempt.status === "canceled") addFailedAttempt(path, attempt);
    }
    if (entry.traceID && !path.traces.includes(entry.traceID)) {
      path.traces.push(entry.traceID);
    }
    path.traceCount = path.traces.length;
    path.requests.push(entry.id);
    path.firstSeenAt = Math.min(path.firstSeenAt, Number.isFinite(entry.time) ? entry.time : Infinity);
    const seen = [entry.time, updatedAt, ...attempts.map((attempt) => attempt.time)]
      .filter((value) => Number.isFinite(value));
    if (seen.length) path.lastSeenAt = Math.max(path.lastSeenAt, ...seen);
  }

  const list = [...paths.values()];
  for (const path of list) {
    path.firstSeenAt = Number.isFinite(path.firstSeenAt) ? path.firstSeenAt : 0;
    path.lastSeenAt = Number.isFinite(path.lastSeenAt) ? path.lastSeenAt : path.firstSeenAt;
    path.total = path.live + path.doneRecent + path.older;
  }
  return list.sort((left, right) => left.firstSeenAt - right.firstSeenAt
    || left.key.localeCompare(right.key));
}

function blankNode(column, rawId, name, hue) {
  return {
    id: nodeIdOf(column, rawId),
    rawId,
    column,
    name,
    ...(hue ? { hue } : {}),
    live: 0,
    doneRecent: 0,
    older: 0,
    stale: 0,
    failed: 0,
    requests: 0,
    cost: 0,
    tokens: 0,
    costComplete: true,
    pathKeys: [],
    // Distinct traceIDs across the requests behind this node. A traceID is a
    // conversation, so a count of two or more means the node mixes sessions.
    traces: [],
    traceCount: 0,
    firstSeenAt: Infinity,
    lastSeenAt: -Infinity,
  };
}

function addTraces(node, traces) {
  for (const id of Array.isArray(traces) ? traces : []) {
    if (id && !node.traces.includes(id)) node.traces.push(id);
  }
  node.traceCount = node.traces.length;
}

function addPathToNode(node, path) {
  node.live += path.live;
  node.doneRecent += path.doneRecent;
  node.older += path.older;
  node.stale += path.stale;
  node.failed += path.failed;
  node.requests += path.requests.length;
  node.cost += path.cost;
  node.tokens += path.tokens;
  node.costComplete = node.costComplete && path.costComplete;
  node.pathKeys.push(path.key);
  addTraces(node, path.traces);
  node.firstSeenAt = Math.min(node.firstSeenAt, path.firstSeenAt);
  node.lastSeenAt = Math.max(node.lastSeenAt, path.lastSeenAt);
}

function mergeNodes(target, node) {
  target.live += node.live;
  target.doneRecent += node.doneRecent;
  target.older += node.older;
  target.stale += node.stale;
  target.failed += node.failed;
  target.requests += node.requests;
  target.cost += node.cost;
  target.tokens += node.tokens;
  target.costComplete = target.costComplete && node.costComplete;
  target.pathKeys.push(...node.pathKeys);
  addTraces(target, node.traces);
  target.firstSeenAt = Math.min(target.firstSeenAt, node.firstSeenAt);
  target.lastSeenAt = Math.max(target.lastSeenAt, node.lastSeenAt);
}

function finalizeNode(node) {
  node.firstSeenAt = Number.isFinite(node.firstSeenAt) ? node.firstSeenAt : 0;
  node.lastSeenAt = Number.isFinite(node.lastSeenAt) ? node.lastSeenAt : node.firstSeenAt;
  node.total = node.live + node.doneRecent + node.older;
  return node;
}

function nodeNameOf(spec, path) {
  const raw = path[spec.namePath] || "";
  return raw || FALLBACK_NAMES[spec.column] || spec.column;
}

function nodesForColumn(spec, paths) {
  const nodes = new Map();
  for (const path of paths) {
    const rawId = path[spec.path] || "";
    let node = nodes.get(rawId);
    if (!node) {
      node = blankNode(spec.column, rawId, nodeNameOf(spec, path), path[spec.huePath]);
      nodes.set(rawId, node);
    }
    addPathToNode(node, path);
  }
  return [...nodes.values()].map(finalizeNode);
}

// Order is sticky. Cached ids keep their slots; only ids seen for the first
// time are appended, sorted by their first appearance in the window. Volume
// never reorders a column, so a node cannot jump while the user is watching.
function orderNodes(nodes, cached) {
  const remaining = new Map(nodes.map((node) => [node.id, node]));
  const ordered = [];
  for (const id of Array.isArray(cached) ? cached : []) {
    const node = remaining.get(id);
    if (!node) continue;
    ordered.push(node);
    remaining.delete(id);
  }
  const fresh = [...remaining.values()].sort((left, right) => left.firstSeenAt - right.firstSeenAt
    || String(left.id).localeCompare(String(right.id)));
  return ordered.concat(fresh);
}

// keepIds accepts every shape the render layer may hold: a typed node id
// (["channel","c0"]), a "column:rawId" token, a plain raw id, a { column, id }
// object, or a full node object from buildFlowNodes.
function keepSetOf(keepIds) {
  const scoped = new Set();
  const bare = new Set();
  const aliases = new Map();
  for (const spec of FLOW_COLUMNS) {
    aliases.set(spec.column.toLowerCase(), spec.column);
    aliases.set(spec.key.toLowerCase(), spec.column);
  }
  const addScoped = (column, rawId) => {
    if (rawId != null) scoped.add(`${column}:${rawId}`);
  };
  const addString = (value) => {
    const typed = parseTypedId(value);
    if (typed) {
      addScoped(typed.column, typed.id);
      return;
    }
    const cut = value.indexOf(":");
    const prefix = cut === -1 ? "" : value.slice(0, cut).toLowerCase();
    const column = aliases.get(prefix);
    if (column) addScoped(column, value.slice(cut + 1));
    else bare.add(value);
  };
  const add = (entry) => {
    if (typeof entry === "string") {
      if (entry) addString(entry);
      return;
    }
    if (!entry || typeof entry !== "object") return;
    let column = aliases.get(String(entry.column || entry.kind || entry.type || "").toLowerCase()) || "";
    let raw = entry.rawId;
    if (raw == null && entry.id != null) {
      const typed = parseTypedId(entry.id);
      if (typed) {
        if (!column) column = typed.column;
        raw = typed.id;
      } else {
        raw = entry.id;
      }
    }
    if (column && raw != null) addScoped(column, raw);
    else if (raw != null) bare.add(String(raw));
  };
  for (const entry of Array.isArray(keepIds) ? keepIds : []) add(entry);
  return { scoped, bare };
}

function isKept(keep, column, rawId) {
  return keep.scoped.has(`${column}:${rawId}`) || keep.bare.has(rawId);
}

function nodePriority(node, keep) {
  const pinned = isKept(keep, node.column, node.rawId) ? 1 : 0;
  const active = node.live > 0 ? 1 : 0;
  // Keep explicit focus/selection first, then preserve the active nodes carrying
  // the most traffic. Historical nodes still use the soft-cap ranking below.
  return [pinned, active, node.total, node.live, node.lastSeenAt, String(node.id)];
}

function compareNodePriority(left, right, keep) {
  const a = nodePriority(left, keep);
  const b = nodePriority(right, keep);
  for (let index = 0; index < a.length - 1; index += 1) {
    if (a[index] !== b[index]) return b[index] - a[index];
  }
  return String(a.at(-1)).localeCompare(String(b.at(-1)));
}

function trimColumn(nodes, spec, limit, keep, hardLimit) {
  const cap = Number.isFinite(limit) && limit >= 0 ? Math.floor(limit) : nodes.length;
  const ceiling = Number.isFinite(hardLimit) && hardLimit > 0 ? Math.floor(hardLimit) : Infinity;
  if (nodes.length <= cap && nodes.length <= ceiling) {
    return { shown: nodes, trimmed: [], remap: new Map(), other: null };
  }
  const exempt = [];
  const rest = [];
  for (const node of nodes) {
    if (node.live > 0 || isKept(keep, spec.column, node.rawId)) exempt.push(node);
    else rest.push(node);
  }

  // The old active-node exemption is deliberately bounded. The ceiling counts
  // the "other" card too; an exactly-full column needs no aggregate card yet.
  const room = Math.max(0, cap - exempt.length);
  const ranked = [...rest].sort((left, right) => right.lastSeenAt - left.lastSeenAt
    || right.total - left.total
    || String(left.id).localeCompare(String(right.id)));
  let candidates = [...exempt, ...ranked.slice(0, room)];
  if (candidates.length > ceiling || (candidates.length === ceiling && candidates.length < nodes.length)) {
    candidates = candidates.sort((left, right) => compareNodePriority(left, right, keep))
      .slice(0, Math.max(0, ceiling - 1));
  }
  const kept = new Set(candidates.map((node) => node.id));
  const shown = nodes.filter((node) => kept.has(node.id));
  const trimmed = nodes.filter((node) => !kept.has(node.id));
  const remap = new Map();
  let other = null;
  if (trimmed.length) {
    other = blankNode(spec.column, null, OTHER_LABEL(trimmed.length));
    other.id = otherNodeId(spec.column);
    other.synthetic = true;
    other.hiddenCount = trimmed.length;
    for (const node of trimmed) {
      mergeNodes(other, node);
      remap.set(node.id, other.id);
    }
    finalizeNode(other);
    shown.push(other);
  }
  return { shown, trimmed, remap, other };
}

function edgeAccumulator(pair, from, to) {
  return {
    pair,
    from,
    to,
    live: 0,
    doneRecent: 0,
    older: 0,
    stale: 0,
    total: 0,
    failed: 0,
    cost: 0,
    tokens: 0,
    costComplete: true,
    paths: [],
    dominantModel: "",
    firstSeenAt: Infinity,
    lastSeenAt: -Infinity,
    models: new Map(),
  };
}

function addPathToEdge(edge, path) {
  edge.live += path.live;
  edge.doneRecent += path.doneRecent;
  edge.older += path.older;
  edge.stale += path.stale;
  edge.failed += path.failed;
  edge.cost += path.cost;
  edge.tokens += path.tokens;
  edge.costComplete = edge.costComplete && path.costComplete;
  edge.paths.push(path.key);
  edge.firstSeenAt = Math.min(edge.firstSeenAt, path.firstSeenAt);
  edge.lastSeenAt = Math.max(edge.lastSeenAt, path.lastSeenAt);
  const model = path.reqModel || "";
  edge.models.set(model, (edge.models.get(model) || 0) + path.total);
}

function finishEdge(edge) {
  let best = "";
  let bestCount = -1;
  for (const [model, count] of edge.models) {
    if (count > bestCount || (count === bestCount && model.localeCompare(best) < 0)) {
      best = model;
      bestCount = count;
    }
  }
  edge.dominantModel = best;
  delete edge.models;
  edge.total = edge.live + edge.doneRecent + edge.older;
  edge.firstSeenAt = Number.isFinite(edge.firstSeenAt) ? edge.firstSeenAt : 0;
  edge.lastSeenAt = Number.isFinite(edge.lastSeenAt) ? edge.lastSeenAt : edge.firstSeenAt;
  return edge;
}

export function buildFlowNodes(paths, options = {}) {
  const list = (Array.isArray(paths) ? paths : []).filter(Boolean);
  const caps = { ...DEFAULT_CAPS, ...(options.caps || {}) };
  const keep = keepSetOf(options.keepIds);
  const order = options.order || {};
  const columns = {};
  const fullColumns = {};
  const displayMaps = new Map();
  const remaps = new Map();
  const fullCounts = {};

  for (const spec of FLOW_COLUMNS) {
    const nodes = orderNodes(nodesForColumn(spec, list), order[spec.key]);
    fullColumns[spec.key] = nodes;
    const result = trimColumn(nodes, spec, caps[spec.key], keep, HARD_CAPS[spec.key]);
    columns[spec.key] = result.shown;
    displayMaps.set(spec.key, new Map(result.shown.map((node, index) => [node.id, index])));
    remaps.set(spec.key, result.remap);
    fullCounts[spec.key] = nodes.length;
  }

  const trimmed = {};
  for (const spec of FLOW_COLUMNS) {
    const other = columns[spec.key].find((node) => node.synthetic);
    trimmed[spec.key] = other ? other.hiddenCount : 0;
  }

  const mapId = (specKey, column, rawId) => {
    const remap = remaps.get(specKey);
    const id = nodeIdOf(column, rawId);
    return remap && remap.has(id) ? remap.get(id) : id;
  };

  const edges = new Map();
  for (const path of list) {
    const ends = [
      ["client-reqmodel", mapId("clients", "client", path.client), mapId("reqModels", "reqModel", path.reqModel)],
      ["reqmodel-key", mapId("reqModels", "reqModel", path.reqModel), mapId("keys", "key", path.keyId)],
      ["key-hub", mapId("keys", "key", path.keyId), HUB],
      ["hub-channel", HUB, mapId("channels", "channel", path.channel)],
      ["channel-exemodel", mapId("channels", "channel", path.channel), mapId("exeModels", "exeModel", path.exeModel)],
    ];
    for (const [pair, from, to] of ends) {
      const edgeKey = JSON.stringify([pair, from, to]);
      let edge = edges.get(edgeKey);
      if (!edge) {
        edge = edgeAccumulator(pair, from, to);
        edges.set(edgeKey, edge);
      }
      addPathToEdge(edge, path);
    }
  }

  const hubIndex = new Map([[HUB, 0]]);
  const pairRank = new Map(FLOW_PAIRS.map((pair, index) => [pair, index]));
  const rankOf = (pair, side, id) => {
    const specKey = PAIR_ENDS[pair][side];
    const map = specKey === "hub" ? hubIndex : displayMaps.get(specKey);
    const index = map ? map.get(id) : undefined;
    return Number.isFinite(index) ? index : Number.MAX_SAFE_INTEGER;
  };
  const edgeList = [...edges.values()].map(finishEdge).sort((left, right) => {
    const pairDelta = pairRank.get(left.pair) - pairRank.get(right.pair);
    if (pairDelta) return pairDelta;
    const fromDelta = rankOf(left.pair, 0, left.from) - rankOf(right.pair, 0, right.from);
    if (fromDelta) return fromDelta;
    return rankOf(left.pair, 1, left.to) - rankOf(right.pair, 1, right.to)
      || String(left.from).localeCompare(String(right.from))
      || String(left.to).localeCompare(String(right.to));
  });

  const pathCount = list.length;
  const stats = {
    pathCount,
    totalRequests: list.reduce((sum, path) => sum + path.requests.length, 0),
    totalLive: list.reduce((sum, path) => sum + path.live, 0),
    totalDoneRecent: list.reduce((sum, path) => sum + path.doneRecent, 0),
    totalOlder: list.reduce((sum, path) => sum + path.older, 0),
    totalFailed: list.reduce((sum, path) => sum + path.failed, 0),
    totalCost: list.reduce((sum, path) => sum + path.cost, 0),
    totalTokens: list.reduce((sum, path) => sum + path.tokens, 0),
    costComplete: pathCount > 0 && list.every((path) => path.costComplete),
    counts: { ...fullCounts },
    trimmed,
  };

  // Full pre-trim order for the next round, so a node coming back from the
  // "other" bucket keeps its old slot instead of jumping.
  const nextOrder = {};
  for (const spec of FLOW_COLUMNS) {
    nextOrder[spec.key] = fullColumns[spec.key].map((node) => node.id);
  }

  return { columns, edges: edgeList, stats, order: nextOrder };
}

function resolveColumn(value) {
  const text = String(value || "").trim().toLowerCase().replace(/[\s_-]/g, "");
  if (!text) return "";
  const map = {
    client: "client",
    clients: "client",
    reqmodel: "reqModel",
    reqmodels: "reqModel",
    model: "reqModel",
    models: "reqModel",
    requestmodel: "reqModel",
    key: "key",
    keys: "key",
    apikey: "key",
    apikeys: "key",
    channel: "channel",
    channels: "channel",
    exemodel: "exeModel",
    exemodels: "exeModel",
    executedmodel: "exeModel",
    upstreammodel: "exeModel",
  };
  return map[text] || "";
}

// Typed node ids are JSON tuples; parse them back so a focused node object can
// also be addressed by its node id string.
function parseTypedId(value) {
  const text = String(value == null ? "" : value);
  if (!text.startsWith("[")) return null;
  try {
    const tuple = JSON.parse(text);
    if (!Array.isArray(tuple) || tuple.length !== 2) return null;
    const column = resolveColumn(tuple[0]);
    if (!column) return null;
    return { column, id: String(tuple[1] == null ? "" : tuple[1]) };
  } catch (error) {
    return null;
  }
}

function resolveFocus(focusNode) {
  if (typeof focusNode === "string") {
    const typed = parseTypedId(focusNode);
    if (typed) return typed;
    const cut = focusNode.indexOf(":");
    if (cut === -1) return null;
    const column = resolveColumn(focusNode.slice(0, cut));
    const id = focusNode.slice(cut + 1);
    return column && id ? { column, id } : null;
  }
  if (!focusNode || typeof focusNode !== "object") return null;
  const column = resolveColumn(focusNode.column || focusNode.kind || focusNode.type);
  if (!column) return null;
  const hasRawId = Object.prototype.hasOwnProperty.call(focusNode, "rawId");
  const hasId = Object.prototype.hasOwnProperty.call(focusNode, "id");
  const raw = hasRawId ? focusNode.rawId : (hasId ? focusNode.id : (focusNode.name ?? focusNode.value));
  // An empty id is a valid identity for the unknown model buckets.
  if (raw == null) return null;
  let id = String(raw);
  const typed = parseTypedId(id);
  if (typed && typed.column === column) {
    id = typed.id;
  } else {
    const prefixed = id.match(/^(client|reqmodel|key|channel|exemodel):(.+)$/i);
    if (prefixed && resolveColumn(prefixed[1]) === column) id = prefixed[2];
  }
  return { column, id };
}

// Highlight set for one node, computed from complete paths. Two paths that
// merely converge on the same node are not treated as connected: only paths
// that actually pass through the focused node are returned.
//
// A node object from buildFlowNodes carries `pathKeys`, which makes synthetic
// nodes ("其他 N 个") and the unknown-model bucket focusable too. A channel
// focus matches the final channel; failed attempts stay in `failedChannels`
// and are rendered as their own anomaly marker.
export function focusPathSet(paths, focusNode) {
  const list = (Array.isArray(paths) ? paths : []).filter(Boolean);
  const set = new Set();
  if (focusNode && typeof focusNode === "object" && Array.isArray(focusNode.pathKeys)) {
    const known = new Set(list.map((path) => path.key).filter(Boolean));
    for (const key of focusNode.pathKeys) if (known.has(key)) set.add(key);
    return set;
  }
  const focus = resolveFocus(focusNode);
  if (!focus) return set;
  for (const path of list) {
    if (!path || !path.key) continue;
    let hit = false;
    if (focus.column === "client") hit = path.client === focus.id;
    else if (focus.column === "reqModel") hit = path.reqModel === focus.id;
    else if (focus.column === "key") hit = path.keyId === focus.id;
    else if (focus.column === "channel") hit = path.channel === focus.id;
    else if (focus.column === "exeModel") hit = path.exeModel === focus.id;
    if (hit) set.add(path.key);
  }
  return set;
}
