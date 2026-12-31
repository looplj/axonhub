// Pure render model for the six-column flow view. It sits between the path
// model (pathmodel.js) and the DOM painter in app.js: colors, stroke widths,
// aging layers, port stacking, input merging and focus filtering live here so
// they can be tested without a browser.
//
// No DOM, no bridge, no clock access.

import { compareTimestamps, identifyClient, isLiveStatus } from "./format.js";
import { FLOW_COLUMNS, PATH_BUDGET, nodeIdOf, otherNodeId } from "./pathmodel.js";

export const OLDER_HUE = "#8a919c";
export const STALE_HUE = "#6b7280";
export const FAIL_HUE = "#dc2626";
export const AGGREGATE_WIDTH = 1.2;
export const AGGREGATE_DASH = "3 4";
export const AGGREGATE_OPACITY = 0.45;
export const FLOW_DOT_REDUCE_THRESHOLD = 100;
export const FLOW_DOT_DISABLE_THRESHOLD = 300;
export const FLOW_DOT_REDUCED_PATH_CAP = 20;

// Topology mode keeps widths fixed: live work is a little heavier so it reads
// first, everything else shares one hairline.
export const TOPO_LIVE_WIDTH = 2.6;
export const TOPO_IDLE_WIDTH = 1.8;
// Volume modes scale by sqrt so one hot path cannot flatten every other one.
export const MIN_VOLUME_WIDTH = 1.4;
export const MAX_VOLUME_WIDTH = 9;

// Model families share a hue band, so related models read as one family and
// a glance at the colors tells which families are working. Variants inside a
// family shift hue and lightness slightly by a stable hash. Red stays reserved
// for failures, so no family sits near hue 0.
const FAMILIES = [
  { id: "deepseek", test: /deepseek|(^|[^a-z])ds([^a-z]|$)|ds-?flash/, h: 195, s: 78, l: 42 },
  { id: "swe", test: /swe|devin|windsurf|cognition/, h: 238, s: 68, l: 58 },
  { id: "kimi", test: /kimi|moonshot|(^|[^a-z])k[23]([^a-z0-9]|$)/, h: 32, s: 90, l: 47 },
  { id: "glm", test: /glm|zhipu|z-ai|(^|[^a-z])zai([^a-z]|$)/, h: 330, s: 72, l: 55 },
  { id: "claude", test: /claude|anthropic|opus|sonnet|haiku/, h: 168, s: 68, l: 36 },
  { id: "gpt", test: /gpt|openai|chatgpt|codex|(^|[^a-z])o[1-9]([^0-9]|$)/, h: 270, s: 66, l: 58 },
  { id: "gemini", test: /gemini|gemma/, h: 125, s: 52, l: 38 },
  { id: "qwen", test: /qwen|qwq|tongyi/, h: 48, s: 88, l: 40 },
  { id: "minimax", test: /minimax|abab/, h: 298, s: 55, l: 50 },
  { id: "grok", test: /grok|xai/, h: 214, s: 28, l: 46 },
  { id: "llama", test: /llama|mistral|mixtral/, h: 80, s: 55, l: 36 },
];

function hashOf(value) {
  let hash = 2166136261;
  const text = String(value == null ? "" : value);
  for (let index = 0; index < text.length; index += 1) {
    hash ^= text.charCodeAt(index);
    hash = Math.imul(hash, 16777619) >>> 0;
  }
  return hash >>> 0;
}

function hslToHex(h, s, l) {
  const hue = ((h % 360) + 360) % 360;
  const sat = Math.max(0, Math.min(100, s)) / 100;
  const light = Math.max(0, Math.min(100, l)) / 100;
  const chroma = (1 - Math.abs(2 * light - 1)) * sat;
  const x = chroma * (1 - Math.abs(((hue / 60) % 2) - 1));
  const m = light - chroma / 2;
  let rgb;
  if (hue < 60) rgb = [chroma, x, 0];
  else if (hue < 120) rgb = [x, chroma, 0];
  else if (hue < 180) rgb = [0, chroma, x];
  else if (hue < 240) rgb = [0, x, chroma];
  else if (hue < 300) rgb = [x, 0, chroma];
  else rgb = [chroma, 0, x];
  return `#${rgb.map((part) => Math.round((part + m) * 255).toString(16).padStart(2, "0")).join("")}`;
}

export function modelFamily(model) {
  const text = String(model == null ? "" : model).toLowerCase();
  if (!text) return "unknown";
  for (const family of FAMILIES) {
    if (family.test.test(text)) return family.id;
  }
  return "unknown";
}

export function modelHue(model) {
  const family = FAMILIES.find((item) => item.id === modelFamily(model));
  const hash = hashOf(String(model == null ? "" : model).toLowerCase());
  if (!family) {
    // Unknown models stay in a gray band; lightness still separates them.
    return hslToHex(215, 8 + (hash % 6), 44 + ((hash >>> 4) % 14));
  }
  const dh = ((hash % 21) - 10);
  const dl = (((hash >>> 8) % 11) - 5);
  return hslToHex(family.h + dh, family.s, family.l + dl);
}

