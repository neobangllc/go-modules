// NEXT_PUBLIC_ADMIN_ONLY (lib/env.ts) deploys only the administrator console, at the root of its own
// domain: /users serves the console's /admin/users, old /admin links redirect to the root, the public
// and customer pages are unreachable and nothing is indexed. Read here because routing is fixed at build.
const adminOnly = ["1", "true", "yes", "on"].includes((process.env.NEXT_PUBLIC_ADMIN_ONLY || "").trim().toLowerCase());

/** @type {import('next').NextConfig} */
const nextConfig = {
  reactStrictMode: true,
  async redirects() {
    if (adminOnly) {
      return [
        { source: "/admin", destination: "/", permanent: false },
        { source: "/admin/:path*", destination: "/:path*", permanent: false }
      ];
    }
    return [
      ...["/notes", "/files"].map(source => ({ source, destination: "/account", permanent: false })),
      ...["/examples/notes-to-markdown", "/examples/private-image-upload"].flatMap(source => [
        { source, destination: "/examples", permanent: false },
        { source: `/zh${source}`, destination: "/zh/examples", permanent: false }
      ])
    ];
  },
  async rewrites() {
    if (!adminOnly) return [];
    // Before the file system, so the console takes every page path. Next.js internals, the API and
    // root files with an extension (robots.txt, favicon.ico) are left alone.
    return {
      beforeFiles: [
        { source: "/", destination: "/admin" },
        { source: "/:first((?!(?:_next|admin|api)(?:/|$))(?!__next)[^/.]+)/:rest*", destination: "/admin/:first/:rest*" }
      ]
    };
  },
  async headers() {
    return [
      {
        source: "/(.*)",
        headers: [
          { key: "X-Content-Type-Options", value: "nosniff" },
          { key: "X-Frame-Options", value: "DENY" },
          { key: "Referrer-Policy", value: "strict-origin-when-cross-origin" },
          { key: "Permissions-Policy", value: "camera=(), microphone=(), geolocation=()" },
          ...(adminOnly ? [{ key: "X-Robots-Tag", value: "noindex, nofollow" }] : [])
        ]
      },
      ...["account", "dashboard", "billing", "referrals", "credits", "files", "notes", "admin", "login", "invite", "oauth", "api"].map(segment => ({
        source: `/${segment}/:path*`,
        headers: [{ key: "X-Robots-Tag", value: "noindex, nofollow" }]
      }))
    ];
  }
};

export default nextConfig;
