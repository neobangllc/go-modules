import { siteConfig } from "../content/site";

function normalizeOrigin(value: string | undefined, fallback: string): string {
  const raw = value?.trim() || fallback;
  return raw.replace(/\/+$/, "");
}

function normalizePath(value: string | undefined, fallback: string): string {
  const raw = value?.trim() || fallback;
  return raw.startsWith("/") ? raw : `/${raw}`;
}

function parsePositiveInt(value: string | undefined, fallback: number): number {
  const parsed = Number.parseInt((value || "").trim(), 10);
  return Number.isFinite(parsed) && parsed > 0 ? parsed : fallback;
}

function parseBoolean(value: string | undefined, fallback: boolean): boolean {
  if (value === undefined || value.trim() === "") {
    return fallback;
  }
  return ["1", "true", "yes", "on"].includes(value.trim().toLowerCase());
}

export type OAuthProvider = "google" | "github";

function parseOAuthProviders(value: string | undefined): OAuthProvider[] {
  const raw = value || "";
  return Array.from(new Set(
    raw
      .split(",")
      .map((provider) => provider.trim().toLowerCase())
      .filter((provider): provider is OAuthProvider => provider === "google" || provider === "github")
  ));
}

export const appEnv = {
  apiConfigured: Boolean(process.env.NEXT_PUBLIC_API_BASE_URL?.trim()),
  appName: process.env.NEXT_PUBLIC_APP_NAME?.trim() || siteConfig.brand.name,
  // Presentation only. Actual test/live payments are controlled by backend Stripe credentials.
  demoMode: parseBoolean(process.env.NEXT_PUBLIC_DEMO_MODE, true),
  appUrl: normalizeOrigin(process.env.NEXT_PUBLIC_APP_URL, "http://localhost:3000"),
  // Serve only the administrator console, at the site root, for an admin deployed on its own domain.
  adminOnly: parseBoolean(process.env.NEXT_PUBLIC_ADMIN_ONLY, false),
  // Optional: enable the native Costs & model pricing admin section; off by default.
  adminCostsEnabled: parseBoolean(process.env.NEXT_PUBLIC_ADMIN_COSTS_ENABLED, false),
  // The customer website that an admin-only deployment links back to; blank hides those links.
  websiteUrl: normalizeOrigin(process.env.NEXT_PUBLIC_WEBSITE_URL, ""),
  apiBaseUrl: normalizeOrigin(process.env.NEXT_PUBLIC_API_BASE_URL, "http://localhost:8080/api/v1"),
  authEmailConfigured: process.env.NEXT_PUBLIC_AUTH_EMAIL_ENABLED !== undefined,
  authEmailEnabled: parseBoolean(process.env.NEXT_PUBLIC_AUTH_EMAIL_ENABLED, true),
  authOAuthProvidersConfigured: process.env.NEXT_PUBLIC_AUTH_OAUTH_PROVIDERS !== undefined,
  authOAuthProviders: parseOAuthProviders(process.env.NEXT_PUBLIC_AUTH_OAUTH_PROVIDERS),
  analyticsMeasurementId: (process.env.NEXT_PUBLIC_GA4_MEASUREMENT_ID || "").trim(),
  crispWebsiteId: (process.env.NEXT_PUBLIC_CRISP_WEBSITE_ID || "").trim(),
  supportEmail: (process.env.NEXT_PUBLIC_SUPPORT_EMAIL || "").trim(),
  supportURL: (process.env.NEXT_PUBLIC_SUPPORT_URL || "").trim(),
  defaultPlan: (process.env.NEXT_PUBLIC_DEFAULT_PLAN || "pro").trim(),
  defaultInterval: (process.env.NEXT_PUBLIC_DEFAULT_INTERVAL || "monthly").trim(),
  defaultCreditsQuantity: parsePositiveInt(process.env.NEXT_PUBLIC_DEFAULT_CREDITS_QUANTITY, 1),
  stripeSuccessPath: normalizePath(process.env.NEXT_PUBLIC_STRIPE_SUCCESS_PATH, "/billing?checkout=success"),
  stripeCancelPath: normalizePath(process.env.NEXT_PUBLIC_STRIPE_CANCEL_PATH, "/billing?checkout=cancelled")
};

export function apiUrl(path: string): string {
  const suffix = path.startsWith("/") ? path : `/${path}`;
  return `${appEnv.apiBaseUrl}${suffix}`;
}

export function appUrl(path: string): string {
  const suffix = path.startsWith("/") ? path : `/${path}`;
  return `${appEnv.appUrl}${suffix}`;
}
