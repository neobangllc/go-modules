import assert from "node:assert/strict";
import { test } from "node:test";

const ENV_KEYS = [
  "NEXT_PUBLIC_APP_NAME",
  "NEXT_PUBLIC_DEMO_MODE",
  "NEXT_PUBLIC_APP_URL",
  "NEXT_PUBLIC_API_BASE_URL",
  "NEXT_PUBLIC_AUTH_EMAIL_ENABLED",
  "NEXT_PUBLIC_AUTH_OAUTH_PROVIDERS",
  "NEXT_PUBLIC_DEFAULT_PLAN",
  "NEXT_PUBLIC_DEFAULT_INTERVAL",
  "NEXT_PUBLIC_DEFAULT_CREDITS_QUANTITY",
  "NEXT_PUBLIC_STRIPE_SUCCESS_PATH",
  "NEXT_PUBLIC_STRIPE_CANCEL_PATH",
  "NEXT_PUBLIC_ADMIN_ONLY",
  "NEXT_PUBLIC_WEBSITE_URL",
  "NEXT_PUBLIC_ADMIN_EXTRA_LINKS"
] as const;

function loadEnvModule(overrides: Partial<Record<(typeof ENV_KEYS)[number], string>>) {
  for (const key of ENV_KEYS) {
    delete process.env[key];
  }
  for (const [key, value] of Object.entries(overrides)) {
    if (value !== undefined) {
      process.env[key] = value;
    }
  }

  const modPath = require.resolve("../lib/env");
  delete require.cache[modPath];
  return require("../lib/env") as typeof import("../lib/env");
}

test("env defaults are stable and normalized", () => {
  const env = loadEnvModule({});

  assert.equal(env.appEnv.appName, "SaaS Starter");
  assert.equal(env.appEnv.demoMode, true);
  assert.equal(env.appEnv.appUrl, "http://localhost:3000");
  assert.equal(env.appEnv.apiBaseUrl, "http://localhost:8080/api/v1");
  assert.equal(env.appEnv.authEmailConfigured, false);
  assert.equal(env.appEnv.authEmailEnabled, true);
  assert.equal(env.appEnv.authOAuthProvidersConfigured, false);
  assert.deepEqual(env.appEnv.authOAuthProviders, []);
  assert.equal(env.appEnv.defaultPlan, "pro");
  assert.equal(env.appEnv.defaultInterval, "monthly");
  assert.equal(env.appEnv.defaultCreditsQuantity, 1);
  assert.equal(env.appEnv.stripeSuccessPath, "/billing?checkout=success");
  assert.equal(env.appEnv.stripeCancelPath, "/billing?checkout=cancelled");
  assert.equal(env.appEnv.adminOnly, false);
  assert.equal(env.appEnv.websiteUrl, "");
  assert.deepEqual(env.appEnv.adminExtraLinks, []);
  assert.equal(env.apiUrl("auth/send-code"), "http://localhost:8080/api/v1/auth/send-code");
  assert.equal(env.appUrl("login"), "http://localhost:3000/login");
});

test("env trims origins, normalizes paths, and parses positive ints", () => {
  const env = loadEnvModule({
    NEXT_PUBLIC_APP_NAME: "  Demo App  ",
    NEXT_PUBLIC_DEMO_MODE: "false",
    NEXT_PUBLIC_APP_URL: "https://app.example.com///",
    NEXT_PUBLIC_API_BASE_URL: "https://api.example.com/api/v1/",
    NEXT_PUBLIC_AUTH_EMAIL_ENABLED: "false",
    NEXT_PUBLIC_AUTH_OAUTH_PROVIDERS: " github, google,github,unknown ",
    NEXT_PUBLIC_DEFAULT_PLAN: " lifetime ",
    NEXT_PUBLIC_DEFAULT_INTERVAL: " yearly ",
    NEXT_PUBLIC_DEFAULT_CREDITS_QUANTITY: "3",
    NEXT_PUBLIC_STRIPE_SUCCESS_PATH: "billing/success",
    NEXT_PUBLIC_STRIPE_CANCEL_PATH: "/billing/cancel"
  });

  assert.equal(env.appEnv.appName, "Demo App");
  assert.equal(env.appEnv.demoMode, false);
  assert.equal(env.appEnv.appUrl, "https://app.example.com");
  assert.equal(env.appEnv.apiBaseUrl, "https://api.example.com/api/v1");
  assert.equal(env.appEnv.authEmailConfigured, true);
  assert.equal(env.appEnv.authEmailEnabled, false);
  assert.equal(env.appEnv.authOAuthProvidersConfigured, true);
  assert.deepEqual(env.appEnv.authOAuthProviders, ["github", "google"]);
  assert.equal(env.appEnv.defaultPlan, "lifetime");
  assert.equal(env.appEnv.defaultInterval, "yearly");
  assert.equal(env.appEnv.defaultCreditsQuantity, 3);
  assert.equal(env.appEnv.stripeSuccessPath, "/billing/success");
  assert.equal(env.appEnv.stripeCancelPath, "/billing/cancel");
  assert.equal(env.apiUrl("/stripe/subscription"), "https://api.example.com/api/v1/stripe/subscription");
  assert.equal(env.appUrl("/billing"), "https://app.example.com/billing");
});

test("invalid credits quantity falls back to default", () => {
  const env = loadEnvModule({
    NEXT_PUBLIC_DEFAULT_CREDITS_QUANTITY: "0"
  });

  assert.equal(env.appEnv.defaultCreditsQuantity, 1);
});