function toTime(value) {
  if (value instanceof Date) return value.getTime();
  if (typeof value === "number") return value;
  if (value == null || value === "") return NaN;
  return new Date(value).getTime();
}

// Path input assembly. latestRequests, historyCache and visible stale copies
// overlap by id; exactly one copy per id goes to the path model (its own
// dedupe prefers usage, which may pick an older snapshot).
//
// Two questions are answered separately:
// 1. Which snapshot is authoritative? The newest updatedAt, compared with
//    sub-millisecond precision; on a tie a terminal status beats a live or
//    stale one (a request never leaves a terminal state); then the fresher
//    source (stale tracking > current list > cache).
// 2. Is a live status confirmed? Only when the id appears in the current list
//    or in stale tracking. Which source won step 1 does not matter: history
//    may return a newer processing snapshot than the in-flight list, and that
//    request is still confirmed. A live row that only the cache holds left
//    the in-flight list without being resolved, so it is not drawn.
//
// Fields the winner lacks are then filled from the other copies, independent
// of the order they arrived in: usage from the newest copy that has it, and
// executions only from a copy with the same status and updatedAt (a changed
// parent cannot vouch for attempts loaded against an older snapshot).
//
// Ids in `keep` (lingering completions) bypass the creation-window filter, so
// a long request does not vanish on completion.
const SOURCE_RANK = { cache: 0, latest: 1, stale: 2 };
const TERMINAL = new Set(["completed", "failed", "canceled"]);

function compareCopies(left, right) {
  return compareTimestamps(left.item.updatedAt, right.item.updatedAt)
    || (Number(TERMINAL.has(left.item.status)) - Number(TERMINAL.has(right.item.status)))
    || (SOURCE_RANK[left.source] - SOURCE_RANK[right.source]);
}

export function authoritativeCopy(copies) {
  const list = (Array.isArray(copies) ? copies : []).filter((copy) => copy && copy.item);
  if (!list.length) return null;
  let winner = list[0];
  for (const copy of list.slice(1)) {
    if (compareCopies(copy, winner) >= 0) winner = copy;
  }
  let item = winner.item;
  if (!item.usage) {
    const priced = list.filter((copy) => copy.item.usage)
      .sort((left, right) => compareCopies(right, left))[0];
    if (priced) item = { ...item, usage: priced.item.usage };
  }
  if (!Array.isArray(item.executions)) {
    const sameSnapshot = list.find((copy) => copy !== winner && Array.isArray(copy.item.executions)
      && copy.item.status === item.status && compareTimestamps(copy.item.updatedAt, item.updatedAt) === 0);
    if (sameSnapshot) {
      item = {
        ...item,
        executions: sameSnapshot.item.executions,
        executionTotalCount: sameSnapshot.item.executionTotalCount ?? null,
      };
    }
  }
  return { item, source: winner.source };
}

export function pathInputs({ latest, cache, stale, sinceMs, clientFilter, keep } = {}) {
  const copies = new Map();
  const confirmed = new Set();
  const offer = (list, source) => {
    for (const item of Array.isArray(list) ? list : []) {
      if (!item || !item.id) continue;
      if (!copies.has(item.id)) copies.set(item.id, []);
      copies.get(item.id).push({ item, source });
      if (source !== "cache") confirmed.add(item.id);
    }
  };
  offer(cache, "cache");
  offer(latest, "latest");
  offer(stale, "stale");

  const filter = clientFilter && clientFilter !== "all" ? clientFilter : "";
  const since = Number.isFinite(sinceMs) ? sinceMs : -Infinity;
  const kept = keep instanceof Set ? keep : new Set(keep || []);
  const out = [];
  for (const [id, list] of copies) {
    const { item } = authoritativeCopy(list);
    const live = isLiveStatus(item.status);
    if (live && !confirmed.has(id)) continue;
    const created = toTime(item.createdAt);
    const active = live || item.status === "stale" || kept.has(id);
    if (!active && !(Number.isFinite(created) && created >= since)) continue;
    if (filter && identifyClient(item.userAgent, item.source).id !== filter) continue;
    out.push(item);
  }
  return out;
}

export function activeCount(path) {
  return Math.max(0, (path && path.live ? path.live : 0) - (path && path.stale ? path.stale : 0));
}

// "Live only" leaves just the paths with work happening now.
export function visiblePaths(paths, { liveOnly = false } = {}) {
  const list = (Array.isArray(paths) ? paths : []).filter(Boolean);
  if (!liveOnly) return list;
  return list.filter((path) => path.live > 0);
}

// Width measure per mode. "Live only" only decides which paths are drawn; it
// never changes what a width means, so count and cost both stay window totals
// of the drawn paths whether history is shown or not.
export function pathMeasure(path, mode) {
  if (!path) return 0;
  if (mode === "cost") return Number.isFinite(path.cost) ? Math.max(0, path.cost) : 0;
  if (mode === "count") return path.total;
  return activeCount(path);
}

