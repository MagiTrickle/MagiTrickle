import { expect, test, type Page } from "@playwright/test";

async function setup(page: Page) {
  let settings = { interfacePriorities: ["wg0", "nwg0"] };
  let reject = false;
  await page.route("**/api/v1/**", async (route) => {
    const path = new URL(route.request().url()).pathname;
    if (path.endsWith("/auth")) return route.fulfill({ json: { enabled: false } });
    if (path.endsWith("/interfaces"))
      return route.fulfill({
        json: { interfaces: [{ id: "wg0" }, { id: "nwg0" }, { id: "eth0" }, { id: "blackhole" }] },
      });
    if (path.endsWith("/settings")) {
      if (route.request().method() === "PUT") {
        if (reject) return route.fulfill({ status: 500, json: { error: "save failed" } });
        settings = route.request().postDataJSON();
      }
      return route.fulfill({ json: settings });
    }
    return route.fulfill({ json: { groups: [], subscriptions: [] } });
  });
  await page.goto("/");
  await page.getByRole("tab", { name: "Settings", exact: true }).click();
  await expect(page.getByRole("heading", { name: "Interface priorities" })).toBeVisible();
  return {
    get settings() {
      return settings;
    },
    failSave() {
      reject = true;
    },
  };
}

test("edits, saves and reloads interface priorities with blackhole always last", async ({
  page,
}) => {
  const state = await setup(page);
  await page.getByRole("button", { name: "Move down wg0", exact: true }).click();
  await page.getByRole("button", { name: "Interface to add", exact: true }).click();
  await page.getByRole("option", { name: "eth0", exact: true }).click();
  await page.getByRole("button", { name: "Add interface", exact: true }).click();
  await page.getByRole("button", { name: "Save settings", exact: true }).click();
  await expect(page.getByRole("button", { name: "Save settings", exact: true })).toBeDisabled();
  expect(state.settings.interfacePriorities).toEqual(["nwg0", "wg0", "eth0"]);
  await page.reload();
  await expect(page.locator("fieldset li").last()).toContainText("blackhole");
  await expect(page.locator("fieldset li").first()).toContainText("nwg0");
});

test("keeps unsaved changes after save failure and supports reset", async ({ page }) => {
  const state = await setup(page);
  state.failSave();
  await page.getByRole("button", { name: "Remove nwg0", exact: true }).click();
  await page.getByRole("button", { name: "Save settings", exact: true }).click();
  await expect(page.getByRole("button", { name: "Save settings", exact: true })).toBeEnabled();
  await expect(page.locator("fieldset li")).toHaveCount(2);
  await page.getByRole("button", { name: "Reset changes", exact: true }).click();
  await expect(page.locator("fieldset li")).toHaveCount(3);
  expect(state.settings.interfacePriorities).toEqual(["wg0", "nwg0"]);
});
