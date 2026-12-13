import { redirect, notFound } from "next/navigation";
import AdminConsoleEntry from "@/components/admin-console-entry";
import { adminHref, adminSections, type AdminSection } from "@/lib/admin-navigation";
import { appEnv } from "@/lib/env";
const sections: readonly string[] = adminSections.filter((section) => section !== "overview");
export function generateStaticParams() {
  return sections.filter((section) => section !== "costs" || appEnv.adminCostsEnabled).map((section) => ({ section }));
}
export default async function AdminSectionPage({ params }: { params: Promise<{ section: string }> }) {
  const { section } = await params;
  if (!sections.includes(section)) notFound();
  if (section === "costs" && !appEnv.adminCostsEnabled) notFound();
  if (section==="orders")redirect(adminHref("/users?view=payments"));
  if (section==="referrals")redirect(adminHref("/users?view=invitations"));
  if (section==="subscriptions"||section==="credits")redirect(adminHref("/users"));
  if (section==="integrations")redirect(adminHref("/settings"));
  return <AdminConsoleEntry section={section as AdminSection} />;
}
