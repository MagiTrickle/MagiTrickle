import { expect, test } from "@playwright/test";

import { GroupsPage } from "./pages/GroupsPage";

for (const viewport of [
  { width: 1280, height: 900 },
  { width: 540, height: 800 },
]) {
  test(`interface list stays clickable over the next group (${viewport.width}px)`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await page.route("**/auth", (route) => route.fulfill({ json: { enabled: false } }));
    await page.route("**/groups?with_rules=true", (route) =>
      route.fulfill({ json: { groups: [] } }),
    );
    await page.route("**/interfaces", (route) =>
      route.fulfill({
        json: {
          interfaces: Array.from({ length: 8 }, (_, i) => ({
            id: `eth${i}`,
            name: `Network ${i}`,
          })),
        },
      }),
    );
    const groups = new GroupsPage(page);
    await groups.goto();
    await groups.createGroup();
    await groups.createGroup();

    const trigger = page.locator(".group-header [data-select-trigger]").first();
    await trigger.click();
    const list = page.getByRole("listbox");
    await expect(list).toBeVisible();
    // Visibility alone misses clipping and overlapping siblings: hit-test the
    // portion of the popup that extends into the next group's rectangle.
    await expect
      .poll(async () =>
        list.evaluate((element) => {
          const next = document.querySelectorAll(".group")[1].getBoundingClientRect();
          const popup = element.getBoundingClientRect();
          const x = Math.max(popup.left, next.left) + 8;
          const y = Math.max(popup.top, next.top) + 8;
          return (
            y < Math.min(popup.bottom, next.bottom) &&
            element.contains(document.elementFromPoint(x, y))
          );
        }),
      )
      .toBe(true);

    await page.getByRole("option", { name: "eth4 Network 4", exact: true }).click();
    await expect(trigger).toContainText("eth4");
    await expect(list).toHaveCount(0);
    await trigger.click();
    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);
    await expect(trigger).toBeFocused();
  });

  test(`subscription interface list stays above the next card selection corner (${viewport.width}px)`, async ({
    page,
  }) => {
    await page.setViewportSize(viewport);
    await page.route("**/auth", (route) => route.fulfill({ json: { enabled: false } }));
    await page.route("**/groups?with_rules=true", (route) =>
      route.fulfill({ json: { groups: [] } }),
    );
    await page.route("**/subscriptions", (route) =>
      route.fulfill({
        json: {
          subscriptions: [
            {
              id: "sub1",
              name: "First",
              url: "https://one.example/list.txt",
              interface: "eth0",
              enable: true,
              interval: 86400,
              rules: [],
            },
            {
              id: "sub2",
              name: "Second",
              url: "https://two.example/list.txt",
              interface: "eth0",
              enable: true,
              interval: 86400,
              rules: [],
            },
          ],
        },
      }),
    );
    await page.route("**/interfaces", (route) =>
      route.fulfill({
        json: {
          interfaces: Array.from({ length: 8 }, (_, i) => ({
            id: `eth${i}`,
            name: `Network ${i}`,
          })),
        },
      }),
    );

    await page.goto("/");
    if (viewport.width <= 700) {
      await page.getByRole("button", { name: "Open menu" }).click();
    }
    await page.getByRole("tab", { name: "Subscriptions" }).click();

    const trigger = page.locator(".subscription-interface [data-select-trigger]").first();
    await trigger.click();
    const list = page.getByRole("listbox");
    await expect(list).toBeVisible();
    await expect.poll(() => page.evaluate(() => document.body.style.overflow)).toBe("hidden");

    await expect
      .poll(async () =>
        list.evaluate((element) => {
          const next = document.querySelectorAll(".selection-frame")[1].getBoundingClientRect();
          const popup = element.getBoundingClientRect();
          const x = Math.max(popup.left, next.left) + 8;
          const y = Math.max(popup.top, next.top) + 8;
          return (
            y < Math.min(popup.bottom, next.bottom) &&
            element.contains(document.elementFromPoint(x, y))
          );
        }),
      )
      .toBe(true);

    await page.keyboard.press("Escape");
    await expect(list).toHaveCount(0);
    await expect.poll(() => page.evaluate(() => document.body.style.overflow)).not.toBe("hidden");
  });
}
