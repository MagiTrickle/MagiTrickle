// Live browser smoke test driven by TestWebUILiveSmoke (e2e/webui_test.go) against the real router WebUI.
// Uses Playwright from the src/frontend submodule without modifying it.
import { createRequire } from "node:module";

const require = createRequire(new URL("../src/frontend/package.json", import.meta.url));
const { chromium } = require("@playwright/test");

const baseURL = process.env.BASE_URL || "http://127.0.0.1:8081";
const login = process.env.LOGIN || "root";
const password = process.env.PASSWORD || "openwrt";
const groupName = process.env.GROUP_NAME || "WebUI Smoke";
const domain = process.env.DOMAIN || "webui-smoke.test";

const errors = [];
const executablePath = process.env.CHROME_PATH || undefined;
const browser = await chromium.launch({
  headless: true,
  ...(executablePath ? { executablePath } : {}),
});

try {
  const context = await browser.newContext({ baseURL, locale: "en-US" });
  const page = await context.newPage();
  page.setDefaultTimeout(15000);

  page.on("pageerror", (err) => errors.push(`pageerror: ${err.message}`));
  page.on("response", (res) => {
    if (res.url().startsWith(baseURL) && res.status() >= 500) {
      errors.push(`HTTP ${res.status()} ${res.request().method()} ${res.url()}`);
    }
  });

  await page.addInitScript(() => {
    localStorage.setItem("locale", JSON.stringify({ value: "en" }));
  });

  // 1. Open WebUI from the router and sign in against real /etc/shadow auth.
  await page.goto("/");
  const title = await page.title();
  if (!/MagiTrickle/.test(title)) {
    throw new Error(`unexpected title: ${title}`);
  }
  await page.locator("#login").fill(login);
  await page.locator("#password").fill(password);
  await page.getByRole("button", { name: "Sign In" }).click();
  await page.locator(".group-controls").waitFor({ state: "visible" });

  // 2. Create a group with a domain rule and save to /etc/magitrickle/state/config.yaml.
  await page.locator('[data-value="Add Group"] button').click();
  const groupInput = page.locator('.group-header[data-group-index="0"] input.group-name');
  await groupInput.fill(groupName);
  await page.locator('.group-wrapper').nth(0).locator('.rule[data-index="0"] .pattern input').fill(domain);

  const saveBtn = page.locator("#save-changes");
  await page.waitForFunction(() => {
    const el = document.querySelector("#save-changes");
    return el && !el.classList.contains("inactive");
  });
  await saveBtn.click();
  await page.getByText("Saved").waitFor({ state: "visible" });
  await page.waitForFunction(() => {
    const el = document.querySelector("#save-changes");
    return el && el.classList.contains("inactive");
  });

  // 3. Reload the browser: auth token and saved group must persist.
  await page.reload();
  await groupInput.waitFor({ state: "visible" });
  const persistedName = await groupInput.inputValue();
  if (persistedName !== groupName) {
    throw new Error(`persisted group name = ${JSON.stringify(persistedName)}, want ${JSON.stringify(groupName)}`);
  }

  // 4. Start recording, then wait for the live SSE connection before asking Go for a LAN query.
  const menuBtn = page.locator(".mobile-dropdown-btn");
  if (await menuBtn.isVisible()) await menuBtn.click();
  const tab = (name) => page.getByRole("tab", { name, exact: true });
  const streamReady = () => page.waitForResponse(
    (r) => r.url().endsWith("/api/v1/dns/journal") && r.status() === 200,
  );
  const start = { name: "Start recording", exact: true };
  let button = page.getByRole("button", start);
  if (await tab("Journal").isVisible()) {
    await tab("Journal").click();
  } else {
    // Settings opens an idle stream and replaces it when recording is confirmed.
    const idle = streamReady();
    await tab("Settings").click();
    await tab("DNS queries").click();
    await idle;
    await button.click();
    button = page.getByRole("dialog", { name: "Enable DNS recording?" }).getByRole("button", start);
  }
  await Promise.all([streamReady(), button.click()]);
  await page.getByRole("button", { name: "Stop recording", exact: true }).waitFor();

  process.stdout.write("READY_FOR_DNS\n");

  // 5. Verify the live DNS entry arrives over SSE with the group created in step 2.
  const entry = page
    .locator(".journal-page .entry")
    .filter({ has: page.locator(".name", { hasText: domain }) });
  await entry.waitFor({ state: "visible" });
  const matched = (await entry.locator(".result .match").textContent())?.trim();
  if (matched !== groupName) {
    throw new Error(`journal match = ${JSON.stringify(matched)}, want ${JSON.stringify(groupName)}`);
  }

  if (errors.length > 0) {
    throw new Error(`browser errors:\n${errors.join("\n")}`);
  }
} finally {
  await browser.close();
}
