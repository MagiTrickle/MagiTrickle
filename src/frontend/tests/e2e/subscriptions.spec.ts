import { expect, test, type Page } from "@playwright/test";

type Subscription = {
  id: string;
  name: string;
  interface: string;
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

const makeSubscriptionWithRules = (
  id: string,
  url: string,
  name: string,
  rules: Subscription["rules"],
): Subscription => ({
  ...makeSubscription(id, url, name),
  rules,
});

async function setupSubscriptions(
  page: Page,
  data: Subscription[],
  options: { syncRules?: Subscription["rules"] } = {},
) {
  let subscriptions = structuredClone(data);
  let savedBody: { subscriptions: Subscription[] } | null = null;
  let syncBody: { url?: string } | null = null;

  await page.route("**/auth", async (route) => route.fulfill({ json: { enabled: false } }));
  await page.route("**/groups?with_rules=true", async (route) =>
    route.fulfill({ json: { groups: [] } }),
  );
  await page.route("**/interfaces", async (route) =>
    route.fulfill({ json: { interfaces: ["eth0", "wlan0"] } }),
  );
  await page.route("**/subscriptions", async (route) => {
    if (route.request().method() === "PUT") {
      savedBody = route.request().postDataJSON();
      subscriptions = structuredClone(savedBody?.subscriptions ?? []);
      await route.fulfill({ json: { status: "ok" } });
      return;
    }

    await route.fulfill({ json: { subscriptions } });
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
    subscription.rules = options.syncRules ?? [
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
    await expect(page.locator(".subscription-rule")).toContainText("synced.example.com");
  });

  test("shows duplicate markers after syncing generated subscription rules", async ({ page }) => {
    const duplicatePattern = "generated.duplicate.example.com";
    await setupSubscriptions(
      page,
      [makeSubscription("a1b2c3d4", "https://old.example/list.txt", "Generated")],
      {
        syncRules: [
          { enable: true, id: "aa000001", rule: duplicatePattern, type: "domain" },
          { enable: true, id: "aa000002", rule: "generated.unique.example.com", type: "domain" },
          { enable: true, id: "aa000003", rule: duplicatePattern, type: "domain" },
        ],
      },
    );

    await page.locator(".action.sync button").first().click();

    const header = page.locator(".subscription-header").first();
    await expect(header.locator(".group-duplicate-indicator")).toBeVisible();

    await header.locator("[data-collapsible-trigger]").click();
    await expect(page.locator(".subscription-rule .duplicate-indicator")).toHaveCount(2);
  });

  test("shows duplicate rule markers across subscriptions and paginated rules", async ({
    page,
  }) => {
    const duplicatePattern = "shared-subscription.example.com";
    const largeRules = Array.from({ length: 60 }, (_, i) => ({
      enable: true,
      id: `aa00${i.toString(16).padStart(4, "0")}`,
      rule: i === 0 || i === 55 ? duplicatePattern : `unique-sub-${i}.example.com`,
      type: "domain",
    }));

    await setupSubscriptions(page, [
      makeSubscriptionWithRules(
        "a1b2c3d4",
        "https://one.example/list.txt",
        "Large Subscription",
        largeRules,
      ),
      makeSubscriptionWithRules("b1c2d3e4", "https://two.example/list.txt", "Second", [
        { enable: true, id: "bb000001", rule: duplicatePattern, type: "domain" },
        { enable: true, id: "bb000002", rule: "second-unique.example.com", type: "domain" },
      ]),
      makeSubscriptionWithRules("c1d2e3f4", "https://three.example/list.txt", "Clean", [
        { enable: true, id: "cc000001", rule: "clean-only.example.com", type: "domain" },
      ]),
    ]);

    const headers = page.locator(".subscription-header");
    await expect(headers.nth(0).locator(".group-duplicate-indicator")).toBeVisible();
    await expect(headers.nth(1).locator(".group-duplicate-indicator")).toBeVisible();
    await expect(headers.nth(2).locator(".group-duplicate-indicator")).toHaveCount(0);

    await headers.nth(0).locator("[data-collapsible-trigger]").click();
    const largeSubscription = page.locator(".subscription-wrapper").nth(0);
    await expect(largeSubscription.locator(".subscription-rule")).toHaveCount(50);
    await expect(
      largeSubscription.locator(
        '.subscription-rule[data-subscription-index="0"][data-index="0"] .duplicate-indicator',
      ),
    ).toBeVisible();

    await largeSubscription.getByTitle("Next Page").click();
    await expect(largeSubscription.locator(".subscription-rule")).toHaveCount(10);
    await expect(
      largeSubscription.locator(
        '.subscription-rule[data-subscription-index="0"][data-index="55"] .duplicate-indicator',
      ),
    ).toBeVisible();
  });

  test("opens duplicate conflict menu and focuses selected subscription rule", async ({ page }) => {
    const duplicatePattern = "menu-duplicate.example.com";
    await setupSubscriptions(page, [
      makeSubscriptionWithRules("a1b2c3d4", "https://one.example/list.txt", "First", [
        { enable: true, id: "aa000001", rule: duplicatePattern, type: "domain" },
      ]),
      makeSubscriptionWithRules("b1c2d3e4", "https://two.example/list.txt", "Second", [
        { enable: true, id: "bb000001", rule: duplicatePattern, type: "domain" },
      ]),
    ]);

    await page
      .locator(".subscription-header")
      .first()
      .locator(".group-duplicate-indicator")
      .click();

    const duplicateMenu = page.locator(".group-duplicate-menu-list");
    await expect(duplicateMenu).toBeVisible();

    const conflictButtons = duplicateMenu.locator(".duplicate-conflict-button");
    await expect(conflictButtons).toHaveCount(2);
    await conflictButtons.filter({ hasText: "Second" }).click();

    const focusedRule = page.locator(
      '.subscription-rule[data-group-uuid="b1c2d3e4"][data-uuid="bb000001"]',
    );
    await expect(focusedRule).toBeVisible();
    await expect(focusedRule).toHaveAttribute("data-duplicate-highlighted", "true");
  });

  test("ignores empty subscription rule patterns in duplicate detection", async ({ page }) => {
    await setupSubscriptions(page, [
      makeSubscriptionWithRules("a1b2c3d4", "https://one.example/list.txt", "Empty One", [
        { enable: true, id: "aa000001", rule: "", type: "domain" },
        { enable: true, id: "aa000002", rule: "   ", type: "domain" },
      ]),
      makeSubscriptionWithRules("b1c2d3e4", "https://two.example/list.txt", "Empty Two", [
        { enable: true, id: "bb000001", rule: "", type: "domain" },
        { enable: true, id: "bb000002", rule: "   ", type: "domain" },
      ]),
    ]);

    await expect(page.locator(".subscription-header .group-duplicate-indicator")).toHaveCount(0);
    await page
      .locator(".subscription-header")
      .first()
      .locator("[data-collapsible-trigger]")
      .click();
    await page.locator(".subscription-header").nth(1).locator("[data-collapsible-trigger]").click();
    await expect(page.locator(".subscription-rule .duplicate-indicator")).toHaveCount(0);
  });
});
