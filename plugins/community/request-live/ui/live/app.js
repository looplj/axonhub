import {
  buildStage,
  clientLabel,
  formatLatency,
  formatTime,
  isChinese,
  isLiveStatus,
  LINGER_MS,
  logRows,
  pageWindow,
  requestFocus,
  statusLine,
  toggleSelection,
  visibleExecutionIds,
} from "./format.js";
import {
  activeCount,
  aggregatePathSegments,
  AGGREGATE_DASH,
  AGGREGATE_OPACITY,
  AGGREGATE_WIDTH,
  aliveIds,
  columnCaps,
  drawOrder,
  flowDots,
  focusRequestIds,
  formatValue,
  hubTotals,
  layerWidth,
  mergeBadge,
  insertColumnNodes,
  layoutRoutes,
  reorderColumns,
  modelHue,
  nodeHeights,
  pathInputs,
  pathLayers,
  pathNodeIds,
  pathWidths,
  responsiveLayout,
  retryChannels,
  routePath,
  routePoints,
  placeBadges,
  segmentHead,
  segmentPath,
  selectBudgetPaths,
  shownIdsOf,
  visiblePaths,
  displayNodeId,
  dotTiming,
  FAIL_HUE,
  OLDER_HUE,
} from "./flowview.js";
import {
  DEFAULT_CAPS,
  FLOW_COLUMNS,
  NO_CHANNEL,
  NO_KEY,
  buildFlowNodes,
  buildPaths,
  focusPathSet,
} from "./pathmodel.js";
import { iconSvg } from "./icons.js";
import {
  DEFAULT_LIMIT,
  DEFAULT_PAGE_SIZE,
  DEFAULT_GRAPH_MODE,
  DEFAULT_RECENT_MINUTES,
  DEFAULT_REFRESH_BUSY,
  DEFAULT_REFRESH_IDLE,
  DEFAULT_WINDOW,
  FOLLOW_REFRESH,
  GRAPH_MODES,
  HISTORY_BUDGET,
  HISTORY_LIMIT,
  INFLIGHT_BUDGET,
  INFLIGHT_LIMIT,
  LIMITS,
  PAGE_SIZES,
  UNLIMITED_LIMIT,
  REFRESH_BUSY_OPTIONS,
  RECENT_MINUTES,
  REFRESH_IDLE_SECONDS,
  TERMINAL_QUERY_BUDGET,
  WINDOW_OPTIONS,
  attachCachedExecutions,
  attachExecutions,
  backfillDecision,
  channelRetryPlan,
  channelSelectionForbidden,
  clampClientFilter,
  clampGraphMode,
  clampLimit,
  clampPageSize,
  clampPrefs,
  clampRecentMinutes,
  clampRefreshBusy,
  clampRefreshIdle,
  clampWindow,
  connectionOf,
  effectiveLimit,
  defaultPrefs,
  effectiveRefresh,
  errorsOf,
  executionsQuery,
  hasForbidden,
  historyQuery,
  historySnapshotDue,
  historyWatermark,
  inflightQuery,
  isComplexityError,
  isForbiddenError,
  isLookupSizeError,
  kvValueOf,
  mapRequest,
  meIdOf,
  meQuery,
  mergeHistory,
  mergeRequests,
  nextInflightCursor,
  nodesOf,
  pageInfoOf,
  parsePrefs,
  pluginKVQuery,
  prefsKeyFor,
  readStateNodes,
  readTotals,
  requestBatches,
  requestStateQuery,
  retiredLiveIds,
  serializePrefs,
  setPluginKVQuery,
  settle,
  sinceFor,
  statsAccept,
  statsDue,
  statsQuery,
  statsVisible,
  statsWindowMatches,
  statsTotalsForWindow,
  transportErrors,
  windowMsFor,
} from "./query.js";

const SVG_NS = "http://www.w3.org/2000/svg";
const HUB_ICON = `<svg xmlns="http://www.w3.org/2000/svg" width="16" height="16" viewBox="0 0 24 24" fill="none" aria-hidden="true"><circle cx="12" cy="12" r="3" fill="currentColor"/><path d="M12 3v4M12 17v4M3 12h4M17 12h4" stroke="currentColor" stroke-width="2" stroke-linecap="round"/></svg>`;

const COPY = {
  zh: {
    title: "实时请求",
    filter: "客户端",
    allClients: "全部客户端",
    window: "时间窗",
    windows: {
      "5m": "近 5 分钟",
      "10m": "近 10 分钟",
      "15m": "近 15 分钟",
      "30m": "近 30 分钟",
      "1h": "近 1 小时",
      "2h": "近 2 小时",
      today: "今天",
      "24h": "过去 24 小时",
    },
    loading: "正在读取…",
    updated: (time) => `更新于 ${time}`,
    emptyWindow: (label) => (label === "今天" ? "今天还没有请求。" : `${label}里还没有请求。`),
    emptyFilter: "这个客户端在当前窗口里没有请求。",
    requests: "窗口共",
    listLatest: "列表最新",
    inFlightNow: "当前进行中",
    failedWindow: "窗口失败",
    limit: "条数",
    limitOption: (count) => (count === UNLIMITED_LIMIT ? "不限" : `${count} 条`),
    limitTitle: "列表显示的最新请求条数。流量图始终使用整个时间窗内已加载的请求（最多 2000 条），不受条数限制。",
    idleRefresh: "空闲刷新",
    busyRefresh: "忙碌刷新",
    followRefresh: "跟随空闲",
    refreshOption: (seconds) => `${seconds} 秒`,
    statsWindow: (total, count) => `窗口共 ${total} 条 · 列表显示其中最新 ${count} 条`,
    statsWindowComplete: (total) => `窗口共 ${total} 条`,
    statsList: (count) => `列表最新 ${count} 条（窗口总数未取得）`,
    statsSample: (count) => `客户端筛选后的样本统计（历史最新 ${count} 条 + 当前进行中）`,
    statsHint: "窗口统计每 10 秒更新，与刷新设置无关",
    statsUnavailable: "窗口统计暂时不可用，下面是列表样本。",
    emptyFilterSample: (count) => `历史最新 ${count} 条和进行中请求里没有这个客户端的请求。`,
    noKey: "无密钥",
    time: "时间",
    client: "客户端",
    apiKey: "API 密钥",
    model: "模型",
    status: "状态",
    channel: "渠道",
    latency: "耗时",
    colClient: "客户端",
    colKey: "API 密钥",
    colChannel: "渠道",
    statusPending: "等待中",
    statusProcessing: "处理中",
    statusCompleted: "已完成",
    statusFailed: "失败",
    statusCanceled: "已取消",
    statusStale: "状态未知",
    channelHint: "未授予 read_channels，渠道只显示 ID。",
    logTitle: "最近请求",
    pinHint: "点击列表行查看请求详情；Esc 回到实时",
    pinnedHint: "已选中。再次点击、Esc 或「回到实时」取消",
    tagPinned: "已选中",
    backToLive: "回到实时",
    tracksLabel: "请求路径",
    inFlightLimited: (loaded, total) => `进行中请求已加载 ${loaded} / 共 ${total} 条（达到查询上限）。`,
    inFlightMore: (loaded) => `已加载 ${loaded} 条进行中请求，仍有更多（精确总数尚未取得）。`,
    noChannel: "无渠道",
    hubIdle: "空闲",
    hubBusy: (count) => `${count} 进行中`,
    requestFailed: (message) => (message ? `请求失败：${message}` : "请求失败。"),
    graphModes: { topo: "实时拓扑", count: "请求流量", cost: "成本流向" },
    graphModeLabel: "流量模式",
    recentLabel: "近期阈值",
    recentOption: (minutes) => `${minutes} 分钟`,
    showCount: "显示次数",
    showCost: "显示金额",
    showFailures: "显示失败",
    organizeLayout: "整理布局",
    liveOnly: "仅看实时",
    colReqModel: "请求模型",
    colExeModel: "实际模型",
    colHub: "网关",
    countN: (count) => `${count} 次`,
    otherNodes: (count) => `其他 ${count} 个`,
    unknownModel: "未知模型",
    unknownKey: "未知密钥",
    valueUnknown: "无定价",
    valueLabel: "价值",
    valuePartial: "部分请求没有定价，金额只计已定价部分",
    legendLive: "进行中",
    legendRecent: (minutes) => `近期完成（${minutes} 分钟内）`,
    legendOlder: "较早历史",
    legendStale: "状态未知",
    legendFailed: "失败 / 重试",
    widthTopo: "线宽固定，进行中略粗",
    widthCount: "线宽 = 窗口累计次数",
    widthCost: "线宽 = 价值（无定价请求不计入）",
    colorNote: "颜色 = 请求模型",
    flowHint: "点节点或连线聚焦完整路径，下方列表随之筛选",
    focusNodeTag: (column) => `聚焦 · ${column}`,
    focusPathTag: "聚焦 · 路径",
    clearFocus: "清除聚焦",
    clearSelection: "取消选中",
    pathsN: (count) => `${count} 条路径`,
    liveN: (count) => `进行中 ${count}`,
    recentN: (count) => `近期 ${count}`,
    olderN: (count) => `较早 ${count}`,
    staleN: (count) => `状态未知 ${count}`,
    failedN: (count) => `失败 ${count}`,
    retrySample: (count, names) => `重试失败 ${count} 次（已加载样本${names ? `：${names}` : ""}）`,
    sessionsN: (count) => `${count} 会话`,
    mergeTitle: (count) => `${count} 个请求同路进行中`,
    retryTitle: (count, name) => `${name}：已加载样本中失败 ${count} 次，随后改走其他渠道`,
    logFiltered: (count) => `已按聚焦筛选 · ${count} 条；Esc 或「清除聚焦」恢复`,
    pageSize: "每页",
    pageSizeOption: (count) => `${count} 条`,
    pageOf: (current, total) => `第 ${current} / ${total} 页`,
    pageRange: (start, end, total) => `显示第 ${start} - ${end} 条，共 ${total} 条`,
    firstPage: "首页",
    previousPage: "上一页",
    nextPage: "下一页",
    lastPage: "末页",
    recentOnlyTopo: "仅影响实时拓扑",
    pricedPrefix: "已定价",
    graphSample: (loaded, total, aggregated = 0) => `流量图基于已加载的 ${loaded} 条请求${Number.isInteger(total) ? `（窗口共 ${total} 条）` : ""}${aggregated ? `，聚合显示其中 ${aggregated} 条路径` : ""}。`,
    noLivePaths: "当前没有进行中的路径。关闭「仅看实时」可查看窗口内的历史。",
    loadFailed: "请求列表没有加载。",
    bridgeMissing: "AxonHub bridge 没有加载。",
  },
  en: {
    title: "Live requests",
    filter: "Client",
    allClients: "All clients",
    window: "Window",
    windows: {
      "5m": "Last 5 min",
      "10m": "Last 10 min",
      "15m": "Last 15 min",
      "30m": "Last 30 min",
      "1h": "Last 1 hour",
      "2h": "Last 2 hours",
      today: "Today",
      "24h": "Last 24 hours",
    },
    loading: "Loading…",
    updated: (time) => `Updated ${time}`,
    emptyWindow: (label) => {
      const value = label.toLowerCase();
      return value === "today" ? "No requests yet today." : `No requests in the ${value}.`;
    },
    emptyFilter: "No requests for this client in the current window.",
    requests: "In window",
    listLatest: "List latest",
    inFlightNow: "In flight now",
    failedWindow: "Failed in window",
    limit: "Rows",
    limitOption: (count) => (count === UNLIMITED_LIMIT ? "No limit" : `${count} rows`),
    limitTitle: "How many of the latest requests the list shows. The flow graph always uses every loaded request in the window (up to 2000), whatever this is set to.",
    idleRefresh: "Idle refresh",
    busyRefresh: "Busy refresh",
    followRefresh: "Same as idle",
    refreshOption: (seconds) => `${seconds}s`,
    statsWindow: (total, count) => `${total} in window · the list shows the latest ${count} of them`,
    statsWindowComplete: (total) => `${total} in window`,
    statsList: (count) => `List shows the latest ${count} (window total unavailable)`,
    statsSample: (count) => `Client-filtered sample (latest ${count} history rows + in-flight)`,
    statsHint: "Window stats update every 10s, independent of refresh settings",
    statsUnavailable: "Window counts are temporarily unavailable; the sample below comes from the list.",
    emptyFilterSample: (count) => `No requests for this client in the latest ${count} history rows or in-flight work.`,
    noKey: "No API key",
    time: "Time",
    client: "Client",
    apiKey: "API key",
    model: "Model",
    status: "Status",
    channel: "Channel",
    latency: "Latency",
    colClient: "Client",
    colKey: "API key",
    colChannel: "Channel",
    statusPending: "Waiting",
    statusProcessing: "Processing",
    statusCompleted: "Completed",
    statusFailed: "Failed",
    statusCanceled: "Canceled",
    statusStale: "Unknown",
    channelHint: "read_channels is not granted, so channel ids are shown.",
    logTitle: "Recent requests",
    pinHint: "Click a row to inspect a request; press Esc to return to live",
    pinnedHint: "Selected. Click again, press Esc, or choose Back to live to clear.",
    tagPinned: "Selected",
    backToLive: "Back to live",
    tracksLabel: "Request paths",
    inFlightLimited: (loaded, total) => `Loaded ${loaded} of ${total} in-flight requests (query budget reached).`,
    inFlightMore: (loaded) => `Loaded ${loaded} in-flight requests; more remain and the exact total is not available yet.`,
    noChannel: "No channel",
    hubIdle: "Idle",
    hubBusy: (count) => `${count} in flight`,
    requestFailed: (message) => (message ? `Request failed: ${message}` : "Request failed."),
    graphModes: { topo: "Live topology", count: "Request volume", cost: "Cost flow" },
    graphModeLabel: "Flow mode",
    recentLabel: "Recent",
    recentOption: (minutes) => `${minutes} min`,
    showCount: "Show counts",
    showCost: "Show value",
    showFailures: "Show failures",
    organizeLayout: "Organize layout",
    liveOnly: "Live only",
    colReqModel: "Requested model",
    colExeModel: "Served model",
    colHub: "Gateway",
    countN: (count) => `${count}×`,
    otherNodes: (count) => (count === 1 ? "1 other" : `${count} others`),
    unknownModel: "Unknown model",
    unknownKey: "Unknown key",
    valueUnknown: "Unpriced",
    valueLabel: "Value",
    valuePartial: "Some requests have no price; only priced requests are counted",
    legendLive: "In flight",
    legendRecent: (minutes) => `Finished < ${minutes} min`,
    legendOlder: "Older history",
    legendStale: "Unknown state",
    legendFailed: "Failed / retried",
    widthTopo: "Fixed width, in-flight slightly heavier",
    widthCount: "Width = requests in window",
    widthCost: "Width = value (unpriced requests excluded)",
    colorNote: "Color = requested model",
    flowHint: "Click a node or a line to focus its complete paths; the list below follows",
    focusNodeTag: (column) => `Focus · ${column}`,
    focusPathTag: "Focus · path",
    clearFocus: "Clear focus",
    clearSelection: "Clear selection",
    pathsN: (count) => `${count} paths`,
    liveN: (count) => `${count} in flight`,
    recentN: (count) => `${count} recent`,
    olderN: (count) => `${count} older`,
    staleN: (count) => `${count} unknown`,
    failedN: (count) => `${count} failed`,
    retrySample: (count, names) => `${count} failed attempts (loaded sample${names ? `: ${names}` : ""})`,
    sessionsN: (count) => `${count} sessions`,
    mergeTitle: (count) => `${count} requests in flight on this path`,
    retryTitle: (count, name) => `${name}: ${count} failed attempts in the loaded sample before another channel served the request`,
    logFiltered: (count) => `Filtered by focus · ${count} rows; press Esc or Clear focus to reset`,
    pageSize: "Rows per page",
    pageSizeOption: (count) => String(count),
    pageOf: (current, total) => `Page ${current} of ${total}`,
    pageRange: (start, end, total) => `Showing ${start}-${end} of ${total}`,
    firstPage: "First page",
    previousPage: "Previous page",
    nextPage: "Next page",
    lastPage: "Last page",
    recentOnlyTopo: "Live topology only",
    pricedPrefix: "priced",
    graphSample: (loaded, total, aggregated = 0) => `The flow graph uses ${loaded} loaded requests${Number.isInteger(total) ? ` (${total} in window)` : ""}${aggregated ? `, aggregating ${aggregated} paths` : ""}.`,
    noLivePaths: "No paths in flight. Turn off Live only to see the window history.",
    loadFailed: "The request list could not be loaded.",
    bridgeMissing: "AxonHub bridge did not load.",
  },
};

