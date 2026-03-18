import fs from "fs";
import path from "path";
import { expect, test } from "@playwright/test";

const EXISTING_GROUP = {
  id: "deadbeef",
  name: "Existing Group",
  rules: [],
  color: "#654321",
  enable: true,
  interface: "",
};

const EXISTING_SUBSCRIPTION = {
  id: "feedface",
  name: "Existing Subscription",
  url: "https://example.com/existing.txt",
  rules: [],
  enable: true,
  interface: "",
  last_update: 0,
  interval: 86400,
};

function writeFixture(fileName: string, data: unknown) {
  const testDir = "tests/e2e/fixtures";
  if (!fs.existsSync(testDir)) fs.mkdirSync(testDir, { recursive: true });

  const filePath = path.join(testDir, fileName);
  fs.writeFileSync(filePath, JSON.stringify(data));
  return filePath;
}

test.describe("Subscriptions Import/Export", () => {
  test.beforeEach(async ({ page }) => {
    await page.addInitScript(() => {
      localStorage.setItem("active_tab", JSON.stringify({ value: "subscriptions" }));
    });

    await page.route("**/auth", async (route) => route.fulfill({ json: { enabled: false } }));
    await page.route("**/groups?with_rules=true", async (route) =>
      route.fulfill({ json: { groups: [EXISTING_GROUP] } }),
    );
    await page.route("**/subscriptions", async (route) =>
      route.fulfill({ json: { subscriptions: [EXISTING_SUBSCRIPTION] } }),
    );
    await page.route("**/interfaces", async (route) => route.fulfill({ json: { interfaces: [] } }));

    await page.goto("/");
  });

  test("should export one config file with groups and subscriptions", async ({ page }) => {
    const activeContent = page.locator('[data-tabs-content][data-state="active"]');

    await page.evaluate(() => {
      localStorage.removeItem("groups_config_snapshot");
    });

    const downloadPromise = page.waitForEvent("download");
    await activeContent
      .locator('.subscription-controls-actions [data-value="Export Config"] button')
      .click();

    const download = await downloadPromise;
    expect(download.suggestedFilename()).toBe("config.mtrickle");

    const downloadPath = await download.path();
    const payload = JSON.parse(fs.readFileSync(downloadPath!, "utf8"));

    expect(payload.groups).toHaveLength(1);
    expect(payload.subscriptions).toHaveLength(1);
    expect(payload.groups[0].name).toBe("Existing Group");
    expect(payload.subscriptions[0].name).toBe("Existing Subscription");
  });

  test("should import subscriptions from a combined config dialog", async ({ page }) => {
    const filePath = writeFixture("subscriptions-config.mtrickle", {
      groups: [EXISTING_GROUP],
      subscriptions: [
        {
          id: "12345678",
          name: "Imported Subscription",
          url: "https://example.com/rules.txt",
          rules: [],
          enable: true,
          interface: "",
          last_update: 0,
          interval: 86400,
        },
      ],
    });

    const activeContent = page.locator('[data-tabs-content][data-state="active"]');

    const fileChooserPromise = page.waitForEvent("filechooser");
    await activeContent
      .locator('.subscription-controls-actions [data-value="Import Config"] button')
      .click();

    const fileChooser = await fileChooserPromise;
    await fileChooser.setFiles(filePath);

    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await expect(dialog.getByRole("tab", { name: "Groups" })).toBeVisible();
    await expect(dialog.getByRole("tab", { name: "Subscriptions" })).toBeVisible();
    await expect(dialog.getByText("Imported Subscription")).toBeVisible();

    await dialog.getByRole("button", { name: "All", exact: true }).click();
    await dialog.getByRole("button", { name: "Import" }).click();

    await expect(activeContent.locator(".subscription-wrapper")).toHaveCount(2);
    await expect(activeContent.locator("input.subscription-name").first()).toHaveValue(
      "Imported Subscription",
    );
  });

  test("should open import dialog even when imported subscriptions have duplicate ids", async ({
    page,
  }) => {
    const filePath = writeFixture("duplicate-ids-config.mtrickle", {
      subscriptions: [
        {
          id: "b91ea0c4",
          name: "Imported Subscription A",
          url: "https://example.com/a.txt",
          rules: [],
          enable: true,
          interface: "",
          last_update: 0,
          interval: 86400,
        },
        {
          id: "b91ea0c4",
          name: "Imported Subscription B",
          url: "https://example.com/b.txt",
          rules: [],
          enable: true,
          interface: "",
          last_update: 0,
          interval: 86400,
        },
      ],
    });

    const activeContent = page.locator('[data-tabs-content][data-state="active"]');

    const fileChooserPromise = page.waitForEvent("filechooser");
    await activeContent
      .locator('.subscription-controls-actions [data-value="Import Config"] button')
      .click();

    const fileChooser = await fileChooserPromise;
    await fileChooser.setFiles(filePath);

    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText("Imported Subscription A")).toBeVisible();
    await expect(dialog.getByText("Imported Subscription B")).toBeVisible();
  });

  test("should import groups from the same combined config dialog", async ({ page }) => {
    const filePath = writeFixture("mixed-config.mtrickle", {
      groups: [
        {
          id: "87654321",
          name: "Imported Group",
          rules: [],
          color: "#123456",
          enable: true,
          interface: "",
        },
      ],
      subscriptions: [EXISTING_SUBSCRIPTION],
    });

    const activeContent = page.locator('[data-tabs-content][data-state="active"]');

    const fileChooserPromise = page.waitForEvent("filechooser");
    await activeContent
      .locator('.subscription-controls-actions [data-value="Import Config"] button')
      .click();

    const fileChooser = await fileChooserPromise;
    await fileChooser.setFiles(filePath);

    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await dialog.getByRole("tab", { name: "Groups" }).click();
    await expect(dialog.getByText("Imported Group")).toBeVisible();

    await dialog.getByRole("button", { name: "All", exact: true }).click();
    await dialog.getByRole("button", { name: "Import" }).click();

    await page.locator("nav").getByRole("tab", { name: "Groups", exact: true }).click();

    const groupsContent = page.locator('[data-tabs-content][data-state="active"]');
    await expect(groupsContent.locator(".group-wrapper")).toHaveCount(2);
    await expect(groupsContent.locator("input.group-name").first()).toHaveValue("Imported Group");
  });
});
