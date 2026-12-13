import assert from "node:assert/strict";
import { test } from "node:test";
import { activeAdminSection, adminHref, adminNavigationGroupsFor, adminPrimarySection, adminSectionHref, adminSections, websiteHref } from "../lib/admin-navigation";
import { isWorkspacePath, workspaceNavItems } from "../lib/workspace";

test("administrator sections belong to a separate route space from the customer workspace", () => {
  for (const section of adminSections) {
    const path = adminSectionHref(section);
    assert.match(path, /^\/admin(?:\/|$)/);
    assert.equal(activeAdminSection(path), section);
    assert.equal(isWorkspacePath(path), false);
    assert.equal(workspaceNavItems.some((item) => item.href === path), false);
  }
  for (const path of ["/account", "/billing", "/referrals", "/credits"]) {
    assert.equal(activeAdminSection(path), null);
    assert.equal(isWorkspacePath(path), true);
  }
});

test("admin navigation accepts known sections only and handles query strings", () => {
  assert.equal(activeAdminSection("/admin/credits?user_id=customer#form"), "credits");
  assert.equal(activeAdminSection("/admin/integrations"), "integrations");
  assert.equal(activeAdminSection("/admin/"), "overview");
  for (const path of ["/administrator", "/admin/settings/extra", "/admin/unknown", "//admin", "/"]) assert.equal(activeAdminSection(path), null);
});

test("admin navigation has five primary destinations and retains legacy route recognition", async () => {
  const { adminNavigationGroups, adminSectionDescriptions } = await import("../lib/admin-navigation");
  const grouped = adminNavigationGroups.flatMap(group => group.sections);
  assert.equal(new Set(grouped).size,5);
 assert.deepEqual(grouped,["overview","users","articles","settings","audit"]);
 const {adminPrimarySection}=await import("../lib/admin-navigation");
 for(const section of adminSections)assert.ok(grouped.includes(adminPrimarySection(section)!));
  for (const group of adminNavigationGroups) assert.ok(group.label.en && group.label.zh);
  for (const section of adminSections) assert.ok(adminSectionDescriptions[section].en && adminSectionDescriptions[section].zh);
});

test("an admin-only deployment serves the console at the root and still recognizes old /admin links", () => {
  assert.equal(adminHref("", true), "/");
  assert.equal(adminHref("/users?view=payments", true), "/users?view=payments");
  assert.equal(adminHref("/articles/12", false), "/admin/articles/12");
  for (const section of adminSections) {
    const path = adminSectionHref(section, true);
    assert.doesNotMatch(path, /^\/admin(?:\/|$)/);
    assert.equal(activeAdminSection(path, true), section);
    assert.equal(activeAdminSection(adminSectionHref(section, false), true), section);
  }
  assert.equal(adminSectionHref("overview", true), "/");
  assert.equal(activeAdminSection("/articles/new", true), "articles");
  assert.equal(activeAdminSection("/admin/articles/new", true), "articles");
  assert.equal(activeAdminSection("/users?view=payments#list", true), "users");
  for (const path of ["/account", "/pricing", "/articles", "/settings/extra", "/administrator"]) {
    assert.equal(activeAdminSection(path, true), path === "/articles" ? "articles" : null);
  }
});

test("links from the console to the customer website follow the deployment", () => {
  assert.equal(websiteHref("/account", false, ""), "/account");
  assert.equal(websiteHref("/", true, "https://www.example.com"), "https://www.example.com");
  assert.equal(websiteHref("/docs/admin", true, "https://www.example.com"), "https://www.example.com/docs/admin");
  assert.equal(websiteHref("/account", true, ""), null);
});

test("costs navigation entry appears only when NEXT_PUBLIC_ADMIN_COSTS_ENABLED is enabled", () => {
  const disabledSections = adminNavigationGroupsFor(false).flatMap((group) => group.sections);
  const enabledSections = adminNavigationGroupsFor(true).flatMap((group) => group.sections);
  assert.deepEqual(disabledSections, ["overview", "users", "articles", "settings", "audit"]);
  assert.deepEqual(enabledSections, ["overview", "users", "articles", "costs", "settings", "audit"]);
  assert.equal(adminPrimarySection("costs", false), "overview");
  assert.equal(adminPrimarySection("costs", true), "costs");
  assert.equal(adminSectionHref("costs", false), "/admin/costs");
  assert.equal(adminSectionHref("costs", true), "/costs");
  assert.equal(activeAdminSection("/admin/costs", false), "costs");
  assert.equal(activeAdminSection("/costs", true), "costs");
});