const titleEl = document.querySelector("#title");
const filterLabel = document.querySelector("#filter-label");
const filterEl = document.querySelector("#client-filter");
const windowLabel = document.querySelector("#window-label");
const windowEl = document.querySelector("#window");
const limitLabel = document.querySelector("#limit-label");
const limitEl = document.querySelector("#limit");
const idleRefreshLabel = document.querySelector("#idle-refresh-label");
const idleRefreshEl = document.querySelector("#idle-refresh");
const busyRefreshLabel = document.querySelector("#busy-refresh-label");
const busyRefreshEl = document.querySelector("#busy-refresh");
const updatedEl = document.querySelector("#updated");
const hintEl = document.querySelector("#hint");
const statusEl = document.querySelector("#status");
const stageScroll = document.querySelector("#stage-scroll");
const stage = document.querySelector("#stage");
const wires = document.querySelector("#wires");
const tickEl = document.querySelector("#tick");
const summaryEl = document.querySelector("#summary");
const focusBar = document.querySelector("#focus-bar");
const focusTag = document.querySelector("#focus-tag");
const clearButton = document.querySelector("#clear-selection");
const overviewNote = document.querySelector("#overview-note");
const organizeLayoutEl = document.querySelector("#organize-layout");
const app = document.querySelector("#app");
const statsBlock = document.querySelector("#stats-block");
const sampleNoteText = document.querySelector("#sample-note-text");
const statsHintEl = document.querySelector("#stats-hint");
const countsEl = document.querySelector("#counts");
const logPanel = document.querySelector("#log-panel");
const logTitle = document.querySelector("#log-title");
const logHint = document.querySelector("#log-hint");
const logWrap = document.querySelector("#log-wrap");
const logPager = document.querySelector("#log-pager");
const pagerInfo = document.querySelector("#pager-info");
const pagerPage = document.querySelector("#pager-page");
const pageSizeLabel = document.querySelector("#page-size-label");
const pageSizeEl = document.querySelector("#page-size");
const pageFirstEl = document.querySelector("#page-first");
const pagePrevEl = document.querySelector("#page-prev");
const pageNextEl = document.querySelector("#page-next");
const pageLastEl = document.querySelector("#page-last");
const emptyEl = document.querySelector("#empty");
const emptyText = document.querySelector("#empty-text");
const colClients = document.querySelector("#col-clients");
const colReqModels = document.querySelector("#col-reqmodels");
const colKeys = document.querySelector("#col-keys");
const colHub = document.querySelector("#col-hub");
const colChannels = document.querySelector("#col-channels");
const colExeModels = document.querySelector("#col-exemodels");
const flowPanel = document.querySelector("#flow-panel");
const flowNote = document.querySelector("#flow-note");
const flowLegend = document.querySelector("#flow-legend");
const flowDetail = document.querySelector("#flow-detail");
const graphModeEl = document.querySelector("#graph-mode");
const recentLabelEl = document.querySelector("#recent-label");
const recentEl = document.querySelector("#recent");
const showCountEl = document.querySelector("#show-count");
const showCountLabel = document.querySelector("#show-count-label");
const showCostEl = document.querySelector("#show-cost");
const showCostLabel = document.querySelector("#show-cost-label");
const showFailuresEl = document.querySelector("#show-failures");
const showFailuresLabel = document.querySelector("#show-failures-label");
const liveOnlyEl = document.querySelector("#live-only");
const liveOnlyLabel = document.querySelector("#live-only-label");

let locale = document.documentElement.lang || "en";
let text = copy(locale);
let mode = DEFAULT_WINDOW;
let limit = DEFAULT_LIMIT;
let refreshIdle = DEFAULT_REFRESH_IDLE;
let refreshBusy = DEFAULT_REFRESH_BUSY;
let fetchedLimit = DEFAULT_LIMIT;
let clientFilter = "all";
let pendingFilter = "";
let canWriteKV = false;
let prefsKey = prefsKeyFor(null);
let prefsTimer = 0;
const PREFS_TIMEOUT_MS = 2500;
const PREFS_DEBOUNCE_MS = 1000;
let selectedId = "";
let namesDenied = false;
let latestRequests = [];
let latestHistoryCount = 0;
let historyCache = [];
let historyCacheKey = "";
let historyUpdatedSince = null;
let historySnapshotAt = 0;
let historyComplete = false;
let latestInFlightMore = false;
let latestTotals = null;
let statsAt = 0;
let statsLoaded = false;
let statsError = false;
let statsMode = "";
let statsToken = 0;
let statsVersion = 0;
// Requests the flow graph protects across a poll: every live or stale request
// it drew, plus the requests behind the current focus and selection. Linger,
// stale visibility and terminal-lookup priority follow this set. Execution
// lookups keep their own small budget (visibleExecutionIds over the ten
// buildStage lanes) and never define what the graph may show.
let protectedIds = new Set();
let focusedIds = new Set();
let prevRequests = new Map();
let fetchedAt = null;
let hasInFlight = false;
let loadedOnce = false;
let timer = 0;
let fetching = false;
let queued = false;
let generation = 0;
let filterKey = "";
let barFocus = "";
let seenRows = null;
// Client-side list paging. pageScope resets to the first (newest) page when
// the listed set changes meaning (window, client filter, focus). The page
// follows the selected row, also when polls shift it to another page, until
// the user turns a page by hand; pageDetachedId remembers that choice.
let pageSize = DEFAULT_PAGE_SIZE;
let pageIndex = 0;
let pageScope = "";
let pageDetachedId = "";
let lastLog = null;
let graphMode = DEFAULT_GRAPH_MODE;
let recentMinutes = DEFAULT_RECENT_MINUTES;
let showCount = true;
let showCost = true;
let showFailures = true;
let liveOnly = false;
// Flow view state. flowFocus is { type: "node", id, key, node } or
// { type: "path", key }; it is independent of the selected request id, which
// still drives execution lookups and the detail line.
let flowFocus = null;
let flowOrder = {};
let flowLayoutScope = "";
let flowLayoutPending = true;
let flowModel = null;
let flowFrame = 0;
let flowCompact = false;
let flowCards = new Map();
let flowGroups = new Map();
let flowRoutes = new Map();
let graphModeButtons = [];
// Hover/keyboard preview of a node's or line's paths. It only overrides the
// highlight; it never changes focus, selection or the log.
let flowPreview = null;
let restoringFocus = false;
const lingering = new Map();
const staleTracking = new Map();
let terminalQueue = [];
let listsUnavailable = false;
// Queue ids without retry metadata are deferred. A failed/fatal response adds
// attempts and a deadline; a resolved row or fresh snapshot removes both.
const terminalRetry = new Map();
const TERMINAL_BACKOFF_MS = [10_000, 30_000, 120_000, 600_000];
const TERMINAL_FATAL_RETRY_MS = 60_000;
let lingerTimer = 0;
let stopTheme = () => {};

applyStaticCopy();
wireControls();

const bridge = window.axonhub;
if (!bridge || typeof bridge.ready !== "function") {
  statusEl.hidden = false;
  statusEl.textContent = text.bridgeMissing;
} else {
  const onPageHide = () => {
    stopTheme();
    clearTimeout(timer);
    clearTimeout(lingerTimer);
    if (prefsTimer) {
      // Best effort: a pending save should not wait out the debounce when the
      // page goes away.
      clearTimeout(prefsTimer);
      writePrefs();
    }
  };
  window.addEventListener("pagehide", onPageHide, { once: true });
  document.addEventListener("visibilitychange", () => {
    if (document.hidden) {
      clearTimeout(timer);
      timer = 0;
      return;
    }
    poll();
  });
  start().catch(showError);
}

function copy(nextLocale) {
  return isChinese(nextLocale) ? COPY.zh : COPY.en;
}

function applyStaticCopy() {
  text = copy(locale);
  filterKey = "";
  document.title = text.title;
  titleEl.textContent = text.title;
  logTitle.textContent = text.logTitle;
  filterLabel.textContent = text.filter;
  clearButton.textContent = text.backToLive;
  wires.setAttribute("aria-label", text.tracksLabel);
  fillWindow();
  fillLimit();
  fillIdleRefresh();
  fillBusyRefresh();
  fillPageSize();
  fillFlowControls();
  if (!fetchedAt) updatedEl.textContent = text.loading;
  if (!hintEl.hidden) hintEl.textContent = text.channelHint;
  statsHintEl.textContent = text.statsHint;
}

function applyTheme(theme) {
  document.documentElement.dataset.theme = theme && theme.theme ? theme.theme : "light";
}

async function start() {
  const init = await bridge.ready();
  locale = init.locale || "en";
  document.documentElement.lang = locale;
  applyTheme(init);
  stopTheme = bridge.onTheme(applyTheme);
  applyStaticCopy();
  // Restore saved parameters before the first poll so the page opens in the
  // user's own configuration. Any failure falls back to the defaults.
  await loadPrefs(init);
  applyStaticCopy();
  poll();
}

// A bridge call that never settles must not hold the first poll hostage.
function withTimeout(promise, ms) {
  return new Promise((resolve) => {
    const timerId = setTimeout(() => resolve(null), ms);
    Promise.resolve(promise).then((value) => {
      clearTimeout(timerId);
      resolve(value);
    }, () => {
      clearTimeout(timerId);
      resolve(null);
    });
  });
}

async function loadPrefs(init) {
  canWriteKV = Boolean(init && init.canWriteKV);
  const me = await withTimeout(settle(() => bridge.graphql(meQuery())), PREFS_TIMEOUT_MS);
  const userId = me && me.ok ? meIdOf(me.value) : null;
  prefsKey = prefsKeyFor(userId);
  const stored = await withTimeout(settle(() => bridge.graphql(pluginKVQuery(prefsKey))), PREFS_TIMEOUT_MS);
  const raw = stored && stored.ok ? kvValueOf(stored.value) : null;
  applyPrefs(raw ? parsePrefs(raw) : defaultPrefs());
}

function applyPrefs(prefs) {
  const next = clampPrefs(prefs);
  mode = clampWindow(next.window);
  limit = clampLimit(next.limit);
  refreshIdle = clampRefreshIdle(next.refreshIdle);
  refreshBusy = clampRefreshBusy(next.refreshBusy);
  graphMode = clampGraphMode(next.graphMode);
  recentMinutes = clampRecentMinutes(next.recentMinutes);
  showCount = next.showCount;
  showCost = next.showCost;
  showFailures = next.showFailures;
  liveOnly = next.liveOnly;
  pageSize = clampPageSize(next.pageSize);
  // The client filter options only exist after the first load, so the saved
  // value is applied once those options are built.
  pendingFilter = clampClientFilter(next.clientFilter);
}

function currentPrefs() {
  return clampPrefs({
    window: mode,
    limit,
    refreshIdle,
    refreshBusy,
    clientFilter,
    graphMode,
    recentMinutes,
    showCount,
    showCost,
    showFailures,
    liveOnly,
    pageSize,
  });
}

function savePrefsLater() {
  if (!canWriteKV) return;
  clearTimeout(prefsTimer);
  prefsTimer = setTimeout(writePrefs, PREFS_DEBOUNCE_MS);
}

async function writePrefs() {
  prefsTimer = 0;
  if (!canWriteKV) return;
  try {
    const response = await bridge.graphql(setPluginKVQuery(prefsKey, serializePrefs(currentPrefs())));
    const errors = errorsOf(response);
    if (errors.length) {
      console.warn("live prefs not saved:", errors.map((error) => error && error.message).filter(Boolean).join(" "));
    }
  } catch (error) {
    console.warn("live prefs not saved:", (error && error.message) || error);
  }
}

