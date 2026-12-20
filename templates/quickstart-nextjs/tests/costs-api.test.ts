import assert from "node:assert/strict";
import { test } from "node:test";
import {
  costsQueryString,
  deleteModelPricing,
  formatCostUSD,
  formatRatePerMTok,
  formatRecalculateMessage,
  describeCallCost,
  formatRunsSummary,
  formatUnknownCalls,
  formatSavePricingMessage,
  formatTokens,
  formatTokensCompact,
  formatTokensTooltip,
  getConversationCostDetail,
  getCostsOverview,
  getModelPricing,
  getRunCostDetail,
  listAccountCosts,
  listConversationCosts,
  listCostRuns,
  listMonitorCosts,
  listReportCosts,
  normalizeRecalculatedRuns,
  parsePricingFormDraft,
  recalculateCosts,
  resolveTotalTokens,
  shouldShowUnpricedBanner,
  upsertModelPricing
} from "../lib/costs-api";

type RecordedRequest = {
  url: string;
  method: string;
  authorization: string | null;
  body: unknown;
};

function withMockFetch<T>(responseData: unknown, run: (requests: RecordedRequest[]) => Promise<T>): Promise<T> {
  const originalFetch = globalThis.fetch;
  const requests: RecordedRequest[] = [];
  globalThis.fetch = (async (input: string | URL | Request, init?: RequestInit) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const headers = new Headers(init?.headers);
    const rawBody = typeof init?.body === "string" ? init.body : undefined;
    requests.push({
      url,
      method: (init?.method || "GET").toUpperCase(),
      authorization: headers.get("Authorization"),
      body: rawBody ? JSON.parse(rawBody) : undefined
    });
    return new Response(JSON.stringify({ code: 200, msg: "ok", data: responseData }), {
      status: 200,
      headers: { "Content-Type": "application/json" }
    });
  }) as typeof fetch;

  return run(requests).finally(() => {
    globalThis.fetch = originalFetch;
  });
}

test("costsQueryString serializes booleans, trims strings, and omits empty values", () => {
  assert.equal(
    costsQueryString({
      days: 30,
      from: "",
      to: undefined,
      user_id: "  usr_123  ",
      include_guest: true,
      only_unpriced: false,
      page: 2,
      limit: 20
    }),
    "days=30&user_id=usr_123&include_guest=true&only_unpriced=false&page=2&limit=20"
  );
  assert.equal(costsQueryString({ from: "   ", to: null }), "");
});

test("cost USD, token, and per-MTok formatters handle micro-costs and edge values", () => {
  assert.equal(formatCostUSD(0), "$0.00");
  assert.equal(formatCostUSD(null), "$0.00");
  assert.equal(formatCostUSD(Number.NaN), "$0.00");
  assert.equal(formatCostUSD(12.5), "$12.50");
  assert.equal(formatCostUSD(0.12345), "$0.1235");
  assert.equal(formatCostUSD(0.00042), "$0.00042");
  assert.equal(formatCostUSD(0.000001), "$0.000001");

  assert.equal(formatRatePerMTok(null), "—");
  assert.equal(formatRatePerMTok(0), "$0");
  assert.equal(formatRatePerMTok(0.14), "$0.14");
  assert.equal(formatRatePerMTok(0.0145), "$0.0145");

  assert.equal(formatTokens(1234567), "1,234,567");
  assert.equal(formatTokens(undefined), "0");
  assert.equal(formatTokensCompact(850), "850");
  assert.equal(formatTokensCompact(15400), "15.4K");
  assert.equal(formatTokensCompact(2_340_000), "2.34M");
});

test("resolveTotalTokens does not double-count cached input tokens and prefers backend total_tokens", () => {
  // Backend input_tokens already includes cached_input_tokens.
  assert.equal(
    resolveTotalTokens({ input_tokens: 100_000, cached_input_tokens: 80_000, output_tokens: 20_000 }),
    120_000
  );
  // Explicit total_tokens from backend takes precedence when positive.
  assert.equal(
    resolveTotalTokens({ input_tokens: 100_000, cached_input_tokens: 80_000, output_tokens: 20_000, total_tokens: 125_000 }),
    125_000
  );
  // Zero total_tokens falls back to input + output when tokens are non-zero.
  assert.equal(
    resolveTotalTokens({ input_tokens: 5_000, cached_input_tokens: 4_000, output_tokens: 1_000, total_tokens: 0 }),
    6_000
  );
  // Handles missing/null/NaN values cleanly.
  assert.equal(resolveTotalTokens({}), 0);
  assert.equal(resolveTotalTokens({ input_tokens: 0, cached_input_tokens: 0, output_tokens: 0, total_tokens: 0 }), 0);
  assert.equal(resolveTotalTokens({ input_tokens: Number.NaN, cached_input_tokens: 500, output_tokens: 200 }), 200);
});

