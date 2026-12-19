import assert from "node:assert";
import { describe, it } from "node:test";

import type { Group, Rule } from "../../src/types";
import { installSvelteRunesMocks } from "../mocks/setup-svelte-runes";

installSvelteRunesMocks();

const { parseConfig } = await import("../../src/types");

const {
  cloneGroupsWithNewIds,
  prependGroups,
  prependRules,
  restoreGroupRulesOrder,
  sortGroupRules,
  toConfigPayload,
} = await import("../../src/modules/groups/groups-data");

const makeRule = (id: string, pattern = `${id}.example.com`): Rule => ({
  id,
  enable: true,
  rule: pattern,
  type: "domain",
});

const makeGroup = (id: string, rules: Rule[] = []): Group => ({
  id,
  name: `group-${id}`,
  color: "#ffffff",
  interface: "all",
  enable: true,
  rules,
});

const makeExportedSubscription = (id: string, url = `https://${id}.example.com/list.txt`) => ({
  id,
  name: `sub-${id}`,
  interface: "wg0",
  fetchInterface: "wan0",
  enable: true,
  url,
  interval: 86400,
});

describe("Groups data API", () => {
  it("prepends groups in source order", async () => {
    const target: Group[] = [];

    await prependGroups(target, [makeGroup("g1"), makeGroup("g2")]);

    assert.deepStrictEqual(
      target.map((group) => group.id),
      ["g1", "g2"],
    );
  });

  it("prepends rules with stable order", async () => {
    const group = makeGroup("g1");
    const rules = [makeRule("r1"), makeRule("r2"), makeRule("r3")];

    await prependRules(group, rules);

    assert.deepStrictEqual(
      group.rules.map((rule) => rule.id),
      ["r1", "r2", "r3"],
    );
  });

  it("sorts and restores rule order", () => {
    const group = makeGroup("g1", [
      makeRule("r1", "beta.example.com"),
      makeRule("r2", "alpha.example.com"),
    ]);
    const initialOrder = group.rules.map((rule) => rule.id);

    sortGroupRules(group, "asc");
    assert.strictEqual(group.rules[0].rule, "alpha.example.com");

    const restored = restoreGroupRulesOrder(group, initialOrder);
    assert.strictEqual(restored, true);
    assert.deepStrictEqual(
      group.rules.map((rule) => rule.id),
      initialOrder,
    );
  });

  it("keeps rules added after sorting when restoring manual order", () => {
    const group = makeGroup("g1", [
      makeRule("r1", "beta.example.com"),
      makeRule("r2", "alpha.example.com"),
      makeRule("r3", "gamma.example.com"),
    ]);
    const initialOrder = group.rules.map((rule) => rule.id);

    sortGroupRules(group, "asc");
    group.rules.unshift(makeRule("r4", "delta.example.com"));
    sortGroupRules(group, "desc");

    const restored = restoreGroupRulesOrder(group, initialOrder);
    assert.strictEqual(restored, true);
    assert.deepStrictEqual(
      group.rules.map((rule) => rule.id),
      ["r1", "r2", "r3", "r4"],
    );
  });

  it("clones groups with fresh ids", async () => {
    const source = [makeGroup("g1", [makeRule("r1"), makeRule("r2")])];

    const cloned = await cloneGroupsWithNewIds(source);

    assert.strictEqual(cloned.length, 1);
    assert.notStrictEqual(cloned[0].id, "g1");
    assert.notStrictEqual(cloned[0].rules[0].id, "r1");
    assert.notStrictEqual(cloned[0].rules[1].id, "r2");
  });

  it("creates detached config payload without empty rules", () => {
    const groups = [makeGroup("g1", [makeRule("r1"), makeRule("r2", ""), makeRule("r3", "   ")])];
    const payload = toConfigPayload(groups);

    payload.groups[0].name = "mutated";

    assert.strictEqual(groups[0].name, "group-g1");
    assert.strictEqual(groups[0].rules.length, 3);
    assert.deepStrictEqual(
      payload.groups[0].rules.map((rule) => rule.id),
      ["r1"],
    );
  });

  it("parses configs with and without subscriptions and strips legacy rule names", () => {
    const legacy = parseConfig(
      JSON.stringify({
        groups: [
          {
            ...makeGroup("a1b2c3d4"),
            rules: [{ ...makeRule("11223344"), name: "legacy comment" }],
          },
        ],
      }),
    );
    assert.strictEqual(legacy.groups.length, 1);
    assert.strictEqual("name" in legacy.groups[0].rules[0], false);
    assert.deepStrictEqual(legacy.subscriptions, []);

    const full = parseConfig(
      JSON.stringify({
        groups: [makeGroup("a1b2c3d4")],
        subscriptions: [makeExportedSubscription("b2c3d4e5")],
      }),
    );
    assert.strictEqual(full.groups.length, 1);
    assert.strictEqual(full.subscriptions.length, 1);
    assert.strictEqual(full.subscriptions[0].url, "https://b2c3d4e5.example.com/list.txt");
    assert.strictEqual(full.subscriptions[0].fetchInterface, "wan0");
    assert.deepStrictEqual(full.subscriptions[0].rules, []);
    assert.strictEqual(full.subscriptions[0].lastUpdate, 0);

    const subsOnly = parseConfig(
      JSON.stringify({
        subscriptions: [makeExportedSubscription("b2c3d4e5")],
      }),
    );
    assert.deepStrictEqual(subsOnly.groups, []);
    assert.strictEqual(subsOnly.subscriptions.length, 1);

    assert.throws(() => parseConfig(JSON.stringify({ groups: [], subscriptions: "invalid" })));
  });
});