function wireControls() {
  filterEl.addEventListener("change", () => {
    clientFilter = clampClientFilter(filterEl.value);
    filterEl.value = clientFilter;
    savePrefsLater();
    protectedIds = new Set();
    focusedIds = new Set();
    if (loadedOnce) render();
    // Execution lookups follow the filtered lanes, so refresh them.
    poll();
  });
  windowEl.addEventListener("change", () => {
    const next = clampWindow(windowEl.value);
    windowEl.value = next;
    if (next === mode) return;
    mode = next;
    savePrefsLater();
    // Keep the global stats throttle: the new window waits for the remaining
    // interval instead of issuing a fresh stats query immediately.
    latestTotals = null;
    statsMode = "";
    statsLoaded = false;
    statsError = false;
    statsVersion += 1;
    latestHistoryCount = 0;
    protectedIds = new Set();
    focusedIds = new Set();
    if (loadedOnce) render();
    poll();
  });
  limitEl.addEventListener("change", () => {
    const next = clampLimit(limitEl.value);
    limitEl.value = String(next);
    if (next === limit) return;
    limit = next;
    savePrefsLater();
    poll();
  });
  idleRefreshEl.addEventListener("change", () => {
    const next = clampRefreshIdle(idleRefreshEl.value);
    idleRefreshEl.value = String(next);
    if (next === refreshIdle) return;
    refreshIdle = next;
    savePrefsLater();
    // Re-arm the timer with the new cadence instead of waiting out the old one.
    if (!fetching) poll();
  });
  busyRefreshEl.addEventListener("change", () => {
    const next = clampRefreshBusy(busyRefreshEl.value);
    busyRefreshEl.value = String(next);
    if (next === refreshBusy) return;
    refreshBusy = next;
    savePrefsLater();
    if (!fetching) poll();
  });
  logWrap.addEventListener("click", (event) => {
    const row = event.target.closest("tr[data-id]");
    if (!row) return;
    selectTrack(row.dataset.id);
  });
  logWrap.addEventListener("keydown", (event) => {
    if (event.key !== "Enter" && event.key !== " ") return;
    const row = event.target.closest("tr[data-id]");
    if (!row) return;
    event.preventDefault();
    row.click();
  });
  wirePager();
  wireFlowControls();
  clearButton.addEventListener("click", () => {
    clearFocus();
  });
  document.addEventListener("keydown", (event) => {
    if (event.key !== "Escape") return;
    clearPreview();
    clearFocus();
  });
}

function selectTrack(id) {
  selectedId = toggleSelection(selectedId, id);
  render();
}

function windowLabelFor(id) {
  return (text.windows && text.windows[id]) || id;
}

function fillWindow() {
  windowLabel.textContent = text.window;
  windowEl.setAttribute("aria-label", text.window);
  windowEl.replaceChildren();
  for (const option of WINDOW_OPTIONS) {
    const el = document.createElement("option");
    el.value = option.id;
    el.textContent = windowLabelFor(option.id);
    windowEl.append(el);
  }
  windowEl.value = mode;
}

function fillLimit() {
  limitLabel.textContent = text.limit;
  limitEl.setAttribute("aria-label", text.limit);
  limitEl.title = text.limitTitle;
  limitEl.replaceChildren();
  for (const value of LIMITS) {
    const option = document.createElement("option");
    option.value = String(value);
    option.textContent = text.limitOption(value);
    limitEl.append(option);
  }
  limitEl.value = String(limit);
}

function fillPageSize() {
  pageSizeLabel.textContent = text.pageSize;
  pageSizeEl.setAttribute("aria-label", text.pageSize);
  pageSizeEl.replaceChildren();
  for (const size of PAGE_SIZES) {
    const option = document.createElement("option");
    option.value = String(size);
    option.textContent = text.pageSizeOption(size);
    pageSizeEl.append(option);
  }
  pageSizeEl.value = String(pageSize);
  for (const [el, label] of [[pageFirstEl, text.firstPage], [pagePrevEl, text.previousPage],
    [pageNextEl, text.nextPage], [pageLastEl, text.lastPage]]) {
    el.setAttribute("aria-label", label);
    el.title = label;
  }
}

function wirePager() {
  pageSizeEl.addEventListener("change", () => {
    const next = clampPageSize(pageSizeEl.value);
    pageSizeEl.value = String(next);
    if (next === pageSize) return;
    // Keep the first row of the current page on screen.
    const firstRow = pageIndex * pageSize;
    pageSize = next;
    pageIndex = Math.floor(firstRow / next);
    savePrefsLater();
    repaintLog();
  });
  const go = (el, target) => el.addEventListener("click", () => {
    if (el.disabled) return;
    pageIndex = target();
    pageDetachedId = selectedId;
    repaintLog(true);
  });
  go(pageFirstEl, () => 0);
  go(pagePrevEl, () => pageIndex - 1);
  go(pageNextEl, () => pageIndex + 1);
  go(pageLastEl, () => Number.MAX_SAFE_INTEGER);
}

function repaintLog(toTop) {
  if (!lastLog) return;
  if (toTop) logWrap.scrollTop = 0;
  paintLog(lastLog);
}

function fillIdleRefresh() {
  idleRefreshLabel.textContent = text.idleRefresh;
  idleRefreshEl.setAttribute("aria-label", text.idleRefresh);
  idleRefreshEl.replaceChildren();
  for (const seconds of REFRESH_IDLE_SECONDS) {
    const option = document.createElement("option");
    option.value = String(seconds);
    option.textContent = text.refreshOption(seconds);
    idleRefreshEl.append(option);
  }
  idleRefreshEl.value = String(refreshIdle);
}

function fillBusyRefresh() {
  busyRefreshLabel.textContent = text.busyRefresh;
  busyRefreshEl.setAttribute("aria-label", text.busyRefresh);
  busyRefreshEl.replaceChildren();
  for (const value of REFRESH_BUSY_OPTIONS) {
    const option = document.createElement("option");
    option.value = String(value);
    option.textContent = value === FOLLOW_REFRESH ? text.followRefresh : text.refreshOption(value);
    busyRefreshEl.append(option);
  }
  busyRefreshEl.value = String(refreshBusy);
}

function fillFlowControls() {
  graphModeEl.setAttribute("aria-label", text.graphModeLabel);
  graphModeEl.replaceChildren();
  graphModeButtons = GRAPH_MODES.map((id) => {
    const button = document.createElement("button");
    button.type = "button";
    button.dataset.mode = id;
    button.textContent = text.graphModes[id];
    button.setAttribute("aria-pressed", id === graphMode ? "true" : "false");
    graphModeEl.append(button);
    return button;
  });
  recentLabelEl.textContent = text.recentLabel;
  recentEl.setAttribute("aria-label", text.recentLabel);
  recentEl.replaceChildren();
  for (const minutes of RECENT_MINUTES) {
    const option = document.createElement("option");
    option.value = String(minutes);
    option.textContent = text.recentOption(minutes);
    recentEl.append(option);
  }
  recentEl.value = String(recentMinutes);
  showCountLabel.textContent = text.showCount;
  showCostLabel.textContent = text.showCost;
  showFailuresLabel.textContent = text.showFailures;
  organizeLayoutEl.textContent = text.organizeLayout;
  liveOnlyLabel.textContent = text.liveOnly;
  showCountEl.checked = showCount;
  showCostEl.checked = showCost;
  showFailuresEl.checked = showFailures;
  liveOnlyEl.checked = liveOnly;
}

function poll() {
  clearTimeout(timer);
  timer = 0;
  if (fetching) {
    queued = true;
    return;
  }
  fetching = true;
  const gen = ++generation;
  load(gen).catch((error) => {
    if (gen === generation) showError(error);
  }).finally(() => {
    fetching = false;
    if (queued) {
      queued = false;
      poll();
      return;
    }
    if (gen === generation) schedule();
  });
}

function schedule() {
  clearTimeout(timer);
  timer = 0;
  if (document.hidden) return;
  // The cadence follows the last completed load: work in flight may poll
  // faster, an empty page idles. Before the first load (and right after a
  // window or filter change) the idle cadence applies.
  const seconds = effectiveRefresh(refreshIdle, refreshBusy, loadedOnce && hasInFlight);
  // Only unattempted work accelerates polling. Failed/fatal items keep their
  // own retry deadlines and must not override the user's refresh cadence.
  // Both lists failing prevents queue work entirely. Wait at the user's normal
  // cadence until a list recovers; do not blame unqueried ids for the outage.
  const deferred = !listsUnavailable && terminalQueue.some((id) => !terminalRetry.has(id));
  timer = setTimeout(poll, (deferred ? Math.min(seconds, 2) : seconds) * 1000);
}

