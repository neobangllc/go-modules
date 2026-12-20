import { apiRequest } from "./api";
import type { PageResult } from "./operations-api";

export type CostsTab = "accounts" | "conversations" | "reports" | "monitors" | "pricing";
export type CostsWindowDays = 7 | 30 | 90;

export type CostsTotals = {
  runs: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens: number;
  model_usd: number;
  data_usd: number;
  total_usd: number;
  dataforseo_usd: number;
  aisa_usd: number;
  apify_usd: number;
  net_credits: number;
  unpriced_runs: number;
  /** Calls whose cost has not been read from the provider yet (left out of every amount). */
  unknown_calls: number;
};

export type CostsKindBreakdown = {
  kind: string;
  runs: number;
  input_tokens?: number;
  cached_input_tokens?: number;
  output_tokens?: number;
  total_tokens?: number;
  model_usd: number;
  data_usd: number;
  total_usd: number;
  unpriced_runs?: number;
};

export type CostsProviderBreakdown = {
  provider: string;
  calls?: number;
  runs?: number;
  cost_usd?: number;
  total_usd?: number;
  unknown_calls?: number;
};

export type CostsDailyPoint = {
  date: string;
  runs?: number;
  model_usd?: number;
  data_usd?: number;
  total_usd?: number;
};

export type CostsOverview = {
  totals: CostsTotals;
  by_kind: CostsKindBreakdown[];
  by_provider: CostsProviderBreakdown[];
  daily: CostsDailyPoint[];
};

export type AccountCostItem = {
  user_id: string;
  is_guest: boolean;
  email: string;
  username: string;
  plan: string;
  runs: number;
  chat_runs: number;
  report_runs: number;
  monitor_runs: number;
  other_runs: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens?: number;
  model_usd: number;
  data_usd: number;
  dataforseo_usd: number;
  aisa_usd: number;
  apify_usd: number;
  total_usd: number;
  credits_charged: number;
  credits_refunded: number;
  unpriced_runs: number;
  last_finished_at: string | null;
};

export type ConversationCostItem = {
  conversation_id: string;
  title: string;
  deleted: boolean;
  user_id: string;
  email: string;
  is_guest: boolean;
  requested_via: string;
  runs: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens?: number;
  model_usd: number;
  data_usd: number;
  dataforseo_usd: number;
  aisa_usd: number;
  apify_usd: number;
  total_usd: number;
  credits_net: number;
  unpriced_runs: number;
  last_finished_at: string | null;
};

/** actual: the provider's own figure; official: official unit price × count; free; unknown: not read yet (cost 0). */
export type CostBasis = "actual" | "official" | "free" | "unknown";

export type CostCallRecord = {
  id: number | string;
  provider: string;
  endpoint: string;
  status: string;
  cost_usd: number;
  /** Set for calls billed in CNY (e.g. web search). */
  cost_cny?: number;
  cost_basis: CostBasis | string;
  task_id: string;
  duration_ms: number;
  error: string;
  called_at: string | null;
  /** When the cost was read after the call (a later lookup). */
  resolved_at?: string | null;
  /** Where the later lookup read it from, or how an official price was worked out. */
  resolved_via?: string;
};

export type CostRunRecord = {
  id: number | string;
  kind: string;
  ref_id: string;
  detail: string;
  model_provider: string;
  model_name: string;
  model_basis: string;
  model_price_source: string;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens?: number;
  model_usd: number;
  data_usd: number;
  dataforseo_usd: number;
  aisa_usd: number;
  apify_usd: number;
  total_usd: number;
  status: string;
  data_calls?: number;
  unknown_calls?: number;
  started_at: string | null;
  finished_at: string | null;
  calls?: CostCallRecord[];
};

export type ConversationCostDetail = {
  summary: ConversationCostItem;
  runs: CostRunRecord[];
};

export type ReportCostItem = {
  report_id: string;
  conversation_id: string;
  user_id: string;
  email: string;
  report_kind: string;
  subject: string;
  status: string;
  deleted: boolean;
  attempts: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens?: number;
  model_usd: number;
  data_usd: number;
  dataforseo_usd: number;
  aisa_usd: number;
  apify_usd: number;
  total_usd: number;
  credits_net: number;
  unpriced_runs: number;
  last_finished_at: string | null;
};

