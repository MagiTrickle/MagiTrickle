import { expect, test, type Page, type Route } from "@playwright/test";

type Match = {
  kind: "group" | "subscription";
  id: string;
  name: string;
  ruleId: string;
  ruleType: string;
  rule: string;
  domain: string;
};

type Entry = {
  id: number;
  time: number;
  client: string;
  network: string;
  name: string;
  type: string;
  rcode: string;
  answers: { name: string; type: string; value: string; ttl: number }[];
  droppedAAAA?: boolean;
  matches: Match[];
};

const EPOCH = "e2e00001";

const groups = [
  {
    id: "aaaa0001",
    name: "Broad",
    color: "#2196f3",
    interface: "eth0",
    enable: true,
    rules: [{ id: "a1000001", name: "", type: "namespace", rule: "example.com", enable: true }],
  },
  {
    id: "1a2b3c4e",
    name: "Google",
    color: "#4caf50",
    interface: "wlan0",
    enable: true,
    rules: [{ id: "b1000001", name: "", type: "wildcard", rule: "*google.com", enable: true }],
  },
];

const subscriptions = [
  {
    id: "5ab5c000",
    name: "Blocklist",
    interface: "eth0",
    enable: true,
    url: "https://lists.example/list.txt",
    lastUpdate: 1700000000,
    interval: 86400,
    rules: [{ enable: true, id: "5ab5c001", rule: "cdn.example.net", type: "namespace" }],
  },
];

const groupMatch = (index: number, domain: string): Match => {
  const group = groups[index];
  const rule = group.rules[0];
  return {
    kind: "group",
    id: group.id,
    name: group.name,
    ruleId: rule.id,
    ruleType: rule.type,
    rule: rule.rule,
    domain,
  };
};

const subscriptionMatch = (domain: string): Match => ({
  kind: "subscription",
  id: subscriptions[0].id,
  name: subscriptions[0].name,
  ruleId: subscriptions[0].rules[0].id,
  ruleType: subscriptions[0].rules[0].type,
  rule: subscriptions[0].rules[0].rule,
  domain,
});

let nextId = 1;
function entry(name: string, matches: Match[] = [], extra: Partial<Entry> = {}): Entry {
  return {
    id: nextId++,
    time: Date.UTC(2026, 11, 2, 12, 0, nextId),
    client: "192.168.1.10:53124",
    network: "udp",
    name,
    type: "A",
    rcode: "NOERROR",
    answers: [{ name, type: "A", value: `203.0.113.${nextId}`, ttl: 300 }],
    matches,
    ...extra,
  };
}

function sse(hello: { size: number; resumed: boolean }, entries: Entry[]) {
  let body = `event: hello\ndata: ${JSON.stringify(hello)}\n\n`;
  for (const e of entries) {
    body += `id: ${EPOCH}:${e.id}\nevent: entry\ndata: ${JSON.stringify(e)}\n\n`;
  }
  return body;
}

type JournalServer = {
  /** Entries the next connection delivers after its hello. */
  push(...entries: Entry[]): void;
  /** Last-Event-ID header of every connection, "" when absent. */
  requests: string[];
  authHeaders: (string | undefined)[];
  savedGroups: unknown;
  /** Matches the server reports for a name from now on, as its rematch on connect would. */
  rematch(name: string, matches: Match[]): void;
  /** Replaces the subscriptions the server returns, like a background auto-update does. */
  setSubscriptions(list: typeof subscriptions): void;
  subscriptionFetches: number;
};

const TAB_NAMES: Record<string, string> = {
  groups: "Groups",
  subscriptions: "Subscriptions",
  journal: "Journal",
};

async function openTab(page: Page, tab: string) {
  if (tab === "groups") return;
  const menuButton = page.locator(".mobile-dropdown-btn");
  if (await menuButton.isVisible()) await menuButton.click();
  await page.getByRole("tab", { name: TAB_NAMES[tab] ?? tab }).click();
}