async function load(gen) {
  const windowMode = mode;
  const now = new Date();
  const since = sinceFor(windowMode, now).toISOString();
  const first = effectiveLimit(limit);
  const cacheKey = `${windowMode}|${clampLimit(limit)}|${clientFilter}`;
  const isCurrent = () => gen === generation && cacheKey === `${mode}|${clampLimit(limit)}|${clientFilter}`;
  const fullHistory = historySnapshotDue(cacheKey, historyCacheKey, historySnapshotAt, now.getTime(), historyComplete);
  const updatedSince = fullHistory ? null : historyUpdatedSince;
  const previousRequests = prevRequests;
  maybeRefreshStats(since, now, windowMode);

  const withChannel = !namesDenied;
  let [history, inflight] = await Promise.all([
    fetchHistory(withChannel, { since, updatedSince }, isCurrent),
    fetchInflight(withChannel, gen, windowMode),
  ]);
  if (!isCurrent() || history.aborted || inflight.aborted) return;

  let listErrors = [
    ...history.errors,
    ...(history.error ? [{ message: history.error.message }] : []),
    ...inflight.errors,
    ...(inflight.error ? [{ message: inflight.error.message }] : []),
  ];

  if (withChannel) {
    // Retry only the side whose own query hit the channel-object FORBIDDEN.
    // A failed retry never replaces an original successful response.
    const plan = channelRetryPlan(true, history.errors, inflight.errors);
    let historyRetryOk = !plan.history;
    let inflightRetryOk = !plan.inflight;
    if (plan.history) {
      const retry = await fetchHistory(false, { since, updatedSince }, isCurrent);
      if (!isCurrent() || retry.aborted) return;
      listErrors.push(...retry.errors, ...(retry.error ? [{ message: retry.error.message }] : []));
      historyRetryOk = retry.ok && !retry.error && retry.errors.length === 0;
      if (historyRetryOk) history = retry;
    }
    if (plan.inflight) {
      const retry = await fetchInflight(false, gen, windowMode);
      if (!isCurrent() || retry.aborted) return;
      listErrors.push(...retry.errors, ...(retry.error ? [{ message: retry.error.message }] : []));
      if (retry.ok && !retry.error && retry.errors.length === 0) {
        inflightRetryOk = true;
        inflight = retry;
      } else {
        inflightRetryOk = false;
      }
    }
    if ((plan.history || plan.inflight) && historyRetryOk && inflightRetryOk) {
      namesDenied = true;
      showHint(true);
    }
  }

  const inflightReady = inflight.ok;
  const historyReady = history.ok;
  listsUnavailable = !historyReady && !inflightReady;
  if (listsUnavailable) {
    showProblems(listErrors, true);
    return;
  }

  const inflightRequests = inflightReady ? inflight.nodes : [];
  const historyClean = historyReady && !history.error && history.errors.length === 0;
  let nextHistory = mergeHistory(fullHistory && historyClean ? [] : (cacheKey === historyCacheKey ? historyCache : []),
    historyReady ? history.nodes : [], { since });
  let historyRequests = nextHistory.slice(0, first);

  // Lifecycle transitions use the complete fresh set before latest-N membership
  // is selected. A long request must not vanish just because it is an old row.
  const fresh = mergeRequests(inflightRequests, historyReady ? history.nodes : []);
  const retainedCompletions = fresh.filter((item) => {
    const before = previousRequests.get(item.id);
    const tracked = staleTracking.get(item.id);
    const trackedVisible = tracked && tracked.visible && backfillDecision(Date.now(), tracked.since, null, false) !== "expire";
    return ((before && isLiveStatus(before.status)) || tracked) && !isLiveStatus(item.status)
      && (protectedIds.has(item.id) || trackedVisible || item.id === selectedId);
  });
  const pendingCompletions = new Map(retainedCompletions.map((item) => [item.id, item]));
  const currentIds = new Set(fresh.map((item) => item.id));
  terminalQueue = terminalQueue.filter((id) => !currentIds.has(id));
  for (const id of currentIds) terminalRetry.delete(id);
  for (const id of [...staleTracking.keys()]) {
    if (currentIds.has(id)) staleTracking.delete(id);
  }
  let requests = mergeRequests(inflightRequests, historyRequests.filter((item) => !staleTracking.has(item.id)));
  const candidates = new Set([
    ...terminalQueue,
    ...staleTracking.keys(),
    ...retiredLiveIds(previousRequests, fresh),
  ]);
  const missing = [...candidates].filter((id) => !currentIds.has(id));
  if (missing.length) {
    const stateOutcome = await fetchTerminalStates(missing, isCurrent);
    if (!isCurrent()) return;
    if (stateOutcome.errors.length) listErrors = [...listErrors, ...stateOutcome.errors];
    const keep = [];
    for (const id of missing) {
      const row = stateOutcome.rows.get(id) || { resolved: false, request: null };
      const tracked = staleTracking.get(id);
      const since = tracked ? tracked.since : Date.now();
      if (stateOutcome.deferred.has(id)) {
        // Not yet queried: preserve any visible fallback without starting TTL.
        const base = (tracked && tracked.request) || previousRequests.get(id);
        const retry = terminalRetry.get(id);
        if (base && !tracked) staleTracking.set(id, {
          since: retry ? retry.failedAt : null,
          visible: protectedIds.has(id) || id === selectedId,
          request: { ...base, status: "stale" },
        });
        continue;
      }
      const failureSince = Number.isFinite(since) ? since : Date.now();
      const decision = backfillDecision(Date.now(), failureSince, row.request, row.resolved);
      if (decision === "active") {
        staleTracking.delete(id);
        keep.push(row.request);
        continue;
      }
      if (decision === "terminal") {
        staleTracking.delete(id);
        const trackedVisible = tracked && tracked.visible && backfillDecision(Date.now(), tracked.since, null, false) !== "expire";
        if (protectedIds.has(id) || trackedVisible || id === selectedId) {
          pendingCompletions.set(id, row.request);
        }
        keep.push(row.request);
        continue;
      }
      if (decision === "gone") {
        // A complete idIn response omitted this id: stop active tracking.
        staleTracking.delete(id);
        lingering.delete(id);
        continue;
      }
      if (decision === "expire") {
        // Expiry only ends visibility, never deletes a cached request. Keep
        // cached unknowns queued; rows evicted from the window need no tracking.
        if (tracked && nextHistory.some((item) => item.id === id)) staleTracking.set(id, { ...tracked, visible: false });
        else staleTracking.delete(id);
        continue;
      }
      const base = row.request || (tracked && tracked.request) || previousRequests.get(id);
      if (base) {
        staleTracking.set(id, {
          since: failureSince,
          visible: Boolean((tracked && tracked.visible) || protectedIds.has(id) || id === selectedId),
          request: { ...base, status: "stale" },
        });
      } else {
        staleTracking.delete(id);
      }
    }
    const deletedIds = [...stateOutcome.rows].filter(([, row]) => row.resolved && !row.request).map(([id]) => id);
    nextHistory = mergeHistory(nextHistory, keep, { since, deletedIds });
    historyRequests = nextHistory.slice(0, first);
    const missingSet = new Set(missing);
    const shown = mergeRequests(requests.filter((item) => !missingSet.has(item.id)),
      historyRequests.filter((item) => !staleTracking.has(item.id)));
    const historyIds = new Set(historyRequests.map((item) => item.id));
    const visibleKeep = keep.filter((item) => isLiveStatus(item.status) || historyIds.has(item.id)
      || protectedIds.has(item.id) || pendingCompletions.has(item.id) || item.id === selectedId);
    requests = mergeRequests(visibleKeep, shown);
  }

  requests = mergeRequests(requests, retainedCompletions);
  for (const item of requests) {
    const before = previousRequests.get(item.id);
    if (before && isLiveStatus(before.status) && !isLiveStatus(item.status)) pendingCompletions.set(item.id, item);
  }
  // Preview-only completion rows select final-attempt lookups. Their visible
  // linger interval starts at commit, after slow or failed lookups settle.
  const previewLingering = new Map(lingeringItems().map((item) => [item.id, item]));
  for (const [id, request] of pendingCompletions) previewLingering.set(id, { id, doneAt: now.getTime(), request });
  const preview = buildStage({
    requests,
    now,
    window: windowMode === "today" ? "today" : "live",
    windowMs: windowMsFor(windowMode),
    selectedId,
    clientFilter,
    limit: first,
    totals: statsTotalsForWindow(statsMode, windowMode, latestTotals, statsLoaded),
    historyCount: latestHistoryCount,
    lingering: [...previewLingering.values()],
    stale: staleItems(),
    inFlightTotal: clientFilter === "all" && statsWindowMatches(statsMode, mode) ? (latestTotals && latestTotals.inFlight) : null,
    inFlightMore: clientFilter === "all" ? inflight.more : false,
  });
  // A selection made from a focused log may be a cached row outside the
  // current list. Its attempts land on the cache copy instead of being
  // dropped; a finished one that already carries attempts is not re-queried.
  const listedIds = new Set(requests.map((item) => item.id));
  const cachedSelection = selectedId && !listedIds.has(selectedId)
    ? nextHistory.find((item) => item.id === selectedId) || null
    : null;
  const cachedDone = cachedSelection && !isLiveStatus(cachedSelection.status) && Array.isArray(cachedSelection.executions);
  const ids = visibleExecutionIds(preview.tracks, cachedDone ? "" : selectedId);
  let executionErrors = [];
  for (const batch of requestBatches(ids)) {
    let outcome = await settle(() => bridge.graphql(executionsQuery(batch, !namesDenied)));
    if (!isCurrent()) return;
    let result = outcome.ok ? outcome.value : null;
    let resultErrors = errorsOf(result);
    if (!namesDenied && hasForbidden(resultErrors)) {
      const retry = await settle(() => bridge.graphql(executionsQuery(batch, false)));
      if (!isCurrent()) return;
      if (retry.ok && connectionOf(retry.value) && errorsOf(retry.value).length === 0) {
        namesDenied = true;
        showHint(true);
        outcome = retry;
        result = retry.value;
        resultErrors = [];
      } else {
        outcome = retry;
        result = retry.ok ? retry.value : null;
        resultErrors = retry.ok && errorsOf(retry.value).length
          ? errorsOf(retry.value)
          : [{ message: retry.error ? retry.error.message : text.loadFailed }];
      }
    }
    resultErrors = [...resultErrors, ...transportErrors(outcome)];
    executionErrors.push(...resultErrors);
    requests = attachExecutions(requests, batch, (result && result.data) || {});
    if (cachedSelection && batch.includes(cachedSelection.id) && !resultErrors.length) {
      nextHistory = attachCachedExecutions(nextHistory, [cachedSelection.id], (result && result.data) || {});
    }
    if (!resultErrors.length) {
      const deletedIds = [...readStateNodes(result && result.data, batch)]
        .filter(([, row]) => row.resolved && !row.request).map(([id]) => id);
      const deleted = new Set(deletedIds);
      requests = requests.filter((item) => !deleted.has(item.id));
      nextHistory = mergeHistory(nextHistory, [], { since, deletedIds });
      terminalQueue = terminalQueue.filter((id) => !deleted.has(id));
      for (const id of deleted) {
        pendingCompletions.delete(id);
        lingering.delete(id);
        staleTracking.delete(id);
        terminalRetry.delete(id);
      }
    }
  }
  if (!isCurrent()) return;

  const committedAt = Date.now();
  const committedById = new Map(requests.map((item) => [item.id, item]));
  for (const [id, item] of lingering) {
    const updated = committedById.get(id);
    if (updated) lingering.set(id, { ...item, request: updated });
  }
  for (const id of pendingCompletions.keys()) {
    const request = committedById.get(id);
    if (request) lingering.set(id, { at: committedAt, request });
  }
  if (pendingCompletions.size) armLinger();
  showProblems([...listErrors, ...executionErrors], false);
  nextHistory = mergeHistory(nextHistory, requests.filter((item) => nextHistory.some((cached) => cached.id === item.id)), { since });
  if (historyReady) {
    historyCache = nextHistory;
    historyCacheKey = cacheKey;
    historyComplete = !history.error && history.errors.length === 0 && (fullHistory || !history.more);
    if (historyComplete) {
      historyUpdatedSince = historyWatermark(history.nodes, updatedSince);
      historyComplete = Boolean(historyUpdatedSince);
      if (fullHistory) historySnapshotAt = now.getTime();
    }
  } else if (cacheKey === historyCacheKey) {
    historyCache = nextHistory;
  }
  latestRequests = requests;
  latestInFlightMore = inflight.more;
  latestHistoryCount = Math.min(first, nextHistory.length);
  fetchedLimit = first;
  fetchedAt = now;
  prevRequests = new Map(requests.map((item) => [item.id, item]));
  hasInFlight = (latestTotals && latestTotals.inFlight > 0)
    || requests.some((item) => isLiveStatus(item.status))
    || [...lingering.values()].some((item) => isLiveStatus(item.request && item.request.status));
  render({ loaded: true });
  paintTick(true);
}

async function fetchHistory(withChannel, { since, updatedSince }, isCurrent) {
  let after = null;
  let more = false;
  const seen = new Set();
  const nodes = [];
  const errors = [];
  while (nodes.length < HISTORY_BUDGET) {
    const vars = { since, first: Math.min(HISTORY_LIMIT, HISTORY_BUDGET - nodes.length), after };
    if (updatedSince) vars.updatedSince = updatedSince;
    const outcome = await settle(() => bridge.graphql(historyQuery(withChannel, Boolean(updatedSince)), vars));
    if (!isCurrent()) return { aborted: true, ok: false, nodes, more, errors };
    if (!outcome.ok) return { ok: nodes.length > 0, error: outcome.error, nodes, more, errors };
    errors.push(...errorsOf(outcome.value));
    const connection = connectionOf(outcome.value);
    if (!connection || errors.length) return { ok: false, nodes, more, errors };
    const page = nodesOf(connection).slice(0, HISTORY_BUDGET - nodes.length);
    nodes.push(...page.map(mapRequest).filter(Boolean));
    const info = pageInfoOf(connection);
    more = info.hasNext;
    if (!more) break;
    if (!page.length || !info.endCursor || seen.has(info.endCursor)) {
      return { ok: true, error: new Error("History cursor did not advance."), nodes, more, errors };
    }
    seen.add(info.endCursor);
    after = info.endCursor;
  }
  return { ok: true, nodes, more, errors };
}

async function fetchInflight(withChannel, gen, windowMode) {
  let after = null;
  let more = false;
  const nodes = [];
  const errors = [];
  let lastResponse = null;
  while (true) {
    const outcome = await settle(() => bridge.graphql(inflightQuery(withChannel), { first: INFLIGHT_LIMIT, after }));
    if (gen !== generation || windowMode !== mode) return { aborted: true, ok: false, nodes, more, errors };
    if (!outcome.ok) return { ok: nodes.length > 0, error: outcome.error, nodes, more, errors };
    lastResponse = outcome.value;
    errors.push(...errorsOf(lastResponse));
    const connection = connectionOf(lastResponse);
    if (!connection) return { ok: nodes.length > 0, response: lastResponse, nodes, more, errors };
    for (const node of nodesOf(connection)) {
      const mapped = mapRequest(node);
      if (mapped) nodes.push(mapped);
    }
    if (nodes.length >= INFLIGHT_BUDGET) {
      more = pageInfoOf(connection).hasNext;
      break;
    }
    const cursor = nextInflightCursor(connection, nodes.length, INFLIGHT_BUDGET);
    if (!cursor || cursor === after) {
      more = false;
      break;
    }
    after = cursor;
    more = true;
  }
  return { ok: true, response: lastResponse, nodes, more, errors };
}

async function fetchTerminalStates(ids, isCurrent) {
  const wanted = new Set(ids);
  const ordered = [...new Set([...terminalQueue.filter((id) => wanted.has(id)), ...ids])];
  // Focus and selection first, then everything else the graph drew.
  const focused = new Set([...focusedIds, selectedId]);
  const eligible = ordered.filter((id) => {
    const retry = terminalRetry.get(id);
    return !retry || Date.now() >= retry.nextAttemptAt;
  });
  // Deferred work drains first. Visible items only take precedence within the
  // same retry class so a failing visible request cannot starve the backlog.
  const untried = eligible.filter((id) => !terminalRetry.has(id));
  const retrying = eligible.filter((id) => terminalRetry.has(id));
  const tier = (id) => (focused.has(id) ? 0 : (protectedIds.has(id) ? 1 : 2));
  const prioritize = (list) => list.map((id, index) => ({ id, index }))
    .sort((left, right) => tier(left.id) - tier(right.id) || left.index - right.index).map((item) => item.id);
  const work = requestBatches([...prioritize(untried), ...prioritize(retrying)]).map((batch) => ({ ids: batch, split: false }));
  const rows = readStateNodes(null, ids);
  const deferred = new Set(ids);
  const allErrors = [];
  let queries = 0;
  // Count actual bridge calls, including permission and size retries. Unfinished
  // ids lead the next cycle's queue; failed ids rotate behind them for fairness.
  while (work.length && queries < TERMINAL_QUERY_BUDGET) {
    const entry = work.shift();
    const batch = entry.ids;
    for (const id of batch) deferred.delete(id);
    let withoutChannel = Boolean(entry.withoutChannel || namesDenied);
    let downgradePending = Boolean(entry.downgradePending);
    let outcome = await settle(() => bridge.graphql(requestStateQuery(batch, !withoutChannel)));
    queries += 1;
    if (!isCurrent()) return { rows, deferred, errors: allErrors };
    let result = outcome.ok ? outcome.value : null;
    let errors = [...errorsOf(result), ...transportErrors(outcome)];
    let permissionDenied = withoutChannel && hasForbidden(errors);
    if (!withoutChannel && hasForbidden(errors) && queries < TERMINAL_QUERY_BUDGET) {
      withoutChannel = true;
      downgradePending = true;
      const retry = await settle(() => bridge.graphql(requestStateQuery(batch, false)));
      queries += 1;
      if (!isCurrent()) return { rows, deferred, errors: allErrors };
      const retryResult = retry.ok ? retry.value : null;
      const retryErrors = [...errorsOf(retryResult), ...transportErrors(retry)];
      permissionDenied = hasForbidden(retryErrors);
      if (retry.ok && connectionOf(retryResult) && retryErrors.length === 0) {
        namesDenied = true;
        showHint(true);
        outcome = retry;
        result = retryResult;
        errors = [];
      } else {
        outcome = retry;
        errors.push(...retryErrors);
      }
    }
    const oversized = errors.some(isLookupSizeError) || (!outcome.ok && isLookupSizeError(outcome.error));
    if (oversized && !entry.split && batch.length > 1 && queries < TERMINAL_QUERY_BUDGET) {
      const middle = Math.ceil(batch.length / 2);
      // Only response-volume errors can recover by halving; selection-shape
      // complexity cannot. Each half gets one attempt, never recursive splits.
      work.unshift({ ids: batch.slice(0, middle), split: true, withoutChannel, downgradePending },
        { ids: batch.slice(middle), split: true, withoutChannel, downgradePending });
      if (queries + 2 > TERMINAL_QUERY_BUDGET) allErrors.push(...errors);
      continue;
    }
    if (downgradePending && !errors.length && connectionOf(result)) {
      namesDenied = true;
      showHint(true);
    }
    allErrors.push(...errors);
    const fatal = errors.some(isComplexityError) || permissionDenied;
    for (const [id, row] of readStateNodes(errors.length ? null : result && result.data, batch)) {
      rows.set(id, row);
      if (row.resolved) terminalRetry.delete(id);
      else noteTerminalFailure(id, fatal);
    }
  }
  // Split children left over after a failed volume lookup were attempted as
  // part of the parent batch; back them off rather than relabeling as new work.
  for (const entry of work) {
    for (const id of entry.ids) {
      if (!deferred.has(id)) noteTerminalFailure(id, false);
    }
  }
  terminalQueue = [...new Set([...work.flatMap((entry) => entry.ids), ...ordered.filter((id) => !rows.get(id).resolved)])];
  const queuedIds = new Set(terminalQueue);
  for (const id of terminalRetry.keys()) {
    if (!queuedIds.has(id)) terminalRetry.delete(id);
  }
  return { rows, deferred, errors: allErrors };
}

