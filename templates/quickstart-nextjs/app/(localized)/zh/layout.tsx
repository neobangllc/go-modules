import { SitePresentationProvider } from "@/components/site-presentation";
import { NavigationData } from "@/components/navigation-data";
import { websitePresentation } from "@/lib/public-content";
import type { Metadata } from "next";
import "@fontsource-variable/manrope";
import "@fontsource-variable/newsreader";
import { appEnv } from "@/lib/env";
import { SiteExtensions } from "@/components/site-extensions";
import { LocaleProvider } from "@/lib/i18n";
import { siteOrigin } from "@/lib/seo";
import "../../globals.css";

export const revalidate = 30;
export const metadata: Metadata = {
  metadataBase: new URL(siteOrigin),
  applicationName: appEnv.appName
};

export default async function RootLayout({ children }: { children: React.ReactNode }) {
  const presentation=await websitePresentation();
  return (
    <html lang="zh-CN" data-scroll-behavior="smooth" suppressHydrationWarning>
      <body>
        <SitePresentationProvider value={presentation}><NavigationData locales={["zh"]}><LocaleProvider initialLocale="zh">{children}<SiteExtensions /></LocaleProvider></NavigationData></SitePresentationProvider>
      </body>
    </html>
  );
}