test("a blank brand override preserves the configured public brand", () => {
  const env = loadEnvModule({ NEXT_PUBLIC_APP_NAME: "   " });
  assert.equal(env.appEnv.appName, "SaaS Starter");
});

test("an admin-only deployment is opt-in and links back to a normalized website origin", () => {
  const env = loadEnvModule({ NEXT_PUBLIC_ADMIN_ONLY: " TRUE ", NEXT_PUBLIC_WEBSITE_URL: " https://www.example.com/ " });
  assert.equal(env.appEnv.adminOnly, true);
  assert.equal(env.appEnv.websiteUrl, "https://www.example.com");
  assert.equal(loadEnvModule({ NEXT_PUBLIC_ADMIN_ONLY: "no" }).appEnv.adminOnly, false);
});

test("admin extra links parse valid https, localhost, and website-relative entries with whitelisted icons", () => {
  const env = loadEnvModule({
    NEXT_PUBLIC_WEBSITE_URL: "https://nichepop.app/",
    NEXT_PUBLIC_ADMIN_EXTRA_LINKS: JSON.stringify([
      { label_en: "Model Costs", label_zh: "成本明细", href: "/admin/costs", icon: "billing" },
      { label_en: "External Report", label_zh: "外部报表", href: "https://analytics.example.com/costs?days=30", icon: "CREDITS" },
      { label_en: "Local Dev", label_zh: "本地调试", href: "http://localhost:3001/admin/costs", icon: "unknown-icon" },
      { label_en: "Loopback", label_zh: "回环调试", href: "http://127.0.0.1:4000/costs" },
      { label_en: "Duplicate", label_zh: "重复项", href: "https://nichepop.app/admin/costs", icon: "audit" },
      { label_en: "English only", label_zh: "", href: "https://docs.example.com/ops" }
    ])
  });

  assert.deepEqual(env.appEnv.adminExtraLinks, [
    { label: { en: "Model Costs", zh: "成本明细" }, href: "https://nichepop.app/admin/costs", icon: "billing" },
    { label: { en: "External Report", zh: "外部报表" }, href: "https://analytics.example.com/costs?days=30", icon: "credits" },
    { label: { en: "Local Dev", zh: "本地调试" }, href: "http://localhost:3001/admin/costs", icon: "arrow" },
    { label: { en: "Loopback", zh: "回环调试" }, href: "http://127.0.0.1:4000/costs", icon: "arrow" },
    { label: { en: "English only", zh: "English only" }, href: "https://docs.example.com/ops", icon: "arrow" }
  ]);
});

test("admin extra links safely ignore malformed JSON, unsafe protocols, and unresolved relative paths", () => {
  assert.deepEqual(loadEnvModule({ NEXT_PUBLIC_ADMIN_EXTRA_LINKS: "{not-json" }).appEnv.adminExtraLinks, []);
  assert.deepEqual(loadEnvModule({ NEXT_PUBLIC_ADMIN_EXTRA_LINKS: '{"href":"https://example.com"}' }).appEnv.adminExtraLinks, []);

  // Relative paths are skipped when NEXT_PUBLIC_WEBSITE_URL is blank.
  const withoutWebsite = loadEnvModule({
    NEXT_PUBLIC_ADMIN_EXTRA_LINKS: JSON.stringify([
      { label_en: "Costs", label_zh: "成本", href: "/admin/costs", icon: "billing" },
      { label_en: "Safe", label_zh: "安全", href: "https://example.com/ops" }
    ])
  });
  assert.deepEqual(withoutWebsite.appEnv.adminExtraLinks, [
    { label: { en: "Safe", zh: "安全" }, href: "https://example.com/ops", icon: "arrow" }
  ]);

  // Unsafe schemes, protocol-relative URLs, non-localhost http, credentials, backslashes, and control chars are rejected.
  const unsafe = loadEnvModule({
    NEXT_PUBLIC_WEBSITE_URL: "https://nichepop.app",
    NEXT_PUBLIC_ADMIN_EXTRA_LINKS: JSON.stringify([
      null,
      "string-item",
      { label_en: "", label_zh: "", href: "https://example.com/no-label" },
      { label_en: "Bad\nLabel", label_zh: "换行", href: "https://example.com/ctrl" },
      { label_en: "JS", label_zh: "JS", href: "javascript:alert(1)" },
      { label_en: "Data", label_zh: "Data", href: "data:text/html,<h1>hi</h1>" },
      { label_en: "ProtoRel", label_zh: "相对协议", href: "//evil.com/costs" },
      { label_en: "PlainHTTP", label_zh: "明文HTTP", href: "http://example.com/costs" },
      { label_en: "SpoofLocal", label_zh: "伪造本地", href: "http://localhost.evil.com/costs" },
      { label_en: "Creds", label_zh: "含凭证", href: "https://user:pass@example.com/costs" },
      { label_en: "Backslash", label_zh: "反斜杠", href: "/admin\\costs" },
      { label_en: "BarePath", label_zh: "无斜杠", href: "admin/costs" }
    ])
  });
  assert.deepEqual(unsafe.appEnv.adminExtraLinks, []);

  // Relative path against a non-localhost http websiteUrl is also rejected.
  const httpWebsite = loadEnvModule({
    NEXT_PUBLIC_WEBSITE_URL: "http://example.com",
    NEXT_PUBLIC_ADMIN_EXTRA_LINKS: JSON.stringify([
      { label_en: "Costs", label_zh: "成本", href: "/admin/costs" }
    ])
  });
  assert.deepEqual(httpWebsite.appEnv.adminExtraLinks, []);
});
