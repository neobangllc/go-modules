"use client";

import { useCallback, useEffect, useState } from "react";
import { useI18n } from "@/lib/i18n";
import { formatDate } from "@/lib/format";
import {
  describeCallCost,
  formatCostUSD,
  formatUnknownCalls,
  formatTokensCompact,
  formatTokensTooltip,
  getConversationCostDetail,
  getRunCostDetail,
  listCostRuns,
  type CostCallRecord,
  type CostRunRecord,
  type ConversationCostDetail,
  type MonitorCostItem,
  type ReportCostItem
} from "@/lib/costs-api";
import { ConsoleError, useConsoleResource } from "./console-kit";
import { PendingLabel } from "./pending-label";
import { ResponsiveDialog } from "./responsive-dialog";
import { StatusBadge } from "./status-badge";
import adminStyles from "./admin-shell.module.css";
import styles from "./costs-console.module.css";

export type CostDetailTarget =
  | { kind: "conversation"; id: string; title: string }
  | { kind: "report"; item: ReportCostItem }
  | { kind: "monitor"; item: MonitorCostItem };

type LoadedDetail = {
  runs: CostRunRecord[];
  conversation?: ConversationCostDetail["summary"];
  totalRuns: number;
};

function statusTone(status: string): "success" | "warning" | "danger" | "neutral" {
  const normalized = status.trim().toLowerCase();
  if (["completed", "succeeded", "success", "ok", "done"].includes(normalized)) return "success";
  if (["failed", "error", "errored"].includes(normalized)) return "danger";
  if (["running", "pending", "queued", "partial"].includes(normalized)) return "warning";
  return "neutral";
}

function CallsTable({ calls, locale }: { calls: readonly CostCallRecord[]; locale: string }) {
  const { t } = useI18n();
  const formatTime = (iso: string) => formatDate(iso, locale);
  if (calls.length === 0) {
    return <p className={adminStyles.mutedCell}>{t({ en: "No external data calls recorded for this run.", zh: "本次运行没有外部数据源调用记录。" })}</p>;
  }
  return <div className={styles.callsTableWrap}>
    <table className={styles.callsTable}>
      <thead>
        <tr>
          <th>{t({ en: "Provider", zh: "服务商" })}</th>
          <th>{t({ en: "Endpoint", zh: "接口" })}</th>
          <th>{t({ en: "Status", zh: "状态" })}</th>
          <th>{t({ en: "Cost", zh: "费用" })}</th>
          <th>{t({ en: "Basis", zh: "计价方式" })}</th>
          <th>{t({ en: "Task ID", zh: "任务编号" })}</th>
          <th>{t({ en: "Duration", zh: "耗时" })}</th>
          <th>{t({ en: "Called at", zh: "调用时间" })}</th>
        </tr>
      </thead>
      <tbody>
        {calls.map((call) => {
          const cost = describeCallCost(call, formatTime);
          const costTip = cost.tooltip ? t(cost.tooltip) : undefined;
          return <tr key={`${call.provider}-${call.id}`}>
            <td><strong>{call.provider || "—"}</strong></td>
            <td>
              <span className={adminStyles.mono} title={call.endpoint}>{call.endpoint || "—"}</span>
              {call.error ? <div className={styles.callError}>{call.error}</div> : null}
            </td>
            <td><StatusBadge tone={statusTone(call.status)}>{call.status || "—"}</StatusBadge></td>
            <td className={styles.numCell}>
              {cost.amount ?? <span className={adminStyles.mutedCell}>—</span>}
              {cost.cny ? <small className={styles.callCny}>{cost.cny}</small> : null}
            </td>
            <td>
              <span className={costTip ? styles.hint : undefined} title={costTip}>
                <StatusBadge tone={cost.basis.tone}>{t(cost.basis.label)}</StatusBadge>
              </span>
            </td>
            <td><span className={adminStyles.mono} title={call.task_id}>{call.task_id || "—"}</span></td>
            <td className={styles.numCell}>{call.duration_ms > 0 ? `${call.duration_ms} ms` : "—"}</td>
            <td className={styles.numCell}>{call.called_at ? formatDate(call.called_at, locale) : "—"}</td>
          </tr>;
        })}
      </tbody>
    </table>
  </div>;
}

