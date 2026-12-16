import assert from "node:assert/strict";
import { readFileSync } from "node:fs";
import path from "node:path";
import { test } from "node:test";

const cssSource = readFileSync(
  path.join(process.cwd(), "components", "costs-console.module.css"),
  "utf8"
);
const pricingPanelSource = readFileSync(
  path.join(process.cwd(), "components", "costs-pricing-panel.tsx"),
  "utf8"
);
const costsConsoleSource = readFileSync(
  path.join(process.cwd(), "components", "costs-console.tsx"),
  "utf8"
);

test("pricingGrid stacks full-width single-column sections without implicit 12-column clipping", () => {
  assert.match(
    cssSource,
    /\.pricingGrid\s*\{[^}]*grid-template-columns:\s*minmax\(0,\s*1fr\);/
  );
  assert.match(
    cssSource,
    /\.pricingGrid\s*>\s*\*,\s*\.pricingGrid\s*>\s*:global\(\.panel\)\s*\{[^}]*grid-column:\s*1\s*\/\s*-1;[^}]*min-width:\s*0;/
  );
  assert.match(
    pricingPanelSource,
    /<Panel\b[^>]*className=\{styles\.pricingPanel\}/
  );
});

test("costs console hides the top unpriced banner while already viewing the pricing tab", () => {
  assert.match(costsConsoleSource, /shouldShowUnpricedBanner\(tab,\s*totals\)/);
});

test("recalculate controls render localized pending labels and nearby status/error feedback", () => {
  assert.match(pricingPanelSource, /Recalculating…/);
  assert.match(pricingPanelSource, /重算中…/);
  assert.match(pricingPanelSource, /formatRecalculateMessage/);
  assert.match(pricingPanelSource, /formatSavePricingMessage/);

  const observedSectionStart = pricingPanelSource.indexOf('en: "Observed models"');
  const observedTableStart = pricingPanelSource.indexOf("rows={data?.observed_models || []}", observedSectionStart);
  const feedbackMarker = pricingPanelSource.indexOf('feedbackScope === "recalculate"', observedSectionStart);

  assert.notEqual(observedSectionStart, -1);
  assert.notEqual(observedTableStart, -1);
  assert.ok(
    feedbackMarker > observedSectionStart && feedbackMarker < observedTableStart,
    "recalculate feedback should render inside the observed models section near its action buttons"
  );
});
