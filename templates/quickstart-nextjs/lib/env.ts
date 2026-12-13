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

export const adminExtraLinkIcons = [
  "account", "billing", "credits", "notes", "files", "referrals", "arrow",
  "chevron", "close", "logout", "menu", "ai", "overview", "settings",
  "integrations", "audit", "refresh"
] as const;
export type AdminExtraLinkIcon = typeof adminExtraLinkIcons[number];
export type AdminExtraLink = {
  label: { en: string; zh: string };
  href: string;
  icon: AdminExtraLinkIcon;
};

const adminExtraLinkIconSet = new Set<string>(adminExtraLinkIcons);

function hasControlChars(value: string): boolean {
  for (let i = 0; i < value.length; i++) {
    const code = value.charCodeAt(i);
    if (code <= 0x1f || code === 0x7f) {
      return true;
    }
  }
  return false;
}

function isAllowedExtraLinkUrl(url: URL): boolean {
  if (url.username || url.password || !url.hostname) {
    return false;
  }
  if (url.protocol === "https:") {
    return true;
  }
  return url.protocol === "http:" && (url.hostname === "localhost" || url.hostname === "127.0.0.1");
}

function resolveAdminExtraLinkHref(rawHref: string, websiteUrl: string): string | null {
  const href = rawHref.trim();
  if (!href || hasControlChars(href) || href.includes("\\") || href.startsWith("//")) {
    return null;
  }
  let candidate = href;
  if (href.startsWith("/")) {
    const base = normalizeOrigin(websiteUrl, "");
    if (!base || hasControlChars(base) || base.includes("\\")) {
      return null;
    }
    candidate = `${base}${href}`;
  }
  try {
    const parsed = new URL(candidate);
    return isAllowedExtraLinkUrl(parsed) ? parsed.toString() : null;
  } catch {
    return null;
  }
}

export function parseAdminExtraLinks(value: string | undefined, websiteUrl = ""): AdminExtraLink[] {
  const raw = value?.trim();
  if (!raw) {
    return [];
  }
  let parsed: unknown;
  try {
    parsed = JSON.parse(raw);
  } catch {
    return [];
  }
  if (!Array.isArray(parsed)) {
    return [];
  }

  const links: AdminExtraLink[] = [];
  const seen = new Set<string>();
  for (const item of parsed) {
    if (!item || typeof item !== "object" || Array.isArray(item)) {
      continue;
    }
    const record = item as Record<string, unknown>;
    const rawEn = typeof record.label_en === "string" ? record.label_en.trim() : "";
    const rawZh = typeof record.label_zh === "string" ? record.label_zh.trim() : "";
    if ((!rawEn && !rawZh) || hasControlChars(rawEn) || hasControlChars(rawZh)) {
      continue;
    }
    if (typeof record.href !== "string") {
      continue;
    }
    const href = resolveAdminExtraLinkHref(record.href, websiteUrl);
    if (!href || seen.has(href)) {
      continue;
    }
    seen.add(href);
    const rawIcon = typeof record.icon === "string" ? record.icon.trim().toLowerCase() : "";
    const icon: AdminExtraLinkIcon = adminExtraLinkIconSet.has(rawIcon) ? (rawIcon as AdminExtraLinkIcon) : "arrow";
    links.push({
      label: { en: rawEn || rawZh, zh: rawZh || rawEn },
      href,
      icon
    });
  }
  return links;
}

function parseOAuthProviders(value: string | undefined): OAuthProvider[] {
  const raw = value || "";
  return Array.from(new Set(
    raw
      .split(",")
      .map((provider) => provider.trim().toLowerCase())
      .filter((provider): provider is OAuthProvider => provider === "google" || provider === "github")
  ));
}

const websiteUrl = normalizeOrigin(process.env.NEXT_PUBLIC_WEBSITE_URL, "");

export const appEnv = {
  apiConfigured: Boolean(process.env.NEXT_PUBLIC_API_BASE_URL?.trim()),
  appName: process.env.NEXT_PUBLIC_APP_NAME?.trim() || siteConfig.brand.name,
  // Presentation only. Actual test/live payments are controlled by backend Stripe credentials.
  demoMode: parseBoolean(process.env.NEXT_PUBLIC_DEMO_MODE, true),
  appUrl: normalizeOrigin(process.env.NEXT_PUBLIC_APP_URL, "http://localhost:3000"),
  // Serve only the administrator console, at the site root, for an admin deployed on its own domain.
  adminOnly: parseBoolean(process.env.NEXT_PUBLIC_ADMIN_ONLY, false),
  // The customer website that an admin-only deployment links back to; blank hides those links.
  websiteUrl,
  // Optional external links shown in a separate sidebar group in the admin console.
  adminExtraLinks: parseAdminExtraLinks(process.env.NEXT_PUBLIC_ADMIN_EXTRA_LINKS, websiteUrl),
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