export function CostsDetailDialog({ target, token, onClose }: { target: CostDetailTarget | null; token: string; onClose: () => void }) {
  const { t, locale } = useI18n();
  const dateLocale = locale === "zh" ? "zh-CN" : "en-US";
  const [callsByRun, setCallsByRun] = useState<Record<string, CostCallRecord[]>>({});
  const [loadingRuns, setLoadingRuns] = useState<Record<string, boolean>>({});
  const [runErrors, setRunErrors] = useState<Record<string, unknown>>({});

  useEffect(() => {
    setCallsByRun({});
    setLoadingRuns({});
    setRunErrors({});
  }, [target]);

  const loader = useCallback(async (currentToken: string): Promise<LoadedDetail> => {
    if (!target) return { runs: [], totalRuns: 0 };
    if (target.kind === "conversation") {
      const detail = await getConversationCostDetail(currentToken, target.id);
      return {
        runs: detail.runs || [],
        conversation: detail.summary,
        totalRuns: (detail.runs || []).length
      };
    }
    if (target.kind === "report") {
      const result = await listCostRuns(currentToken, { report_id: target.item.report_id, page: 1, limit: 100 });
      return { runs: result.items || [], totalRuns: result.total };
    }
    const result = await listCostRuns(currentToken, { monitor_id: target.item.monitor_id, page: 1, limit: 100 });
    return { runs: result.items || [], totalRuns: result.total };
  }, [target]);

  const resource = useConsoleResource(target ? token : "", loader);

  async function loadCalls(runID: number | string) {
    const key = String(runID);
    if (!token || loadingRuns[key] || callsByRun[key]) return;
    setLoadingRuns((prev) => ({ ...prev, [key]: true }));
    setRunErrors((prev) => ({ ...prev, [key]: null }));
    try {
      const detail = await getRunCostDetail(token, runID);
      setCallsByRun((prev) => ({ ...prev, [key]: detail.calls || [] }));
    } catch (error) {
      setRunErrors((prev) => ({ ...prev, [key]: error }));
    } finally {
      setLoadingRuns((prev) => ({ ...prev, [key]: false }));
    }
  }

  const title = !target
    ? ""
    : target.kind === "conversation"
      ? t({ en: `Conversation costs · ${target.title || target.id}`, zh: `对话成本明细 · ${target.title || target.id}` })
      : target.kind === "report"
        ? t({ en: `Report costs · ${target.item.subject || target.item.report_id}`, zh: `报告成本明细 · ${target.item.subject || target.item.report_id}` })
        : t({ en: `Monitor costs · ${target.item.name || target.item.monitor_id}`, zh: `监控成本明细 · ${target.item.name || target.item.monitor_id}` });

  const description = !target
    ? undefined
    : target.kind === "conversation"
      ? target.id
      : target.kind === "report"
        ? `${target.item.report_id}${target.item.email ? ` · ${target.item.email}` : ""}`
        : `${target.item.monitor_id}${target.item.email ? ` · ${target.item.email}` : ""}`;

  const summary = target?.kind === "conversation"
    ? resource.data?.conversation
    : target?.kind === "report"
      ? target.item
      : target?.kind === "monitor"
        ? target.item
        : null;

  return <ResponsiveDialog open={target !== null} size="wide" onClose={onClose} title={title} description={description} closeLabel={t({ en: "Close", zh: "关闭" })}>
    <div className={styles.detailStack}>
      <ConsoleError error={resource.error} retry={() => void resource.refresh()} />
      {summary ? <dl className={styles.detailFacts}>
        <div><dt>{t({ en: "Total cost", zh: "总成本" })}</dt><dd>{formatCostUSD(summary.total_usd)}</dd></div>
        <div><dt>{t({ en: "Model cost", zh: "模型费" })}</dt><dd>{formatCostUSD(summary.model_usd)}</dd></div>
        <div>
          <dt>{t({ en: "Data sources", zh: "数据源费" })}</dt>
          <dd>{formatCostUSD(summary.data_usd)}</dd>
        </div>
        <div>
          <dt>{t({ en: "Tokens (in / cached / out)", zh: "Token（输入 / 缓存 / 输出）" })}</dt>
          <dd title={t(formatTokensTooltip(summary))}>
            {formatTokensCompact(summary.input_tokens)} / {formatTokensCompact(summary.cached_input_tokens)} / {formatTokensCompact(summary.output_tokens)}
          </dd>
        </div>
      </dl> : null}

      {resource.loading ? <p role="status"><PendingLabel>{t({ en: "Loading run & call details…", zh: "正在加载运行与调用明细…" })}</PendingLabel></p> : null}

      {!resource.loading && resource.data && resource.data.runs.length === 0 ? (
        <p className={adminStyles.mutedCell}>{t({ en: "No runs recorded for this item.", zh: "暂无运行记录。" })}</p>
      ) : null}

      {resource.data && resource.data.runs.length > 0 ? <div className={styles.runList}>
        {resource.data.runs.map((run) => {
          const runKey = String(run.id);
          const inlineCalls = Array.isArray(run.calls) ? run.calls : undefined;
          const loadedCalls = inlineCalls ?? callsByRun[runKey];
          const isLoadingCalls = Boolean(loadingRuns[runKey]);
          const callError = runErrors[runKey];
          const unknown = formatUnknownCalls(run.unknown_calls);
          return <article className={styles.runCard} key={runKey}>
            <div className={styles.runHeader}>
              <div className={styles.runTitle}>
                <span className={adminStyles.mono}>#{runKey}</span>
                <StatusBadge tone={statusTone(run.status)}>{run.status || "—"}</StatusBadge>
                {run.kind ? <StatusBadge tone="neutral">{run.kind}</StatusBadge> : null}
                <span>{run.model_provider ? `${run.model_provider} / ` : ""}{run.model_name || t({ en: "Unknown model", zh: "未知模型" })}</span>
                {run.model_basis === "estimated" ? (
                  <span className={styles.hint} title={t({ en: "The model did not report its token usage; these tokens are estimated and their cost is not counted.", zh: "模型没有返回用量，Token 是估算的，模型费不计入。" })}>
                    <StatusBadge tone="warning">{t({ en: "Tokens estimated", zh: "Token 估算" })}</StatusBadge>
                  </span>
                ) : null}
              </div>
              <div className={styles.runTotal}>
                <strong className={styles.numCell}>{formatCostUSD(run.total_usd)}</strong>
                {unknown ? <small className={styles.hint} title={t(unknown.tooltip)}>{t(unknown.label)}</small> : null}
              </div>
            </div>
            <div className={styles.runMeta}>
              <span title={t(formatTokensTooltip(run))}>
                {t({ en: "Tokens", zh: "Token" })}: {formatTokensCompact(run.input_tokens)} / {formatTokensCompact(run.cached_input_tokens)} / {formatTokensCompact(run.output_tokens)}
              </span>
              <span
                className={run.model_price_source ? styles.hint : undefined}
                title={run.model_price_source ? `${t({ en: "Price source", zh: "单价来源" })}: ${run.model_price_source}` : undefined}
              >
                {t({ en: "Model", zh: "模型" })}: {formatCostUSD(run.model_usd)}
              </span>
              <span>DataForSEO: {formatCostUSD(run.dataforseo_usd)}</span>
              <span>AIsa: {formatCostUSD(run.aisa_usd)}</span>
              <span>Apify: {formatCostUSD(run.apify_usd)}</span>
              {run.finished_at ? <span>{t({ en: "Finished", zh: "完成于" })}: {formatDate(run.finished_at, dateLocale)}</span> : null}
            </div>
            {run.detail ? <p className={styles.runDetailNote}>{run.detail}</p> : null}
            <div className={styles.callsBlock}>
              {loadedCalls ? (
                <CallsTable calls={loadedCalls} locale={dateLocale} />
              ) : (
                <div className={styles.callsToggle}>
                  <button type="button" className={`button ${adminStyles.tableAction}`} disabled={isLoadingCalls} onClick={() => void loadCalls(run.id)}>
                    {isLoadingCalls ? <PendingLabel>{t({ en: "Loading calls…", zh: "正在加载调用…" })}</PendingLabel> : t({ en: "Load data-source calls", zh: "展开数据源调用明细" })}
                  </button>
                </div>
              )}
              {callError ? <ConsoleError error={callError} retry={() => void loadCalls(run.id)} /> : null}
            </div>
          </article>;
        })}
      </div> : null}
    </div>
  </ResponsiveDialog>;
}