function noteTerminalFailure(id, fatal) {
  const before = terminalRetry.get(id);
  const attempts = (before ? before.attempts : 0) + 1;
  const delay = fatal ? TERMINAL_FATAL_RETRY_MS : TERMINAL_BACKOFF_MS[Math.min(attempts - 1, TERMINAL_BACKOFF_MS.length - 1)];
  terminalRetry.set(id, {
    state: fatal ? "fatal" : "failed",
    attempts,
    failedAt: before ? before.failedAt : Date.now(),
    nextAttemptAt: Date.now() + delay,
  });
}

function armLinger() {
  clearTimeout(lingerTimer);
  lingerTimer = setTimeout(() => {
    lingerTimer = 0;
    if (loadedOnce) render();
  }, LINGER_MS + 150);
}

function pruneLingering() {
  const wall = Date.now();
  for (const [id, item] of lingering) {
    if (wall - item.at >= LINGER_MS) lingering.delete(id);
  }
}

function lingeringItems() {
  return [...lingering].map(([id, item]) => ({ id, doneAt: item.at, request: item.request }));
}

function staleItems() {
  const now = Date.now();
  return [...staleTracking.values()].filter((item) => item.visible
    && backfillDecision(now, item.since, null, false) !== "expire").map((item) => item.request).filter(Boolean);
}

function maybeRefreshStats(since, now, windowMode) {
  if (!statsDue(statsAt, now)) return;
  statsAt = now.getTime();
  const token = ++statsToken;
  const version = statsVersion;
  Promise.resolve().then(() => bridge.graphql(statsQuery(), { since })).then((response) => {
    if (!statsAccept(token, statsToken, version, statsVersion)) return;
    const totals = readTotals(response && response.data);
    if (!totals) {
      statsError = true;
      render();
      return;
    }
    latestTotals = totals;
    statsMode = windowMode;
    statsLoaded = true;
    statsError = false;
    render();
  }).catch(() => {
    if (!statsAccept(token, statsToken, version, statsVersion)) return;
    statsError = true;
    render();
  });
}

function showHint(denied) {
  hintEl.hidden = !denied;
  hintEl.textContent = denied ? text.channelHint : "";
}

function showProblems(errors, failed) {
  const messages = (errors || [])
    .filter((error) => error && !(namesDenied && (isForbiddenError(error) || channelSelectionForbidden([error]))))
    .map((error) => error.message)
    .filter(Boolean);
  if (!messages.length) {
    statusEl.textContent = failed ? text.loadFailed : "";
    statusEl.hidden = !failed;
    return;
  }
  statusEl.hidden = false;
  statusEl.textContent = messages.join(" ");
}

function showError(error) {
  paintTick(false);
  const message = error && error.message ? error.message : "";
  statusEl.hidden = false;
  statusEl.textContent = text.requestFailed(message);
}

function buildView(now) {
  return buildStage({
    requests: latestRequests,
    now,
    window: mode === "today" ? "today" : "live",
    windowMs: windowMsFor(mode),
    selectedId,
    clientFilter,
    limit: fetchedLimit,
    totals: statsTotalsForWindow(statsMode, mode, latestTotals, statsLoaded),
    historyCount: latestHistoryCount,
    lingering: lingeringItems(),
    stale: staleItems(),
    inFlightTotal: clientFilter === "all" && statsWindowMatches(statsMode, mode) && latestTotals
      ? latestTotals.inFlight
      : null,
    inFlightMore: clientFilter === "all" ? latestInFlightMore : false,
  });
}

function render(options) {
  const now = fetchedAt || new Date();
  pruneLingering();
  let view = buildView(now);
  if (pendingFilter && options && options.loaded) {
    // The saved client filter is applied only once a load has produced the
    // option list. An unknown value falls back to all clients.
    const wanted = pendingFilter;
    pendingFilter = "";
    const known = view.availableClients.some((client) => client.id === wanted);
    const next = known ? wanted : "all";
    if (next !== clientFilter) {
      clientFilter = next;
      view = buildView(now);
      // Execution lookups ran for the unfiltered lanes, so refresh them once.
      if (fetching) queued = true;
      else poll();
    }
  }
  const scope = `${mode}|${clientFilter}`;
  if (options?.loaded && scope !== flowLayoutScope) {
    flowLayoutScope = scope;
    flowLayoutPending = true;
  }
  const commitOrder = scope === flowLayoutScope || options?.organizeLayout === true;
  flowModel = computeFlow(commitOrder);
  // A request picked from a focused log may sit outside the latest-N list; it
  // stays selected while its path is still in the flow window.
  if (selectedId && view.focusId !== selectedId && !flowModel.selectedKey) {
    selectedId = "";
    flowModel = computeFlow(commitOrder);
  }
  rememberProtected();
  if (options && options.loaded) loadedOnce = true;
  const empty = isEmpty(view);
  paintChrome(view, empty);
  paintFlowPanel(view, empty);
  paintFocusedLog(view);
}

function rememberProtected() {
  const model = flowModel;
  const drawn = new Set();
  const focused = new Set();
  if (model) {
    for (const item of model.requests) {
      if (isLiveStatus(item.status) || item.status === "stale") drawn.add(item.id);
    }
    if (model.focusSet) for (const id of focusRequestIds(model.paths, model.focusSet)) focused.add(id);
  }
  if (selectedId) focused.add(selectedId);
  for (const id of focused) drawn.add(id);
  protectedIds = drawn;
  focusedIds = focused;
}

function isEmpty(view) {
  return view.shown === 0 && view.tracks.length === 0 && !(flowModel && flowModel.all.length);
}

function paintChrome(view, empty) {
  fillFilter(view.availableClients);
  updatedEl.textContent = fetchedAt ? text.updated(formatTime(fetchedAt, locale)) : text.loading;
  emptyEl.hidden = !empty;
  emptyText.textContent = view.windowCount === 0
    ? text.emptyWindow(windowLabelFor(mode))
    : (view.scope === "sample" ? text.emptyFilterSample(view.pageCount) : text.emptyFilter);
  paintStats(view);
  paintOverviewNote(view, empty);
  paintFocusBar(view, empty);
}

// The log follows the flow focus: a focused node or path lists exactly the
// requests on its complete paths. Without a focus it is the latest-N list.
function paintFocusedLog(view) {
  const set = flowModel ? flowModel.focusSet : null;
  if (!set) {
    // A selection kept after its focus ended may be a cached row outside the
    // latest N; it stays in the list (in time order) so the marked row never
    // disappears from under the user.
    let log = view.log;
    if (selectedId && flowModel && !log.some((row) => row.id === selectedId)) {
      const request = flowModel.requests.find((item) => item.id === selectedId);
      if (request) {
        log = [...log, ...logRows([request])].sort((left, right) => (Date.parse(right.createdAt) || 0) - (Date.parse(left.createdAt) || 0));
      }
    }
    logPanel.hidden = log.length === 0;
    logHint.textContent = selectedId ? text.pinnedHint : text.pinHint;
    paintLog({ ...view, shown: Math.max(view.shown, log.length), log });
    return;
  }
  const ids = focusRequestIds(flowModel.paths, set);
  // Every matching loaded request is listed; the page bar keeps the DOM small.
  const rows = logRows(flowModel.requests.filter((item) => ids.has(item.id)));
  logPanel.hidden = false;
  logHint.textContent = text.logFiltered(ids.size);
  paintLog({ shown: rows.length, log: rows });
}

function paintOverviewNote(view, empty) {
  const parts = [];
  if (!empty && view.inFlightTruncated) {
    parts.push(text.inFlightLimited(view.inFlightLoaded, view.inFlightTotal));
  } else if (!empty && view.inFlightMore) {
    parts.push(text.inFlightMore(view.inFlightLoaded));
  }
  // The graph aggregates the loaded cache, not a server-side aggregate. Say
  // so when the window holds more requests than were loaded.
  const aggregated = flowModel ? flowModel.budget.overflowCount : 0;
  if (!empty && flowModel && (aggregated || (view.scope === "window" && Number.isInteger(view.windowTotal)
    && view.windowTotal > flowModel.requests.length))) {
    const total = view.scope === "window" ? view.windowTotal : null;
    parts.push(text.graphSample(flowModel.requests.length, total, aggregated));
  }
  overviewNote.hidden = !parts.length;
  // One line, at the right end of the flow toolbar: the load progress and the
  // sample note merge instead of stacking.
  overviewNote.textContent = parts.join(" · ");
  overviewNote.title = overviewNote.textContent;
}

// Counts have their own lifecycle. A successful stats response stays visible
// even when the first list request failed and returned no rows.
function paintStats(view) {
  const show = statsVisible(statsLoaded, view.shown);
  statsBlock.hidden = !show;
  if (!show) return;
  const unavailable = statsError && !statsLoaded;
  sampleNoteText.textContent = unavailable ? text.statsUnavailable : statsNote(view);
  // The 10-second cadence only describes the window counts. A client-filtered
  // sample note and the unavailable fallback speak for themselves.
  statsHintEl.hidden = unavailable || view.scope === "sample";
  countsEl.replaceChildren(
    stat(view.scope === "window" ? text.requests : text.listLatest, view.counts.requests, ""),
    stat(text.inFlightNow, view.counts.inFlight, view.counts.inFlight ? "busy" : ""),
    stat(text.failedWindow, view.counts.failed, view.counts.failed ? "bad" : ""),
  );
}

function statsNote(view) {
  if (view.scope === "window") {
    const total = view.windowTotal == null ? view.pageCount : view.windowTotal;
    if (total > view.pageCount) return text.statsWindow(total, view.pageCount);
    return text.statsWindowComplete(total);
  }
  if (view.scope === "list") return text.statsList(view.pageCount);
  return text.statsSample(view.pageCount);
}

function stat(label, value, state) {
  const tile = document.createElement("div");
  tile.className = state ? `stat ${state}` : "stat";
  const head = document.createElement("span");
  head.className = "stat-label";
  const dot = document.createElement("span");
  dot.className = "tick";
  head.append(dot, label);
  const number = document.createElement("span");
  number.className = "stat-value";
  number.textContent = String(value);
  tile.append(head, number);
  return tile;
}

// The bar describes the most specific thing in focus: the selected request,
// then a selected request known only to the flow window, then a focused node
// or path.
function paintFocusBar(view, empty) {
  const bar = empty ? null : focusBarContent(view);
  focusBar.hidden = !bar;
  if (!bar) {
    barFocus = "";
    return;
  }
  focusBar.style.setProperty("--client", bar.hue);
  focusTag.textContent = bar.tag;
  summaryEl.textContent = bar.line;
  summaryEl.title = bar.line;
  // Clearing peels one layer, so the label names the layer that goes away.
  clearButton.textContent = bar.request ? (flowFocus ? text.clearSelection : text.backToLive) : text.clearFocus;
  if (bar.id !== barFocus) {
    barFocus = bar.id;
    restartAnimation(focusBar, "in");
  }
}

// The bar follows the same layers as the graph: a selected request (the
// narrowest highlight) wins, and when it was picked inside a node or path
// focus the tag says so; clearing peels the selection first.
function focusBarContent(view) {
  const model = flowModel;
  const within = flowFocus ? focusTagFor(model) : "";
  if (selectedId) {
    let focus = view.focus && view.focus.id === selectedId ? view.focus : null;
    if (!focus && model && model.selectedKey) {
      const request = model.requests.find((item) => item.id === selectedId);
      focus = requestFocus(request, fetchedAt || new Date());
    }
    if (focus) {
      return {
        id: `request:${selectedId}`,
        request: true,
        hue: focus.hue,
        tag: within ? `${within} · ${text.tagPinned}` : text.tagPinned,
        line: statusLine({ focus }, locale).replace(/[。.]$/, ""),
      };
    }
  }
  if (flowFocus && flowFocus.type === "path" && model) {
    const path = model.paths.find((item) => item.key === flowFocus.key);
    if (!path) return null;
    return { id: `path:${path.key}`, hue: modelHue(path.reqModel), tag: within, line: pathLabel(path) };
  }
  if (flowFocus && flowFocus.type === "node" && flowFocus.node && model) {
    const node = flowFocus.node;
    const name = nodeName(node, flowFocus.key);
    const set = model.focusSet || new Set();
    const live = activeCount(node);
    const parts = [name, text.pathsN(set.size), text.countN(node.requests)];
    if (live) parts.push(text.liveN(live));
    if (node.failed) parts.push(text.failedN(node.failed));
    parts.push(`${text.valueLabel} ${valueText(node.cost, node.costComplete)}`);
    let hue = "";
    if (flowFocus.key === "clients") hue = node.hue || "";
    else if (flowFocus.key === "reqModels" || flowFocus.key === "exeModels") hue = modelHue(node.rawId);
    return {
      id: `node:${node.id}`,
      hue,
      tag: within,
      line: parts.join(" · "),
    };
  }
  return null;
}

