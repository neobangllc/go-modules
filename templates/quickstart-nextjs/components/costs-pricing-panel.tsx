"use client";

import { useRef, useState, type FormEvent } from "react";
import { useI18n } from "@/lib/i18n";
import { formatDate } from "@/lib/format";
import {
  deleteModelPricing,
  formatRatePerMTok,
  formatRecalculateMessage,
  formatSavePricingMessage,
  formatTokens,
  formatTokensCompact,
  parsePricingFormDraft,
  recalculateCosts,
  upsertModelPricing,
  type ModelPricingRule,
  type ModelPricingSnapshot,
  type ObservedModelItem,
  type PricingFormDraft
} from "@/lib/costs-api";
import { ConsoleError, useConsoleAction } from "./console-kit";
import { DataTable, type DataColumn } from "./data-table";
import { Panel } from "./ui";
import { PendingLabel } from "./pending-label";
import { ResponsiveDialog } from "./responsive-dialog";
import { StatusBadge } from "./status-badge";
import adminStyles from "./admin-shell.module.css";
import styles from "./costs-console.module.css";

const emptyDraft: PricingFormDraft = {
  match: "",
  inputRate: "",
  cachedInputRate: "0",
  outputRate: "",
  source: "manual",
  recalculate: true
};

type PricingPendingAction =
  | { kind: "save" }
  | { kind: "delete" }
  | { kind: "recalculate"; scope: "unpriced" | "all" | "model"; modelName?: string };

type PricingFeedbackScope = "top" | "recalculate";

