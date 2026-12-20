"use client";

import { useCallback, useMemo, useState, type FormEvent } from "react";
import { appEnv } from "@/lib/env";
import { useI18n } from "@/lib/i18n";
import { formatDate } from "@/lib/format";
import {
  formatCostUSD,
  formatRunsSummary,
  formatTokensCompact,
  formatTokensTooltip,
  formatUnknownCalls,
  getCostsOverview,
  getModelPricing,
  listAccountCosts,
  listConversationCosts,
  listMonitorCosts,
  listReportCosts,
  resolveTotalTokens,
  shouldShowUnpricedBanner,
  type AccountCostItem,
  type ConversationCostItem,
  type CostsOverview,
  type CostsTab,
  type CostsWindowDays,
  type ModelPricingSnapshot,
  type MonitorCostItem,
  type ReportCostItem
} from "@/lib/costs-api";
import type { PageResult } from "@/lib/operations-api";
import { AdminPageHeader } from "./admin-page-header";
import { ConsoleError, ConsoleGate, consoleStyles, useConsoleResource, useConsoleSession } from "./console-kit";
import { CostsDetailDialog, type CostDetailTarget } from "./costs-detail-dialog";
import { CostsPricingPanel } from "./costs-pricing-panel";
import { DataTable, type DataColumn } from "./data-table";
import { Select } from "./select";
import { StatusBadge } from "./status-badge";
import adminStyles from "./admin-shell.module.css";
import styles from "./costs-console.module.css";

type AccountFilter = {
  id: string;
  label: string;
};

type TabListData =
  | { tab: "accounts"; data: PageResult<AccountCostItem> }
  | { tab: "conversations"; data: PageResult<ConversationCostItem> }
  | { tab: "reports"; data: PageResult<ReportCostItem> }
  | { tab: "monitors"; data: PageResult<MonitorCostItem> }
  | { tab: "pricing"; data: ModelPricingSnapshot };

const PAGE_LIMIT = 20;

const tabCopy: Record<CostsTab, { en: string; zh: string }> = {
  accounts: { en: "By account", zh: "按账户" },
  conversations: { en: "By conversation", zh: "按对话" },
  reports: { en: "By report", zh: "按报告" },
  monitors: { en: "By monitor", zh: "按监控" },
  pricing: { en: "Model pricing", zh: "模型价格" }
};

function defaultSortForTab(tab: CostsTab): string {
  return tab === "accounts" ? "total_usd" : "last_at";
}

function TokenCell({
  input,
  cached,
  output,
  totalTokens
}: {
  input: number;
  cached: number;
  output: number;
  totalTokens?: number;
}) {
  const { t } = useI18n();
  const usage = {
    input_tokens: input,
    cached_input_tokens: cached,
    output_tokens: output,
    total_tokens: totalTokens
  };
  const total = resolveTotalTokens(usage);
  return <span className={styles.numCell} title={t(formatTokensTooltip(usage))}>
    {formatTokensCompact(total)}
    <span className={styles.numSub}>
      {formatTokensCompact(input)} / {formatTokensCompact(cached)} / {formatTokensCompact(output)}
    </span>
  </span>;
}