export type MonitorCostItem = {
  monitor_id: string;
  name: string;
  deleted: boolean;
  user_id: string;
  email: string;
  runs: number;
  completed_runs: number;
  failed_runs: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens?: number;
  model_usd: number;
  data_usd: number;
  dataforseo_usd: number;
  aisa_usd: number;
  apify_usd: number;
  total_usd: number;
  credits_net: number;
  unpriced_runs: number;
  last_finished_at: string | null;
};

export type RunCostDetail = {
  run: CostRunRecord;
  calls: CostCallRecord[];
};

export type ModelPricingRule = {
  match: string;
  input_usd_per_mtok: number;
  cached_input_usd_per_mtok: number;
  output_usd_per_mtok: number;
  source: string;
  origin: string;
  updated_by: string;
  updated_at: string | null;
};

export type ObservedModelItem = {
  model_name: string;
  runs: number;
  unpriced_runs: number;
  input_tokens: number;
  cached_input_tokens: number;
  output_tokens: number;
  total_tokens?: number;
  matched_rule: string;
  current_input_usd_per_mtok: number | null;
  current_cached_input_usd_per_mtok: number | null;
  current_output_usd_per_mtok: number | null;
  last_seen_at: string | null;
};

export type ModelPricingSnapshot = {
  default_price: ModelPricingRule | null;
  rules: ModelPricingRule[];
  observed_models: ObservedModelItem[];
};

export type UpsertModelPricingPayload = {
  match: string;
  input_usd_per_mtok: number;
  cached_input_usd_per_mtok: number;
  output_usd_per_mtok: number;
  source: string;
  recalculate: boolean;
};

export type UpsertModelPricingResult = {
  rule: ModelPricingRule;
  recalculated_runs?: number;
};

export type RecalculateCostsPayload = {
  only_unpriced?: boolean;
  model_name?: string;
};

export type RecalculateCostsResult = {
  recalculated_runs?: number;
};

export type CostsOverviewQuery = {
  days?: number;
  from?: string;
  to?: string;
  user_id?: string;
};

export type AccountCostsQuery = {
  days?: number;
  from?: string;
  to?: string;
  query?: string;
  include_guest?: boolean;
  sort?: string;
  page?: number;
  limit?: number;
};

export type ConversationCostsQuery = {
  days?: number;
  from?: string;
  to?: string;
  user_id?: string;
  guest_only?: boolean;
  query?: string;
  sort?: string;
  page?: number;
  limit?: number;
};

export type ReportCostsQuery = {
  days?: number;
  from?: string;
  to?: string;
  user_id?: string;
  query?: string;
  sort?: string;
  page?: number;
  limit?: number;
};

export type MonitorCostsQuery = {
  days?: number;
  from?: string;
  to?: string;
  user_id?: string;
  query?: string;
  sort?: string;
  page?: number;
  limit?: number;
};

export type CostRunsQuery = {
  days?: number;
  from?: string;
  to?: string;
  kind?: string;
  status?: string;
  user_id?: string;
  conversation_id?: string;
  report_id?: string;
  monitor_id?: string;
  provider?: string;
  model_name?: string;
  only_unpriced?: boolean;
  page?: number;
  limit?: number;
};

type QueryValue = string | number | boolean | undefined | null;

export function costsQueryString(values: Record<string, QueryValue>): string {
  const query = new URLSearchParams();
  for (const [key, value] of Object.entries(values)) {
    if (value === undefined || value === null) continue;
    if (typeof value === "boolean") {
      query.set(key, value ? "true" : "false");
      continue;
    }
    const text = String(value).trim();
    if (text) query.set(key, text);
  }
  return query.toString();
}

function withQuery(path: string, values: Record<string, QueryValue>): string {
  const qs = costsQueryString(values);
  return qs ? `${path}?${qs}` : path;
}

export function getCostsOverview(token: string, query: CostsOverviewQuery = {}, signal?: AbortSignal): Promise<CostsOverview> {
  return apiRequest<CostsOverview>(withQuery("/admin/costs/overview", query), { authToken: token, signal });
}

export function listAccountCosts(token: string, query: AccountCostsQuery = {}, signal?: AbortSignal): Promise<PageResult<AccountCostItem>> {
  return apiRequest<PageResult<AccountCostItem>>(withQuery("/admin/costs/accounts", query), { authToken: token, signal });
}

export function listConversationCosts(token: string, query: ConversationCostsQuery = {}, signal?: AbortSignal): Promise<PageResult<ConversationCostItem>> {
  return apiRequest<PageResult<ConversationCostItem>>(withQuery("/admin/costs/conversations", query), { authToken: token, signal });
}