export function strokeWidth(mode, value, max, { live = false } = {}) {
  if (mode !== "count" && mode !== "cost") return live ? TOPO_LIVE_WIDTH : TOPO_IDLE_WIDTH;
  const top = Number.isFinite(max) && max > 0 ? max : 0;
  const amount = Number.isFinite(value) && value > 0 ? value : 0;
  if (!top || !amount) return MIN_VOLUME_WIDTH;
  const ratio = Math.min(1, amount / top);
  return MIN_VOLUME_WIDTH + (MAX_VOLUME_WIDTH - MIN_VOLUME_WIDTH) * Math.sqrt(ratio);
}

// Return widths only for drawn paths, but normalize against the pre-budget
// set so an overflowing high-volume path still anchors the count/cost scale.
export function pathWidths(paths, mode, scalePaths = paths) {
  const list = Array.isArray(paths) ? paths : [];
  const scale = Array.isArray(scalePaths) ? scalePaths : list;
  const max = scale.reduce((top, path) => Math.max(top, pathMeasure(path, mode)), 0);
  return new Map(list.map((path) => [path.key, strokeWidth(mode, pathMeasure(path, mode), max, { live: activeCount(path) > 0 })]));
}

// The budget limits only complete SVG paths. Node and edge statistics are built
// from the full path set in pathmodel.js, so this selection cannot change the
// numbers shown on cards or at the gateway.
export function selectBudgetPaths(paths, { budget = PATH_BUDGET, focusKeys, selectedKey = "" } = {}) {
  const list = (Array.isArray(paths) ? paths : []).filter(Boolean);
  const limit = Number.isFinite(budget) && budget >= 0 ? Math.floor(budget) : PATH_BUDGET;
  if (list.length <= limit) return { drawn: list, overflow: [], budget: limit };
  const focused = focusKeys instanceof Set ? focusKeys : new Set(focusKeys || []);
  const ranked = list.map((path, index) => ({ path, index })).sort((left, right) => {
    // A selected request remains visible even if a broad node focus already
    // contains more paths than the complete-path budget can hold.
    const selectedDelta = Number(left.path.key === selectedKey) - Number(right.path.key === selectedKey);
    if (selectedDelta) return -selectedDelta;
    const focusDelta = Number(focused.has(left.path.key)) - Number(focused.has(right.path.key));
    if (focusDelta) return -focusDelta;
    const liveDelta = Number(activeCount(left.path) > 0) - Number(activeCount(right.path) > 0);
    if (liveDelta) return -liveDelta;
    const volumeDelta = (right.path.total || 0) - (left.path.total || 0);
    if (volumeDelta) return volumeDelta;
    return left.index - right.index;
  });
  const drawnSet = new Set(ranked.slice(0, limit).map((item) => item.path.key));
  return {
    drawn: list.filter((path) => drawnSet.has(path.key)),
    overflow: list.filter((path) => !drawnSet.has(path.key)),
    budget: limit,
  };
}

// Overflow paths never become one synthetic end-to-end route. Each distinct
// adjacent-node pair gets its own gray segment, which avoids inventing a route
// between nodes that were never connected by one request.
export function aggregatePathSegments(paths, shownIds, compact = false) {
  const segments = new Map();
  for (const path of Array.isArray(paths) ? paths : []) {
    const ids = pathNodeIds(path, shownIds, compact);
    for (let index = 0; index < ids.length - 1; index += 1) {
      const from = ids[index];
      const to = ids[index + 1];
      if (!from || !to) continue;
      const key = JSON.stringify([index, from, to]);
      let segment = segments.get(key);
      if (!segment) {
        segment = {
          key: `aggregate:${key}`,
          segmentIndex: index,
          from,
          to,
          ids: [from, to],
          total: 0,
          live: 0,
          doneRecent: 0,
          older: 0,
          stale: 0,
        };
        segments.set(key, segment);
      }
      segment.total += path.total || 0;
      segment.live += path.live || 0;
      segment.doneRecent += path.doneRecent || 0;
      segment.older += path.older || 0;
      segment.stale += path.stale || 0;
    }
  }
  return [...segments.values()];
}

