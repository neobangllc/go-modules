import type { MetadataRoute } from "next";
import { appEnv } from "@/lib/env";
import { canonicalURL } from "@/lib/seo";

export default function robots(): MetadataRoute.Robots {
  // An admin-only deployment has nothing to list; every response carries noindex (next.config.mjs).
  if (appEnv.adminOnly) return { rules: { userAgent: "*", allow: "/" } };
  return {
    // Workspace HTML must remain crawlable so robots can read its noindex metadata.
    // Authentication still controls access to all account data independently.
    rules: { userAgent: "*", allow: "/", disallow: ["/api", "/*?*ref=", "/*?*token=", "/*?*code=", "/*?*checkout="] },
    sitemap: canonicalURL("/sitemap.xml")
  };
}