test("formatTokensTooltip explains input includes cached tokens in English and Chinese", () => {
  assert.deepEqual(
    formatTokensTooltip({ input_tokens: 120_000, cached_input_tokens: 80_000, output_tokens: 30_000 }),
    {
      en: "Total: 150,000 · Input: 120,000 (incl. 80,000 cached) · Output: 30,000",
      zh: "总计 150,000 · 输入 120,000（含缓存 80,000）· 输出 30,000"
    }
  );
  assert.deepEqual(
    formatTokensTooltip({ input_tokens: 120_000, cached_input_tokens: 80_000, output_tokens: 30_000, total_tokens: 155_000 }),
    {
      en: "Total: 155,000 · Input: 120,000 (incl. 80,000 cached) · Output: 30,000",
      zh: "总计 155,000 · 输入 120,000（含缓存 80,000）· 输出 30,000"
    }
  );
});

test("formatRunsSummary adds the calls not read yet only when there are some", () => {
  assert.deepEqual(formatRunsSummary(0, 0), {
    label: { en: "0 runs", zh: "共 0 次运行" }
  });
  assert.deepEqual(formatRunsSummary(1, 0), {
    label: { en: "1 run", zh: "共 1 次运行" }
  });
  const single = formatRunsSummary(5, 1);
  assert.deepEqual(single.label, {
    en: "5 runs · 1 more not read yet",
    zh: "共 5 次运行 · 另有 1 笔未读到"
  });
  assert.ok(single.tooltip?.en.includes("1 data-source call"));
  assert.ok(single.tooltip?.zh.includes("有 1 笔数据源调用"));

  const multi = formatRunsSummary(42, 7);
  assert.deepEqual(multi.label, {
    en: "42 runs · 7 more not read yet",
    zh: "共 42 次运行 · 另有 7 笔未读到"
  });
});

test("formatUnknownCalls is null when every cost was read", () => {
  assert.equal(formatUnknownCalls(0), null);
  assert.equal(formatUnknownCalls(undefined), null);
  assert.equal(formatUnknownCalls(Number.NaN), null);
  assert.deepEqual(formatUnknownCalls(3)?.label, { en: "3 more not read yet", zh: "另有 3 笔未读到" });
});

test("describeCallCost shows the state on the badge and the explanation on hover", () => {
  const actual = describeCallCost({ cost_usd: 0.0812, cost_basis: "actual" });
  assert.equal(actual.amount, "$0.0812");
  assert.deepEqual(actual.basis.label, { en: "Actual", zh: "实际扣费" });
  assert.equal(actual.basis.tone, "success");
  assert.equal(actual.tooltip, null);

  const lookedUp = describeCallCost(
    { cost_usd: 0.08, cost_basis: "actual", resolved_at: "2026-12-19T14:12:00Z", resolved_via: "apify GET /v2/actor-runs/abc usageTotalUsd" },
    () => "12/19 14:12"
  );
  assert.deepEqual(lookedUp.tooltip, {
    en: "Looked up 12/19 14:12 · from apify GET /v2/actor-runs/abc usageTotalUsd",
    zh: "补查于 12/19 14:12 · 来源：apify GET /v2/actor-runs/abc usageTotalUsd"
  });

  const official = describeCallCost({ cost_usd: 0.012975, cost_cny: 0.0865, cost_basis: "official", resolved_via: "web search 17 × ¥5/1000" });
  assert.equal(official.amount, "$0.013");
  assert.equal(official.cny, "¥0.0865");
  assert.deepEqual(official.basis.label, { en: "Official price × count", zh: "官方价×次数" });
  assert.deepEqual(official.tooltip, { en: "web search 17 × ¥5/1000", zh: "web search 17 × ¥5/1000" });

  for (const basis of ["unknown", "estimated"]) {
    const unknown = describeCallCost({ cost_usd: 0.045, cost_basis: basis });
    assert.equal(unknown.amount, null, "a cost not read is never shown as an amount");
    assert.deepEqual(unknown.basis.label, { en: "Not read", zh: "未读到" });
    assert.equal(unknown.basis.tone, "warning");
  }

  const free = describeCallCost({ cost_usd: 0, cost_basis: "free" });
  assert.equal(free.amount, "$0.00");
  assert.deepEqual(free.basis.label, { en: "Free", zh: "免费" });
});

