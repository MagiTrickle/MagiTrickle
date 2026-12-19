import { expect, test, type Page } from "@playwright/test";

type Subscription = {
  id: string;
  name: string;
  interface: string;
  fetchInterface?: string;
  enable: boolean;
  url: string;
  lastUpdate: number;
  interval: number;
  rules: { enable: boolean; id: string; rule: string; type: string }[];
};

const makeSubscription = (id: string, url: string, name = `Subscription ${id}`): Subscription => ({
  id,
  name,
  interface: "eth0",
  enable: true,
  url,
  lastUpdate: 1700000000,
  interval: 86400,
  rules: [{ enable: true, id: `${id.slice(0, 4)}aaaa`, rule: `${id}.example.com`, type: "domain" }],
});

async function setupSubscriptions(page: Page, data: Subscription[]) {
  let subscriptions = structuredClone(data);
  let savedBody: { subscriptions: Subscription[] } | null = null;
  let syncBody: { url?: string; fetchInterface?: string } | null = null;
  let addedBody: Subscription | null = null;
  const rulesRequests: URL[] = [];

  await page.route("**/auth", async (route) => route.fulfill({ json: { enabled: false } }));
  await page.route("**/groups?with_rules=true", async (route) =>
    route.fulfill({ json: { groups: [] } }),
  );
  await page.route("**/interfaces", async (route) =>
    route.fulfill({
      json: { interfaces: [{ id: "blackhole" }, { id: "eth0" }, { id: "wlan0" }] },
    }),
  );
  await page.route("**/subscriptions", async (route) => {
    if (route.request().method() === "PUT") {
      savedBody = route.request().postDataJSON();
      subscriptions = structuredClone(savedBody?.subscriptions ?? []);
      await route.fulfill({ json: { status: "ok" } });
      return;
    }
    if (route.request().method() === "POST") {
      addedBody = route.request().postDataJSON();
      if (addedBody) subscriptions.push(structuredClone(addedBody));
      await route.fulfill({ json: addedBody });
      return;
    }

    await route.fulfill({ json: { subscriptions } });
  });
  await page.route("**/subscriptions/rules?*", async (route) => {
    rulesRequests.push(new URL(route.request().url()));
    await route.fulfill({
      json: { rules: [{ enable: true, id: "11112222", rule: "new.example.com", type: "domain" }] },
    });
  });
  await page.route("**/subscriptions/*/sync", async (route) => {
    syncBody = route.request().postDataJSON();
    const id = route.request().url().split("/").at(-2);
    const subscription = subscriptions.find((item) => item.id === id);
    if (!subscription) {
      await route.fulfill({ status: 404, json: { error: "subscription not found" } });
      return;
    }

    subscription.url = syncBody?.url ?? subscription.url;
    subscription.rules = [
      { enable: true, id: "87654321", rule: "synced.example.com", type: "domain" },
    ];
    subscription.lastUpdate = 1800000000;

    await route.fulfill({
      json: {
        rules: subscription.rules,
        lastUpdate: subscription.lastUpdate,
        url: subscription.url,
      },
    });
  });

  await page.goto("/");
  await page.getByRole("tab", { name: "Subscriptions" }).click();
  await expect(page.locator(".subscription-panel")).toHaveCount(data.length);

  return {
    get savedBody() {
      return savedBody;
    },
    get syncBody() {
      return syncBody;
    },
    get addedBody() {
      return addedBody;
    },
    rulesRequests,
  };
}