/**
 * Mocks the API and the journal stream. Every connection gets hello plus the queued entries, then the stream
 * ends; the page reconnects with Last-Event-ID, which is how the queued entries reach it "live".
 */
async function setup(
  page: Page,
  options: {
    initial?: Entry[];
    size?: number;
    status?: number;
    auth?: boolean;
    locale?: string;
    tab?: string;
    subscriptions?: typeof subscriptions;
  } = {},
): Promise<JournalServer> {
  const server: JournalServer = {
    push: () => {},
    requests: [],
    authHeaders: [],
    savedGroups: null,
    rematch: () => {},
    setSubscriptions: () => {},
    subscriptionFetches: 0,
  };
  let subscriptionsData = structuredClone(options.subscriptions ?? subscriptions);
  server.setSubscriptions = (list) => (subscriptionsData = structuredClone(list));
  let queue = [...(options.initial ?? [])];
  server.push = (...entries) => queue.push(...entries);
  server.rematch = (name, matches) => {
    queue = queue.map((e) => (e.name === name ? { ...e, matches } : e));
  };

  await page.addInitScript(
    ({ auth, locale }) => {
      if (auth) localStorage.setItem("auth", JSON.stringify({ value: "test-token" }));
      if (locale) localStorage.setItem("locale", JSON.stringify({ value: locale }));
    },
    { auth: options.auth ?? false, locale: options.locale },
  );
  await page.route("**/auth", (route) =>
    route.fulfill({ json: { enabled: options.auth ?? false } }),
  );
  await page.route("**/interfaces", (route) =>
    route.fulfill({ json: { interfaces: [{ id: "eth0" }, { id: "wlan0" }] } }),
  );
  await page.route("**/groups?with_rules=true", (route) =>
    route.fulfill({ json: { groups: structuredClone(groups) } }),
  );
  await page.route("**/groups?save=true", async (route) => {
    server.savedGroups = route.request().postDataJSON();
    await route.fulfill({ json: { status: "ok" } });
  });
  await page.route("**/subscriptions", (route) => {
    server.subscriptionFetches++;
    return route.fulfill({ json: { subscriptions: structuredClone(subscriptionsData) } });
  });
  await page.route("**/dns/journal", async (route: Route) => {
    const headers = route.request().headers();
    const lastEventId = headers["last-event-id"] ?? "";
    server.requests.push(lastEventId);
    server.authHeaders.push(headers["authorization"]);
    if (options.status) {
      await route.fulfill({ status: options.status, json: { error: "refused" } });
      return;
    }
    const resumed = lastEventId.startsWith(`${EPOCH}:`);
    const last = resumed ? Number(lastEventId.split(":")[1]) : 0;
    const entries = queue.filter((e) => e.id > last);
    await route.fulfill({
      status: 200,
      headers: { "Content-Type": "text/event-stream" },
      body: sse({ size: options.size ?? 1000, resumed }, entries),
    });
  });

  await page.goto("/");
  await openTab(page, options.tab ?? "journal");
  return server;
}

const rows = (page: Page) => page.locator(".journal-page .entry");
const row = (page: Page, name: string) =>
  page.locator(".journal-page .entry").filter({
    has: page.locator(".name", {
      hasText: new RegExp(`^\\s*${name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&")}(\\s|$)`),
    }),
  });

