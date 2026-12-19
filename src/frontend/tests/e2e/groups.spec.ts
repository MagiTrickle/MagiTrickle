import { expect, test } from "@playwright/test";

import { GroupsPage } from "./pages/GroupsPage";

test.describe("Groups Management", () => {
  let groupsPage: GroupsPage;

  test.beforeEach(async ({ page }) => {
    groupsPage = new GroupsPage(page);

    // Mock Auth to be disabled
    await page.route("**/auth", async (route) => {
      await route.fulfill({ json: { enabled: false } });
    });

    // Mock initial empty groups
    await page.route("**/groups?with_rules=true", async (route) => {
      await route.fulfill({ json: { groups: [] } });
    });

    // Mock Interfaces fetch (it's called in App.svelte)
    await page.route("**/interfaces", async (route) => {
      await route.fulfill({ json: { interfaces: ["eth0", "wlan0"] } });
    });

    await groupsPage.goto();
  });

  test("should create a new group with a default rule", async ({ page }) => {
    // Expect no groups initially
    await expect(page.locator(".group-wrapper")).toHaveCount(0);
    // The "No groups yet" placeholder should be visible
    await expect(page.getByText("No groups yet")).toBeVisible();

    // Create group
    await groupsPage.createGroup();

    // Expect 1 group
    await expect(page.locator(".group-wrapper")).toHaveCount(1);

    // Check if default rule is added
    await expect(page.locator(".rule")).toHaveCount(1);
  });

  test("should edit group name", async () => {
    await groupsPage.createGroup();
    const newName = "My Test Group";
    await groupsPage.setGroupName(0, newName);

    // Verify input value
    const input = (await groupsPage.getGroupHeader(0)).locator("input.group-name");
    await expect(input).toHaveValue(newName);
  });

  test("should add a rule to a group", async ({ page }) => {
    await groupsPage.createGroup();

    // Add another rule
    await groupsPage.addRuleToGroup(0);

    // Expect 2 rules
    await expect(page.locator(".rule")).toHaveCount(2);
  });

  test("should save changes", async ({ page }) => {
    await groupsPage.createGroup();

    // Fill required fields to make the group valid
    await groupsPage.setGroupName(0, "Valid Group");
    await groupsPage.setRulePattern(0, 0, "domain.com");

    // Wait for validation to update (debounced check might happen)
    // The code does: setTimeout(checkRulesValidityState, 10) on some events,
    // and input events trigger it.
    // Wait for the button to become active
    await expect(groupsPage.saveButton).not.toHaveClass(/inactive/);

    // Mock save request
    let saveRequestReceived = false;
    await page.route("**/groups?save=true", async (route) => {
      saveRequestReceived = true;
      const body = route.request().postDataJSON();
      // Verify body has the group
      expect(body.groups).toHaveLength(1);
      expect(body.groups[0].name).toBe("Valid Group");
      expect("name" in body.groups[0].rules[0]).toBe(false);
      await route.fulfill({ status: 200, json: {} });
    });

    await groupsPage.save();

    expect(saveRequestReceived).toBe(true);

    // Wait for toast or success indication
    await expect(page.getByText("Saved")).toBeVisible();
    expect(saveRequestReceived).toBe(true);
  });

  test("should not flag empty rules as invalid and should omit them when saving", async ({
    page,
  }) => {
    await groupsPage.createGroup();
    await groupsPage.setGroupName(0, "Gemini");
    await groupsPage.setRulePattern(0, 0, "gemini.gstatic.com");

    // Add an empty rule and a whitespace-only rule
    await groupsPage.addRuleToGroup(0);
    await groupsPage.addRuleToGroup(0);
    await groupsPage.setRulePattern(0, 0, "   ");

    await expect(page.locator(".group-invalid-indicator")).toHaveCount(0);
    await expect(page.locator(".rule-invalid-indicator")).toHaveCount(0);
    await expect(page.locator(".rule .pattern input.invalid")).toHaveCount(0);
    await expect(groupsPage.saveButton).not.toHaveClass(/inactive/);

    let savedRules: { rule: string }[] = [];
    await page.route("**/groups?save=true", async (route) => {
      const body = route.request().postDataJSON();
      savedRules = body.groups[0].rules;
      await route.fulfill({ status: 200, json: {} });
    });

    await groupsPage.save();

    await expect(page.getByText("Saved")).toBeVisible();
    expect(savedRules).toHaveLength(1);
    expect(savedRules[0].rule).toBe("gemini.gstatic.com");
    await expect(page.locator(".rule")).toHaveCount(1);
    await expect(groupsPage.saveButton).toHaveClass(/inactive/);

    // Adding only an empty rule to a clean group should not offer saving
    await groupsPage.addRuleToGroup(0);
    await expect(page.locator(".group-invalid-indicator")).toHaveCount(0);
    await expect(page.locator(".rule-invalid-indicator")).toHaveCount(0);
    await expect(groupsPage.saveButton).toHaveClass(/inactive/);

    // Clearing an existing saved rule changes the config, so saving becomes available
    await groupsPage.setRulePattern(0, 1, "");
    await expect(groupsPage.saveButton).not.toHaveClass(/inactive/);
  });

  test("should enable save after switching rule type to IPv6 for IPv6 pattern", async ({
    page,
  }) => {
    await groupsPage.createGroup();

    await groupsPage.setGroupName(0, "IPv6 Group");
    await groupsPage.setRulePattern(0, 0, "2001:db8::1");

    const patternInput = (await groupsPage.getRule(0, 0)).locator(".pattern input");
    const groupIndicator = page.locator(".group-invalid-indicator .alert-indicator.error").first();
    const ruleIndicator = (await groupsPage.getRule(0, 0)).locator(".rule-invalid-indicator");

    await expect(groupsPage.saveButton).toHaveClass(/inactive/);
    await expect(groupIndicator).toBeVisible();
    await expect(groupIndicator).toHaveCSS("color", "rgb(248, 81, 73)");
    await expect(ruleIndicator).toBeVisible();
    await expect(ruleIndicator).toHaveCSS("color", "rgb(248, 81, 73)");
    await expect(patternInput).not.toHaveCSS("border-bottom-color", "rgb(248, 81, 73)");

    await groupsPage.setRuleType(0, 0, "IPv6 subnet");

    await expect(patternInput).not.toHaveClass(/invalid/);
    await expect(groupIndicator).toHaveCount(0);
    await expect(ruleIndicator).toHaveCount(0);
    await expect(groupsPage.saveButton).not.toHaveClass(/inactive/);
  });

  test("should delete a rule", async ({ page }) => {
    await groupsPage.createGroup();
    // Initially 1 rule (default)
    await groupsPage.addRuleToGroup(0);
    // Now 2 rules
    await expect(page.locator(".rule")).toHaveCount(2);

    await groupsPage.deleteRule(0, 0); // Delete first rule
    await expect(page.locator(".rule")).toHaveCount(1);
  });

  test("should delete a group", async ({ page }) => {
    await groupsPage.createGroup();
    await expect(page.locator(".group-wrapper")).toHaveCount(1);

    // Handle confirmation dialog
    page.on("dialog", (dialog) => dialog.accept());

    await groupsPage.deleteGroup(0);
    await expect(page.locator(".group-wrapper")).toHaveCount(0);
  });

  test("should sort rules", async ({ page }) => {
    await groupsPage.createGroup();
    // 1st rule
    await groupsPage.setRulePattern(0, 0, "b.example.com");

    // 2nd rule
    await groupsPage.addRuleToGroup(0);
    await groupsPage.setRulePattern(0, 0, "a.example.com");

    // Initial order: a.example.com (top), b.example.com (bottom) because addRuleToGroup adds to start (unshift).
    const rules = page.locator(".rule");
    await expect(rules.nth(0).locator(".pattern input")).toHaveValue("a.example.com");
    await expect(rules.nth(1).locator(".pattern input")).toHaveValue("b.example.com");

    // Click Sort by Pattern (header)
    const patternHeader = page
      .locator(".group-rules-header-column.clickable")
      .filter({ hasText: "Pattern" });
    await patternHeader.click();

    // 1st click: Ascending -> a.example.com, b.example.com.
    await expect(rules.nth(0).locator(".pattern input")).toHaveValue("a.example.com");
    await expect(rules.nth(1).locator(".pattern input")).toHaveValue("b.example.com");

    // 2nd click: Descending -> b.example.com, a.example.com.
    await patternHeader.click();
    await expect(rules.nth(0).locator(".pattern input")).toHaveValue("b.example.com");
    await expect(rules.nth(1).locator(".pattern input")).toHaveValue("a.example.com");
  });

  test("should keep a newly added rule after cycling sort states", async ({ page }) => {
    await groupsPage.createGroup();
    await groupsPage.setGroupName(0, "Sorted Group");

    await groupsPage.setRulePattern(0, 0, "b.example.com");

    await groupsPage.addRuleToGroup(0);
    await groupsPage.setRulePattern(0, 0, "a.example.com");

    const patternHeader = page
      .locator(".group-rules-header-column.clickable")
      .filter({ hasText: "Pattern" });

    await patternHeader.click();

    await groupsPage.addRuleToGroup(0);
    await groupsPage.setRulePattern(0, 0, "c.example.com");

    await expect(page.locator(".rule")).toHaveCount(3);

    await patternHeader.click();
    await patternHeader.click();

    await expect(page.locator(".rule")).toHaveCount(3);
    const rulePatterns = await page
      .locator(".rule .pattern input")
      .evaluateAll((elements) => elements.map((element) => (element as HTMLInputElement).value));
    expect(rulePatterns).toHaveLength(3);
    expect(rulePatterns).toEqual(
      expect.arrayContaining(["a.example.com", "b.example.com", "c.example.com"]),
    );

    let savedRulePatterns: string[] = [];
    await page.route("**/groups?save=true", async (route) => {
      const body = route.request().postDataJSON();
      expect(body.groups).toHaveLength(1);
      expect(body.groups[0].rules).toHaveLength(3);
      savedRulePatterns = body.groups[0].rules.map((rule: { rule: string }) => rule.rule);
      await route.fulfill({ status: 200, json: {} });
    });

    await expect(groupsPage.saveButton).not.toHaveClass(/inactive/);
    await groupsPage.save();

    await expect(page.getByText("Saved")).toBeVisible();
    expect(savedRulePatterns).toEqual(
      expect.arrayContaining(["a.example.com", "b.example.com", "c.example.com"]),
    );
  });

  test("should render rule columns in number - pattern - type - enabled order without rule name", async ({
    page,
  }) => {
    await groupsPage.createGroup();
    await groupsPage.addRuleToGroup(0);

    const headerCols = page.locator(".group-rules-header-column");
    await expect(headerCols).toHaveText(["#2", "Pattern", "Type", "Enabled"]);
    await expect(page.locator(".rule .name")).toHaveCount(0);

    const firstRow = page.locator(".rule").first();
    await expect(firstRow.locator(".rule-number")).toHaveText("1");
    await expect(firstRow.locator(".pattern input")).toBeFocused();

    const [gripBox, numberBox, indexBox, patternBox, typeBox, actionsBox] = await Promise.all([
      firstRow.locator(".grip").boundingBox(),
      firstRow.locator(".rule-number").boundingBox(),
      firstRow.locator(".rule-index").boundingBox(),
      firstRow.locator(".pattern").boundingBox(),
      firstRow.locator(".type").boundingBox(),
      firstRow.locator(".actions").boundingBox(),
    ]);
    expect(gripBox!.x).toBeLessThan(numberBox!.x);
    expect(gripBox!.x + gripBox!.width).toBeLessThanOrEqual(numberBox!.x + 2);
    expect(indexBox!.x + indexBox!.width).toBeLessThanOrEqual(patternBox!.x);
    expect(patternBox!.x + patternBox!.width).toBeLessThanOrEqual(typeBox!.x);
    expect(typeBox!.x + typeBox!.width).toBeLessThanOrEqual(actionsBox!.x);
  });

  test("should toggle group enabled state", async () => {
    await groupsPage.createGroup();
    const groupHeader = await groupsPage.getGroupHeader(0);
    const toggle = groupHeader.locator(".enable-group");

    // Initial state: enabled (checked)
    await expect(toggle).toHaveAttribute("aria-checked", "true");

    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-checked", "false");
  });

  test("should collapse and expand group", async ({ page }) => {
    await groupsPage.createGroup();
    // Default is expanded. Content visible.
    await expect(page.locator(".group-rules")).toBeVisible();

    const groupHeader = await groupsPage.getGroupHeader(0);
    const collapseTrigger = groupHeader.locator("[data-collapsible-trigger]");

    // Collapse
    await collapseTrigger.click();
    await expect(page.locator(".group-rules")).toBeHidden();

    // Expand
    await collapseTrigger.click();
    await expect(page.locator(".group-rules")).toBeVisible();
  });

  test("should copy non-empty rule patterns to clipboard", async ({ page, context }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"], {
      origin: "http://localhost:5173",
    });

    await page.route("**/groups?with_rules=true", async (route) => {
      await route.fulfill({
        json: {
          groups: [
            {
              id: "12345678",
              name: "Clipboard Group",
              rules: [
                {
                  id: "11111111",
                  rule: "example.com",
                  type: "namespace",
                  enable: true,
                },
                {
                  id: "22222222",
                  rule: "   ",
                  type: "namespace",
                  enable: true,
                },
                {
                  id: "33333333",
                  rule: "192.168.1.1",
                  type: "subnet",
                  enable: true,
                },
              ],
              color: "#000000",
              enable: true,
              interface: "",
            },
          ],
        },
      });
    });

    await groupsPage.goto();

    await groupsPage.copyRulePatterns(0);

    await expect(page.getByText("Copied to clipboard")).toBeVisible();
    await expect
      .poll(async () => {
        const text = await page.evaluate(() => navigator.clipboard.readText());
        return text.replace(/\r\n/g, "\n");
      })
      .toBe("example.com\n192.168.1.1");
  });

  test("should show an error when there are no rule patterns to copy", async ({
    page,
    context,
  }) => {
    await context.grantPermissions(["clipboard-read", "clipboard-write"], {
      origin: "http://localhost:5173",
    });

    await page.route("**/groups?with_rules=true", async (route) => {
      await route.fulfill({
        json: {
          groups: [
            {
              id: "12345678",
              name: "Empty Clipboard Group",
              rules: [
                {
                  id: "11111111",
                  rule: "",
                  type: "namespace",
                  enable: true,
                },
                {
                  id: "22222222",
                  rule: "   ",
                  type: "namespace",
                  enable: true,
                },
              ],
              color: "#000000",
              enable: true,
              interface: "",
            },
          ],
        },
      });
    });

    await groupsPage.goto();
    await page.evaluate(() => navigator.clipboard.writeText("previous clipboard value"));

    await groupsPage.copyRulePatterns(0);

    await expect(page.getByText("Nothing to copy")).toBeVisible();
    await expect
      .poll(() => page.evaluate(() => navigator.clipboard.readText()))
      .toBe("previous clipboard value");
  });

  test("should paginate rules", async ({ page }) => {
    // Generate 60 rules
    const rules = Array.from({ length: 60 }, (_, i) => ({
      id: (10000000 + i).toString(), // 8 digit decimal string is mostly valid? Hex is safer.
      // 10000000 is 8 chars.
      rule: `rule${i}`,
      type: "namespace",
      enable: true,
    }));

    // Override mock
    await page.route("**/groups?with_rules=true", async (route) => {
      await route.fulfill({
        json: {
          groups: [
            {
              id: "12345678",
              name: "Large Group",
              rules: rules,
              color: "#000000",
              enable: true,
              interface: "",
            },
          ],
        },
      });
    });

    await groupsPage.goto(); // Reload to get new mock

    // Ensure group is expanded (fetched groups are closed by default)
    const groupRules = page.locator(".group-rules");
    if (!(await groupRules.isVisible())) {
      await page.locator("[data-collapsible-trigger]").first().click();
    }
    await expect(groupRules).toBeVisible();

    // Check total count header
    await expect(page.locator(".group-rules-header-column.total")).toHaveText("#60");

    // Check visible rules (first page 50)
    await expect(page.locator(".rule")).toHaveCount(50);

    // Check pagination controls
    // Button uses title attribute "Next Page"
    await expect(page.getByTitle("Next Page")).toBeVisible();

    // Go to next page
    await page.getByTitle("Next Page").click();

    // Check remaining 10
    await expect(page.locator(".rule")).toHaveCount(10);
  });

  test("should toggle rule enabled state", async () => {
    await groupsPage.createGroup();
    // Use the default rule
    const rule = await groupsPage.getRule(0, 0);
    // Switch in RuleRow is inside .actions -> Tooltip -> Switch
    // Switch renders button[role="switch"]
    const toggle = rule.locator('.actions button[role="switch"]');

    // Initial state: enabled (checked)
    await expect(toggle).toHaveAttribute("aria-checked", "true");

    await toggle.click();
    await expect(toggle).toHaveAttribute("aria-checked", "false");
  });

  test("should change group color", async () => {
    await groupsPage.createGroup();
    const groupHeader = await groupsPage.getGroupHeader(0);
    const colorInput = groupHeader.locator('input[type="color"]');
    // color input is often hidden/0-size, force fill
    await colorInput.fill("#ff0000", { force: true });
    await expect(colorInput).toHaveValue("#ff0000");
  });
});