export function getConversationCostDetail(token: string, conversationID: string, signal?: AbortSignal): Promise<ConversationCostDetail> {
  return apiRequest<ConversationCostDetail>(`/admin/costs/conversations/${encodeURIComponent(conversationID)}`, { authToken: token, signal });
}

export function listReportCosts(token: string, query: ReportCostsQuery = {}, signal?: AbortSignal): Promise<PageResult<ReportCostItem>> {
  return apiRequest<PageResult<ReportCostItem>>(withQuery("/admin/costs/reports", query), { authToken: token, signal });
}

export function listMonitorCosts(token: string, query: MonitorCostsQuery = {}, signal?: AbortSignal): Promise<PageResult<MonitorCostItem>> {
  return apiRequest<PageResult<MonitorCostItem>>(withQuery("/admin/costs/monitors", query), { authToken: token, signal });
}

export function listCostRuns(token: string, query: CostRunsQuery = {}, signal?: AbortSignal): Promise<PageResult<CostRunRecord>> {
  return apiRequest<PageResult<CostRunRecord>>(withQuery("/admin/costs/runs", query), { authToken: token, signal });
}

export function getRunCostDetail(token: string, runCostID: number | string, signal?: AbortSignal): Promise<RunCostDetail> {
  return apiRequest<RunCostDetail>(`/admin/costs/runs/${encodeURIComponent(String(runCostID))}`, { authToken: token, signal });
}

export function getModelPricing(token: string, signal?: AbortSignal): Promise<ModelPricingSnapshot> {
  return apiRequest<ModelPricingSnapshot>("/admin/costs/pricing", { authToken: token, signal });
}

export function upsertModelPricing(token: string, payload: UpsertModelPricingPayload): Promise<UpsertModelPricingResult> {
  return apiRequest<UpsertModelPricingResult>("/admin/costs/pricing", {
    authToken: token,
    method: "PUT",
    json: payload
  });
}

export function deleteModelPricing(token: string, match: string): Promise<unknown> {
  return apiRequest<unknown>(withQuery("/admin/costs/pricing", { match }), {
    authToken: token,
    method: "DELETE"
  });
}

export function recalculateCosts(token: string, payload: RecalculateCostsPayload = {}): Promise<RecalculateCostsResult> {
  return apiRequest<RecalculateCostsResult>("/admin/costs/recalculate", {
    authToken: token,
    method: "POST",
    json: payload
  });
}

export function formatCostUSD(value?: number | null): string {
  if (typeof value !== "number" || !Number.isFinite(value) || value === 0) {
    return "$0.00";
  }
  const abs = Math.abs(value);
  const digits = abs >= 1 ? 2 : abs >= 0.01 ? 4 : 6;
  const formatted = new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: Math.min(2, digits),
    maximumFractionDigits: digits
  }).format(value);
  return formatted === "-$0.00" ? "$0.00" : formatted;
}

export function formatRatePerMTok(value?: number | null): string {
  if (typeof value !== "number" || !Number.isFinite(value)) {
    return "—";
  }
  if (value === 0) {
    return "$0";
  }
  return new Intl.NumberFormat("en-US", {
    style: "currency",
    currency: "USD",
    minimumFractionDigits: 2,
    maximumFractionDigits: 4
  }).format(value);
}

export function formatTokens(value?: number | null): string {
  const count = typeof value === "number" && Number.isFinite(value) ? Math.round(value) : 0;
  return new Intl.NumberFormat("en-US").format(count);
}

export function formatTokensCompact(value?: number | null): string {
  const count = typeof value === "number" && Number.isFinite(value) ? Math.round(value) : 0;
  const abs = Math.abs(count);
  if (abs >= 1_000_000) {
    return `${(count / 1_000_000).toFixed(abs >= 10_000_000 ? 1 : 2)}M`;
  }
  if (abs >= 1_000) {
    return `${(count / 1_000).toFixed(abs >= 10_000 ? 1 : 2)}K`;
  }
  return String(count);
}

export type TokenUsage = {
  input_tokens?: number | null;
  cached_input_tokens?: number | null;
  output_tokens?: number | null;
  total_tokens?: number | null;
};

function finiteTokenCount(value?: number | null): number {
  return typeof value === "number" && Number.isFinite(value) ? value : 0;
}

/**
 * Resolve total tokens for a run or aggregate row.
 * Backend `input_tokens` already includes `cached_input_tokens`, so total is
 * `input_tokens + output_tokens` unless the backend provides an explicit `total_tokens`.
 */