test("parsePricingFormDraft validates match and non-negative numeric rates", () => {
  assert.deepEqual(
    parsePricingFormDraft({
      match: "  deepseekv4flash  ",
      inputRate: "0.14",
      cachedInputRate: "0.014",
      outputRate: "0.28",
      source: "  ",
      recalculate: true
    }),
    {
      ok: true,
      payload: {
        match: "deepseekv4flash",
        input_usd_per_mtok: 0.14,
        cached_input_usd_per_mtok: 0.014,
        output_usd_per_mtok: 0.28,
        source: "manual",
        recalculate: true
      }
    }
  );

  assert.deepEqual(
    parsePricingFormDraft({ match: "   ", inputRate: "0.1", cachedInputRate: "0", outputRate: "0.2", source: "manual", recalculate: true }),
    { ok: false, error: "match_required" }
  );
  assert.deepEqual(
    parsePricingFormDraft({ match: "gpt-4o", inputRate: "-1", cachedInputRate: "0", outputRate: "0.2", source: "manual", recalculate: true }),
    { ok: false, error: "invalid_rate" }
  );
  assert.deepEqual(
    parsePricingFormDraft({ match: "gpt-4o", inputRate: "abc", cachedInputRate: "0", outputRate: "0.2", source: "manual", recalculate: true }),
    { ok: false, error: "invalid_rate" }
  );
});

test("costs API wrappers call documented admin endpoints with bearer auth", async () => {
  await withMockFetch({ totals: { runs: 1 }, by_kind: [], by_provider: [], daily: [] }, async (requests) => {
    await getCostsOverview("tok_test", { days: 7, user_id: "u_1" });
    await listAccountCosts("tok_test", { days: 30, include_guest: true, sort: "total_usd", page: 1, limit: 20 });
    await listConversationCosts("tok_test", { days: 30, user_id: "u_1", guest_only: true, sort: "last_at", page: 2, limit: 20 });
    await getConversationCostDetail("tok_test", "conv/1");
    await listReportCosts("tok_test", { days: 30, query: "seo", sort: "last_at", page: 1, limit: 20 });
    await listMonitorCosts("tok_test", { days: 90, user_id: "u_1", sort: "last_at", page: 1, limit: 20 });
    await listCostRuns("tok_test", { report_id: "rep_1", only_unpriced: true, page: 1, limit: 50 });
    await getRunCostDetail("tok_test", 42);
    await getModelPricing("tok_test");
    await upsertModelPricing("tok_test", {
      match: "deepseekv4flash",
      input_usd_per_mtok: 0.14,
      cached_input_usd_per_mtok: 0.014,
      output_usd_per_mtok: 0.28,
      source: "manual",
      recalculate: true
    });
    await deleteModelPricing("tok_test", "deepseek*");
    await recalculateCosts("tok_test", { only_unpriced: true, model_name: "deepseekv4flash" });

    assert.equal(requests.length, 12);
    for (const req of requests) {
      assert.equal(req.authorization, "Bearer tok_test");
    }
    assert.match(requests[0].url, /\/admin\/costs\/overview\?days=7&user_id=u_1$/);
    assert.match(requests[1].url, /\/admin\/costs\/accounts\?days=30&include_guest=true&sort=total_usd&page=1&limit=20$/);
    assert.match(requests[2].url, /\/admin\/costs\/conversations\?days=30&user_id=u_1&guest_only=true&sort=last_at&page=2&limit=20$/);
    assert.match(requests[3].url, /\/admin\/costs\/conversations\/conv%2F1$/);
    assert.match(requests[4].url, /\/admin\/costs\/reports\?days=30&query=seo&sort=last_at&page=1&limit=20$/);
    assert.match(requests[5].url, /\/admin\/costs\/monitors\?days=90&user_id=u_1&sort=last_at&page=1&limit=20$/);
    assert.match(requests[6].url, /\/admin\/costs\/runs\?report_id=rep_1&only_unpriced=true&page=1&limit=50$/);
    assert.match(requests[7].url, /\/admin\/costs\/runs\/42$/);
    assert.match(requests[8].url, /\/admin\/costs\/pricing$/);
    assert.equal(requests[9].method, "PUT");
    assert.match(requests[9].url, /\/admin\/costs\/pricing$/);
    assert.deepEqual(requests[9].body, {
      match: "deepseekv4flash",
      input_usd_per_mtok: 0.14,
      cached_input_usd_per_mtok: 0.014,
      output_usd_per_mtok: 0.28,
      source: "manual",
      recalculate: true
    });
    assert.equal(requests[10].method, "DELETE");
    assert.equal(new URL(requests[10].url).pathname, "/api/v1/admin/costs/pricing");
    assert.equal(new URL(requests[10].url).searchParams.get("match"), "deepseek*");
    assert.equal(requests[11].method, "POST");
    assert.match(requests[11].url, /\/admin\/costs\/recalculate$/);
    assert.deepEqual(requests[11].body, { only_unpriced: true, model_name: "deepseekv4flash" });
  });
});