// Line layers for one path, bottom to top. Topology mode is the four-stage
// aging ladder (older gray, recent dashed color, live solid color, stale gray
// dots). Volume modes draw one colored band whose opacity does not decay with
// age, and add a thin solid line on top while work is in flight.
export function pathLayers(path, { mode = "topo", width, liveOnly = false } = {}) {
  if (!path) return [];
  const color = modelHue(path.reqModel);
  const active = activeCount(path);
  const w = Number.isFinite(width) ? width : strokeWidth(mode, 0, 0, { live: active > 0 });
  const layers = [];
  if (mode === "count" || mode === "cost") {
    // Nothing on a stale-only path is known to have finished or to be
    // running: draw it exactly like topology mode does, gray dots only.
    if (active === 0 && path.stale > 0 && !path.doneRecent && !path.older) {
      return [{ kind: "stale", color: STALE_HUE, width: 1.6, dash: "1.5 4", opacity: 0.85, flow: false }];
    }
    layers.push({ kind: "band", color, width: w, dash: "", opacity: 0.42, flow: false });
    if (path.stale > 0) layers.push({ kind: "stale", color: STALE_HUE, width: 1.4, dash: "1.5 4", opacity: 0.85, flow: false });
    if (active > 0) layers.push({ kind: "live", color, width: 1.6, dash: "", opacity: 0.95, flow: false });
    return layers;
  }
  if (!liveOnly && path.older > 0) {
    layers.push({ kind: "older", color: OLDER_HUE, width: Math.max(1, w * 0.6), dash: "3 4", opacity: 0.45, flow: false });
  }
  if (!liveOnly && path.doneRecent > 0) {
    layers.push({ kind: "recent", color, width: Math.max(1.4, w * 0.85), dash: "6 4", opacity: 0.6, flow: false });
  }
  if (path.stale > 0) {
    layers.push({ kind: "stale", color: STALE_HUE, width: Math.max(1.4, w * 0.8), dash: "1.5 4", opacity: 0.85, flow: false });
  }
  if (active > 0) {
    layers.push({ kind: "live", color, width: w, dash: "", opacity: 0.95, flow: true });
  }
  return layers;
}

export function layerWidth(layers) {
  return (Array.isArray(layers) ? layers : []).reduce((top, layer) => Math.max(top, layer.width || 0), 0);
}

// Live paths draw last so they stay on top of history; within a tier the
// first-seen order is kept, so nothing reshuffles between polls.
export function drawRank(path) {
  if (activeCount(path) > 0) return 3;
  if (path.stale > 0) return 2;
  if (path.doneRecent > 0) return 1;
  return 0;
}

export function drawOrder(paths, highlight) {
  const set = highlight instanceof Set ? highlight : null;
  return (Array.isArray(paths) ? paths : []).map((path, index) => ({ path, index }))
    .sort((left, right) => {
      const lit = Number(Boolean(set && set.has(left.path.key))) - Number(Boolean(set && set.has(right.path.key)));
      return lit || drawRank(left.path) - drawRank(right.path) || left.index - right.index;
    })
    .map((item) => item.path);
}

// Ports: every path that touches one side of a node gets a vertical slot.
// Slots stack by stroke width (plus a small gap), ordered by the far end's y
// so neighboring curves do not cross needlessly. A stack taller than the
// card side is compressed to fit, keeping the order.
export function portOffsets(entries, { gap = 2, span = Infinity } = {}) {
  const list = (Array.isArray(entries) ? entries : []).filter(Boolean)
    .map((entry, index) => ({ ...entry, seq: index }))
    .sort((left, right) => (left.rank - right.rank) || ((left.order ?? left.seq) - (right.order ?? right.seq)));
  const total = list.reduce((sum, entry) => sum + Math.max(0, entry.width || 0), 0) + gap * Math.max(0, list.length - 1);
  const scale = Number.isFinite(span) && span >= 0 && total > span && total > 0 ? span / total : 1;
  const offsets = new Map();
  let cursor = -total / 2;
  for (const entry of list) {
    const width = Math.max(0, entry.width || 0);
    offsets.set(entry.id, (cursor + width / 2) * scale);
    cursor += width + gap;
  }
  return offsets;
}

// Lane layout for every drawn path. `routes` is an ordered list of
// { key, ids } (display node ids per visited column, first-seen order);
// `rects` maps node id -> { left, right, cy, height } relative to the stage.
// Each node side stacks the paths touching it by stroke width, ordered by the
// far end's height and then by path order, so parallel paths between one
// pair of nodes keep the same relative order at both ends and never cross.
// Returns path key -> list of [start, end] point pairs, one per segment.
export function routePoints(routes, rects, widths, { gap = 2, inset = 8 } = {}) {
  const list = (Array.isArray(routes) ? routes : []).filter((route) => route && Array.isArray(route.ids)
    && route.ids.length >= 2 && route.ids.every((id) => id && rects.has(id)));
  const sides = new Map();
  const sideOf = (id, side) => {
    const token = `${side}\u0000${id}`;
    if (!sides.has(token)) sides.set(token, []);
    return sides.get(token);
  };
  list.forEach((route, order) => {
    const width = widths && widths.get ? (widths.get(route.key) || 0) : 0;
    for (let index = 0; index < route.ids.length - 1; index += 1) {
      const from = route.ids[index];
      const to = route.ids[index + 1];
      sideOf(from, "out").push({ id: `${route.key}\u0000${index}`, width, rank: rects.get(to).cy, order });
      sideOf(to, "in").push({ id: `${route.key}\u0000${index}`, width, rank: rects.get(from).cy, order });
    }
  });
  const offsets = new Map();
  for (const [token, entries] of sides) {
    const id = token.slice(token.indexOf("\u0000") + 1);
    const rect = rects.get(id);
    const span = Math.max(0, (rect.height || 0) - inset);
    offsets.set(token, portOffsets(entries, { gap, span }));
  }
  const result = new Map();
  for (const route of list) {
    const segments = [];
    for (let index = 0; index < route.ids.length - 1; index += 1) {
      const from = rects.get(route.ids[index]);
      const to = rects.get(route.ids[index + 1]);
      const entry = `${route.key}\u0000${index}`;
      const out = offsets.get(`out\u0000${route.ids[index]}`).get(entry) || 0;
      const into = offsets.get(`in\u0000${route.ids[index + 1]}`).get(entry) || 0;
      segments.push([[from.right, from.cy + out], [to.left, to.cy + into]]);
    }
    result.set(route.key, segments);
  }
  return result;
}