export function resolveTotalTokens(usage: TokenUsage): number {
  const input = finiteTokenCount(usage.input_tokens);
  const output = finiteTokenCount(usage.output_tokens);
  if (
    typeof usage.total_tokens === "number" &&
    Number.isFinite(usage.total_tokens) &&
    (usage.total_tokens > 0 || (input === 0 && output === 0))
  ) {
    return usage.total_tokens;
  }
  return input + output;
}

export function formatTokensTooltip(usage: TokenUsage): { en: string; zh: string } {
  const total = formatTokens(resolveTotalTokens(usage));
  const input = formatTokens(usage.input_tokens);
  const cached = formatTokens(usage.cached_input_tokens);
  const output = formatTokens(usage.output_tokens);
  return {
    en: `Total: ${total} · Input: ${input} (incl. ${cached} cached) · Output: ${output}`,
    zh: `总计 ${total} · 输入 ${input}（含缓存 ${cached}）· 输出 ${output}`
  };
}

export type RunsSummaryCopy = {
  label: { en: string; zh: string };
  tooltip?: { en: string; zh: string };
};

export function formatRunsSummary(runs: number, unknownCalls: number): RunsSummaryCopy {
  const safeRuns = finiteTokenCount(runs);
  const runLabel = { en: `${safeRuns} ${safeRuns === 1 ? "run" : "runs"}`, zh: `共 ${safeRuns} 次运行` };
  const unknown = formatUnknownCalls(unknownCalls);
  if (!unknown) {
    return { label: runLabel };
  }
  return {
    label: { en: `${runLabel.en} · ${unknown.label.en}`, zh: `${runLabel.zh} · ${unknown.label.zh}` },
    tooltip: unknown.tooltip
  };
}

/** "N more not read yet" next to an amount; null when every cost was read. */
export function formatUnknownCalls(unknownCalls?: number | null): Required<RunsSummaryCopy> | null {
  const count = Math.trunc(finiteTokenCount(unknownCalls));
  if (count <= 0) return null;
  return {
    label: {
      en: `${count} more not read yet`,
      zh: `另有 ${count} 笔未读到`
    },
    tooltip: {
      en: `The provider's charge for ${count} data-source ${count === 1 ? "call" : "calls"} has not been read yet, so ${count === 1 ? "it is" : "they are"} left out of the amounts. The backend keeps looking them up and adds them once read.`,
      zh: `有 ${count} 笔数据源调用还没读到服务商的实际扣费，金额里没算它们；后端会定时补查，读到后计入。`
    }
  };
}

export function formatCostCNY(value?: number | null): string {
  if (typeof value !== "number" || !Number.isFinite(value) || value <= 0) return "";
  const digits = value >= 1 ? 2 : 4;
  return `¥${value.toFixed(digits)}`;
}

export type CallCostView = {
  /** What the cost cell shows; null for a cost not read yet (never shown as $0). */
  amount: string | null;
  /** The cost in CNY when the call was billed in CNY. */
  cny: string;
  basis: { label: LocalizedCostMessage; tone: "success" | "info" | "warning" | "neutral" };
  /** Hover text: how the figure was obtained (lookup time and source, or the official-price formula). */
  tooltip: LocalizedCostMessage | null;
};

/**
 * How one data-source call's cost is shown in the run detail: the badge says only the state,
 * the explanation goes in the tooltip.
 */
export function describeCallCost(
  call: Pick<CostCallRecord, "cost_usd" | "cost_cny" | "cost_basis" | "resolved_at" | "resolved_via">,
  formatTime: (iso: string) => string = (iso) => iso
): CallCostView {
  const basis = String(call.cost_basis || "").trim().toLowerCase();
  const via = (call.resolved_via || "").trim();
  const at = call.resolved_at ? formatTime(call.resolved_at) : "";
  const cny = formatCostCNY(call.cost_cny);
  if (basis === "unknown" || basis === "estimated") {
    return {
      amount: null,
      cny: "",
      basis: { label: { en: "Not read", zh: "未读到" }, tone: "warning" },
      tooltip: {
        en: "The provider's charge has not been read yet; it is not counted in any amount. The backend keeps looking it up.",
        zh: "还没读到服务商的实际扣费，不计入任何金额；后端会定时补查。"
      }
    };
  }
  if (basis === "official") {
    return {
      amount: formatCostUSD(call.cost_usd),
      cny,
      basis: { label: { en: "Official price × count", zh: "官方价×次数" }, tone: "info" },
      tooltip: via ? { en: via, zh: via } : null
    };
  }
  if (basis === "free") {
    return {
      amount: formatCostUSD(0),
      cny: "",
      basis: { label: { en: "Free", zh: "免费" }, tone: "neutral" },
      tooltip: null
    };
  }
  const lookup: string[] = [];
  const lookupZh: string[] = [];
  if (at) {
    lookup.push(`Looked up ${at}`);
    lookupZh.push(`补查于 ${at}`);
  }
  if (via) {
    lookup.push(`from ${via}`);
    lookupZh.push(`来源：${via}`);
  }
  return {
    amount: formatCostUSD(call.cost_usd),
    cny,
    basis: { label: { en: "Actual", zh: "实际扣费" }, tone: "success" },
    tooltip: lookup.length ? { en: lookup.join(" · "), zh: lookupZh.join(" · ") } : null
  };
}