function focusTagFor(model) {
  if (!flowFocus || !model) return "";
  if (flowFocus.type === "path") return text.focusPathTag;
  return text.focusNodeTag(columnTitle(flowFocus.key));
}

function paintTick(ok) {
  tickEl.classList.toggle("on", ok);
  tickEl.classList.toggle("busy", ok && hasInFlight);
}

function fillFilter(clients) {
  const current = clientFilter;
  const nextKey = ["all", ...clients.map((client) => `${client.id}\t${clientLabel(client, locale)}`)].join("\n");
  if (nextKey === filterKey && [...filterEl.options].some((option) => option.value === current)) return;
  filterKey = nextKey;
  filterEl.replaceChildren();
  const all = document.createElement("option");
  all.value = "all";
  all.textContent = text.allClients;
  filterEl.append(all);
  for (const client of clients) {
    const option = document.createElement("option");
    option.value = client.id;
    option.textContent = clientLabel(client, locale);
    filterEl.append(option);
  }
  if (current !== "all" && ![...filterEl.options].some((option) => option.value === current)) {
    const extra = document.createElement("option");
    extra.value = current;
    extra.textContent = current;
    filterEl.append(extra);
  }
  filterEl.value = current;
}

function badge(kind, label) {
  const el = document.createElement("span");
  el.className = `badge ${kind}`;
  el.textContent = label;
  return el;
}

function requestStatus(status) {
  if (status === "pending") return text.statusPending;
  if (status === "processing") return text.statusProcessing;
  if (status === "completed") return text.statusCompleted;
  if (status === "failed") return text.statusFailed;
  if (status === "canceled") return text.statusCanceled;
  if (status === "stale") return text.statusStale;
  return status || "";
}

function logScope() {
  let focus = "";
  if (flowFocus && flowFocus.type === "node") focus = `node:${flowFocus.id}`;
  else if (flowFocus && flowFocus.type === "path") focus = `path:${flowFocus.key}`;
  return `${mode}|${clientFilter}|${focus}`;
}

function currentPage(rows) {
  const scope = logScope();
  if (scope !== pageScope) {
    pageScope = scope;
    pageIndex = 0;
    pageDetachedId = "";
    logWrap.scrollTop = 0;
  }
  if (pageDetachedId && pageDetachedId !== selectedId) pageDetachedId = "";
  const anchorIndex = selectedId && selectedId !== pageDetachedId
    ? rows.findIndex((row) => row.id === selectedId)
    : -1;
  const before = pageIndex;
  const page = pageWindow(rows.length, { pageSize, pageIndex, anchorIndex });
  pageIndex = page.pageIndex;
  if (pageIndex !== before) logWrap.scrollTop = 0;
  return page;
}

function paintPager(page) {
  logPager.hidden = page.total === 0;
  if (!page.total) return;
  pagerInfo.textContent = text.pageRange(page.start + 1, page.end, page.total);
  pagerPage.textContent = text.pageOf(page.pageIndex + 1, page.pageCount);
  pageSizeEl.value = String(pageSize);
  const atFirst = page.pageIndex === 0;
  const atLast = page.pageIndex >= page.pageCount - 1;
  pageFirstEl.disabled = atFirst;
  pagePrevEl.disabled = atFirst;
  pageNextEl.disabled = atLast;
  pageLastEl.disabled = atLast;
}

// The list holds every loaded row of the current view; only one page of it
// is turned into DOM.
function paintLog(view) {
  lastLog = view;
  const all = view.shown ? view.log : [];
  const page = currentPage(all);
  paintPager(page);
  const scroll = logWrap.scrollTop;
  logWrap.replaceChildren();
  if (!all.length) return;
  const table = document.createElement("table");
  const head = document.createElement("thead");
  const headRow = document.createElement("tr");
  const headings = [text.time, text.client, text.apiKey, text.model, text.status, text.channel, text.latency];
  headings.forEach((heading, index) => {
    const cell = document.createElement("th");
    cell.textContent = heading;
    if (index === headings.length - 1) cell.className = "num";
    headRow.append(cell);
  });
  head.append(headRow);
  const body = document.createElement("tbody");
  // Fresh-row animation compares against the whole list, so turning a page
  // does not make every row on it look new.
  const seen = new Set(all.map((row) => row.id));
  for (const row of all.slice(page.start, page.end)) {
    const tr = document.createElement("tr");
    tr.dataset.id = row.id;
    tr.tabIndex = 0;
    tr.style.setProperty("--client", row.hue || row.client.hue);
    if (selectedId && selectedId === row.id) {
      tr.classList.add("selected");
      tr.setAttribute("aria-current", "true");
    }
    if (seenRows && !seenRows.has(row.id)) tr.classList.add("fresh");
    const who = document.createElement("span");
    who.className = "who";
    who.textContent = clientLabel(row.client, locale);
    tr.append(
      cell(formatTime(row.createdAt, locale), "time mono"),
      cell(who),
      cell(row.apiKeyName || text.noKey, row.apiKeyName ? "" : "muted"),
      cell(row.modelID, "model mono"),
      cell(badge(row.status, requestStatus(row.status))),
      cell(row.channelName ? logChannelName(row.channelName) : "—", row.channelName ? "" : "muted"),
      cell(row.latencyMs == null ? "—" : formatLatency(row.latencyMs), "num mono"),
    );
    body.append(tr);
  }
  seenRows = seen;
  table.append(head, body);
  logWrap.append(table);
  logWrap.scrollTop = scroll;
}

// Without read_channels the row only knows the channel id. Label it instead
// of printing the raw gid.
function logChannelName(name) {
  return /^gid:\/\/axonhub\/Channel\/\d+$/.test(String(name)) ? channelDisplayName(name, "") : name;
}

function cell(content, className) {
  const td = document.createElement("td");
  if (className) td.className = className;
  if (typeof content === "string") td.textContent = content;
  else td.append(content);
  return td;
}

function restartAnimation(el, className) {
  el.classList.remove(className);
  void el.offsetWidth;
  el.classList.add(className);
}

// ---------------------------------------------------------------------------
// Six-column flow view: client -> requested model -> API key -> AxonHub ->
// channel -> served model. One continuous line per complete path, colored by
// the requested model. The data side (polling, merging, lifecycle) is above;
// this layer only reads latestRequests / historyCache / lingering / stale.
// ---------------------------------------------------------------------------

const COLUMN_KEYS = ["clients", "reqModels", "keys", "hub", "channels", "exeModels"];
const COLUMN_SPECS = new Map(FLOW_COLUMNS.map((spec) => [spec.key, spec]));
const HUB_CAP_HEIGHT = 360;

function columnTitle(key) {
  if (key === "clients") return text.colClient;
  if (key === "reqModels") return text.colReqModel;
  if (key === "keys") return text.colKey;
  if (key === "hub") return text.colHub;
  if (key === "channels") return text.colChannel;
  return text.colExeModel;
}

function lingeringIds() {
  return new Set([...lingering.keys()]);
}

// Focused nodes and the selected request's path must survive column caps.
function focusKeepIds(paths) {
  const keep = [];
  if (flowFocus && flowFocus.type === "node" && flowFocus.node) keep.push(flowFocus.node);
  const pinned = [];
  if (flowFocus && flowFocus.type === "path") pinned.push(flowFocus.key);
  const selectedPath = selectedId ? paths.find((path) => path.requests.includes(selectedId)) : null;
  if (selectedPath) pinned.push(selectedPath.key);
  for (const key of pinned) {
    const path = paths.find((item) => item.key === key);
    if (!path) continue;
    for (const spec of FLOW_COLUMNS) keep.push({ column: spec.column, rawId: path[spec.path] });
  }
  return keep;
}

function isCompactFlow() {
  let width = stageScroll.clientWidth;
  if (!width && app.clientWidth) {
    // The flow panel is hidden before its first paint. Its width will be the
    // main content width minus the two panel borders.
    const style = window.getComputedStyle(app);
    width = app.clientWidth - parseFloat(style.paddingLeft) - parseFloat(style.paddingRight) - 2;
  }
  return responsiveLayout(width) === "compact";
}

function computeFlow(commitOrder) {
  const now = fetchedAt || new Date();
  const linger = lingeringItems().map((item) => item.request).filter(Boolean);
  const inputs = pathInputs({
    latest: [...latestRequests, ...linger],
    cache: historyCache,
    stale: staleItems(),
    sinceMs: sinceFor(mode, now).getTime(),
    clientFilter,
    keep: lingeringIds(),
  });
  const all = buildPaths(inputs, { now, doneRecentMs: recentMinutes * 60 * 1000 });
  const paths = visiblePaths(all, { liveOnly });
  const compact = isCompactFlow();
  const order = insertColumnNodes(flowOrder, aliveIds(all), all, { mode: graphMode, liveOnly, compact, focusKeys: flowModel && highlightSet(flowModel) });
  const nodeOptions = { keepIds: focusKeepIds(paths), caps: columnCaps(paths, DEFAULT_CAPS) };
  let flow = buildFlowNodes(paths, { ...nodeOptions, order });
  const nodeById = new Map();
  for (const key of COLUMN_KEYS) {
    if (key === "hub") continue;
    for (const node of flow.columns[key] || []) nodeById.set(node.id, { node, key });
  }
  // Re-resolve the focus against fresh data; a focus whose paths left the
  // window clears itself instead of pointing at nothing.
  let focusSet = null;
  if (flowFocus && flowFocus.type === "node") {
    const hit = nodeById.get(flowFocus.id);
    if (hit) {
      flowFocus = { ...flowFocus, node: hit.node };
      focusSet = focusPathSet(paths, hit.node);
    } else {
      flowFocus = null;
    }
  } else if (flowFocus && flowFocus.type === "path") {
    if (paths.some((path) => path.key === flowFocus.key)) focusSet = new Set([flowFocus.key]);
    else flowFocus = null;
  }
  const selectedPath = selectedId ? paths.find((path) => path.requests.includes(selectedId)) : null;
  // Two-layer invariant: a selection always sits inside the focus it was
  // picked from. A lookup or refresh can move the selected request to another
  // path (first channel, a different final channel, the served model filled
  // in) while the rest of the focus stays put. The user's explicit pick wins:
  // keep the selection and leave the outer focus. A request that still passes
  // through a focused node (say its channel changed but its client did not)
  // stays inside, so both layers are kept.
  if (focusSet && selectedPath && !focusSet.has(selectedPath.key)) {
    flowFocus = null;
    focusSet = null;
  }
  const budgetFocus = new Set(focusSet || []);
  if (selectedPath) budgetFocus.add(selectedPath.key);
  const budget = selectBudgetPaths(paths, { focusKeys: budgetFocus, selectedKey: selectedPath ? selectedPath.key : "" });
  if (commitOrder && flowLayoutPending && paths.length) {
    flowLayoutPending = false;
    const visibleOrder = Object.fromEntries(FLOW_COLUMNS.map(({ key }) => [key, flow.columns[key].map((node) => node.id)]));
    const routes = layoutRoutes(paths, budget.drawn, budget.overflow, flow.columns,
      { mode: graphMode, liveOnly, compact, focusKeys: budgetFocus });
    const optimized = reorderColumns(visibleOrder, routes, { compact });
    for (const { key } of FLOW_COLUMNS) {
      const shown = new Set(visibleOrder[key]);
      const queue = optimized[key].filter((id) => order[key].includes(id));
      // Keep the slots of hidden nodes; only permute the visible ones.
      let index = 0;
      order[key] = order[key].map((id) => shown.has(id) ? queue[index++] : id);
    }
    flow = buildFlowNodes(paths, { ...nodeOptions, order });
    for (const { key } of FLOW_COLUMNS) {
      for (const node of flow.columns[key]) nodeById.set(node.id, { node, key });
    }
  }
  if (commitOrder) flowOrder = order;
  return {
    requests: inputs,
    all,
    paths,
    drawnPaths: budget.drawn,
    overflowPaths: budget.overflow,
    budget: {
      limit: budget.budget,
      drawnCount: budget.drawn.length,
      overflowCount: budget.overflow.length,
    },
    flow,
    nodeById,
    focusSet,
    selectedKey: selectedPath ? selectedPath.key : "",
    alive: aliveIds(paths),
    hub: hubTotals(paths),
  };
}

// The selected request's path is the narrowest highlight; a node or path
// focus without a selection highlights all its paths.
function highlightSet(model) {
  if (model.selectedKey) return new Set([model.selectedKey]);
  if (model.focusSet) return model.focusSet;
  return null;
}

function paintFlowPanel(view, empty) {
  flowPanel.hidden = empty;
  if (empty) {
    wires.replaceChildren();
    flowCards = new Map();
    flowGroups = new Map();
    return;
  }
  paintFlowControls();
  paintLegend();
  const nothingLive = !flowModel.paths.length;
  flowNote.hidden = !nothingLive;
  flowNote.textContent = nothingLive ? text.noLivePaths : "";
  stage.hidden = nothingLive;
  stageScroll.hidden = nothingLive;
  paintPathDetail();
  scheduleFlowPaint();
}

// Painting waits for the next frame so a slow layout never holds up the
// polling cycle that triggered it. Several renders in one frame paint once.
function scheduleFlowPaint() {
  if (typeof requestAnimationFrame !== "function") {
    paintFlow();
    return;
  }
  if (flowFrame) return;
  flowFrame = requestAnimationFrame(() => {
    flowFrame = 0;
    paintFlow();
  });
}