// Card height that fits the stacked lanes on its busier side.
export function nodeHeights(routes, widths, { gap = 2, base = 46, max = 150, pad = 12, caps = {} } = {}) {
  const stacks = new Map();
  const add = (id, side, width) => {
    const item = stacks.get(id) || { in: 0, out: 0, inCount: 0, outCount: 0 };
    item[side] += width;
    item[`${side}Count`] += 1;
    stacks.set(id, item);
  };
  for (const route of Array.isArray(routes) ? routes : []) {
    if (!route || !Array.isArray(route.ids)) continue;
    const width = widths && widths.get ? (widths.get(route.key) || 0) : 0;
    for (let index = 0; index < route.ids.length - 1; index += 1) {
      if (route.ids[index]) add(route.ids[index], "out", width);
      if (route.ids[index + 1]) add(route.ids[index + 1], "in", width);
    }
  }
  const heights = new Map();
  for (const [id, item] of stacks) {
    const side = Math.max(item.in + gap * Math.max(0, item.inCount - 1), item.out + gap * Math.max(0, item.outCount - 1));
    const cap = Number.isFinite(caps[id]) ? caps[id] : max;
    heights.set(id, Math.round(Math.min(cap, Math.max(base, side + pad))));
  }
  return heights;
}

// Columns a path visits, in drawing order. The compact layout folds the
// request model column into the client card.
export function routeColumns(compact) {
  const keys = compact ? ["clients", "keys", "hub", "channels", "exeModels"] : ["clients", "reqModels", "keys", "hub", "channels", "exeModels"];
  return keys;
}

const SPEC_BY_KEY = new Map(FLOW_COLUMNS.map((spec) => [spec.key, spec]));

// The displayed node id for one column of a path: its own node, or the
// column's "other" node when the real one was trimmed into it.
// The displayed node id for one column: its own node, or the column's
// "other" node when the real one was trimmed into it. With `alive` (all node
// ids that exist before trimming), an id that never existed in the column
// maps to null instead of "other": a failed attempt's channel may never have
// been anyone's final channel, and must not be drawn into "other N".
export function displayNodeId(columnKey, rawId, shownIds, alive) {
  if (columnKey === "hub") return "hub";
  const spec = SPEC_BY_KEY.get(columnKey);
  if (!spec) return null;
  const set = shownIds && shownIds.get ? shownIds.get(columnKey) : null;
  if (!set) return null;
  const id = nodeIdOf(spec.column, rawId);
  if (set.has(id)) return id;
  const pool = alive && alive[columnKey];
  if (pool instanceof Set && !pool.has(id)) return null;
  const other = otherNodeId(spec.column);
  return set.has(other) ? other : null;
}

export function shownIdsOf(columns) {
  const map = new Map();
  for (const spec of FLOW_COLUMNS) {
    map.set(spec.key, new Set(((columns && columns[spec.key]) || []).map((node) => node.id)));
  }
  return map;
}

export function pathNodeIds(path, shownIds, compact) {
  return routeColumns(compact).map((columnKey) => {
    if (columnKey === "hub") return "hub";
    const spec = SPEC_BY_KEY.get(columnKey);
    return displayNodeId(columnKey, path[spec.path], shownIds);
  });
}

// Failed attempts that ended on a different channel than the final one: the
// renderer draws a short red dashed hop from the gateway to each of them.
export function retryChannels(path) {
  const list = path && Array.isArray(path.failedChannels) ? path.failedChannels : [];
  return list.filter((item) => item && item.channel && item.channel !== path.channel);
}

// Merge-count badge: several requests in flight on one identical path.
export function mergeBadge(path) {
  const count = activeCount(path);
  return count >= 2 ? count : 0;
}

// Live dots are capped so busy paths cannot turn into hundreds of animations.
// At higher cardinalities, first restrict dots to the busiest paths and then
// disable them altogether; the solid path layers remain visible in both cases.
export function flowDots(paths, { cap = 30, sourceCount } = {}) {
  const result = new Map();
  const list = Array.isArray(paths) ? paths : [];
  const count = Number.isFinite(sourceCount) ? sourceCount : list.length;
  if (count > FLOW_DOT_DISABLE_THRESHOLD) return result;
  const pathCap = count > FLOW_DOT_REDUCE_THRESHOLD ? FLOW_DOT_REDUCED_PATH_CAP : Infinity;
  let used = 0;
  const busy = list.filter((path) => activeCount(path) > 0)
    .sort((left, right) => activeCount(right) - activeCount(left)).slice(0, pathCap);
  for (const path of busy) {
    if (used >= cap) break;
    const want = activeCount(path) >= 3 ? 2 : 1;
    const take = Math.min(want, cap - used);
    result.set(path.key, take);
    used += take;
  }
  return result;
}