test("shouldShowUnpricedBanner hides the top banner on the pricing tab and when no runs are unpriced", () => {
  assert.equal(shouldShowUnpricedBanner("accounts", { unpriced_runs: 3 }), true);
  assert.equal(shouldShowUnpricedBanner("conversations", { unpriced_runs: 1 }), true);
  assert.equal(shouldShowUnpricedBanner("reports", { unpriced_runs: 2 }), true);
  assert.equal(shouldShowUnpricedBanner("monitors", { unpriced_runs: 5 }), true);
  assert.equal(shouldShowUnpricedBanner("pricing", { unpriced_runs: 3 }), false);
  assert.equal(shouldShowUnpricedBanner("accounts", { unpriced_runs: 0 }), false);
  assert.equal(shouldShowUnpricedBanner("accounts", null), false);
  assert.equal(shouldShowUnpricedBanner("accounts", undefined), false);
});

test("normalizeRecalculatedRuns and recalculate/save messages handle 0, undefined, and positive counts cleanly", () => {
  assert.equal(normalizeRecalculatedRuns(undefined), 0);
  assert.equal(normalizeRecalculatedRuns(null), 0);
  assert.equal(normalizeRecalculatedRuns(Number.NaN), 0);
  assert.equal(normalizeRecalculatedRuns(-3), 0);
  assert.equal(normalizeRecalculatedRuns(0), 0);
  assert.equal(normalizeRecalculatedRuns(4), 4);

  const zeroBulk = formatRecalculateMessage(0);
  assert.match(zeroBulk.en, /0 runs updated/);
  assert.match(zeroBulk.en, /pricing rule/i);
  assert.match(zeroBulk.zh, /共更新 0 条记录/);
  assert.match(zeroBulk.zh, /配置单价规则/);

  const undefinedBulk = formatRecalculateMessage(undefined);
  assert.deepEqual(undefinedBulk, zeroBulk);
  assert.doesNotMatch(undefinedBulk.en, /undefined/);
  assert.doesNotMatch(undefinedBulk.zh, /undefined/);

  const zeroModel = formatRecalculateMessage(0, { modelName: "deepseek-v4" });
  assert.match(zeroModel.en, /0 runs updated for "deepseek-v4"/);
  assert.match(zeroModel.zh, /模型「deepseek-v4」共更新 0 条记录/);

  const oneRun = formatRecalculateMessage(1);
  assert.equal(oneRun.en, "Recalculated 1 run.");
  assert.equal(oneRun.zh, "已完成重算，共更新 1 条运行记录。");

  const multiModel = formatRecalculateMessage(7, { modelName: "gpt-4o" });
  assert.equal(multiModel.en, 'Recalculated 7 runs for "gpt-4o".');
  assert.equal(multiModel.zh, "已完成「gpt-4o」重算，共更新 7 条运行记录。");

  const saveUndefined = formatSavePricingMessage("deepseek-v4", undefined);
  assert.equal(saveUndefined.en, 'Saved pricing for "deepseek-v4" (recalculated 0 runs).');
  assert.equal(saveUndefined.zh, "已保存「deepseek-v4」单价（重算历史记录 0 条）。");
});