function paintFlow() {
  const model = flowModel;
  if (!model || stage.hidden || flowPanel.hidden) return;
  const keyboard = activeFlowTarget();
  // The cards and lines are rebuilt; a preview tied to the old DOM ends.
  flowPreview = null;
  const compact = isCompactFlow();
  flowCompact = compact;
  stage.classList.toggle("compact", compact);
  const shownIds = shownIdsOf(model.flow.columns);
  const drawnPaths = model.drawnPaths || model.paths;
  const widths = pathWidths(drawnPaths, graphMode, model.paths);
  const layersByKey = new Map();
  const laneWidths = new Map();
  for (const path of drawnPaths) {
    const layers = pathLayers(path, { mode: graphMode, width: widths.get(path.key), liveOnly });
    layersByKey.set(path.key, layers);
    laneWidths.set(path.key, Math.max(1, layerWidth(layers)));
  }
  const drawnRoutes = drawnPaths.map((path) => ({ key: path.key, ids: pathNodeIds(path, shownIds, compact) }));
  const aggregateSegments = aggregatePathSegments(model.overflowPaths || [], shownIds, compact);
  const aggregateRoutes = aggregateSegments.map((segment) => ({
    key: segment.key,
    ids: segment.ids,
    aggregate: true,
  }));
  for (const segment of aggregateSegments) laneWidths.set(segment.key, AGGREGATE_WIDTH);
  const routes = [...drawnRoutes, ...aggregateRoutes];
  const twoLines = showCount || showCost;
  const heights = nodeHeights(routes, laneWidths, { base: twoLines ? 46 : 32, caps: { hub: HUB_CAP_HEIGHT } });
  // Keep full-path identities even when only their aggregate segments are drawn.
  flowRoutes = new Map(model.paths.map((path) => [path.key, pathNodeIds(path, shownIds, compact)]));
  const highlight = highlightSet(model);
  paintColumns(model, heights, compact);
  // Set the initial classes before measurement flushes styles and starts transitions.
  applyCardHighlight(highlight);
  drawFlow(model, drawnRoutes, aggregateRoutes, laneWidths, layersByKey, shownIds, highlight);
  // drawFlow already measured the cards, so this read reuses that layout.
  markClippedSubtitles();
  restoreFlowTarget(keyboard);
}

// Cards and lines are rebuilt on every poll. Keep keyboard focus on the same
// node or path so tabbing through the graph survives a refresh.
function activeFlowTarget() {
  const el = document.activeElement;
  if (!el || !stage.contains || !stage.contains(el)) return null;
  if (el.dataset && el.dataset.node) return { node: el.dataset.node };
  const path = el.getAttribute && el.getAttribute("data-path");
  return path ? { path } : null;
}

function restoreFlowTarget(target) {
  if (!target) return;
  const el = target.node
    ? flowCards.get(target.node)
    : [...wires.querySelectorAll(".track-hit")].find((item) => item.getAttribute("data-path") === target.path);
  if (!el || typeof el.focus !== "function") return;
  restoringFocus = true;
  try {
    el.focus({ preventScroll: true });
  } finally {
    restoringFocus = false;
  }
}

function paintColumns(model, heights, compact) {
  const nodeColumns = [
    ["clients", colClients],
    ["reqModels", colReqModels],
    ["keys", colKeys],
    ["channels", colChannels],
    ["exeModels", colExeModels],
  ];
  flowCards = new Map();
  for (const [key, el] of nodeColumns) {
    const nodes = model.flow.columns[key] || [];
    const slot = columnCards();
    for (const node of nodes) {
      const card = nodeCard(node, key, model, compact);
      const height = heights.get(node.id);
      if (height) card.style.minHeight = `${height}px`;
      flowCards.set(node.id, card);
      slot.append(card);
    }
    el.replaceChildren(columnHead(columnTitle(key), nodes.filter((node) => !node.synthetic).length), slot);
  }
  colHub.replaceChildren(columnHead(text.colHub), columnCards(hubCard(model, heights.get("hub"))));
}

function columnCards(...cards) {
  const slot = document.createElement("div");
  slot.className = "col-cards";
  slot.append(...cards);
  return slot;
}

function columnHead(title, count) {
  const head = document.createElement("div");
  head.className = "col-label";
  const name = document.createElement("span");
  name.textContent = title;
  head.append(name);
  if (count != null) {
    const badgeEl = document.createElement("span");
    badgeEl.className = "col-count";
    badgeEl.textContent = String(count);
    head.append(badgeEl);
  }
  return head;
}

function nodeName(node, key) {
  if (node.synthetic) return text.otherNodes(node.hiddenCount);
  if (key === "clients") return clientLabel({ id: node.rawId, name: node.name }, locale);
  if (key === "reqModels" || key === "exeModels") return node.rawId || text.unknownModel;
  if (key === "keys") {
    if (node.rawId === NO_KEY) return text.noKey;
    return node.name && node.name !== "未知密钥" ? node.name : text.unknownKey;
  }
  if (key === "channels") return channelDisplayName(node.rawId, node.name);
  return node.name || "";
}

// Channels show their remark name. Without read_channels the name is the raw
// id; then the card says so instead of passing an id off as a name.
function channelDisplayName(rawId, name) {
  if (rawId === NO_CHANNEL || !rawId) return text.noChannel;
  if (name && name !== rawId && name !== "未分配") return name;
  const tail = String(rawId).match(/(\d+)$/);
  const ref = `ch${tail ? tail[1] : "?"}`;
  return isChinese(locale) ? `名称不可见（${ref}）` : `Name hidden (${ref})`;
}

function valueText(cost, complete) {
  if (!complete && !(cost > 0)) return text.valueUnknown;
  return formatValue(cost, complete, { pricedPrefix: text.pricedPrefix });
}

function clientModels(node, model) {
  return [...new Set(model.paths.filter((path) => node.pathKeys.includes(path.key)).map((path) => path.reqModel || text.unknownModel))];
}

// Each stat is its own element so a line can only break between stats, at a
// separator. The full text stays in the card's title and aria-label.
function subtitleEl(parts) {
  const sub = document.createElement("div");
  sub.className = "node-sub";
  sub.dataset.text = parts.join(" · ");
  const row = document.createElement("div");
  row.className = "sub-row";
  for (const part of parts) {
    const item = document.createElement("span");
    item.className = "sub-part";
    item.textContent = part;
    row.append(item);
  }
  sub.append(row);
  return sub;
}

// Run after layout: a subtitle that needs a third line shows a trailing
// ellipsis. A single stat wider than the card carries its own ellipsis.
function markClippedSubtitles() {
  for (const card of flowCards.values()) {
    const sub = card.querySelector ? card.querySelector(".node-sub") : null;
    if (!sub || !sub.classList || !Number.isFinite(sub.scrollHeight)) continue;
    sub.classList.toggle("clipped", sub.scrollHeight > sub.clientHeight + 1);
  }
}

function nodeSubtitle(node, key, model, compact) {
  const parts = [];
  if (compact && key === "clients") {
    const models = clientModels(node, model);
    if (models.length) parts.push(models.length > 2 ? `${models.slice(0, 2).join(", ")} +${models.length - 2}` : models.join(", "));
  }
  if (showCount) parts.push(text.countN(node.requests));
  if (showCost) parts.push(valueText(node.cost, node.costComplete));
  if (showFailures && key === "channels" && node.failed > 0) parts.push(text.failedN(node.failed));
  if (key === "clients" && node.traceCount >= 2) parts.push(text.sessionsN(node.traceCount));
  return parts;
}

function nodeCard(node, key, model, compact) {
  const card = document.createElement("article");
  card.className = `node ${key}`;
  if (node.synthetic) card.classList.add("other");
  card.dataset.node = node.id;
  card.tabIndex = 0;
  card.setAttribute("role", "button");
  const name = nodeName(node, key);
  const head = document.createElement("div");
  head.className = "node-head";
  if (key === "clients" && !node.synthetic) {
    const icon = document.createElement("span");
    icon.className = "node-icon";
    icon.style.setProperty("--client", node.hue || "");
    icon.innerHTML = iconSvg(node.rawId);
    head.append(icon);
  } else if ((key === "reqModels" || key === "exeModels") && !node.synthetic) {
    const dot = document.createElement("span");
    dot.className = "node-dot";
    dot.style.setProperty("--dot", modelHue(node.rawId));
    head.append(dot);
  }
  const title = document.createElement("span");
  title.className = "node-name";
  title.textContent = name;
  head.append(title);
  card.append(head);
  const parts = nodeSubtitle(node, key, model, compact);
  if (parts.length) card.append(subtitleEl(parts));
  const live = activeCount(node);
  if (live > 0) {
    const badgeEl = document.createElement("span");
    badgeEl.className = "live-badge";
    badgeEl.textContent = String(live);
    card.append(badgeEl);
  }
  const tip = [name, text.countN(node.requests), `${text.valueLabel} ${valueText(node.cost, node.costComplete)}`];
  // The compact subtitle shortens the model list to two names; the tooltip
  // keeps all of them.
  const models = compact && key === "clients" ? clientModels(node, model) : [];
  if (models.length) tip.splice(1, 0, models.join(", "));
  if (live > 0) tip.push(text.liveN(live));
  if (node.stale > 0) tip.push(text.staleN(node.stale));
  if (showFailures && node.failed > 0) tip.push(text.failedN(node.failed));
  if (key === "clients" && node.traceCount >= 2) tip.push(text.sessionsN(node.traceCount));
  if (!node.costComplete) tip.push(text.valuePartial);
  card.title = tip.join(" · ");
  card.setAttribute("aria-label", card.title);
  return card;
}

function hubCard(model, height) {
  const card = document.createElement("article");
  card.className = "node hub";
  card.dataset.node = "hub";
  if (height) card.style.minHeight = `${height}px`;
  const totals = model.hub;
  if (totals.live > 0) card.classList.add("busy");
  const head = document.createElement("div");
  head.className = "node-head";
  const mark = document.createElement("span");
  mark.className = "hub-mark";
  mark.innerHTML = HUB_ICON;
  const name = document.createElement("span");
  name.className = "node-name";
  name.textContent = "AxonHub";
  head.append(mark, name);
  card.append(head);
  const parts = [];
  if (showCount) parts.push(text.countN(totals.requests));
  if (showCost) parts.push(valueText(totals.cost, totals.costComplete));
  if (totals.traceCount >= 2) parts.push(text.sessionsN(totals.traceCount));
  if (!parts.length) parts.push(totals.live > 0 ? text.hubBusy(totals.live) : text.hubIdle);
  card.append(subtitleEl(parts));
  if (totals.live > 0) {
    const badgeEl = document.createElement("span");
    badgeEl.className = "live-badge";
    badgeEl.textContent = String(totals.live);
    card.append(badgeEl);
  }
  card.title = [text.liveN(totals.live), text.countN(totals.requests), `${text.valueLabel} ${valueText(totals.cost, totals.costComplete)}`,
    showFailures && totals.failed ? text.failedN(totals.failed) : "",
    totals.traceCount >= 2 ? text.sessionsN(totals.traceCount) : ""].filter(Boolean).join(" · ");
  return card;
}

// One getBoundingClientRect per card per paint. Every line looks positions up
// in this table instead of scanning the DOM.
function measureNodes() {
  const origin = stage.getBoundingClientRect();
  const rects = new Map();
  for (const el of stage.querySelectorAll("[data-node]")) {
    const rect = el.getBoundingClientRect();
    if (!rect.width && !rect.height) continue;
    rects.set(el.dataset.node, {
      left: rect.left - origin.left,
      right: rect.right - origin.left,
      cy: rect.top - origin.top + rect.height / 2,
      height: rect.height,
    });
  }
  return { origin, rects };
}

function svgEl(name, attrs) {
  const el = document.createElementNS(SVG_NS, name);
  for (const [key, value] of Object.entries(attrs || {})) {
    if (value !== "" && value != null) el.setAttribute(key, String(value));
  }
  return el;
}

function reducedMotion() {
  return typeof window.matchMedia === "function" && window.matchMedia("(prefers-reduced-motion: reduce)").matches;
}

function drawFlow(model, routes, aggregateRoutes, laneWidths, layersByKey, shownIds, highlight) {
  const { origin, rects } = measureNodes();
  syncSvg(wires, origin);
  wires.replaceChildren();
  flowGroups = new Map();
  const points = routePoints([...routes, ...aggregateRoutes], rects, laneWidths);
  const drawnPaths = model.drawnPaths || model.paths;
  // Count the source paths, including aggregated ones: otherwise the 200-path
  // budget would make the >300 animation cutoff impossible to reach.
  const dots = reducedMotion() || graphMode !== "topo" ? new Map()
    : flowDots(highlight ? drawnPaths.filter((path) => highlight.has(path.key)) : drawnPaths,
      { sourceCount: model.paths.length });
  const aggregate = svgEl("g", { class: "flow-aggregate", "aria-hidden": "true" });
  for (const route of aggregateRoutes) {
    const segments = points.get(route.key);
    if (!segments) continue;
    aggregate.append(svgEl("path", {
      d: routePath(segments),
      class: "lane older aggregate-segment",
      stroke: OLDER_HUE,
      "stroke-width": AGGREGATE_WIDTH,
      "stroke-dasharray": AGGREGATE_DASH,
      opacity: AGGREGATE_OPACITY,
    }));
  }
  if (aggregateRoutes.length) wires.append(aggregate);
  const badges = svgEl("g", { class: "flow-badges" });
  const hub = rects.get("hub");
  const ordered = drawOrder(drawnPaths, highlight);
  const badgeQueue = [];
  ordered.forEach((path) => {
    const segments = points.get(path.key);
    if (!segments) return;
    const d = routePath(segments);
    const group = svgEl("g", { class: "flow-path", "data-path": path.key });
    for (const layer of layersByKey.get(path.key) || []) {
      group.append(svgEl("path", {
        d,
        class: `lane ${layer.kind}`,
        stroke: layer.color,
        "stroke-width": layer.width.toFixed(2),
        "stroke-dasharray": layer.dash,
        opacity: layer.opacity,
      }));
    }
    const last = segments[segments.length - 1];
    if (showFailures && path.failed > 0) {
      group.append(svgEl("path", {
        d: segmentHead(last[0], last[1], 0.45),
        class: "lane fail",
        stroke: FAIL_HUE,
        "stroke-width": Math.min(2.6, Math.max(1.6, (laneWidths.get(path.key) || 2) * 0.7)).toFixed(2),
      }));
    }
    if (showFailures && hub) drawRetries(group, path, hub, rects, shownIds, model.alive);
    const dotCount = dots.get(path.key) || 0;
    for (let index = 0; index < dotCount; index += 1) {
      const dot = svgEl("circle", { class: "flow-dot", r: 2.8, fill: modelHue(path.reqModel) });
      const { duration, begin } = dotTiming(path.key, index, dotCount);
      dot.append(svgEl("animateMotion", {
        dur: `${duration.toFixed(2)}s`,
        begin: `${begin.toFixed(2)}s`,
        repeatCount: "indefinite",
        path: d,
      }));
      group.append(dot);
    }
    const label = pathLabel(path);
    const hit = svgEl("path", {
      d,
      class: "track-hit",
      "data-path": path.key,
      tabindex: "0",
      role: "button",
      "aria-label": label,
    });
    const title = svgEl("title");
    title.textContent = label;
    hit.append(title);
    group.append(hit);
    wires.append(group);
    const merged = mergeBadge(path);
    if (merged) badgeQueue.push({ key: path.key, segments, count: merged, color: modelHue(path.reqModel) });
    flowGroups.set(path.key, group);
  });
  const spots = placeBadges(badgeQueue);
  for (const item of badgeQueue) {
    const [x, y] = spots.get(item.key);
    {
      const merged = item.count;
      const path = { key: item.key };
      const tag = svgEl("g", { class: "merge-badge", "data-path": path.key, transform: `translate(${x.toFixed(1)} ${y.toFixed(1)})` });
      tag.append(svgEl("circle", { r: merged > 9 ? 9.5 : 8, fill: item.color }));
      const count = svgEl("text", { "text-anchor": "middle", dy: "3.6" });
      count.textContent = String(merged);
      const tip = svgEl("title");
      tip.textContent = text.mergeTitle(merged);
      tag.append(count, tip);
      badges.append(tag);
      flowGroups.set(`${path.key}\u0000badge`, tag);
    }
  }
  wires.append(badges);
  applyHighlight(highlight);
}