// Live dot timing per path. SMIL begin times count from the SVG document
// start, so a phase derived from the path key keeps a dot where it was when
// the lines are rebuilt on the next poll, instead of jumping back.
export function dotTiming(key, index, count) {
  const hash = hashOf(key);
  const duration = 2.4 + (hash % 9) * 0.15;
  const phase = ((hash >>> 8) % 1000) / 1000;
  const slot = count > 0 ? index / count : 0;
  return { duration, begin: -duration * ((phase + slot) % 1) };
}

// Request ids behind a focus, for filtering the log below the graph.
export function focusRequestIds(paths, keys) {
  const set = keys instanceof Set ? keys : new Set(keys || []);
  const ids = new Set();
  for (const path of Array.isArray(paths) ? paths : []) {
    if (!path || !set.has(path.key)) continue;
    for (const id of path.requests || []) ids.add(id);
  }
  return ids;
}

// Convert the drawn routes into weighted links. Parallel links can be summed:
// their crossing cost against any other link is linear in their combined width.
function layoutNeighbors(routes) {
  const neighbors = new Map();
  const add = (id, peer, weight) => {
    if (!neighbors.has(id)) neighbors.set(id, new Map());
    const map = neighbors.get(id);
    map.set(peer, (map.get(peer) || 0) + weight);
  };
  for (const { ids, weight } of routes) {
    for (let index = 1; index < ids.length; index += 1) {
      const from = ids[index - 1];
      const to = ids[index];
      if (!from || !to || from === "hub" || to === "hub") continue;
      add(from, to, weight);
      add(to, from, weight);
    }
  }
  return neighbors;
}

function routeWeight(path, width, { mode, liveOnly, focusKeys }) {
  const stroke = layerWidth(pathLayers(path, { mode, width, liveOnly }));
  // Use hundredths of a pixel like the renderer, for exact score comparisons.
  return Math.round(Math.max(1, stroke) * 100) * (activeCount(path) > 0 ? 2 : 1)
    * (focusKeys?.has(path.key) ? 3 : 1);
}

export function layoutRoutes(paths, drawn, overflow, columns, options) {
  const shown = shownIdsOf(columns);
  const widths = pathWidths(drawn, options.mode, paths);
  return [
    ...drawn.map((path) => ({ ids: pathNodeIds(path, shown, options.compact), weight: routeWeight(path, widths.get(path.key), options) })),
    ...aggregatePathSegments(overflow, shown, options.compact).map(({ ids }) => ({ ids, weight: AGGREGATE_WIDTH * 100 })),
  ];
}

const indices = (list) => new Map(list.map((id, index) => [id, index]));
const linkedTo = (neighbors, id) => neighbors.get(id) || [];

function crossingCost(columns, links) {
  let score = 0;
  for (let layer = 1; layer < columns.length; layer += 1) {
    const right = indices(columns[layer]);
    const edges = columns[layer - 1].flatMap((id, from) => [...linkedTo(links, id)]
      .filter(([peer]) => right.has(peer)).map(([peer, weight]) => [from, right.get(peer), weight]));
    for (let index = 0; index < edges.length; index += 1) {
      const [from, to, weight] = edges[index];
      for (let next = index + 1; next < edges.length; next += 1) {
        const [otherFrom, otherTo, otherWeight] = edges[next];
        if (from < otherFrom && to > otherTo) score += weight * otherWeight;
      }
    }
  }
  return score;
}

export function weightedCrossings(order, routes, compact = false) {
  return crossingCost(routeColumns(compact).map((key) => order[key] || []), layoutNeighbors(routes));
}