export type PricingFormDraft = {
  match: string;
  inputRate: string;
  cachedInputRate: string;
  outputRate: string;
  source: string;
  recalculate: boolean;
};

export type ParsedPricingForm =
  | { ok: true; payload: UpsertModelPricingPayload }
  | { ok: false; error: "match_required" | "invalid_rate" };

function parseNonNegativeRate(raw: string): number | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  const num = Number(trimmed);
  if (!Number.isFinite(num) || num < 0) return null;
  return num;
}

export function parsePricingFormDraft(draft: PricingFormDraft): ParsedPricingForm {
  const match = draft.match.trim();
  if (!match) {
    return { ok: false, error: "match_required" };
  }
  const inputRate = parseNonNegativeRate(draft.inputRate);
  const cachedInputRate = parseNonNegativeRate(draft.cachedInputRate);
  const outputRate = parseNonNegativeRate(draft.outputRate);
  if (inputRate === null || cachedInputRate === null || outputRate === null) {
    return { ok: false, error: "invalid_rate" };
  }
  return {
    ok: true,
    payload: {
      match,
      input_usd_per_mtok: inputRate,
      cached_input_usd_per_mtok: cachedInputRate,
      output_usd_per_mtok: outputRate,
      source: draft.source.trim() || "manual",
      recalculate: draft.recalculate
    }
  };
}

export type LocalizedCostMessage = {
  en: string;
  zh: string;
};

export function shouldShowUnpricedBanner(
  tab: CostsTab,
  totals?: Pick<CostsTotals, "unpriced_runs"> | null
): boolean {
  return tab !== "pricing" && Boolean(totals && totals.unpriced_runs > 0);
}

export function normalizeRecalculatedRuns(value?: number | null): number {
  const count = value ?? 0;
  return typeof count === "number" && Number.isFinite(count) && count > 0 ? Math.trunc(count) : 0;
}

export function formatRecalculateMessage(
  recalculatedRuns?: number | null,
  options?: { modelName?: string }
): LocalizedCostMessage {
  const count = normalizeRecalculatedRuns(recalculatedRuns);
  const modelName = options?.modelName?.trim();
  if (count === 0) {
    if (modelName) {
      return {
        en: `0 runs updated for "${modelName}". Add a pricing rule for this model first.`,
        zh: `模型「${modelName}」共更新 0 条记录：请先为该模型配置单价规则后再重算。`
      };
    }
    return {
      en: "0 runs updated. Add a pricing rule for unpriced models first.",
      zh: "共更新 0 条记录：请先为未定价模型配置单价规则后再重算。"
    };
  }
  const runUnit = count === 1 ? "run" : "runs";
  if (modelName) {
    return {
      en: `Recalculated ${count} ${runUnit} for "${modelName}".`,
      zh: `已完成「${modelName}」重算，共更新 ${count} 条运行记录。`
    };
  }
  return {
    en: `Recalculated ${count} ${runUnit}.`,
    zh: `已完成重算，共更新 ${count} 条运行记录。`
  };
}

export function formatSavePricingMessage(
  match: string,
  recalculatedRuns?: number | null
): LocalizedCostMessage {
  const count = normalizeRecalculatedRuns(recalculatedRuns);
  const runUnit = count === 1 ? "run" : "runs";
  return {
    en: `Saved pricing for "${match}" (recalculated ${count} ${runUnit}).`,
    zh: `已保存「${match}」单价（重算历史记录 ${count} 条）。`
  };
}