// Retries: a short red dashed hop from the gateway to every channel that
// failed before the final one. A failed channel without a card of its own
// gets a stub ending in a cross; its name is in the tooltip and the detail.
// Retries: a short red dashed hop from the gateway to every channel that
// failed before the final one. Only a channel that really was folded into
// "other N" points there; a failed channel that never was anyone's final
// channel has no card, so it gets a stub ending in a cross. Every hop carries
// its own transparent hit stroke so the tooltip is reachable.
function drawRetries(group, path, hub, rects, shownIds, alive) {
  const retried = retryChannels(path);
  retried.forEach((item, index) => {
    const count = path.failedAttempts.filter((attempt) => attempt.channel === item.channel).length;
    const name = channelDisplayName(item.channel, item.channelName);
    const target = displayNodeId("channels", item.channel, shownIds, alive);
    const rect = target ? rects.get(target) : null;
    const start = [hub.right, hub.cy + (index - (retried.length - 1) / 2) * 4];
    let d;
    if (rect) {
      d = `M${start[0]} ${start[1]} ${segmentPath(start, [rect.left, rect.cy])}`;
    } else {
      const end = [start[0] + 30, start[1] - 14 - index * 6];
      d = `M${start[0]} ${start[1]} ${segmentPath(start, end)} M${end[0] - 3} ${end[1] - 3} L${end[0] + 3} ${end[1] + 3} M${end[0] - 3} ${end[1] + 3} L${end[0] + 3} ${end[1] - 3}`;
    }
    const label = text.retryTitle(count, name);
    group.append(svgEl("path", { d, class: "lane retry", stroke: FAIL_HUE, "data-retry": item.channel }));
    const hit = svgEl("path", { d, class: "retry-hit", "data-retry": item.channel, "aria-label": label });
    const title = svgEl("title");
    title.textContent = label;
    hit.append(title);
    group.append(hit);
  });
}

function applyHighlight(set) {
  for (const [key, el] of flowGroups) {
    const pathKey = key.split("\u0000")[0];
    el.classList.toggle("dim", Boolean(set) && !set.has(pathKey));
    el.classList.toggle("lit", Boolean(set) && set.has(pathKey));
  }
  applyCardHighlight(set);
}

function applyCardHighlight(set) {
  const touched = new Set();
  for (const key of set || []) {
    for (const id of flowRoutes.get(key) || []) if (id) touched.add(id);
  }
  const focusId = flowFocus && flowFocus.type === "node" ? flowFocus.id : "";
  for (const [id, el] of flowCards) {
    el.classList.toggle("dimmed", Boolean(set) && !touched.has(id));
    el.classList.toggle("lit", id === focusId);
  }
}

function pathNames(path) {
  const names = [
    clientLabel({ id: path.client, name: path.clientName }, locale),
    path.reqModel || text.unknownModel,
    path.keyId === NO_KEY ? text.noKey : (path.keyName || text.unknownKey),
    "AxonHub",
    channelDisplayName(path.channel, path.channelName),
    path.exeModel || text.unknownModel,
  ];
  if (flowCompact) names.splice(1, 1);
  return names;
}

function pathLabel(path) {
  const parts = [pathNames(path).join(" → "), text.countN(path.total)];
  const active = activeCount(path);
  if (active) parts.push(text.liveN(active));
  if (path.stale) parts.push(text.staleN(path.stale));
  if (path.failed) parts.push(text.failedN(path.failed));
  parts.push(`${text.valueLabel} ${valueText(path.cost, path.costComplete)}`);
  return parts.join(" · ");
}

function paintPathDetail() {
  const path = flowFocus && flowFocus.type === "path" ? flowModel.paths.find((item) => item.key === flowFocus.key) : null;
  flowDetail.hidden = !path;
  if (!path) {
    flowDetail.textContent = "";
    return;
  }
  const parts = [
    text.countN(path.total),
    text.liveN(activeCount(path)),
    text.recentN(path.doneRecent),
    liveOnly ? "" : text.olderN(path.older),
    path.stale ? text.staleN(path.stale) : "",
    `${text.valueLabel} ${valueText(path.cost, path.costComplete)}`,
    path.failed ? text.failedN(path.failed) : "",
  ];
  if (path.failedAttemptCount) {
    const names = retryChannels(path).map((item) => channelDisplayName(item.channel, item.channelName));
    parts.push(text.retrySample(path.failedAttemptCount, [...new Set(names)].join("、")));
  }
  if (path.traceCount > 1) parts.push(text.sessionsN(path.traceCount));
  flowDetail.replaceChildren();
  const route = document.createElement("strong");
  route.textContent = pathNames(path).join(" → ");
  const rest = document.createElement("span");
  rest.textContent = parts.filter(Boolean).join(" · ");
  flowDetail.append(route, rest);
}

function paintFlowControls() {
  for (const button of graphModeButtons) {
    const active = button.dataset.mode === graphMode;
    button.setAttribute("aria-pressed", active ? "true" : "false");
  }
  recentEl.value = String(recentMinutes);
  // The threshold only splits recent from older history in live topology.
  // In the volume modes it stays in place, disabled, so nothing jumps.
  const topo = graphMode === "topo";
  recentEl.disabled = !topo;
  recentEl.title = topo ? "" : text.recentOnlyTopo;
  recentLabelEl.textContent = topo ? text.recentLabel : `${text.recentLabel}（${text.recentOnlyTopo}）`;
  if (!isChinese(locale)) recentLabelEl.textContent = topo ? text.recentLabel : `${text.recentLabel} (${text.recentOnlyTopo})`;
  showCountEl.checked = showCount;
  showCostEl.checked = showCost;
  showFailuresEl.checked = showFailures;
  liveOnlyEl.checked = liveOnly;
  organizeLayoutEl.disabled = !flowModel.paths.length;
}

function legendLine(className, label) {
  const item = document.createElement("span");
  item.className = "legend-item";
  const swatch = svgEl("svg", { width: 30, height: 10, viewBox: "0 0 30 10", "aria-hidden": "true" });
  swatch.append(svgEl("line", { x1: 1, y1: 5, x2: 29, y2: 5, class: `legend-line ${className}` }));
  item.append(swatch, label);
  return item;
}

function paintLegend() {
  const items = [];
  if (graphMode === "topo") {
    items.push(legendLine("live", text.legendLive), legendLine("recent", text.legendRecent(recentMinutes)));
    if (!liveOnly) items.push(legendLine("older", text.legendOlder));
  } else {
    items.push(legendLine("band", graphMode === "cost" ? text.widthCost : text.widthCount), legendLine("live-thin", text.legendLive));
  }
  items.push(legendLine("stale", text.legendStale));
  if (showFailures) items.push(legendLine("fail", text.legendFailed));
  const note = document.createElement("span");
  note.className = "legend-note";
  note.textContent = [graphMode === "topo" ? text.widthTopo : "", text.colorNote, text.flowHint].filter(Boolean).join(" · ");
  flowLegend.replaceChildren(...items, note);
}

// An explicit node or path click starts a new focus, so a request picked in
// the old focus's log no longer applies.
function focusFlowNode(id) {
  const hit = flowModel && flowModel.nodeById.get(id);
  if (!hit) return;
  if (flowFocus && flowFocus.type === "node" && flowFocus.id === id) flowFocus = null;
  else flowFocus = { type: "node", id, key: hit.key, node: hit.node };
  selectedId = "";
  flowPreview = null;
  render();
}

function focusFlowPath(key) {
  if (!key) return;
  if (flowFocus && flowFocus.type === "path" && flowFocus.key === key) flowFocus = null;
  else flowFocus = { type: "path", key };
  selectedId = "";
  flowPreview = null;
  render();
}

// Two layers: a node or path focus filters the log and the graph; a request
// picked in the log narrows the graph highlight to that request's path while
// the log keeps the focus filter. Esc and the clear button peel one layer at
// a time: the selection first, then the focus.
function clearFocus() {
  if (selectedId) {
    selectedId = "";
    render();
    return true;
  }
  if (flowFocus) {
    flowFocus = null;
    render();
    return true;
  }
  return false;
}

function clearPreview() {
  if (!flowPreview) return;
  flowPreview = null;
  if (flowModel) applyHighlight(highlightSet(flowModel));
}

// Hover or keyboard focus previews a node's or a line's complete paths
// without re-rendering. Leaving the target restores the real highlight.
function previewTarget(target) {
  if (!flowModel) return;
  const node = target && target.closest ? target.closest("[data-node]") : null;
  if (node && node.dataset.node !== "hub") {
    const hit = flowModel.nodeById.get(node.dataset.node);
    if (hit) {
      flowPreview = { node: node.dataset.node };
      applyHighlight(focusPathSet(flowModel.paths, hit.node));
      return;
    }
  }
  const line = target && target.closest ? target.closest("[data-path]") : null;
  if (line) {
    flowPreview = { path: line.getAttribute("data-path") };
    applyHighlight(new Set([flowPreview.path]));
    return;
  }
  clearPreview();
}

function wireFlowControls() {
  // Delegated: the buttons are rebuilt whenever the locale copy is applied.
  graphModeEl.addEventListener("click", (event) => {
    const button = event.target.closest("button[data-mode]");
    if (!button) return;
    const next = clampGraphMode(button.dataset.mode);
    if (next === graphMode) return;
    graphMode = next;
    savePrefsLater();
    if (loadedOnce) render();
  });
  recentEl.addEventListener("change", () => {
    const next = clampRecentMinutes(recentEl.value);
    recentEl.value = String(next);
    if (next === recentMinutes) return;
    recentMinutes = next;
    savePrefsLater();
    if (loadedOnce) render();
  });
  const toggle = (el, apply) => el.addEventListener("change", () => {
    apply(Boolean(el.checked));
    savePrefsLater();
    if (loadedOnce) render();
  });
  toggle(showCountEl, (value) => { showCount = value; });
  toggle(showCostEl, (value) => { showCost = value; });
  toggle(showFailuresEl, (value) => { showFailures = value; });
  toggle(liveOnlyEl, (value) => {
    if (value === liveOnly) return;
    liveOnly = value;
    flowLayoutPending = true;
  });
  organizeLayoutEl.addEventListener("click", () => {
    if (!flowModel?.paths.length) return;
    flowLayoutPending = true;
    render({ organizeLayout: true });
  });
  stage.addEventListener("click", (event) => {
    const node = event.target.closest("[data-node]");
    if (node) {
      if (node.dataset.node !== "hub") focusFlowNode(node.dataset.node);
      return;
    }
    if (event.target.closest("[data-retry]")) return;
    const line = event.target.closest("[data-path]");
    if (line) {
      focusFlowPath(line.getAttribute("data-path"));
      return;
    }
    if (flowFocus || selectedId) {
      flowFocus = null;
      selectedId = "";
      render();
    }
  });
  stage.addEventListener("keydown", (event) => {
    if (event.key !== "Enter" && event.key !== " ") return;
    const target = event.target.closest("[data-node], [data-path]");
    if (!target) return;
    event.preventDefault();
    if (target.dataset.node) {
      if (target.dataset.node !== "hub") focusFlowNode(target.dataset.node);
    } else {
      focusFlowPath(target.getAttribute("data-path"));
    }
  });
  stage.addEventListener("mouseover", (event) => previewTarget(event.target));
  stage.addEventListener("mouseleave", () => clearPreview());
  // Restoring keyboard position after a repaint must not reopen a preview.
  stage.addEventListener("focusin", (event) => {
    if (!restoringFocus) previewTarget(event.target);
  });
  stage.addEventListener("focusout", (event) => {
    const next = event.relatedTarget;
    if (next && stage.contains(next)) return;
    clearPreview();
  });
  if (typeof ResizeObserver === "function") {
    let lastWidth = 0;
    const observer = new ResizeObserver(() => {
      const width = stageScroll.clientWidth;
      if (!loadedOnce || width === lastWidth) return;
      lastWidth = width;
      scheduleFlowPaint();
    });
    observer.observe(stageScroll);
  } else {
    window.addEventListener("resize", () => {
      if (loadedOnce) scheduleFlowPaint();
    });
  }
}

function syncSvg(svg, rect) {
  const width = Math.max(1, rect.width);
  const height = Math.max(1, rect.height);
  svg.setAttribute("width", String(width));
  svg.setAttribute("height", String(height));
  svg.setAttribute("viewBox", `0 0 ${width} ${height}`);
}