// Six back-and-forth barycenter rounds, then improve the best candidate by
// adjacent swaps. Shared endpoints don't cross; the lane sorter handles them.
export function reorderColumns(order, routes, { compact = false } = {}) {
  const keys = routeColumns(compact);
  const fixed = keys.map((key) => key === "hub" ? "hub" : otherNodeId(SPEC_BY_KEY.get(key).column));
  const links = layoutNeighbors(routes);
  let columns = keys.map((key, layer) => {
    const ids = order[key] || [];
    return [...ids.filter((id) => id !== fixed[layer]), ...ids.filter((id) => id === fixed[layer])];
  });
  let best = columns.map((ids) => ids.slice());
  let score = crossingCost(best, links);
  for (let round = 0; round < 6 && score > 0; round += 1) {
    for (const direction of [1, -1]) {
      for (let step = 1; step < keys.length; step += 1) {
        const layer = direction > 0 ? step : keys.length - 1 - step;
        const ranks = indices(columns[layer - direction]);
        const moving = columns[layer].filter((id) => id !== fixed[layer]);
        const scored = moving.map((id, index) => {
          let sum = 0;
          let total = 0;
          for (const [peer, weight] of linkedTo(links, id)) {
            if (!ranks.has(peer)) continue;
            sum += ranks.get(peer) * weight;
            total += weight;
          }
          return { id, sum: total ? sum : index, total: total || 1 };
        });
        scored.sort((a, b) => a.sum * b.total - b.sum * a.total);
        columns[layer] = [...scored.map(({ id }) => id), ...columns[layer].filter((id) => id === fixed[layer])];
      }
      const cost = crossingCost(columns, links);
      if (cost < score) {
        score = cost;
        best = columns.map((ids) => ids.slice());
      }
    }
  }
  columns = best;
  for (let pass = 0; pass < 6 && score > 0; pass += 1) {
    let improved = false;
    for (let layer = 0; layer < keys.length; layer += 1) {
      const ids = columns[layer];
      const sides = [indices(columns[layer - 1] || []), indices(columns[layer + 1] || [])];
      for (let index = 1; index < ids.length && ids[index] !== fixed[layer]; index += 1) {
        const above = ids[index - 1];
        const below = ids[index];
        let delta = 0;
        for (const ranks of sides) {
          for (const [a, wa] of linkedTo(links, above)) {
            if (!ranks.has(a)) continue;
            for (const [b, wb] of linkedTo(links, below)) {
              if (ranks.has(b)) delta += Math.sign(ranks.get(b) - ranks.get(a)) * wa * wb;
            }
          }
        }
        if (delta < 0) {
          [ids[index - 1], ids[index]] = [below, above];
          score += delta;
          improved = true;
        }
      }
    }
    if (!improved) break;
  }
  return { ...order, ...Object.fromEntries(keys.map((key, layer) => [key, columns[layer]])) };
}

// New ids choose slots against the existing nodes' normalized positions. All
// new ids in this poll use the same anchors; none can reorder the old nodes.
export function insertColumnNodes(previous, alive, paths, options) {
  const retained = {};
  const added = {};
  for (const { key } of FLOW_COLUMNS) {
    retained[key] = (previous[key] || []).filter((id) => alive[key].has(id));
    const known = new Set(retained[key]);
    added[key] = [...alive[key]].filter((id) => !known.has(id));
  }
  if (Object.values(added).every((ids) => !ids.length)) return retained;
  const ranks = new Map();
  for (const ids of Object.values(retained)) ids.forEach((id, index) => ranks.set(id, (index + 0.5) / ids.length));
  const widths = pathWidths(paths, options.mode);
  // Use all (untrimmed) nodes, so even a node inside "other" has a stable slot.
  const links = layoutNeighbors(paths.map((path) => ({
    ids: routeColumns(options.compact).map((key) => {
      const spec = SPEC_BY_KEY.get(key);
      return spec ? nodeIdOf(spec.column, path[spec.path]) : "hub";
    }),
    weight: routeWeight(path, widths.get(path.key), options),
  })));
  return Object.fromEntries(FLOW_COLUMNS.map(({ key }) => {
    const old = retained[key];
    if (!old.length || !added[key].length) return [key, [...old, ...added[key]]];
    const slots = Array.from({ length: old.length + 1 }, () => []);
    for (const id of added[key]) {
      let sum = 0;
      let total = 0;
      for (const [peer, weight] of linkedTo(links, id)) {
        if (!ranks.has(peer)) continue;
        sum += ranks.get(peer) * weight;
        total += weight;
      }
      const center = total ? sum / total : 1;
      slots[Math.min(old.length, Math.floor(center * (old.length + 1)))].push({ id, center });
    }
    return [key, slots.flatMap((slot, index) => {
      const ids = slot.sort((a, b) => a.center - b.center).map(({ id }) => id);
      if (index < old.length) ids.push(old[index]);
      return ids;
    })];
  }));
}

export function aliveIds(paths) {
  const out = {};
  for (const spec of FLOW_COLUMNS) out[spec.key] = new Set();
  for (const path of Array.isArray(paths) ? paths : []) {
    for (const spec of FLOW_COLUMNS) out[spec.key].add(nodeIdOf(spec.column, path[spec.path]));
  }
  return out;
}

// Totals over every path in the window (not just the drawn ones) for the
// gateway card. traceCount is the number of distinct conversations behind
// those requests; paths already dedupe their own traces.
export function hubTotals(paths) {
  const list = Array.isArray(paths) ? paths : [];
  const traces = new Set();
  for (const path of list) {
    for (const id of Array.isArray(path.traces) ? path.traces : []) {
      if (id) traces.add(id);
    }
  }
  return {
    live: list.reduce((sum, path) => sum + activeCount(path), 0),
    stale: list.reduce((sum, path) => sum + (path.stale || 0), 0),
    requests: list.reduce((sum, path) => sum + (path.requests ? path.requests.length : 0), 0),
    failed: list.reduce((sum, path) => sum + (path.failed || 0), 0),
    cost: list.reduce((sum, path) => sum + (Number.isFinite(path.cost) ? path.cost : 0), 0),
    costComplete: list.length > 0 && list.every((path) => path.costComplete),
    traceCount: traces.size,
  };
}

