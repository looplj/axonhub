import assert from "node:assert/strict";
import { readFileSync, readdirSync } from "node:fs";
import { join } from "node:path";
import test from "node:test";

const root = import.meta.dirname;
const page = join(root, "ui", "day");
const read = (file) => readFileSync(join(page, file), "utf8");

const scope = {};
new Function("globalThis", read("view.js"))(scope);
const V = scope.DayView;

const bgScope = {};
new Function("globalThis", read("backgrounds.js"))(bgScope);
const B = bgScope.DayBackgrounds;

const now = new Date(2026, 10, 9, 23, 4);

const overview = {
  totalRequests: 412,
  totalInputTokens: 1_700_000,
  totalCachedInputTokens: 500_000,
  totalUncachedInputTokens: 1_200_000,
  totalOutputTokens: 300_000,
  totalCost: 12.345,
};

test("asks the server for aggregates, not usage rows", () => {
  const view = read("view.js");
  const app = read("app.js");
  assert.match(V.DAY_QUERY, /dimension: \$dimension/);
  assert.match(view, /analyticsOverview/);
  assert.match(view, /analyticsDailyStats/);
  assert.match(V.modelsQuery(2), /dimension: "model"/);
  assert.match(V.modelsQuery(2), /\$f0: AnalyticsFilter!/);
  assert.match(V.modelsQuery(2), /\$f1: AnalyticsFilter!/);
  assert.equal(V.DAY_QUERY.includes("totalCount"), true);
  for (const source of [view, app]) {
    assert.equal(source.includes("promptTokens"), false);
    assert.equal(source.includes("edges"), false);
    assert.equal(/\bfetch\(|XMLHttpRequest|WebSocket/.test(source), false);
  }
  assert.deepEqual(V.modelFilter("apiKey", "12"), { apiKeyIDs: ["gid://axonhub/APIKey/12"] });
  assert.deepEqual(V.modelFilter("apiKey", "gid://axonhub/APIKey/12"), { apiKeyIDs: ["gid://axonhub/APIKey/12"] });
  assert.deepEqual(V.modelFilter("channel", "12"), { channelIDs: ["gid://axonhub/Channel/12"] });
  assert.equal(V.modelFilter("channel", ""), null);
  assert.equal(V.modelFilter("model", "12"), null);
});

test("provider channels rank by cost with models under their own channel", () => {
  const day = V.assemble({
    date: "2026-12-06", today: "2026-12-06", period: "week", grouping: "channel",
    overview: { totalRequests: 4, totalCost: 10 },
    keys: [{ id: "1", name: "A", cost: 2, requestCount: 1 }, { id: "2", name: "B", cost: 7, requestCount: 2 }],
    modelsByKey: { 1: [{ name: "x", cost: 2 }], 2: [{ name: "x", cost: 1 }, { name: "y", cost: 6 }] },
  });
  const c = V.card(day, "zh");
  assert.equal(c.agentHead[0], "供应商 / 模型");
  assert.deepEqual(c.agents.map((a) => a.name), ["B", "A", "未关联供应商"]);
  assert.deepEqual(c.agents[0].models.map((m) => m.name), ["Y", "X"]);
  assert.equal(c.total, "$10.00");
  assert.match(c.footer[1][0], /渠道/);
});

test("model totals are flat and independent of the displayed group limit", () => {
  const day = V.assemble({
    date: "2026-12-06", today: "2026-12-06", period: "month", grouping: "model", limit: 1,
    overview: { totalRequests: 3, totalCost: 9 },
    keys: [{ id: "x", cost: 2, requestCount: 1 }, { id: "y", cost: 7, requestCount: 2 }],
  });
  const c = V.card(day, "zh");
  assert.equal(c.agentHead[0], "模型");
  assert.equal(c.total, "$9.00");
  assert.equal(c.agents[0].name, "Y");
  assert.equal(c.agents[0].value, "$7.00");
  assert.deepEqual(c.agents[0].models, []);
  assert.equal(c.moreAgents, "还有 1 个");
});

test("API keys become the receipt's agents, with models already aggregated", () => {
  const day = V.assemble({
    date: "2026-11-09",
    today: "2026-11-09",
    currency: "USD",
    errors: 3,
    unpriced: 2,
    overview,
    keys: [
      { id: "7", name: "claude", cost: 10, requestCount: 300, inputTokens: 1_100_000, cachedInputTokens: 400_000, outputTokens: 200_000 },
      { id: "8", name: "codex", cost: 2.3, requestCount: 100, inputTokens: 200_000, cachedInputTokens: 50_000, outputTokens: 90_000 },
    ],
    modelsByKey: {
      7: [
        { id: "claude-opus-4-1", name: "claude-opus-4-1", cost: 1, inputTokens: 10, cachedInputTokens: 0, outputTokens: 1 },
        { id: "claude-haiku-4-5", name: "claude-haiku-4-5", cost: 9, inputTokens: 10, cachedInputTokens: 0, outputTokens: 1 },
      ],
    },
    days: [
      { date: "2026-11-08", requestCount: 10, inputTokens: 1000, cachedInputTokens: 0, outputTokens: 0, cost: 2.5 },
      { date: "2026-11-09", requestCount: 412, inputTokens: 1_700_000, cachedInputTokens: 500_000, outputTokens: 300_000, cost: 12.345 },
    ],
  });
  assert.equal(day.input, 1_200_000);
  assert.equal(day.cacheRead, 500_000);
  assert.equal(day.calls, 412);
  // 412 - 400 requests were not attached to an API key
  assert.equal(day.agents.some((agent) => agent.id === ""), true);
  const card = V.card(day, "en", {}, now);
  assert.equal(card.title, "DAILY AI STATEMENT");
  assert.equal(card.tagline, "Routed through AxonHub.");
  assert.equal(card.agentHead[0], "API KEY / MODEL");
  assert.equal(card.total, "$12.35");
  assert.deepEqual(card.agents.map((agent) => agent.name), ["CLAUDE", "CODEX", "NO API KEY"]);
  assert.deepEqual(card.agents[0].models.map((model) => model.name), ["CLAUDE-HAIKU-4-5", "CLAUDE-OPUS-4-1"]);
  assert.equal(card.footer[0][1], "AxonHub");
  assert.equal(card.tokens[0].value, "2.00M");
  assert.equal(card.tokens.at(-1).value, "29%");
  assert.equal(card.note, "2 requests without a price");
  assert.equal(V.card(day, "zh", {}, now).tagline, "经 AxonHub 路由");
});

test("streak, average and currency stay on the receipt", () => {
  const days = [
    { date: "2026-11-06", calls: 10, tokens: 2000, cost: 2 },
    { date: "2026-11-07", calls: 10, tokens: 3000, cost: 3 },
    { date: "2026-11-08", calls: 10, tokens: 4000, cost: 4 },
    { date: "2026-11-09", calls: 412, tokens: 10_000_000, cost: 12.345 },
  ];
  assert.equal(V.streak(days, "2026-11-09", "2026-11-09"), 4);
  assert.equal(V.streak(days.slice(0, 3), "2026-11-09", "2026-11-09"), 3);
  assert.deepEqual(V.average(days, "2026-11-09"), { days: 3, tokens: 3000, cost: 3 });
  assert.equal(V.versus({ cost: 12.345 }, { cost: 2.5, tokens: 1 }), "4.9×");
  assert.equal(V.money(12.345, "CNY"), "¥12.35");
  assert.equal(V.money(0.004, "USD"), "<$0.01");
  assert.equal(V.fileName("2026-11-09"), "axonhub 2026-11-09");
});

test("a calendar day in the analytics timezone", () => {
  assert.equal(V.startOfDay("2026-11-09", "Asia/Shanghai").toISOString(), "2026-11-08T16:00:00.000Z");
  assert.equal(V.endOfDay("2026-11-09", "Asia/Shanghai").toISOString(), "2026-11-09T15:59:59.999Z");
  assert.equal(V.calendarDate(new Date("2026-11-08T16:00:00.000Z"), "Asia/Shanghai"), "2026-11-09");
  assert.equal(V.shift("2026-03-01", -1), "2026-02-28");
});

test("every language has every word, and the port note stays off the card", () => {
  const keys = Object.keys(V.TEXT.en).sort();
  const readme = readFileSync(join(root, "README.md"), "utf8");
  assert.match(readme, /移植自/);
  assert.match(read("view.js"), /移植自 magpie/);
  for (const t of Object.values(V.TEXT)) {
    assert.deepEqual(Object.keys(t).sort(), keys);
    assert.equal(/移植|ported|portiert|magpie/i.test(t.tagline + t.footer.flat().join("")), false);
    assert.equal(t.footer[0][1], "AxonHub");
  }
  for (const match of read("index.html").matchAll(/data-t(?:-label)?="([^"]+)"/g)) assert.ok(keys.includes(match[1]));
  assert.deepEqual(
    [V.langOf("zh-CN"), V.langOf("zh-TW"), V.langOf("zh-Hant-HK"), V.langOf("ja-JP"), V.langOf("de-DE"), V.langOf("fr")],
    ["zh", "zh-TW", "zh-TW", "ja", "de", "en"],
  );
});

test("weeks start on Monday and months follow the calendar", () => {
  assert.equal(V.periodStart("2026-12-06", "week"), "2026-11-30");
  assert.equal(V.periodEnd("2026-12-06", "week"), "2026-12-06");
  assert.equal(V.periodStart("2026-12-07", "week"), "2026-12-07");
  // 跨年周：周四落在 2026，整周仍属于 2026-W53
  assert.equal(V.periodStart("2027-01-01", "week"), "2026-12-28");
  assert.equal(V.periodEnd("2027-01-01", "week"), "2027-01-03");
  assert.equal(V.periodKey("2026-12-06", "week"), "2026-W49");
  assert.equal(V.periodKey("2027-01-01", "week"), "2026-W53");
  assert.equal(V.periodStart("2026-12-31", "month"), "2026-12-01");
  assert.equal(V.periodEnd("2026-12-31", "month"), "2026-12-31");
  assert.equal(V.periodEnd("2026-02-14", "month"), "2026-02-28");
  assert.equal(V.periodEnd("2028-02-10", "month"), "2028-02-29");
  assert.equal(V.shiftPeriod("2026-12-31", "month", 1), "2027-01-01");
  assert.equal(V.shiftPeriod("2026-01-15", "month", -1), "2025-12-01");
  assert.equal(V.shiftPeriod("2026-12-31", "week", -1), "2026-12-21");
  assert.equal(V.periodKey("2026-12-06", "month"), "2026-12");
  assert.equal(V.fileName("2026-12-06"), "axonhub 2026-12-06");
  assert.equal(V.fileName("2026-12-06", "week"), "axonhub 2026-W49");
  assert.equal(V.fileName("2026-12-06", "month"), "axonhub 2026-12");
});

test("week and month labels stay readable across months and years", () => {
  assert.equal(V.periodLabel("2026-12-02", "week", "en"), "Nov 30 – Dec 6, 2026");
  assert.equal(V.periodLabel("2027-01-01", "week", "en"), "Dec 28, 2026 – Jan 3, 2027");
  assert.equal(V.periodLabel("2026-12-06", "month", "en"), "December 2026");
  assert.equal(V.periodLabel("2026-12-06", "week", "zh"), "2026年11月30日 – 12月6日");
  assert.equal(V.periodLabel("2026-12-06", "month", "zh"), "2026年12月");
  assert.equal(V.periodReceipt("2026-12-06", "week", "en"), "NOV 30 – DEC 6, 2026");
  assert.equal(V.periodReceipt("2026-12-06", "month", "en"), "DECEMBER 2026");
});

test("a week or a month is folded from the daily history before it is read", () => {
  const days = [
    { date: "2026-11-02", calls: 9, tokens: 500, cost: 5 },
    { date: "2026-11-23", calls: 5, tokens: 100, cost: 1 },
    { date: "2026-11-24", calls: 5, tokens: 200, cost: 2 },
    { date: "2026-11-30", calls: 0, tokens: 0, cost: 0 },
    { date: "2026-12-01", calls: 7, tokens: 300, cost: 3 },
    { date: "2026-12-06", calls: 3, tokens: 400, cost: 4 },
  ];
  assert.deepEqual(V.periodBuckets(days, "week"), [
    { date: "2026-11-02", calls: 9, tokens: 500, cost: 5 },
    { date: "2026-11-23", calls: 10, tokens: 300, cost: 3 },
    { date: "2026-11-30", calls: 10, tokens: 700, cost: 7 },
  ]);
  assert.deepEqual(V.periodBuckets(days, "month"), [
    { date: "2026-11-01", calls: 19, tokens: 800, cost: 8 },
    { date: "2026-12-01", calls: 10, tokens: 700, cost: 7 },
  ]);
  assert.equal(V.streak(days, "2026-12-06", "2026-12-06", "week"), 2);
  assert.deepEqual(V.average(days, "2026-12-06", "week"), { days: 2, tokens: 400, cost: 4 });
  assert.equal(V.streak(days, "2026-12-06", "2026-12-06", "month"), 2);
  assert.deepEqual(V.average(days, "2026-12-06", "month"), { days: 1, tokens: 800, cost: 8 });

  // 菜单列连续的周/月，空周期保留；窗口开头不完整的周期跳过。
  const weeks = V.periodMenu(days, "week", "2026-12-06", 40);
  assert.deepEqual(weeks.map((x) => x.date), ["2026-11-02", "2026-11-09", "2026-11-16", "2026-11-23", "2026-11-30"]);
  assert.deepEqual(weeks[1], { date: "2026-11-09", calls: 0, tokens: 0, cost: 0 });
  assert.deepEqual(weeks.at(-1), { date: "2026-11-30", calls: 10, tokens: 700, cost: 7 });
  const months = V.periodMenu(days, "month", "2026-12-06", 400);
  assert.equal(months[0].date, "2025-12-01");
  assert.equal(months.at(-1).date, "2026-12-01");
  assert.equal(months.at(-1).tokens, 700);
});

test("the receipt speaks in days, weeks or months", () => {
  const weekly = V.assemble({
    date: "2026-12-06",
    today: "2026-12-06",
    currency: "USD",
    period: "week",
    overview,
    keys: [],
    days: [
      { date: "2026-11-24", requestCount: 5, inputTokens: 100, cachedInputTokens: 0, outputTokens: 100, cost: 3 },
      { date: "2026-12-06", requestCount: 5, inputTokens: 100, cachedInputTokens: 0, outputTokens: 100, cost: 1 },
    ],
  });
  const wc = V.card(weekly, "en", {}, now);
  assert.equal(wc.title, "WEEKLY AI STATEMENT");
  assert.equal(wc.head[0].value, "NOV 30 – DEC 6, 2026");
  assert.deepEqual(wc.stats[0], { label: "STREAK", value: "2 WEEKS" });
  assert.equal(wc.stats.at(-1).label, "VS AVERAGE WEEK");
  assert.equal(wc.stats.at(-1).value, "4.1×");
  assert.equal(V.card({ ...weekly, calls: 0 }, "en", {}, now).empty, "No calls this week.");

  const monthly = V.assemble({
    date: "2026-12-06",
    today: "2026-12-06",
    currency: "USD",
    period: "month",
    overview,
    keys: [],
    days: [
      { date: "2026-11-10", requestCount: 5, inputTokens: 100, cachedInputTokens: 0, outputTokens: 100, cost: 2 },
      { date: "2026-12-06", requestCount: 5, inputTokens: 100, cachedInputTokens: 0, outputTokens: 100, cost: 1 },
    ],
  });
  const mc = V.card(monthly, "de", {}, now);
  assert.equal(mc.title, "MONATLICHE KI-ABRECHNUNG");
  assert.equal(mc.head[0].value, "DEZEMBER 2026");
  assert.deepEqual(mc.stats[0], { label: "SERIE", value: "2 MONATE" });
  assert.equal(mc.stats.at(-1).label, "VS. DURCHSCHNITTSMONAT");
  assert.equal(V.card({ ...monthly, calls: 0 }, "ja", {}, now).empty, "この月の呼び出しはありません。");
});

test("every language names the three periods and their receipt words", () => {
  const keys = [
    "titleWeek", "titleMonth", "weeks", "months", "vsAverageWeek", "vsAverageMonth",
    "noCallsWeek", "noCallsMonth", "period", "periodDay", "periodWeek", "periodMonth",
    "prevWeek", "nextWeek", "prevMonth", "nextMonth",
  ];
  for (const [lang, t] of Object.entries(V.TEXT)) {
    for (const key of keys) assert.notEqual(t[key], undefined, `${lang}.${key}`);
  }
  const html = read("index.html");
  assert.match(html, /id="period"/);
  for (const value of ["day", "week", "month"]) assert.match(html, new RegExp(`value="${value}"`));
});

test("the receipt face and the photos come with the page", () => {
  const fonts = {};
  new Function("globalThis", read("fonts.js"))(fonts);
  assert.deepEqual(Object.keys(fonts.DayFonts).sort(), ["400", "700", "800"]);
  for (const body of Object.values(fonts.DayFonts)) assert.equal(Buffer.from(body, "base64").subarray(0, 4).toString(), "wOF2");
  assert.match(read("fonts.LICENSE.txt"), /SIL OPEN FONT LICENSE/);
  const thumbs = {};
  new Function("globalThis", read("bg/thumbs.js"))(thumbs);
  for (const backdrop of B.list.filter((item) => item.photo)) {
    const photos = {};
    new Function("globalThis", read(`bg/${backdrop.id}.js`))(photos);
    assert.match(photos.DayPhotos[backdrop.id], /^data:image\/jpeg;base64,\/9j\//);
    assert.match(thumbs.DayThumbs[backdrop.id], /^data:image\/jpeg;base64,\/9j\//);
  }
  assert.equal(readdirSync(page).includes("style.css"), true);
});

test("a saved backdrop is made sound before it is drawn", () => {
  assert.deepEqual(B.norm(null), { bg: "teal", pad: 76, blur: 0, dim: 0, image: "" });
  assert.deepEqual(B.norm({ bg: "seigaiha", pad: 500, blur: -3, dim: "40" }), { bg: "seigaiha", pad: 160, blur: 0, dim: 40, image: "" });
  assert.equal(B.norm({ bg: "custom" }).bg, "teal");
  assert.deepEqual(B.norm({ bg: "custom", image: "data:image/jpeg;base64,AAAA", pad: 24 }), { bg: "custom", pad: 24, blur: 0, dim: 0, image: "data:image/jpeg;base64,AAAA" });
  for (const id of [...B.list.map((item) => item.id), "custom"]) assert.equal(typeof B.meta(id).photo, "boolean");
  assert.match(read("app.js"), /pop\.classList\.toggle\("photo", B\.meta\(bg\.bg\)\.photo === true\)/);
});
