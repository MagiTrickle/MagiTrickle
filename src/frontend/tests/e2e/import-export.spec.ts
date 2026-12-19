import fs from "fs";
import { expect, test } from "@playwright/test";

import { GroupsPage } from "./pages/GroupsPage";

const sampleSubscription = {
  id: "a1b2c3d4",
  name: "Blocklist",
  interface: "eth0",
  fetchInterface: "wlan0",
  enable: true,
  url: "https://example.com/list.txt",
  lastUpdate: 1700000000,
  interval: 86400,
  rules: [{ enable: true, id: "11223344", rule: "ads.example.com", type: "domain" }],
};

test.describe("Import/Export", () => {
  let groupsPage: GroupsPage;

  test.beforeEach(async ({ page }) => {
    groupsPage = new GroupsPage(page);
    await page.route("**/auth", async (route) => route.fulfill({ json: { enabled: false } }));
    await page.route("**/groups?with_rules=true", async (route) =>
      route.fulfill({ json: { groups: [] } }),
    );
    await page.route("**/subscriptions", async (route) =>
      route.fulfill({ json: { subscriptions: [sampleSubscription] } }),
    );
    await page.route("**/interfaces", async (route) =>
      route.fulfill({ json: { interfaces: [{ id: "eth0" }, { id: "wlan0" }] } }),
    );
    await groupsPage.goto();
  });

  test("should export config with groups and subscriptions metadata without rules", async ({
    page,
  }) => {
    await groupsPage.createGroup();

    const downloadPromise = page.waitForEvent("download");
    await page.locator(".group-controls-actions button").nth(2).click();

    const download = await downloadPromise;
    expect(download.suggestedFilename()).toBe("config.mtrickle");

    const filePath = await download.path();
    expect(filePath).toBeTruthy();
    const exported = JSON.parse(fs.readFileSync(filePath!, "utf-8"));
    expect(exported.groups).toHaveLength(1);
    expect(exported.groups[0].rules).toEqual([]);
    expect(exported.subscriptions).toEqual([
      {
        id: sampleSubscription.id,
        name: sampleSubscription.name,
        interface: sampleSubscription.interface,
        fetchInterface: sampleSubscription.fetchInterface,
        enable: sampleSubscription.enable,
        url: sampleSubscription.url,
        interval: sampleSubscription.interval,
      },
    ]);
  });

  test("should import config and fetch subscription rules", async ({ page }, testInfo) => {
    const fetchRequests: URL[] = [];
    await page.route("**/subscriptions/rules?*", async (route) => {
      fetchRequests.push(new URL(route.request().url()));
      await route.fulfill({
        json: {
          rules: [{ enable: true, id: "55667788", rule: "fetched.example.com", type: "domain" }],
        },
      });
    });

    const configData = {
      groups: [
        {
          id: "12345678",
          name: "Imported Group",
          rules: [],
          color: "#123456",
          enable: true,
          interface: "",
        },
      ],
      subscriptions: [
        {
          id: "87654321",
          name: "Imported Sub",
          interface: "eth0",
          fetchInterface: "wlan0",
          enable: true,
          url: "https://imported.example/list.txt",
          interval: 21600,
        },
      ],
    };
    const filePath = testInfo.outputPath("config.mtrickle");
    fs.writeFileSync(filePath, JSON.stringify(configData));

    const fileChooserPromise = page.waitForEvent("filechooser");
    await page.locator(".group-controls-actions button").nth(1).click();

    const fileChooser = await fileChooserPromise;
    await fileChooser.setFiles(filePath);

    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await expect(dialog.getByText("Imported Group")).toBeVisible();
    await expect(dialog.getByText("Imported Sub")).toBeVisible();
    await expect(dialog.getByText("https://imported.example/list.txt")).toBeVisible();

    await dialog.getByRole("button", { name: "All", exact: true }).click();
    await dialog.getByRole("button", { name: "Import" }).click();

    await expect(page.locator(".group-wrapper")).toHaveCount(1);
    await expect(page.locator("input.group-name")).toHaveValue("Imported Group");
    expect(fetchRequests).toHaveLength(1);
    expect(fetchRequests[0].searchParams.get("url")).toBe("https://imported.example/list.txt");
    expect(fetchRequests[0].searchParams.get("fetchInterface")).toBe("wlan0");

    await page.getByRole("tab", { name: "Subscriptions" }).click();
    await expect(page.locator(".subscription-panel")).toHaveCount(2);
    await expect(page.locator("input.subscription-name").first()).toHaveValue("Imported Sub");
    await expect(page.locator(".subscription-url-input").first()).toHaveValue(
      "https://imported.example/list.txt",
    );
    await expect(page.locator(".subscription-rule").first()).toBeHidden();
    await page.locator(".subscription-panel").first().locator("[data-collapsible-trigger]").click();
    await expect(page.locator(".subscription-rule").first()).toBeVisible();
    await expect(page.locator(".subscription-rule").first()).toContainText("fetched.example.com");
    await expect(page.locator("#save-subscriptions")).not.toHaveClass(/inactive/);
  });

  test("should export from subscriptions tab and save both tabs together", async ({
    page,
  }, testInfo) => {
    let savedGroups: unknown = null;
    let savedSubscriptions: unknown = null;
    await page.route("**/groups?save=true", async (route) => {
      savedGroups = route.request().postDataJSON();
      await route.fulfill({ json: { status: "ok" } });
    });
    await page.route("**/subscriptions", async (route) => {
      if (route.request().method() === "PUT") {
        savedSubscriptions = route.request().postDataJSON();
        await route.fulfill({ json: { status: "ok" } });
        return;
      }
      await route.fulfill({ json: { subscriptions: [sampleSubscription] } });
    });
    await page.route("**/subscriptions/rules?*", async (route) =>
      route.fulfill({
        json: {
          rules: [{ enable: true, id: "55667788", rule: "fetched.example.com", type: "domain" }],
        },
      }),
    );

    await page.getByRole("tab", { name: "Subscriptions" }).click();

    const downloadPromise = page.waitForEvent("download");
    await page.locator(".subscription-controls-actions button").nth(2).click();
    const download = await downloadPromise;
    expect(download.suggestedFilename()).toBe("config.mtrickle");

    const filePath = testInfo.outputPath("combined.mtrickle");
    fs.writeFileSync(
      filePath,
      JSON.stringify({
        groups: [
          {
            id: "12345678",
            name: "Combined Group",
            rules: [],
            color: "#123456",
            enable: true,
            interface: "",
          },
        ],
        subscriptions: [
          {
            id: "87654321",
            name: "Combined Sub",
            interface: "eth0",
            fetchInterface: "",
            enable: true,
            url: "https://combined.example/list.txt",
            interval: 86400,
          },
        ],
      }),
    );

    const fileChooserPromise = page.waitForEvent("filechooser");
    await page.locator(".subscription-controls-actions button").nth(1).click();
    await (await fileChooserPromise).setFiles(filePath);
    await page.getByRole("dialog").getByRole("button", { name: "Import" }).click();

    await expect(page.locator("#save-subscriptions")).not.toHaveClass(/inactive/);
    await page.locator("#save-subscriptions").click();

    await expect(page.getByText("Saved")).toBeVisible();
    expect(savedGroups).toBeTruthy();
    expect(savedSubscriptions).toBeTruthy();
    await expect(page.locator("#save-subscriptions")).toHaveClass(/inactive/);
  });

  test("should block save when other tab has validation errors", async ({ page }, testInfo) => {
    await page.route("**/subscriptions/rules?*", async (route) =>
      route.fulfill({ json: { rules: [] } }),
    );

    const filePath = testInfo.outputPath("duplicate-sub.mtrickle");
    fs.writeFileSync(
      filePath,
      JSON.stringify({
        groups: [
          {
            id: "12345678",
            name: "Valid Group",
            rules: [],
            color: "#123456",
            enable: true,
            interface: "",
          },
        ],
        subscriptions: [
          {
            id: "87654321",
            name: "Duplicate Sub",
            interface: "eth0",
            fetchInterface: "",
            enable: true,
            url: sampleSubscription.url,
            interval: 86400,
          },
        ],
      }),
    );

    const fileChooserPromise = page.waitForEvent("filechooser");
    await page.locator(".group-controls-actions button").nth(1).click();
    await (await fileChooserPromise).setFiles(filePath);
    await page.getByRole("dialog").getByRole("button", { name: "Import" }).click();

    await expect(page.locator("#save-changes")).toHaveClass(/inactive/);
    await page.locator(".group-controls-actions [data-value]").first().hover();
    await expect(page.locator("#global-tooltip")).toHaveText("Subscription already exists");
  });

  test("should keep existing subscriptions when replacing groups from a legacy config", async ({
    page,
  }, testInfo) => {
    const configData = {
      groups: [
        {
          id: "12345678",
          name: "Legacy Group",
          rules: [],
          color: "#123456",
          enable: true,
          interface: "",
        },
      ],
    };
    const filePath = testInfo.outputPath("config.mtrickle");
    fs.writeFileSync(filePath, JSON.stringify(configData));

    const fileChooserPromise = page.waitForEvent("filechooser");
    await page.locator(".group-controls-actions button").nth(1).click();
    const fileChooser = await fileChooserPromise;
    await fileChooser.setFiles(filePath);

    const dialog = page.getByRole("dialog");
    await expect(dialog).toBeVisible();
    await dialog.locator("[data-switch-root]").click();
    await dialog.getByRole("button", { name: "Import" }).click();

    await expect(page.locator("input.group-name")).toHaveValue("Legacy Group");

    await page.getByRole("tab", { name: "Subscriptions" }).click();
    await expect(page.locator(".subscription-panel")).toHaveCount(1);
    await expect(page.locator("input.subscription-name").first()).toHaveValue("Blocklist");
  });
});