export function CostsConsole() {
  const { t, locale } = useI18n();
  const dateLocale = locale === "zh" ? "zh-CN" : "en-US";
  const { session, ready } = useConsoleSession();
  const token = session?.user.role === "admin" ? session.token : "";

  const [tab, setTab] = useState<CostsTab>("accounts");
  const [days, setDays] = useState<CostsWindowDays>(30);
  const [searchInput, setSearchInput] = useState("");
  const [query, setQuery] = useState("");
  const [accountFilter, setAccountFilter] = useState<AccountFilter | null>(null);
  const [includeGuest, setIncludeGuest] = useState(true);
  const [guestOnly, setGuestOnly] = useState(false);
  const [sort, setSort] = useState<string>("total_usd");
  const [page, setPage] = useState(1);
  const [detailTarget, setDetailTarget] = useState<CostDetailTarget | null>(null);

  const overviewLoader = useCallback(
    (currentToken: string): Promise<CostsOverview> =>
      getCostsOverview(currentToken, { days, user_id: accountFilter?.id || undefined }),
    [days, accountFilter]
  );
  const overviewResource = useConsoleResource(appEnv.adminCostsEnabled ? token : "", overviewLoader);

  const tabLoader = useCallback(
    async (currentToken: string): Promise<TabListData> => {
      if (tab === "pricing") {
        return { tab: "pricing", data: await getModelPricing(currentToken) };
      }
      if (tab === "accounts") {
        return {
          tab: "accounts",
          data: await listAccountCosts(currentToken, {
            days,
            query: query || accountFilter?.id || undefined,
            include_guest: includeGuest,
            sort,
            page,
            limit: PAGE_LIMIT
          })
        };
      }
      if (tab === "conversations") {
        return {
          tab: "conversations",
          data: await listConversationCosts(currentToken, {
            days,
            user_id: accountFilter?.id || undefined,
            guest_only: guestOnly ? true : undefined,
            query: query || undefined,
            sort,
            page,
            limit: PAGE_LIMIT
          })
        };
      }
      if (tab === "reports") {
        return {
          tab: "reports",
          data: await listReportCosts(currentToken, {
            days,
            user_id: accountFilter?.id || undefined,
            query: query || undefined,
            sort,
            page,
            limit: PAGE_LIMIT
          })
        };
      }
      return {
        tab: "monitors",
        data: await listMonitorCosts(currentToken, {
          days,
          user_id: accountFilter?.id || undefined,
          query: query || undefined,
          sort,
          page,
          limit: PAGE_LIMIT
        })
      };
    },
    [tab, days, query, accountFilter, includeGuest, guestOnly, sort, page]
  );
  const tabResource = useConsoleResource(appEnv.adminCostsEnabled ? token : "", tabLoader);

  const refreshAll = useCallback(() => {
    void overviewResource.refresh();
    void tabResource.refresh();
  }, [overviewResource, tabResource]);

  function selectTab(nextTab: CostsTab) {
    setTab(nextTab);
    setPage(1);
    setSort(defaultSortForTab(nextTab));
  }

  const drillDownAccount = useCallback((item: AccountCostItem, nextTab: "conversations" | "reports" | "monitors") => {
    setAccountFilter({
      id: item.user_id,
      label: item.email || item.username || (item.is_guest ? t({ en: "Guest", zh: "游客" }) : item.user_id)
    });
    setTab(nextTab);
    setPage(1);
    setSort("last_at");
  }, [t]);

  function handleSearchSubmit(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    setPage(1);
    setQuery(searchInput.trim());
  }

  function handleResetFilters() {
    setSearchInput("");
    setQuery("");
    setAccountFilter(null);
    setGuestOnly(false);
    setIncludeGuest(true);
    setPage(1);
  }

  const accountColumns = useMemo<DataColumn<AccountCostItem>[]>(() => [
    {
      key: "account",
      heading: t({ en: "Account", zh: "账户" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span title={row.email || row.username || row.user_id}>
          {row.email || row.username || (row.is_guest ? t({ en: "Guest session", zh: "游客会话" }) : row.user_id)}
        </span>
        <small title={row.user_id}>{row.user_id}</small>
        <span className={styles.cellBadges}>
          {row.is_guest ? <StatusBadge tone="neutral">{t({ en: "Guest", zh: "游客" })}</StatusBadge> : null}
          {row.plan ? <StatusBadge tone="neutral">{row.plan}</StatusBadge> : null}
        </span>
      </span>
    },
    {
      key: "runs",
      heading: t({ en: "Runs", zh: "各类型次数" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        {row.runs}
        <span className={styles.numSub}>
          {t({ en: `C:${row.chat_runs} R:${row.report_runs} M:${row.monitor_runs}`, zh: `对话:${row.chat_runs} 报告:${row.report_runs} 监控:${row.monitor_runs}` })}
          {row.other_runs > 0 ? ` +${row.other_runs}` : ""}
        </span>
      </span>
    },
    {
      key: "tokens",
      heading: t({ en: "Tokens (in/cached/out)", zh: "Token（输入/缓存/输出）" }),
      align: "end",
      cell: (row) => <TokenCell input={row.input_tokens} cached={row.cached_input_tokens} output={row.output_tokens} totalTokens={row.total_tokens} />
    },
    {
      key: "model_usd",
      heading: t({ en: "Model", zh: "模型费" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        {formatCostUSD(row.model_usd)}
        {row.unpriced_runs > 0 ? <span className={styles.cellBadges}><StatusBadge tone="warning">{t({ en: `${row.unpriced_runs} unpriced`, zh: `${row.unpriced_runs} 未定价` })}</StatusBadge></span> : null}
      </span>
    },
    {
      key: "dataforseo_usd",
      heading: "DataForSEO",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.dataforseo_usd)}</span>
    },
    {
      key: "aisa_usd",
      heading: "AIsa",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.aisa_usd)}</span>
    },
    {
      key: "apify_usd",
      heading: "Apify",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.apify_usd)}</span>
    },
    {
      key: "total_usd",
      heading: t({ en: "Total", zh: "总成本" }),
      align: "end",
      cell: (row) => <strong className={styles.numCell}>{formatCostUSD(row.total_usd)}</strong>
    },
    {
      key: "actions",
      heading: t({ en: "Drill down", zh: "下钻查看" }),
      cell: (row) => <div className={adminStyles.rowActions}>
        <button type="button" className={`button ${adminStyles.tableAction}`} onClick={() => drillDownAccount(row, "conversations")}>{t({ en: "Chats", zh: "对话" })}</button>
        <button type="button" className={`button ${adminStyles.tableAction}`} onClick={() => drillDownAccount(row, "reports")}>{t({ en: "Reports", zh: "报告" })}</button>
        <button type="button" className={`button ${adminStyles.tableAction}`} onClick={() => drillDownAccount(row, "monitors")}>{t({ en: "Monitors", zh: "监控" })}</button>
      </div>
    }
  ], [t, drillDownAccount]);

  const conversationColumns = useMemo<DataColumn<ConversationCostItem>[]>(() => [
    {
      key: "conversation",
      heading: t({ en: "Conversation", zh: "对话" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span title={row.title || row.conversation_id}>{row.title || t({ en: "(Untitled conversation)", zh: "（未命名对话）" })}</span>
        <small title={row.conversation_id}>{row.conversation_id}</small>
        <span className={styles.cellBadges}>
          {row.requested_via ? <StatusBadge tone="neutral">{row.requested_via}</StatusBadge> : null}
          {row.deleted ? <StatusBadge tone="danger">{t({ en: "Deleted", zh: "已删除" })}</StatusBadge> : null}
        </span>
      </span>
    },
    {
      key: "account",
      heading: t({ en: "Account", zh: "账户" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span title={row.email || row.user_id}>{row.email || (row.is_guest ? t({ en: "Guest", zh: "游客" }) : row.user_id || "—")}</span>
        {row.user_id ? <small title={row.user_id}>{row.user_id}</small> : null}
      </span>
    },
    {
      key: "runs",
      heading: t({ en: "Runs", zh: "Run 数" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        {row.runs}
        {row.unpriced_runs > 0 ? <span className={styles.numSub}>{t({ en: `${row.unpriced_runs} unpriced`, zh: `${row.unpriced_runs} 未定价` })}</span> : null}
      </span>
    },
    {
      key: "tokens",
      heading: t({ en: "Tokens (in/cached/out)", zh: "Token（输入/缓存/输出）" }),
      align: "end",
      cell: (row) => <TokenCell input={row.input_tokens} cached={row.cached_input_tokens} output={row.output_tokens} totalTokens={row.total_tokens} />
    },
    {
      key: "model_usd",
      heading: t({ en: "Model", zh: "模型费" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.model_usd)}</span>
    },
    {
      key: "dataforseo_usd",
      heading: "DataForSEO",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.dataforseo_usd)}</span>
    },
    {
      key: "aisa_usd",
      heading: "AIsa",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.aisa_usd)}</span>
    },
    {
      key: "apify_usd",
      heading: "Apify",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.apify_usd)}</span>
    },
    {
      key: "total_usd",
      heading: t({ en: "Total", zh: "总成本" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        <strong>{formatCostUSD(row.total_usd)}</strong>
        {row.last_finished_at ? <span className={styles.numSub}>{formatDate(row.last_finished_at, dateLocale)}</span> : null}
      </span>
    },
    {
      key: "actions",
      heading: t({ en: "Details", zh: "明细" }),
      cell: (row) => <button type="button" className={`button ${adminStyles.tableAction}`} onClick={() => setDetailTarget({ kind: "conversation", id: row.conversation_id, title: row.title })}>
        {t({ en: "Inspect", zh: "查看明细" })}
      </button>
    }
  ], [t, dateLocale]);

  const reportColumns = useMemo<DataColumn<ReportCostItem>[]>(() => [
    {
      key: "report",
      heading: t({ en: "Report", zh: "报告" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span title={row.subject || row.report_id}>{row.subject || t({ en: "(Untitled report)", zh: "（未命名报告）" })}</span>
        <small title={row.report_id}>{row.report_id}</small>
        <span className={styles.cellBadges}>
          {row.report_kind ? <StatusBadge tone="neutral">{row.report_kind}</StatusBadge> : null}
          {row.status ? <StatusBadge tone={row.status === "failed" ? "danger" : row.status === "completed" ? "success" : "neutral"}>{row.status}</StatusBadge> : null}
          {row.deleted ? <StatusBadge tone="danger">{t({ en: "Deleted", zh: "已删除" })}</StatusBadge> : null}
        </span>
      </span>
    },
    {
      key: "conversation_id",
      heading: t({ en: "Conversation", zh: "关联对话" }),
      cell: (row) => row.conversation_id
        ? <button type="button" className={styles.inlineLinkButton} title={row.conversation_id} onClick={() => setDetailTarget({ kind: "conversation", id: row.conversation_id, title: row.subject || row.conversation_id })}>
          {row.conversation_id.length > 16 ? `${row.conversation_id.slice(0, 14)}…` : row.conversation_id}
        </button>
        : "—"
    },
    {
      key: "account",
      heading: t({ en: "Account", zh: "账户" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span title={row.email || row.user_id}>{row.email || row.user_id || "—"}</span>
        {row.user_id ? <small title={row.user_id}>{row.user_id}</small> : null}
      </span>
    },
    {
      key: "attempts",
      heading: t({ en: "Attempts", zh: "重试次数" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>{row.attempts}</span>
    },
    {
      key: "tokens",
      heading: t({ en: "Tokens (in/cached/out)", zh: "Token（输入/缓存/输出）" }),
      align: "end",
      cell: (row) => <TokenCell input={row.input_tokens} cached={row.cached_input_tokens} output={row.output_tokens} totalTokens={row.total_tokens} />
    },
    {
      key: "model_usd",
      heading: t({ en: "Model", zh: "模型费" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.model_usd)}</span>
    },
    {
      key: "dataforseo_usd",
      heading: "DataForSEO",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.dataforseo_usd)}</span>
    },
    {
      key: "aisa_usd",
      heading: "AIsa",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.aisa_usd)}</span>
    },
    {
      key: "apify_usd",
      heading: "Apify",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.apify_usd)}</span>
    },
    {
      key: "total_usd",
      heading: t({ en: "Total", zh: "总成本" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        <strong>{formatCostUSD(row.total_usd)}</strong>
        {row.last_finished_at ? <span className={styles.numSub}>{formatDate(row.last_finished_at, dateLocale)}</span> : null}
      </span>
    },
    {
      key: "actions",
      heading: t({ en: "Details", zh: "明细" }),
      cell: (row) => <button type="button" className={`button ${adminStyles.tableAction}`} onClick={() => setDetailTarget({ kind: "report", item: row })}>
        {t({ en: "Inspect", zh: "查看明细" })}
      </button>
    }
  ], [t, dateLocale]);

  const monitorColumns = useMemo<DataColumn<MonitorCostItem>[]>(() => [
    {
      key: "monitor",
      heading: t({ en: "Monitor", zh: "监控" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span title={row.name || row.monitor_id}>{row.name || t({ en: "(Untitled monitor)", zh: "（未命名监控）" })}</span>
        <small title={row.monitor_id}>{row.monitor_id}</small>
        {row.deleted ? <span className={styles.cellBadges}><StatusBadge tone="danger">{t({ en: "Deleted", zh: "已删除" })}</StatusBadge></span> : null}
      </span>
    },
    {
      key: "account",
      heading: t({ en: "Account", zh: "账户" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span title={row.email || row.user_id}>{row.email || row.user_id || "—"}</span>
        {row.user_id ? <small title={row.user_id}>{row.user_id}</small> : null}
      </span>
    },
    {
      key: "runs",
      heading: t({ en: "Runs (ok / fail)", zh: "运行（成功 / 失败）" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        {row.runs}
        <span className={styles.numSub}>{row.completed_runs} / {row.failed_runs}</span>
      </span>
    },
    {
      key: "tokens",
      heading: t({ en: "Tokens (in/cached/out)", zh: "Token（输入/缓存/输出）" }),
      align: "end",
      cell: (row) => <TokenCell input={row.input_tokens} cached={row.cached_input_tokens} output={row.output_tokens} totalTokens={row.total_tokens} />
    },
    {
      key: "model_usd",
      heading: t({ en: "Model", zh: "模型费" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.model_usd)}</span>
    },
    {
      key: "dataforseo_usd",
      heading: "DataForSEO",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.dataforseo_usd)}</span>
    },
    {
      key: "aisa_usd",
      heading: "AIsa",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.aisa_usd)}</span>
    },
    {
      key: "apify_usd",
      heading: "Apify",
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatCostUSD(row.apify_usd)}</span>
    },
    {
      key: "total_usd",
      heading: t({ en: "Total", zh: "总成本" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        <strong>{formatCostUSD(row.total_usd)}</strong>
        {row.last_finished_at ? <span className={styles.numSub}>{formatDate(row.last_finished_at, dateLocale)}</span> : null}
      </span>
    },
    {
      key: "actions",
      heading: t({ en: "Details", zh: "明细" }),
      cell: (row) => <button type="button" className={`button ${adminStyles.tableAction}`} onClick={() => setDetailTarget({ kind: "monitor", item: row })}>
        {t({ en: "Inspect", zh: "查看明细" })}
      </button>
    }
  ], [t, dateLocale]);

  if (!appEnv.adminCostsEnabled) {
    return <>
      <AdminPageHeader section="costs" />
      <p className={adminStyles.dialogNote} role="status">
        {t({
          en: "Cost reporting is disabled for this deployment. Enable NEXT_PUBLIC_ADMIN_COSTS_ENABLED=true and rebuild to use this page.",
          zh: "当前部署未启用成本明细模块。请设置 NEXT_PUBLIC_ADMIN_COSTS_ENABLED=true 并重新构建后使用。"
        })}
      </p>
    </>;
  }

  const totals = overviewResource.data?.totals;
  const runsSummary = totals ? formatRunsSummary(totals.runs, totals.unknown_calls) : null;
  const providerSub = (provider: string) => {
    const unknown = formatUnknownCalls(overviewResource.data?.by_provider.find((p) => p.provider.toLowerCase() === provider)?.unknown_calls);
    return unknown
      ? <span className={`${styles.metricSub} ${styles.metricWarn} ${styles.hint}`} title={t(unknown.tooltip)}>{t(unknown.label)}</span>
      : <span className={styles.metricSub}>{t({ en: "Data source", zh: "数据源费用" })}</span>;
  };
  const activePageResult = tabResource.data && tabResource.data.tab === tab && tabResource.data.tab !== "pricing"
    ? tabResource.data.data
    : null;
  const pagination = activePageResult
    ? {
      page: activePageResult.page,
      limit: activePageResult.limit,
      total: activePageResult.total,
      onPage: setPage,
      previousLabel: t({ en: "Previous", zh: "上一页" }),
      nextLabel: t({ en: "Next", zh: "下一页" }),
      label: (current: number, pages: number) => t({ en: `Page ${current} of ${pages}`, zh: `第 ${current} / ${pages} 页` })
    }
    : undefined;

  const hasActiveFilters = Boolean(query || accountFilter || guestOnly || !includeGuest);

  return <>
    <AdminPageHeader
      section="costs"
      onRefresh={refreshAll}
      busy={overviewResource.loading || tabResource.loading}
      disabled={!token}
      actions={
        <Select
          aria-label={t({ en: "Time window", zh: "时间范围" })}
          value={String(days)}
          onChange={(e) => { setDays(Number(e.target.value) as CostsWindowDays); setPage(1); }}
        >
          <option value="7">{t({ en: "Last 7 days", zh: "最近 7 天" })}</option>
          <option value="30">{t({ en: "Last 30 days", zh: "最近 30 天" })}</option>
          <option value="90">{t({ en: "Last 90 days", zh: "最近 90 天" })}</option>
        </Select>
      }
    />
    <ConsoleGate session={session} ready={ready} admin>
      <div className={consoleStyles.stack}>
        <ConsoleError error={overviewResource.error} retry={() => void overviewResource.refresh()} />

        {accountFilter ? (
          <div className={styles.filterRow}>
            <span className={styles.accountChip}>
              <span>{t({ en: "Filtered account", zh: "当前筛选账户" })}: <strong>{accountFilter.label}</strong></span>
              <small className={adminStyles.mono}>{accountFilter.id}</small>
              <button type="button" aria-label={t({ en: "Clear account filter", zh: "清除账户筛选" })} onClick={() => { setAccountFilter(null); setPage(1); }}>×</button>
            </span>
          </div>
        ) : null}

        {shouldShowUnpricedBanner(tab, totals) && totals ? (
          <div className={styles.banner} role="status">
            <div>
              <strong>{t({ en: `${totals.unpriced_runs} runs do not have model pricing configured`, zh: `当前有 ${totals.unpriced_runs} 条运行记录尚未配置模型单价` })}</strong>
              <p>{t({ en: "Model costs for those runs are currently counted as $0. Set rates in Model pricing to recalculate historical totals.", zh: "这些运行的模型费用暂按 $0 计入。前往「模型价格」填写单价并保存即可自动重算历史成本。" })}</p>
            </div>
            <button type="button" className="button primary" onClick={() => selectTab("pricing")}>
              {t({ en: "Configure model pricing", zh: "前往模型价格" })}
            </button>
          </div>
        ) : null}

        <div className={styles.summarySection}>
          <div className={adminStyles.metrics} aria-label={t({ en: "Cost summary", zh: "成本汇总" })}>
            <div className={adminStyles.metric}>
              <span>{t({ en: "Total cost (USD)", zh: "总成本 (USD)" })}</span>
              <strong>{totals ? <><small className={styles.readPrefix}>{t({ en: "Read", zh: "已读到" })}</small>{formatCostUSD(totals.total_usd)}</> : "—"}</strong>
              <span className={`${styles.metricSub}${runsSummary?.tooltip ? ` ${styles.hint}` : ""}`} title={runsSummary?.tooltip ? t(runsSummary.tooltip) : undefined}>
                {runsSummary ? t(runsSummary.label) : "\u00A0"}
              </span>
            </div>
            <div className={adminStyles.metric}>
              <span>{t({ en: "Model cost", zh: "模型费" })}</span>
              <strong>{totals ? formatCostUSD(totals.model_usd) : "—"}</strong>
              <span className={styles.metricSub} title={totals ? t(formatTokensTooltip(totals)) : undefined}>
                {totals
                  ? `${formatTokensCompact(resolveTotalTokens(totals))} tok (${formatTokensCompact(totals.input_tokens)}/${formatTokensCompact(totals.cached_input_tokens)}/${formatTokensCompact(totals.output_tokens)})`
                  : "\u00A0"}
              </span>
            </div>
            <div className={adminStyles.metric}>
              <span>DataForSEO</span>
              <strong>{totals ? formatCostUSD(totals.dataforseo_usd) : "—"}</strong>
              {providerSub("dataforseo")}
            </div>
            <div className={adminStyles.metric}>
              <span>AIsa</span>
              <strong>{totals ? formatCostUSD(totals.aisa_usd) : "—"}</strong>
              {providerSub("aisa")}
            </div>
            <div className={adminStyles.metric}>
              <span>Apify</span>
              <strong>{totals ? formatCostUSD(totals.apify_usd) : "—"}</strong>
              {providerSub("apify")}
            </div>
          </div>
          <p className={styles.scopeNote}>
            {t({
              en: `Only includes runs recorded in this environment's database within the last ${days} days (excludes usage on shared data-source accounts from other environments). Amounts are what the providers have charged as read so far. Total tokens = input (incl. cached) + output.`,
              zh: `仅统计当前环境数据库在所选时间窗口（最近 ${days} 天）内已记录的运行成本，不含其他环境共享数据源账号的消费；金额是已读到的服务商实际扣费。总 Token = 输入（含缓存）+ 输出。`
            })}
          </p>
        </div>

        <nav className={adminStyles.tabs} role="tablist" aria-label={t({ en: "Cost views", zh: "成本视图" })}>
          {(["accounts", "conversations", "reports", "monitors", "pricing"] as const).map((item) => (
            <button
              key={item}
              type="button"
              role="tab"
              aria-selected={tab === item}
              onClick={() => selectTab(item)}
            >
              {t(tabCopy[item])}
            </button>
          ))}
        </nav>

        {tab !== "pricing" ? (
          <section className={adminStyles.records} aria-label={t(tabCopy[tab])}>
            <div className={adminStyles.listControls}>
              <form className={adminStyles.toolbar} onSubmit={handleSearchSubmit}>
                <div className={adminStyles.search}>
                  <div className="field">
                    <label className="sr-only" htmlFor="costs-search">{t({ en: "Search account or keyword", zh: "搜索账户或关键词" })}</label>
                    <input
                      id="costs-search"
                      type="search"
                      placeholder={t({ en: "Search email, account ID or title…", zh: "搜索邮箱、账户 ID 或标题…" })}
                      value={searchInput}
                      onChange={(e) => setSearchInput(e.target.value)}
                    />
                  </div>
                  <button type="submit" className="button" disabled={tabResource.loading}>{t({ en: "Search", zh: "查询" })}</button>
                </div>

                <div className="field">
                  <label className="sr-only" htmlFor="costs-sort">{t({ en: "Sort by", zh: "排序" })}</label>
                  <Select
                    id="costs-sort"
                    value={sort}
                    onChange={(e) => { setSort(e.target.value); setPage(1); }}
                  >
                    <option value="total_usd">{t({ en: "Highest cost", zh: "按总成本降序" })}</option>
                    <option value="last_at">{t({ en: "Most recent", zh: "按最近时间" })}</option>
                    {tab === "accounts" ? <option value="runs">{t({ en: "Most runs", zh: "按运行次数" })}</option> : null}
                  </Select>
                </div>

                {tab === "accounts" ? (
                  <label className={styles.toggleLabel}>
                    <input type="checkbox" checked={includeGuest} onChange={(e) => { setIncludeGuest(e.target.checked); setPage(1); }} />
                    <span>{t({ en: "Include guests", zh: "包含游客" })}</span>
                  </label>
                ) : null}

                {tab === "conversations" ? (
                  <label className={styles.toggleLabel}>
                    <input type="checkbox" checked={guestOnly} onChange={(e) => { setGuestOnly(e.target.checked); setPage(1); }} />
                    <span>{t({ en: "Guests only", zh: "仅看游客" })}</span>
                  </label>
                ) : null}

                {hasActiveFilters ? (
                  <button type="button" className={`button ${adminStyles.resetFilter}`} onClick={handleResetFilters}>
                    {t({ en: "Reset", zh: "重置筛选" })}
                  </button>
                ) : null}

                {activePageResult ? (
                  <span className={adminStyles.recordCount}>
                    {t({ en: `${activePageResult.total} records`, zh: `共 ${activePageResult.total} 条` })}
                  </span>
                ) : null}
              </form>
            </div>

            <ConsoleError error={tabResource.error} retry={() => void tabResource.refresh()} />

            {tab === "accounts" ? (
              <DataTable
                caption={t(tabCopy.accounts)}
                columns={accountColumns}
                rows={tabResource.data?.tab === "accounts" ? tabResource.data.data.items : []}
                rowKey={(row) => `${row.is_guest ? "guest" : "user"}:${row.user_id}`}
                loading={tabResource.loading}
                loadingLabel={t({ en: "Loading account costs…", zh: "正在加载账户成本…" })}
                empty={t({ en: "No matching account costs in this period.", zh: "该时间范围内暂无账户成本记录。" })}
                pagination={pagination}
              />
            ) : null}

            {tab === "conversations" ? (
              <DataTable
                caption={t(tabCopy.conversations)}
                columns={conversationColumns}
                rows={tabResource.data?.tab === "conversations" ? tabResource.data.data.items : []}
                rowKey={(row) => row.conversation_id}
                loading={tabResource.loading}
                loadingLabel={t({ en: "Loading conversation costs…", zh: "正在加载对话成本…" })}
                empty={t({ en: "No matching conversation costs in this period.", zh: "该时间范围内暂无对话成本记录。" })}
                pagination={pagination}
              />
            ) : null}

            {tab === "reports" ? (
              <DataTable
                caption={t(tabCopy.reports)}
                columns={reportColumns}
                rows={tabResource.data?.tab === "reports" ? tabResource.data.data.items : []}
                rowKey={(row) => row.report_id}
                loading={tabResource.loading}
                loadingLabel={t({ en: "Loading report costs…", zh: "正在加载报告成本…" })}
                empty={t({ en: "No matching report costs in this period.", zh: "该时间范围内暂无报告成本记录。" })}
                pagination={pagination}
              />
            ) : null}

            {tab === "monitors" ? (
              <DataTable
                caption={t(tabCopy.monitors)}
                columns={monitorColumns}
                rows={tabResource.data?.tab === "monitors" ? tabResource.data.data.items : []}
                rowKey={(row) => row.monitor_id}
                loading={tabResource.loading}
                loadingLabel={t({ en: "Loading monitor costs…", zh: "正在加载监控成本…" })}
                empty={t({ en: "No matching monitor costs in this period.", zh: "该时间范围内暂无监控成本记录。" })}
                pagination={pagination}
              />
            ) : null}
          </section>
        ) : (
          <CostsPricingPanel
            token={token}
            data={tabResource.data?.tab === "pricing" ? tabResource.data.data : null}
            loading={tabResource.loading}
            error={tabResource.error}
            onChanged={refreshAll}
          />
        )}
      </div>

      <CostsDetailDialog target={detailTarget} token={token} onClose={() => setDetailTarget(null)} />
    </ConsoleGate>
  </>;
}