// Value copy: unpriced requests are never counted; an incomplete sum is
// marked as a lower bound.
// Small amounts keep one significant digit instead of collapsing to
// "<$0.01", so a partial sum can still be shown as a lower bound ("≥$0.004").
// Below $0.0001 an exact bound is meaningless; a partial sum then reads as
// the priced subtotal (`pricedPrefix`, e.g. "已定价").
export function formatValue(cost, complete, { pricedPrefix = "priced" } = {}) {
  const amount = Number.isFinite(cost) && cost > 0 ? cost : 0;
  if (amount > 0 && amount < 0.0001) return complete ? "<$0.0001" : `${pricedPrefix} <$0.0001`;
  let text;
  if (amount === 0) text = "$0";
  else if (amount < 0.01) text = `$${Number(amount.toPrecision(1))}`;
  else if (amount < 1000) text = `$${amount.toFixed(2)}`;
  else text = `$${Math.round(amount).toLocaleString("en-US")}`;
  return complete ? text : `≥${text}`;
}

// Bezier midpoint of one wire segment drawn with mid-x control points.
export function segmentMidpoint(start, end) {
  return [(start[0] + end[0]) / 2, (start[1] + end[1]) / 2];
}

// The leading part [0, t] of one wire segment, as its own cubic. The failure
// mark uses it to draw a short red stretch right after the channel instead of
// painting the whole segment red.
export function segmentHead(start, end, t = 0.4) {
  const k = Math.max(0, Math.min(1, t));
  const mid = (start[0] + end[0]) / 2;
  const p0 = start;
  const p1 = [mid, start[1]];
  const p2 = [mid, end[1]];
  const p3 = end;
  const lerp = (a, b) => [a[0] + (b[0] - a[0]) * k, a[1] + (b[1] - a[1]) * k];
  const a = lerp(p0, p1);
  const b = lerp(p1, p2);
  const c = lerp(p2, p3);
  const d = lerp(a, b);
  const e = lerp(b, c);
  const f = lerp(d, e);
  return `M${round(p0[0])} ${round(p0[1])} C${round(a[0])} ${round(a[1])} ${round(d[0])} ${round(d[1])} ${round(f[0])} ${round(f[1])}`;
}

// Merge badges prefer the midpoint of the last segment (channel -> served
// model). When that spot is taken, the badge tries the other segments from
// right to left, then off-center points, so parallel paths that share a pair
// of nodes do not stack their badges on top of each other.
export function placeBadges(items, { radius = 9 } = {}) {
  const placed = [];
  const out = new Map();
  const pointAt = ([start, end], t) => {
    const w = t * t * (3 - 2 * t);
    return [start[0] + (end[0] - start[0]) * t, start[1] + (end[1] - start[1]) * w];
  };
  for (const item of Array.isArray(items) ? items : []) {
    const segments = Array.isArray(item.segments) && item.segments.length ? item.segments : [item.segment];
    const order = segments.map((_, index) => index).reverse();
    const candidates = [];
    for (const t of [0.5, 0.3, 0.7]) {
      for (const index of order) candidates.push(pointAt(segments[index], t));
    }
    const free = candidates.find((point) => !placed.some((other) => Math.hypot(other[0] - point[0], other[1] - point[1]) < radius * 2));
    const point = free || candidates[0];
    placed.push(point);
    out.set(item.key, point);
  }
  return out;
}

export function segmentPath(start, end) {
  const mid = (start[0] + end[0]) / 2;
  return `C${round(mid)} ${round(start[1])} ${round(mid)} ${round(end[1])} ${round(end[0])} ${round(end[1])}`;
}

function round(value) {
  return Math.round(value * 10) / 10;
}

// One continuous SVG path through every port pair. Straight hops across a
// card stay hidden behind the opaque card body.
export function routePath(points) {
  let d = "";
  for (const [index, segment] of (Array.isArray(points) ? points : []).entries()) {
    const [start, end] = segment;
    d += index === 0 ? `M${round(start[0])} ${round(start[1])}` : ` L${round(start[0])} ${round(start[1])}`;
    d += ` ${segmentPath(start, end)}`;
  }
  return d;
}

// Column caps for buildFlowNodes. Folding a single node into "1 other" saves
// no space, so a column that is over its cap by exactly one shows them all.
export function columnCaps(paths, caps) {
  const counts = aliveIds(paths);
  const out = {};
  for (const spec of FLOW_COLUMNS) {
    const cap = caps && Number.isFinite(caps[spec.key]) ? caps[spec.key] : Infinity;
    out[spec.key] = counts[spec.key].size === cap + 1 ? cap + 1 : cap;
  }
  return out;
}

export function responsiveLayout(width) {
  if (!Number.isFinite(width) || width <= 0) return "full";
  return width < 1000 ? "compact" : "full";
}
