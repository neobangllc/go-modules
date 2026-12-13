import { appEnv } from "./env";

export const adminSections = ["overview", "users", "articles", "costs", "orders", "subscriptions", "referrals", "credits", "settings", "integrations", "audit"] as const;
export type AdminSection = typeof adminSections[number];
type Copy = { en: string; zh: string };

export const adminSectionNames: Record<AdminSection, Copy> = {
  overview: { en: "Overview", zh: "运营概览" },
  users: { en: "Users", zh: "用户管理" },
 articles: {en:"Content",zh:"内容管理"},
  costs: { en: "Costs", zh: "成本明细" },
  orders: { en: "Payments", zh: "支付记录" },
  subscriptions: { en: "Subscriptions", zh: "订阅管理" },
  referrals: { en: "Referrals", zh: "推荐奖励" },
  credits: { en: "Credit history", zh: "积分流水" },
  settings: { en: "Site settings", zh: "网站设置" },
  integrations: { en: "Integrations", zh: "服务集成" },
  audit: { en: "Audit log", zh: "审计日志" }
};

export const adminSectionDescriptions: Record<AdminSection, Copy> = {
  articles: {en:"Edit homepage, section introductions and articles. Publish each language separately.",zh:"管理首页、栏目介绍与文章，按语言分别发布。"},
  costs: { en: "Track model and data-source costs by account, conversation, report and monitor, and configure model pricing.", zh: "按账户、对话、报告与监控查看模型及数据源成本，并配置模型单价。" },
  overview: { en: "Track daily acquisition, payments and customer conversion.", zh: "查看每日注册、邀请、支付和用户转化趋势。" },
  users: { en: "Manage customers, memberships, payments and invitations.", zh: "管理用户、会员级别、支付与邀请记录。" },
  orders: { en: "Review payments, amounts and their live or test environment.", zh: "查看支付结果、实际金额及所属的正式或测试环境。" },
  subscriptions: { en: "Review customer plans, subscription states and billing periods.", zh: "查看用户套餐、订阅状态与计费周期。" },
  referrals: { en: "Track invitations, activation and recorded referral rewards.", zh: "查看邀请归因、激活状态与已记录的推荐奖励。" },
  credits: { en: "Review credit transactions, grant credits or return a recorded consumption.", zh: "查询积分流水，按需发放积分或退回已记录的消费。" },
  settings: { en: "Manage your website name, logo, support contacts, email sender, navigation and footer.", zh: "管理网站名称、Logo、支持渠道、发件资料，以及导航与页脚。" },
  integrations: { en: "Connect email and payment services. Saved changes require an API restart to take effect.", zh: "管理邮件与支付服务。保存配置后，需要重启后端服务使其生效。" },
  audit: { en: "Review administrator actions, affected resources and recorded outcomes.", zh: "查询管理员操作、关联资源与处理结果。" }
};

export const adminNavigationGroups: ReadonlyArray<{ id: string; label: Copy; sections: readonly AdminSection[] }> = [
 {id:"management",label:{en:"Administration",zh:"网站管理"},sections:["overview","users","articles","settings","audit"]}
];
export function adminNavigationGroupsFor(costsEnabled = appEnv.adminCostsEnabled): ReadonlyArray<{ id: string; label: Copy; sections: readonly AdminSection[] }> {
  if (!costsEnabled) return adminNavigationGroups;
  return [{ id: "management", label: { en: "Administration", zh: "网站管理" }, sections: ["overview", "users", "articles", "costs", "settings", "audit"] }];
}
export const adminPrimarySection = (section: AdminSection | null, costsEnabled = appEnv.adminCostsEnabled): AdminSection | null =>
  section && ["orders", "subscriptions", "referrals", "credits"].includes(section) ? "users"
    : section === "integrations" ? "settings"
    : section === "costs" ? (costsEnabled ? "costs" : "overview")
    : section;

export const adminSectionIcons = {
  articles: "notes", costs: "billing", overview: "overview", users: "account", orders: "billing", subscriptions: "billing", referrals: "referrals",
  credits: "credits", settings: "settings", integrations: "integrations", audit: "audit"
} as const;

/** A console URL. `path` is relative to the console ("", "/users?view=payments", "/articles/12"):
 * under /admin on the full site, at the root of an admin-only deployment (NEXT_PUBLIC_ADMIN_ONLY). */
export function adminHref(path = "", adminOnly = appEnv.adminOnly): string {
  return `${adminOnly ? "" : "/admin"}${path}` || "/";
}

export function adminSectionHref(section: AdminSection, adminOnly = appEnv.adminOnly): string {
  return adminHref(section === "overview" ? "" : `/${section}`, adminOnly);
}

export function activeAdminSection(pathname: string, adminOnly = appEnv.adminOnly): AdminSection | null {
  let path = pathname.split(/[?#]/, 1)[0].replace(/\/$/, "") || "/";
  // An admin-only deployment redirects /admin/* to the root; accept both while that happens.
  if (adminOnly) path = path.replace(/^\/admin(?=\/|$)/, "") || "/";
  if (new RegExp(`^${adminOnly ? "" : "/admin"}/articles/[^/]+$`).test(path)) return "articles";
  return adminSections.find((section) => adminSectionHref(section, adminOnly) === path) ?? null;
}

/** A link from the console to the customer website. An admin-only deployment points at
 * NEXT_PUBLIC_WEBSITE_URL and returns null without it, so the link is hidden. */
export function websiteHref(path: string, adminOnly = appEnv.adminOnly, websiteUrl = appEnv.websiteUrl): string | null {
  if (!adminOnly) return path;
  return websiteUrl ? `${websiteUrl}${path === "/" ? "" : path}` : null;
}