test.describe("Subscriptions", () => {
  test("edits an existing subscription URL and saves it", async ({ page }) => {
    const state = await setupSubscriptions(page, [
      makeSubscription("a1b2c3d4", "https://old.example/list.txt"),
    ]);

    const urlInput = page.locator(".subscription-url-input").first();
    await expect(urlInput).toHaveValue("https://old.example/list.txt");

    await urlInput.fill(" https://new.example/list.txt ");

    const saveButton = page.locator("#save-subscriptions");
    await expect(saveButton).not.toHaveClass(/inactive/);
    await saveButton.click();

    await expect(page.getByText("Saved")).toBeVisible();
    expect(state.savedBody?.subscriptions[0].url).toBe("https://new.example/list.txt");
  });

  test("prevents saving duplicate subscription URLs", async ({ page }) => {
    await setupSubscriptions(page, [
      makeSubscription("a1b2c3d4", "https://one.example/list.txt", "One"),
      makeSubscription("b1c2d3e4", "https://two.example/list.txt", "Two"),
    ]);

    const urlInputs = page.locator(".subscription-url-input");
    await urlInputs.first().fill("https://two.example/list.txt");

    await expect(urlInputs.first()).toHaveClass(/invalid/);
    await expect(page.locator(".url-error")).toHaveCount(0);
    await expect(page.locator("#save-subscriptions")).toHaveClass(/inactive/);
  });

  test("syncs with the edited unsaved subscription URL", async ({ page }) => {
    const state = await setupSubscriptions(page, [
      makeSubscription("a1b2c3d4", "https://old.example/list.txt"),
    ]);

    await page.locator(".subscription-url-input").first().fill(" https://new.example/list.txt ");
    await page.locator(".action.sync button").first().click();

    expect(state.syncBody?.url).toBe("https://new.example/list.txt");
    await expect(page.locator(".subscription-url-input").first()).toHaveValue(
      "https://new.example/list.txt",
    );
    await expect(page.locator("#save-subscriptions")).toHaveClass(/inactive/);
    await page.locator(".subscription-panel").first().locator("[data-collapsible-trigger]").click();
    await expect(page.locator(".subscription-rule")).toContainText("synced.example.com");
  });

  test("downloads the subscription through the chosen interface", async ({ page }) => {
    const state = await setupSubscriptions(page, [
      makeSubscription("a1b2c3d4", "https://old.example/list.txt"),
    ]);

    const fetchSelect = page.locator(".subscription-fetch-interface [data-select-trigger]").first();
    await expect(fetchSelect).toContainText("Direct");
    await fetchSelect.click();
    await page.getByRole("option", { name: "wlan0" }).click();
    await expect(fetchSelect).toContainText("wlan0");

    await page.locator(".action.sync button").first().click();
    await expect(page.getByText("Synced", { exact: true })).toBeVisible();
    expect(state.syncBody?.fetchInterface).toBe("wlan0");

    await page.locator("#save-subscriptions").click();
    await expect(page.getByText("Saved")).toBeVisible();
    expect(state.savedBody?.subscriptions[0].fetchInterface).toBe("wlan0");

    await fetchSelect.click();
    await page.getByRole("option", { name: "Direct" }).click();
    await page.locator("#save-subscriptions").click();
    await expect.poll(() => state.savedBody?.subscriptions[0].fetchInterface).toBe("");
  });

  test("previews and adds a subscription through the chosen interface", async ({ page }) => {
    const state = await setupSubscriptions(page, []);

    await page.locator(".subscription-controls-actions button").last().click();
    const dialog = page.getByRole("dialog");
    await expect(dialog.locator("#sub-url")).toBeFocused();
    await dialog.locator("#sub-url").fill("https://blocked.example/list.txt");
    await dialog.locator("#sub-fetch-interface [data-select-trigger]").click();
    await page.getByRole("option", { name: "wlan0" }).click();
    await dialog.getByRole("button", { name: "Next" }).click();

    await expect(dialog.getByText("Found rules: 1")).toBeVisible();
    const preview = state.rulesRequests.at(-1);
    expect(preview?.searchParams.get("url")).toBe("https://blocked.example/list.txt");
    expect(preview?.searchParams.get("fetchInterface")).toBe("wlan0");

    await dialog.getByRole("button", { name: "Add", exact: true }).click();
    await expect.poll(() => state.addedBody?.fetchInterface).toBe("wlan0");
  });

  test("confirms subscription deletion and persists on save", async ({ page }) => {
    const state = await setupSubscriptions(page, [
      makeSubscription("a1b2c3d4", "https://one.example/list.txt", "One"),
      makeSubscription("b1c2d3e4", "https://two.example/list.txt", "Two"),
    ]);

    let dialogCount = 0;
    let deleteRequests = 0;
    let acceptDialog = false;
    page.on("dialog", async (dialog) => {
      dialogCount += 1;
      if (acceptDialog) await dialog.accept();
      else await dialog.dismiss();
    });
    await page.route("**/subscriptions/*", async (route) => {
      if (route.request().method() === "DELETE") {
        deleteRequests += 1;
        await route.fulfill({ json: { status: "ok" } });
        return;
      }
      await route.fallback();
    });

    const deleteButton = page.locator(".action.delete button").last();
    await deleteButton.hover();
    await expect(page.locator("#global-tooltip")).toBeVisible();
    await deleteButton.click();

    await expect(page.locator(".subscription-panel")).toHaveCount(2);
    expect(dialogCount).toBe(1);

    acceptDialog = true;
    await deleteButton.click();

    await expect(page.locator(".subscription-panel")).toHaveCount(1);
    await expect(page.locator("#global-tooltip")).toHaveCount(0);
    expect(dialogCount).toBe(2);
    expect(deleteRequests).toBe(0);

    const saveButton = page.locator("#save-subscriptions");
    await expect(saveButton).not.toHaveClass(/inactive/);
    await saveButton.click();

    await expect(page.getByText("Saved")).toBeVisible();
    await expect(saveButton).toHaveClass(/inactive/);
    expect(state.savedBody?.subscriptions.map((item) => item.id)).toEqual(["a1b2c3d4"]);
  });

  test("dims a missing interface on subscriptions just like on groups", async ({ page }) => {
    await setupSubscriptions(page, [
      { ...makeSubscription("a1b2c3d4", "https://one.example/list.txt", "One"), interface: "wg9" },
      makeSubscription("b1c2d3e4", "https://two.example/list.txt", "Two"),
    ]);

    const wraps = page.locator(".subscription-interface");
    await expect(wraps.first()).toHaveClass(/select-wrap/);
    await expect(wraps.first()).toHaveClass(/missing/);
    await expect(wraps.nth(1)).not.toHaveClass(/missing/);

    const [missingColor, activeColor] = await page.evaluate(() => {
      const triggers = document.querySelectorAll(".subscription-interface [data-select-trigger]");
      return [getComputedStyle(triggers[0]).color, getComputedStyle(triggers[1]).color];
    });
    expect(missingColor).not.toBe(activeColor);
  });

  test("excludes blackhole from Download via options", async ({ page }) => {
    await setupSubscriptions(page, [
      makeSubscription("a1b2c3d4", "https://one.example/list.txt", "One"),
    ]);

    await page.locator(".subscription-fetch-interface [data-select-trigger]").first().click();
    await expect(page.getByRole("option", { name: "blackhole" })).toHaveCount(0);
    await expect(page.getByRole("option", { name: "eth0" })).toBeVisible();
    await page.keyboard.press("Escape");

    await page.locator(".subscription-interface [data-select-trigger]").first().click();
    await expect(page.getByRole("option", { name: "blackhole" })).toBeVisible();
    await page.keyboard.press("Escape");

    await page.locator(".subscription-controls-actions button").last().click();
    const dialog = page.getByRole("dialog");
    const [urlBox, selectBox] = await Promise.all([
      dialog.locator("#sub-url").boundingBox(),
      dialog.locator("#sub-fetch-interface").boundingBox(),
    ]);
    expect(Math.abs((selectBox?.width ?? 0) - (urlBox?.width ?? 0))).toBeLessThan(2);
    await dialog.locator("#sub-fetch-interface [data-select-trigger]").click();
    await expect(page.getByRole("option", { name: "blackhole" })).toHaveCount(0);
    await expect(page.getByRole("option", { name: "wlan0" })).toBeVisible();
  });

  test("appends a newly added subscription at the end and keeps order after reload", async ({
    page,
  }) => {
    await setupSubscriptions(page, [
      makeSubscription("a1b2c3d4", "https://one.example/list.txt", "First"),
      makeSubscription("b1c2d3e4", "https://two.example/list.txt", "Second"),
    ]);

    await page.locator(".subscription-controls-actions button").last().click();
    const dialog = page.getByRole("dialog");
    await dialog.locator("#sub-url").fill("https://three.example/list.txt");
    await dialog.getByRole("button", { name: "Next" }).click();
    await dialog.locator("#sub-name").fill("Third");
    await dialog.getByRole("button", { name: "Add", exact: true }).click();

    await expect(page.locator(".subscription-panel")).toHaveCount(3);
    await expect(page.locator(".subscription-name").nth(0)).toHaveValue("First");
    await expect(page.locator(".subscription-name").nth(1)).toHaveValue("Second");
    await expect(page.locator(".subscription-name").nth(2)).toHaveValue("Third");
    await expect(page.locator("#save-subscriptions")).toHaveClass(/inactive/);

    await page.reload();
    await page.getByRole("tab", { name: "Subscriptions" }).click();
    await expect(page.locator(".subscription-panel")).toHaveCount(3);
    await expect(page.locator(".subscription-name").nth(0)).toHaveValue("First");
    await expect(page.locator(".subscription-name").nth(1)).toHaveValue("Second");
    await expect(page.locator(".subscription-name").nth(2)).toHaveValue("Third");
  });

  test("shows red triangle indicators for invalid subscription URL and rules without field highlights", async ({
    page,
  }) => {
    await setupSubscriptions(page, [
      {
        ...makeSubscription("a1b2c3d4", "not-a-valid-url", "Broken"),
        rules: [
          { id: "r1", type: "subnet", rule: "example.com", enable: true },
          { id: "r2", type: "namespace", rule: "valid.example.com", enable: true },
        ],
      },
    ]);

    const panel = page.locator(".subscription-panel").first();
    const urlInput = panel.locator(".subscription-url-input");
    const panelIndicator = panel.locator(".subscription-invalid-indicator .alert-indicator.error");

    await expect(urlInput).toHaveClass(/invalid/);
    await expect(panelIndicator).toBeVisible();
    await expect(panelIndicator).toHaveCSS("color", "rgb(248, 81, 73)");
    await expect(urlInput).toHaveCSS("border-bottom-color", "rgba(0, 0, 0, 0)");
    await expect(urlInput).not.toHaveCSS("color", "rgb(248, 81, 73)");

    await panel.locator("[data-collapsible-trigger]").click();
    const rows = panel.locator(".subscription-rule-row");
    const patternValue = panel.locator(".pattern-value").first();
    const ruleIndicator = panel.locator(".subscription-rule .rule-invalid-indicator").first();

    await expect(patternValue).toHaveClass(/invalid/);
    await expect(ruleIndicator).toBeVisible();
    await expect(ruleIndicator).toHaveCSS("color", "rgb(248, 81, 73)");
    await expect(patternValue).toHaveCSS("border-bottom-width", "0px");
    await expect(patternValue).not.toHaveCSS("color", "rgb(248, 81, 73)");

    const [invalidRowBox, validRowBox, ruleIndicatorBox, typeBox] = await Promise.all([
      rows.nth(0).boundingBox(),
      rows.nth(1).boundingBox(),
      ruleIndicator.boundingBox(),
      rows.nth(0).locator(".subscription-rule-type").boundingBox(),
    ]);
    expect(Math.abs((invalidRowBox?.height ?? 0) - (validRowBox?.height ?? 0))).toBeLessThan(1);
    expect((ruleIndicatorBox?.x ?? Infinity) + (ruleIndicatorBox?.width ?? 0)).toBeLessThanOrEqual(
      typeBox?.x ?? 0,
    );

    await page.setViewportSize({ width: 390, height: 844 });
    const [leftBox, infoBox, nameBox, indicatorBox] = await Promise.all([
      panel.locator(".subscription-left").boundingBox(),
      panel.locator(".subscription-info").boundingBox(),
      panel.locator(".subscription-name").boundingBox(),
      panel.locator(".subscription-invalid-indicator").boundingBox(),
    ]);
    expect(Math.abs((leftBox?.width ?? 0) - (infoBox?.width ?? 0))).toBeLessThan(1);
    expect(Math.abs((indicatorBox?.y ?? 0) - (nameBox?.y ?? 0))).toBeLessThan(8);

    const overflow = await page.evaluate(
      () => document.documentElement.scrollWidth - window.innerWidth,
    );
    expect(overflow).toBeLessThanOrEqual(0);
    const toolbarPaddingBottom = await page
      .locator(".page-toolbar")
      .first()
      .evaluate((el) => parseFloat(getComputedStyle(el).paddingBottom));
    expect(toolbarPaddingBottom).toBeGreaterThan(0);
  });
});