test.describe("DNS journal", () => {
  test.beforeEach(() => {
    nextId = 1;
  });

  test("shows the buffered queries newest first with the group they went to", async ({ page }) => {
    await setup(page, {
      initial: [
        entry("example.org"),
        entry("notagoogle.com", [groupMatch(0, "notagoogle.com"), groupMatch(1, "notagoogle.com")]),
        entry("www.cdn.example.net", [subscriptionMatch("www.cdn.example.net")]),
      ],
    });

    await expect(rows(page)).toHaveCount(3);
    await expect(rows(page).locator(".name")).toHaveText([
      "www.cdn.example.net",
      "notagoogle.com",
      "example.org",
    ]);

    const routed = row(page, "notagoogle.com");
    // The last matched rule set wins; the overridden one is counted next to it.
    await expect(routed.locator(".result .match")).toHaveText("Google");
    await expect(routed.locator(".result .more")).toHaveText("+1");
    await expect(row(page, "www.cdn.example.net").locator(".result .match")).toHaveText(
      "Blocklist",
    );
    await expect(row(page, "example.org").locator(".result button.add")).toBeVisible();
  });

  test("details show the answers and the overridden rule sets", async ({ page }) => {
    await setup(page, {
      initial: [
        entry(
          "notagoogle.com",
          [groupMatch(0, "notagoogle.com"), groupMatch(1, "notagoogle.com")],
          {
            answers: [
              { name: "notagoogle.com", type: "CNAME", value: "edge.example.net", ttl: 30 },
              { name: "edge.example.net", type: "A", value: "203.0.113.7", ttl: 60 },
            ],
          },
        ),
        entry("gone.example.org", [], { rcode: "NXDOMAIN", answers: [] }),
        entry("v6.example.org", [], { type: "AAAA", answers: [], droppedAAAA: true }),
      ],
    });

    const routed = row(page, "notagoogle.com");
    await expect
      .poll(() =>
        routed.locator(".name").evaluate((el) => {
          const rect = el.getBoundingClientRect();
          const hit = document.elementFromPoint(
            rect.left + rect.width / 2,
            rect.top + rect.height / 2,
          );
          return hit === el || el.contains(hit);
        }),
      )
      .toBe(true);
    await routed.locator(".result .more").click();
    const details = routed.locator(".details");
    await expect(details.locator(".answers li")).toHaveCount(2);
    await expect(details.locator(".answers")).toContainText("edge.example.net");
    const matches = details.locator(".matches li");
    await expect(matches).toHaveCount(2);
    await expect(matches.nth(0)).toContainText("Google");
    await expect(matches.nth(0)).toContainText("*google.com");
    await expect(matches.nth(0).locator(".verdict")).toHaveText("applied");
    await expect(matches.nth(1)).toContainText("Broad");
    await expect(matches.nth(1).locator(".verdict")).toHaveText("overridden");
    await expect(matches.nth(1).locator(".match")).toHaveClass(/struck/);

    await expect(row(page, "gone.example.org").locator(".rcode")).toHaveText("NXDOMAIN");
    await row(page, "v6.example.org").locator(".row").click();
    await expect(row(page, "v6.example.org").locator(".details")).toContainText(
      "AAAA records were dropped",
    );

    await routed.locator(".row").click();
    await expect(details).toHaveCount(0);
  });

  test("jumps to the matched rule in a group", async ({ page }) => {
    await setup(page, {
      initial: [entry("notagoogle.com", [groupMatch(1, "notagoogle.com")])],
    });
    await row(page, "notagoogle.com").locator(".result .match").click();

    await expect(page.getByRole("tab", { name: "Groups" })).toHaveAttribute("data-state", "active");
    const rule = page.locator('.rule[data-group-uuid="1a2b3c4e"][data-uuid="b1000001"]');
    await expect(rule).toBeVisible();
    await expect(rule).toHaveAttribute("data-duplicate-highlighted", "true");
  });

  test("jumps to the matched rule in a subscription", async ({ page }) => {
    await setup(page, {
      initial: [entry("www.cdn.example.net", [subscriptionMatch("www.cdn.example.net")])],
    });
    await row(page, "www.cdn.example.net").locator(".result .match").click();

    await expect(page.getByRole("tab", { name: "Subscriptions" })).toHaveAttribute(
      "data-state",
      "active",
    );
    const rule = page.locator('.subscription-rule[data-uuid="5ab5c001"]');
    await expect(rule).toBeVisible();
    await expect(rule).toHaveAttribute("data-focused", "true");
  });

  test("finds a subscription rule that a background update added after the page loaded", async ({
    page,
  }) => {
    const before = [{ ...subscriptions[0], rules: [] }];
    const server = await setup(page, {
      subscriptions: before,
      initial: [entry("www.cdn.example.net", [subscriptionMatch("www.cdn.example.net")])],
    });
    await expect(rows(page)).toHaveCount(1);
    await expect.poll(() => server.subscriptionFetches).toBe(1);

    server.setSubscriptions(subscriptions);
    await row(page, "www.cdn.example.net").locator(".result .match").click();

    await expect(page.getByRole("tab", { name: "Subscriptions" })).toHaveAttribute(
      "data-state",
      "active",
    );
    await expect(page.locator('.subscription-rule[data-uuid="5ab5c001"]')).toHaveAttribute(
      "data-focused",
      "true",
    );
    expect(server.subscriptionFetches).toBe(2);
  });

  test("does not reload subscriptions over unsaved edits", async ({ page }) => {
    const server = await setup(page, {
      tab: "subscriptions",
      subscriptions: [{ ...subscriptions[0], rules: [] }],
      initial: [entry("www.cdn.example.net", [subscriptionMatch("www.cdn.example.net")])],
    });
    await page.locator(".subscription-url-input").first().fill("https://edited.example/list.txt");
    server.setSubscriptions(subscriptions);

    await page.getByRole("tab", { name: "Journal" }).click();
    await row(page, "www.cdn.example.net").locator(".result .match").click();

    await expect(page.getByText("save their changes or reload the page")).toBeVisible();
    await expect(page.getByRole("tab", { name: "Journal" })).toHaveAttribute(
      "data-state",
      "active",
    );
    expect(server.subscriptionFetches).toBe(1);
    await page.getByRole("tab", { name: "Subscriptions" }).click();
    await expect(page.locator(".subscription-url-input").first()).toHaveValue(
      "https://edited.example/list.txt",
    );
  });

  test("warns when a subscription rule left the list", async ({ page }) => {
    await setup(page, {
      subscriptions: [{ ...subscriptions[0], rules: [] }],
      initial: [entry("www.cdn.example.net", [subscriptionMatch("www.cdn.example.net")])],
    });
    await row(page, "www.cdn.example.net").locator(".result .match").click();
    await expect(page.getByText("The rule is no longer there")).toBeVisible();
    await expect(page.getByRole("tab", { name: "Journal" })).toHaveAttribute(
      "data-state",
      "active",
    );
  });

  test("warns when the matched rule is gone", async ({ page }) => {
    const stale = { ...groupMatch(1, "old.google.com"), ruleId: "deadbeef" };
    await setup(page, { initial: [entry("old.google.com", [stale])] });
    await row(page, "old.google.com").locator(".result .match").click();

    await expect(page.getByText("The rule is no longer there")).toBeVisible();
    await expect(page.getByRole("tab", { name: "Journal" })).toHaveAttribute(
      "data-state",
      "active",
    );
  });

  test("adds a rule for an unmatched query to a group", async ({ page }) => {
    const server = await setup(page, { initial: [entry("www.news.example.org")] });

    await row(page, "www.news.example.org").locator("button.add").click();
    const dialog = page.locator("[data-dialog-content]");
    await expect(dialog).toBeVisible();
    const pattern = dialog.locator("#journal-rule-pattern");
    await expect(pattern).toHaveValue("www.news.example.org");
    await expect(dialog.locator(".chip")).toHaveText([
      "www.news.example.org",
      "news.example.org",
      "example.org",
    ]);

    await dialog.getByRole("radio", { name: "Wildcard" }).click();
    await expect(pattern).toHaveValue("*www.news.example.org");
    await dialog.locator(".chip", { hasText: "*example.org" }).click();
    await expect(pattern).toHaveValue("*example.org");

    await dialog.getByRole("button", { name: "Add", exact: true }).click();
    await expect(dialog).toBeHidden();

    // The rule goes into the unsaved groups state; the journal offers to save it.
    await expect(page.locator(".unsaved")).toBeVisible();
    await page.locator(".unsaved").getByRole("button", { name: "Save" }).click();
    await expect.poll(() => server.savedGroups).not.toBeNull();
    const saved = server.savedGroups as { groups: typeof groups };
    expect(saved.groups[0].rules[0]).toMatchObject({ type: "wildcard", rule: "*example.org" });
    await expect(page.locator(".unsaved")).toBeHidden();
  });

  test("after a reload the history shows the groups the server matched again", async ({ page }) => {
    const server = await setup(page, { initial: [entry("p2p-fra1.discovery.steamserver.net")] });
    const steam = () => row(page, "p2p-fra1.discovery.steamserver.net");

    await steam().locator("button.add").click();
    const dialog = page.locator("[data-dialog-content]");
    await dialog.locator(".chip", { hasText: /^steamserver\.net$/ }).click();
    await dialog.getByRole("button", { name: "Add", exact: true }).click();
    await page.locator(".unsaved").getByRole("button", { name: "Save" }).click();
    await expect.poll(() => server.savedGroups).not.toBeNull();

    // The journal does not guess on its own: the row changes only once the server says so.
    await expect(steam().locator("button.add")).toBeVisible();

    // A new connection replays the buffer with groups matched against the current rules.
    server.rematch("p2p-fra1.discovery.steamserver.net", [
      { ...groupMatch(0, "p2p-fra1.discovery.steamserver.net"), rule: "steamserver.net" },
    ]);
    await page.reload();
    await openTab(page, "journal");
    await expect(steam().locator(".result .match")).toHaveText("Broad");
    await expect(steam().locator("button.add")).toHaveCount(0);

    // And back: the rule is deleted, the history follows after the next reload.
    server.rematch("p2p-fra1.discovery.steamserver.net", []);
    await page.reload();
    await openTab(page, "journal");
    await expect(steam().locator("button.add")).toBeVisible();
    await expect(steam().locator(".result .match")).toHaveCount(0);
  });

  test("warns that a group placed earlier stays overridden", async ({ page }) => {
    await setup(page, { initial: [entry("mail.google.com", [groupMatch(1, "mail.google.com")])] });

    await row(page, "mail.google.com").locator(".row").click();
    await row(page, "mail.google.com").getByRole("button", { name: "Add rule to group" }).click();
    const dialog = page.locator("[data-dialog-content]");
    await expect(dialog.locator(".note.warning")).toContainText("Google");

    await dialog.locator("[data-select-trigger]").click();
    await page.getByRole("option", { name: /Google/ }).click();
    await expect(dialog.locator(".note.warning")).toHaveCount(0);
  });

  test("rejects an invalid pattern", async ({ page }) => {
    await setup(page, { initial: [entry("example.org")] });
    await row(page, "example.org").locator("button.add").click();
    const dialog = page.locator("[data-dialog-content]");
    await dialog.locator("#journal-rule-pattern").fill("bad pattern!");
    await dialog.getByRole("button", { name: "Add", exact: true }).click();

    await expect(dialog).toBeVisible();
    await expect(dialog.locator("#journal-rule-pattern")).toHaveClass(/invalid/);
  });

  test("receives new queries live and resumes with Last-Event-ID", async ({ page }) => {
    const server = await setup(page, { initial: [entry("first.example.org")] });
    await expect(rows(page)).toHaveCount(1);

    server.push(entry("second.example.org"), entry("third.example.org"));
    await expect(rows(page).locator(".name")).toHaveText(
      ["third.example.org", "second.example.org", "first.example.org"],
      { timeout: 10_000 },
    );

    // The first connection is fresh, every later one resumes after the last entry it got.
    expect(server.requests[0]).toBe("");
    expect(server.requests.slice(1)).toContain(`${EPOCH}:1`);
    await expect.poll(() => server.requests.at(-1)).toBe(`${EPOCH}:3`);
    // Reconnects must not duplicate rows.
    await page.waitForTimeout(1500);
    await expect(rows(page)).toHaveCount(3);
  });

  test("holds new queries while paused", async ({ page }) => {
    const server = await setup(page, { initial: [entry("first.example.org")] });
    await expect(rows(page)).toHaveCount(1);

    await page.locator(".controls .actions button[aria-pressed]").click();
    await expect(page.locator(".status")).toHaveAttribute("data-status", "paused");
    await expect(page.locator(".status")).toHaveText("");
    server.push(entry("held.example.org"));

    const pill = page.locator(".pending");
    await expect(pill).toContainText("+1", { timeout: 10_000 });
    await expect(rows(page)).toHaveCount(1);

    await pill.click();
    await expect(pill).toBeHidden();
    await expect(rows(page).first().locator(".name")).toHaveText("held.example.org");
    await expect(page.locator(".status")).not.toHaveAttribute("data-status", "paused");
  });

  test("filters by text and by whether a group matched", async ({ page }) => {
    await setup(page, {
      initial: [
        entry("example.org", [], { client: "192.168.1.20:4000" }),
        entry("notagoogle.com", [groupMatch(1, "notagoogle.com")]),
        entry("www.example.com", [groupMatch(0, "www.example.com")]),
      ],
    });
    await expect(rows(page)).toHaveCount(3);

    const search = page.getByPlaceholder("Domain, client, IP or group...");
    await search.fill("google");
    await expect(rows(page).locator(".name")).toHaveText(["notagoogle.com"]);
    await search.fill("192.168.1.20");
    await expect(rows(page).locator(".name")).toHaveText(["example.org"]);
    await search.fill("nothing-like-this");
    await expect(page.getByText("No matches found")).toBeVisible();
    await search.fill("");

    await page.locator(".filter [data-select-trigger]").click();
    await page.getByRole("option", { name: "Without a group" }).click();
    await expect(rows(page).locator(".name")).toHaveText(["example.org"]);
    await page.locator(".filter [data-select-trigger]").click();
    await page.getByRole("option", { name: "Routed to a group" }).click();
    await expect(rows(page)).toHaveCount(2);
  });

  test("clear empties only this page", async ({ page }) => {
    const server = await setup(page, { initial: [entry("first.example.org")] });
    await expect(rows(page)).toHaveCount(1);
    await page.locator(".controls .actions button").last().click();
    await expect(rows(page)).toHaveCount(0);

    server.push(entry("after.example.org"));
    await expect(rows(page).locator(".name")).toHaveText(["after.example.org"], {
      timeout: 10_000,
    });
  });

  test("connects only while the journal tab is open", async ({ page }) => {
    const server = await setup(page, { tab: "groups" });
    await expect(page.getByRole("tab", { name: "Groups" })).toHaveAttribute("data-state", "active");
    await page.waitForTimeout(1500);
    expect(server.requests).toHaveLength(0);

    await page.getByRole("tab", { name: "Journal" }).click();
    await expect.poll(() => server.requests.length).toBeGreaterThan(0);
  });

  test("sends the auth token", async ({ page }) => {
    const server = await setup(page, { auth: true, initial: [entry("example.org")] });
    await expect(rows(page)).toHaveCount(1);
    expect(server.authHeaders[0]).toBe("Bearer test-token");
  });

  test("tells that the journal is disabled", async ({ page }) => {
    await setup(page, { size: 0 });
    await expect(page.getByText("DNS journal is disabled")).toBeVisible();
  });

  test("tells that too many journals are open", async ({ page }) => {
    await setup(page, { status: 429 });
    await expect(page.getByText("Too many open journals")).toBeVisible();
  });

  test("stays in connecting state until the first stream succeeds", async ({ page }) => {
    await setup(page, { status: 503 });
    await expect(page.locator(".journal-page .status")).toHaveText("");
    await expect(page.locator(".journal-page .status")).toHaveAttribute(
      "data-status",
      "connecting",
    );
    await expect(page.getByText("No DNS queries yet")).toHaveCount(0);
  });

  test("aligns top controls with groups and subscriptions tabs", async ({ page }) => {
    await setup(page, { tab: "groups" });

    const measure = async (searchSel: string, buttonSel: string) => {
      await expect(page.locator(searchSel)).toBeVisible();
      return page.evaluate(
        ([s, b]) => {
          const sr = document.querySelector(s)!.getBoundingClientRect();
          const br = document.querySelector(b)!.getBoundingClientRect();
          return {
            searchTop: Math.round(sr.top),
            searchHeight: Math.round(sr.height),
            searchWidth: Math.round(sr.width),
            buttonTop: Math.round(br.top),
            buttonHeight: Math.round(br.height),
          };
        },
        [searchSel, buttonSel],
      );
    };

    const groupsRect = await measure(
      ".group-controls .search-container",
      ".group-controls-actions button",
    );

    await openTab(page, "subscriptions");
    const subsRect = await measure(
      ".subscription-controls .search-container",
      ".subscription-controls-actions button",
    );

    await openTab(page, "journal");
    const journalConnectingRect = await measure(
      ".journal-page .search-container",
      ".journal-page .actions button",
    );
    expect(journalConnectingRect).toEqual(groupsRect);
    expect(journalConnectingRect).toEqual(subsRect);

    // Search width stays stable when status text changes (e.g. Reconnecting... -> Paused).
    await page.locator(".controls .actions button[aria-pressed]").click();
    const journalPausedRect = await measure(
      ".journal-page .search-container",
      ".journal-page .actions button",
    );
    expect(journalPausedRect).toEqual(groupsRect);
  });

  test("works on a phone screen", async ({ page }) => {
    await page.setViewportSize({ width: 390, height: 800 });
    await setup(page, {
      initial: [
        entry("a-very-long-subdomain-name.of.some.service.example.org"),
        entry("notagoogle.com", [groupMatch(1, "notagoogle.com")]),
      ],
    });
    await expect(rows(page)).toHaveCount(2);
    await expect(page.locator(".journal-page .status")).toBeVisible();
    await expect(page.locator(".journal-page .input-wrapper")).toHaveCSS("width", "0px");
    const layout = await page.evaluate(() => {
      const status = document.querySelector(".journal-page .status")!.getBoundingClientRect();
      const filter = document
        .querySelector(".journal-page .filter [data-select-trigger]")!
        .getBoundingClientRect();
      return { inlineBefore: status.right <= filter.left + 2, filterLeft: Math.round(filter.left) };
    });
    expect(layout.inlineBefore).toBe(true);

    await page.locator(".controls .actions button[aria-pressed]").click();
    const filterLeftAfterPause = await page.evaluate(() =>
      Math.round(
        document
          .querySelector(".journal-page .filter [data-select-trigger]")!
          .getBoundingClientRect().left,
      ),
    );
    expect(filterLeftAfterPause).toBe(layout.filterLeft);

    const overflowCollapsed = await page.evaluate(
      () => document.documentElement.scrollWidth > window.innerWidth,
    );
    expect(overflowCollapsed).toBe(false);

    await page.locator(".journal-page .search-container").click();
    await expect(page.locator(".journal-page .search-input")).toBeFocused();
    await expect(page.locator(".journal-page .search-input")).toHaveCSS("opacity", "1");
    const overflowExpanded = await page.evaluate(
      () => document.documentElement.scrollWidth > window.innerWidth,
    );
    expect(overflowExpanded).toBe(false);
  });
});