export function CostsPricingPanel({
  token,
  data,
  loading,
  error,
  onChanged
}: {
  token: string;
  data: ModelPricingSnapshot | null;
  loading: boolean;
  error: unknown;
  onChanged: () => void;
}) {
  const { t, locale } = useI18n();
  const dateLocale = locale === "zh" ? "zh-CN" : "en-US";
  const action = useConsoleAction(token);
  const formRef = useRef<HTMLFormElement>(null);
  const [draft, setDraft] = useState<PricingFormDraft>(emptyDraft);
  const [validationError, setValidationError] = useState<string>("");
  const [deleteTarget, setDeleteTarget] = useState<string | null>(null);
  const [pendingAction, setPendingAction] = useState<PricingPendingAction | null>(null);
  const [feedbackScope, setFeedbackScope] = useState<PricingFeedbackScope>("top");

  const isSaving = action.busy && pendingAction?.kind === "save";
  const isDeleting = action.busy && pendingAction?.kind === "delete";
  const isRecalculatingUnpriced = action.busy && pendingAction?.kind === "recalculate" && pendingAction.scope === "unpriced";
  const isRecalculatingAll = action.busy && pendingAction?.kind === "recalculate" && pendingAction.scope === "all";

  function isRecalculatingModel(modelName: string): boolean {
    return action.busy
      && pendingAction?.kind === "recalculate"
      && pendingAction.scope === "model"
      && pendingAction.modelName === modelName;
  }

  function fillFromObserved(item: ObservedModelItem) {
    setValidationError("");
    setDraft({
      match: item.model_name,
      inputRate: item.current_input_usd_per_mtok !== null && item.current_input_usd_per_mtok !== undefined ? String(item.current_input_usd_per_mtok) : "",
      cachedInputRate: item.current_cached_input_usd_per_mtok !== null && item.current_cached_input_usd_per_mtok !== undefined ? String(item.current_cached_input_usd_per_mtok) : "0",
      outputRate: item.current_output_usd_per_mtok !== null && item.current_output_usd_per_mtok !== undefined ? String(item.current_output_usd_per_mtok) : "",
      source: "manual",
      recalculate: true
    });
    formRef.current?.scrollIntoView({ behavior: "smooth", block: "nearest" });
  }

  function fillFromRule(rule: ModelPricingRule) {
    setValidationError("");
    setDraft({
      match: rule.match,
      inputRate: String(rule.input_usd_per_mtok),
      cachedInputRate: String(rule.cached_input_usd_per_mtok),
      outputRate: String(rule.output_usd_per_mtok),
      source: rule.source || "manual",
      recalculate: true
    });
    formRef.current?.scrollIntoView({ behavior: "smooth", block: "nearest" });
  }

  function handleSave(event: FormEvent<HTMLFormElement>) {
    event.preventDefault();
    if (action.busy) return;
    const parsed = parsePricingFormDraft(draft);
    if (!parsed.ok) {
      setValidationError(parsed.error === "match_required"
        ? t({ en: "Enter a model name or match pattern.", zh: "请填写模型名称或匹配规则。" })
        : t({ en: "Enter valid non-negative USD / 1M token rates.", zh: "请填写合法的非负单价（USD / 1M tokens）。" }));
      return;
    }
    setValidationError("");
    const nextPending: PricingPendingAction = { kind: "save" };
    setFeedbackScope("top");
    setPendingAction(nextPending);
    void action.run(
      () => upsertModelPricing(token, parsed.payload),
      (result) => {
        action.setMessage(t(formatSavePricingMessage(result.rule.match, result.recalculated_runs)));
        onChanged();
      }
    ).finally(() => {
      setPendingAction((current) => (current === nextPending ? null : current));
    });
  }

  function handleRecalculate(
    payload: { only_unpriced?: boolean; model_name?: string },
    scope: "unpriced" | "all" | "model"
  ) {
    if (action.busy) return;
    const nextPending: PricingPendingAction = { kind: "recalculate", scope, modelName: payload.model_name };
    setFeedbackScope("recalculate");
    setPendingAction(nextPending);
    void action.run(
      () => recalculateCosts(token, payload),
      (result) => {
        action.setMessage(t(formatRecalculateMessage(result?.recalculated_runs, { modelName: payload.model_name })));
        onChanged();
      }
    ).finally(() => {
      setPendingAction((current) => (current === nextPending ? null : current));
    });
  }

  function handleConfirmDelete() {
    if (!deleteTarget || action.busy) return;
    const match = deleteTarget;
    const nextPending: PricingPendingAction = { kind: "delete" };
    setFeedbackScope("top");
    setPendingAction(nextPending);
    void action.run(
      () => deleteModelPricing(token, match),
      () => {
        setDeleteTarget(null);
        action.setMessage(t({
          en: `Deleted database pricing rule "${match}".`,
          zh: `已删除数据库单价规则「${match}」。`
        }));
        onChanged();
      }
    ).finally(() => {
      setPendingAction((current) => (current === nextPending ? null : current));
    });
  }

  const observedColumns: DataColumn<ObservedModelItem>[] = [
    {
      key: "model_name",
      heading: t({ en: "Model", zh: "模型名称" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <strong className={adminStyles.mono} title={row.model_name}>{row.model_name}</strong>
        <small>{row.matched_rule ? `${t({ en: "Matched", zh: "匹配规则" })}: ${row.matched_rule}` : t({ en: "No rule matched", zh: "未匹配规则" })}</small>
      </span>
    },
    {
      key: "runs",
      heading: t({ en: "Runs / Unpriced", zh: "总次数 / 未定价" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        {row.runs}
        {row.unpriced_runs > 0 ? <span className={styles.cellBadges}><StatusBadge tone="warning">{t({ en: `${row.unpriced_runs} unpriced`, zh: `${row.unpriced_runs} 条未定价` })}</StatusBadge></span> : null}
      </span>
    },
    {
      key: "tokens",
      heading: t({ en: "Tokens (in / cached / out)", zh: "累计 Token（输入/缓存/输出）" }),
      align: "end",
      cell: (row) => <span className={styles.numCell} title={`${formatTokens(row.input_tokens)} / ${formatTokens(row.cached_input_tokens)} / ${formatTokens(row.output_tokens)}`}>
        {formatTokensCompact(row.input_tokens)} / {formatTokensCompact(row.cached_input_tokens)} / {formatTokensCompact(row.output_tokens)}
      </span>
    },
    {
      key: "rates",
      heading: t({ en: "Current USD / 1M tok", zh: "当前单价（USD / 1M）" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>
        {formatRatePerMTok(row.current_input_usd_per_mtok)} / {formatRatePerMTok(row.current_cached_input_usd_per_mtok)} / {formatRatePerMTok(row.current_output_usd_per_mtok)}
      </span>
    },
    {
      key: "last_seen_at",
      heading: t({ en: "Last seen", zh: "最近出现" }),
      cell: (row) => row.last_seen_at ? formatDate(row.last_seen_at, dateLocale) : "—"
    },
    {
      key: "actions",
      heading: t({ en: "Action", zh: "操作" }),
      cell: (row) => <div className={adminStyles.rowActions}>
        <button type="button" className={`button ${adminStyles.tableAction}`} disabled={action.busy} onClick={() => fillFromObserved(row)}>
          {row.unpriced_runs > 0 ? t({ en: "Set price", zh: "填写单价" }) : t({ en: "Edit", zh: "编辑" })}
        </button>
        <button
          type="button"
          className={`button ${adminStyles.tableAction}`}
          disabled={action.busy}
          aria-busy={isRecalculatingModel(row.model_name)}
          onClick={() => handleRecalculate({ model_name: row.model_name }, "model")}
        >
          {isRecalculatingModel(row.model_name)
            ? <PendingLabel>{t({ en: "Recalculating…", zh: "重算中…" })}</PendingLabel>
            : t({ en: "Recalculate", zh: "重算" })}
        </button>
      </div>
    }
  ];

  const ruleColumns: DataColumn<ModelPricingRule>[] = [
    {
      key: "match",
      heading: t({ en: "Match pattern", zh: "匹配规则" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <strong className={adminStyles.mono} title={row.match}>{row.match}</strong>
        <span className={styles.cellBadges}>
          <StatusBadge tone={row.origin === "db" ? "success" : "neutral"}>{row.origin || "default"}</StatusBadge>
          {row.source ? <small>{row.source}</small> : null}
        </span>
      </span>
    },
    {
      key: "input",
      heading: t({ en: "Input ($/1M)", zh: "未缓存输入 ($/1M)" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatRatePerMTok(row.input_usd_per_mtok)}</span>
    },
    {
      key: "cached",
      heading: t({ en: "Cached input ($/1M)", zh: "缓存命中输入 ($/1M)" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatRatePerMTok(row.cached_input_usd_per_mtok)}</span>
    },
    {
      key: "output",
      heading: t({ en: "Output ($/1M)", zh: "输出 ($/1M)" }),
      align: "end",
      cell: (row) => <span className={styles.numCell}>{formatRatePerMTok(row.output_usd_per_mtok)}</span>
    },
    {
      key: "updated",
      heading: t({ en: "Updated", zh: "更新时间" }),
      cell: (row) => <span className={adminStyles.cellIdentity}>
        <span>{row.updated_at ? formatDate(row.updated_at, dateLocale) : "—"}</span>
        {row.updated_by ? <small>{row.updated_by}</small> : null}
      </span>
    },
    {
      key: "actions",
      heading: t({ en: "Action", zh: "操作" }),
      cell: (row) => <div className={adminStyles.rowActions}>
        <button type="button" className={`button ${adminStyles.tableAction}`} disabled={action.busy} onClick={() => fillFromRule(row)}>
          {t({ en: "Edit", zh: "编辑" })}
        </button>
        {row.origin === "db" ? (
          <button type="button" className={`button ${adminStyles.tableAction}`} disabled={action.busy} onClick={() => setDeleteTarget(row.match)}>
            {t({ en: "Delete", zh: "删除" })}
          </button>
        ) : null}
      </div>
    }
  ];

  return <div className={styles.pricingGrid}>
    <ConsoleError error={error} />
    {feedbackScope === "top" ? <ConsoleError error={action.error} /> : null}
    {feedbackScope === "top" && action.message ? <p role="status" aria-live="polite" className={adminStyles.dialogNote}>{action.message}</p> : null}

    <Panel className={styles.pricingPanel} title={t({ en: "Set or update model pricing", zh: "填写 / 更新模型单价" })} subtitle={t({ en: "Enter USD per 1M tokens. Saving recalculates historical runs by default so unpriced costs update immediately.", zh: "填写每百万 Token 单价（USD / 1M tokens）。默认保存时自动重算历史记录，未定价运行会立即更新费用。" })}>
      <form ref={formRef} className={adminStyles.dialogForm} onSubmit={handleSave}>
        <div className={styles.pricingFormMeta}>
          <div className="field">
            <label htmlFor="pricing-match">{t({ en: "Model name or match pattern", zh: "模型名称 / 匹配规则" })}</label>
            <input id="pricing-match" required maxLength={160} placeholder="e.g. deepseekv4flash" value={draft.match} disabled={action.busy} onChange={(e) => setDraft({ ...draft, match: e.target.value })} />
          </div>
          <div className="field">
            <label htmlFor="pricing-source">{t({ en: "Source note", zh: "来源备注" })}</label>
            <input id="pricing-source" maxLength={120} placeholder="manual / official" value={draft.source} disabled={action.busy} onChange={(e) => setDraft({ ...draft, source: e.target.value })} />
          </div>
        </div>
        <div className={styles.pricingFormGrid}>
          <div className="field">
            <label htmlFor="pricing-input">{t({ en: "Uncached input (USD / 1M)", zh: "未缓存输入（USD / 1M）" })}</label>
            <input id="pricing-input" type="number" min="0" step="any" required placeholder="0.14" value={draft.inputRate} disabled={action.busy} onChange={(e) => setDraft({ ...draft, inputRate: e.target.value })} />
          </div>
          <div className="field">
            <label htmlFor="pricing-cached">{t({ en: "Cached input (USD / 1M)", zh: "缓存命中输入（USD / 1M）" })}</label>
            <input id="pricing-cached" type="number" min="0" step="any" required placeholder="0.014" value={draft.cachedInputRate} disabled={action.busy} onChange={(e) => setDraft({ ...draft, cachedInputRate: e.target.value })} />
          </div>
          <div className="field">
            <label htmlFor="pricing-output">{t({ en: "Output (USD / 1M)", zh: "输出（USD / 1M）" })}</label>
            <input id="pricing-output" type="number" min="0" step="any" required placeholder="0.28" value={draft.outputRate} disabled={action.busy} onChange={(e) => setDraft({ ...draft, outputRate: e.target.value })} />
          </div>
        </div>
        {validationError ? <p role="alert" className={styles.callError}>{validationError}</p> : null}
        <div className={styles.pricingFormActions}>
          <label className={styles.toggleLabel}>
            <input type="checkbox" checked={draft.recalculate} disabled={action.busy} onChange={(e) => setDraft({ ...draft, recalculate: e.target.checked })} />
            <span>{t({ en: "Recalculate historical runs after saving", zh: "保存时同时重算历史记录" })}</span>
          </label>
          <div className="button-row">
            <button type="button" className="button" disabled={action.busy} onClick={() => { setDraft(emptyDraft); setValidationError(""); }}>{t({ en: "Reset", zh: "重置" })}</button>
            <button type="submit" className="button primary" disabled={action.busy} aria-busy={isSaving}>
              {isSaving ? <PendingLabel>{t({ en: "Saving…", zh: "保存中…" })}</PendingLabel> : t({ en: "Save pricing", zh: "保存单价" })}
            </button>
          </div>
        </div>
      </form>
    </Panel>

    <section className={adminStyles.records} aria-label={t({ en: "Observed models", zh: "已出现过的模型" })}>
      <div className={styles.sectionHeading}>
        <div>
          <h2>{t({ en: "Observed models", zh: "已出现过的模型" })}</h2>
          <p>{t({ en: "Click a model to prefill the pricing form above, or trigger recalculation.", zh: "点击「填写单价 / 编辑」自动填入上方表单，也可直接触发历史重算。" })}</p>
        </div>
        <div className="button-row">
          <button
            type="button"
            className="button"
            disabled={action.busy}
            aria-busy={isRecalculatingUnpriced}
            onClick={() => handleRecalculate({ only_unpriced: true }, "unpriced")}
          >
            {isRecalculatingUnpriced
              ? <PendingLabel>{t({ en: "Recalculating…", zh: "重算中…" })}</PendingLabel>
              : t({ en: "Recalculate unpriced", zh: "重算未定价记录" })}
          </button>
          <button
            type="button"
            className="button"
            disabled={action.busy}
            aria-busy={isRecalculatingAll}
            onClick={() => handleRecalculate({ only_unpriced: false }, "all")}
          >
            {isRecalculatingAll
              ? <PendingLabel>{t({ en: "Recalculating…", zh: "重算中…" })}</PendingLabel>
              : t({ en: "Recalculate all", zh: "全量重算" })}
          </button>
        </div>
      </div>
      {feedbackScope === "recalculate" && (action.error || action.message) ? (
        <div className={styles.sectionFeedback}>
          <ConsoleError error={action.error} />
          {action.message ? <p role="status" aria-live="polite" className={adminStyles.dialogNote}>{action.message}</p> : null}
        </div>
      ) : null}
      <DataTable
        caption={t({ en: "Observed models", zh: "已出现过的模型" })}
        columns={observedColumns}
        rows={data?.observed_models || []}
        rowKey={(row) => row.model_name}
        loading={loading}
        loadingLabel={t({ en: "Loading models…", zh: "正在加载模型列表…" })}
        empty={t({ en: "No observed model runs yet.", zh: "暂无已记录的模型运行。" })}
      />
    </section>

    <section className={adminStyles.records} aria-label={t({ en: "Configured pricing rules", zh: "已配置单价规则" })}>
      <div className={styles.sectionHeading}>
        <div>
          <h2>{t({ en: "Configured pricing rules", zh: "已配置单价规则" })}</h2>
          <p>
            {data?.default_price
              ? t({
                en: `Fallback default: ${formatRatePerMTok(data.default_price.input_usd_per_mtok)} in / ${formatRatePerMTok(data.default_price.cached_input_usd_per_mtok)} cached / ${formatRatePerMTok(data.default_price.output_usd_per_mtok)} out per 1M tokens.`,
                zh: `兜底默认单价：输入 ${formatRatePerMTok(data.default_price.input_usd_per_mtok)} / 缓存 ${formatRatePerMTok(data.default_price.cached_input_usd_per_mtok)} / 输出 ${formatRatePerMTok(data.default_price.output_usd_per_mtok)}（USD / 1M tokens）。`
              })
              : t({ en: "Database rules override built-in defaults and can be deleted here.", zh: "数据库规则优先于内置默认值，可在此编辑或删除。" })}
          </p>
        </div>
      </div>
      <DataTable
        caption={t({ en: "Configured pricing rules", zh: "已配置单价规则" })}
        columns={ruleColumns}
        rows={data?.rules || []}
        rowKey={(row) => `${row.origin}-${row.match}`}
        loading={loading}
        loadingLabel={t({ en: "Loading rules…", zh: "正在加载规则…" })}
        empty={t({ en: "No pricing rules configured yet.", zh: "暂无单价规则。" })}
      />
    </section>

    <ResponsiveDialog
      open={deleteTarget !== null}
      onClose={() => setDeleteTarget(null)}
      title={t({ en: "Delete pricing rule", zh: "删除单价规则" })}
      description={deleteTarget ? t({ en: `Remove database pricing rule "${deleteTarget}"? Built-in defaults will apply if present.`, zh: `确定删除数据库单价规则「${deleteTarget}」吗？删除后将回退到默认规则或未定价状态。` }) : undefined}
      closeLabel={t({ en: "Close", zh: "关闭" })}
    >
      {(dismiss) => <div className={adminStyles.dialogForm}>
        <ConsoleError error={action.error} />
        <div className="button-row">
          <button type="button" className="button primary" disabled={action.busy} aria-busy={isDeleting} onClick={handleConfirmDelete}>
            {isDeleting ? <PendingLabel>{t({ en: "Deleting…", zh: "删除中…" })}</PendingLabel> : t({ en: "Confirm delete", zh: "确认删除" })}
          </button>
          <button type="button" className="button" disabled={action.busy} onClick={dismiss}>{t({ en: "Cancel", zh: "取消" })}</button>
        </div>
      </div>}
    </ResponsiveDialog>
  </div>;
}
