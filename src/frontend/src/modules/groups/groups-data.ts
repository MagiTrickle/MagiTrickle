import { type Group, type Rule } from "../../types";
import { randomId } from "../../utils/defaults";
import { sortRules, type SortDirection, type SortField } from "../../utils/rule-sorter";
import { isEmptyRule } from "../../utils/rule-validators";

export type YieldToMain = () => Promise<void>;

export function cloneGroupWithNewIds(group: Group): Group {
  return {
    ...group,
    id: randomId(),
    rules: group.rules.map((rule) => ({
      ...rule,
      id: randomId(),
    })),
  };
}

export async function cloneGroupsWithNewIds(
  groups: Group[],
  yieldToMain?: YieldToMain,
  chunkSize = 20,
) {
  const cloned: Group[] = [];
  const now =
    typeof performance !== "undefined" && typeof performance.now === "function"
      ? () => performance.now()
      : () => Date.now();
  let lastYieldAt = now();
  const maybeYield = async (force = false) => {
    if (!yieldToMain) return;
    if (force || now() - lastYieldAt > 8) {
      await yieldToMain();
      lastYieldAt = now();
    }
  };

  for (let i = 0; i < groups.length; i += chunkSize) {
    const end = Math.min(i + chunkSize, groups.length);
    for (let index = i; index < end; index++) {
      const source = groups[index];
      const clonedRules: Rule[] = [];

      for (let ruleIndex = 0; ruleIndex < source.rules.length; ruleIndex++) {
        clonedRules.push({
          ...source.rules[ruleIndex],
          id: randomId(),
        });
        if (ruleIndex < source.rules.length - 1) {
          await maybeYield();
        }
      }

      cloned.push({
        ...source,
        id: randomId(),
        rules: clonedRules,
      });

      if (index < groups.length - 1) {
        await maybeYield();
      }
    }
    if (end < groups.length) {
      await maybeYield(true);
    }
  }

  return cloned;
}

export async function prependGroups(
  target: Group[],
  groups: Group[],
  yieldToMain?: YieldToMain,
  chunkSize = 25,
) {
  for (let end = groups.length; end > 0; end -= chunkSize) {
    const start = Math.max(0, end - chunkSize);
    const chunk = groups.slice(start, end);

    target.unshift(...chunk);

    if (yieldToMain && start > 0) {
      await yieldToMain();
    }
  }
}

export async function prependRules(
  group: Group,
  rules: Rule[],
  yieldToMain?: YieldToMain,
  chunkSize = 300,
) {
  for (let end = rules.length; end > 0; end -= chunkSize) {
    const start = Math.max(0, end - chunkSize);
    const chunk = rules.slice(start, end);

    group.rules.unshift(...chunk);

    if (yieldToMain && start > 0) {
      await yieldToMain();
    }
  }
}

export function sortGroupRules(group: Group, field: SortField, direction: SortDirection) {
  const sorted = sortRules(group.rules, field, direction);
  group.rules.splice(0, group.rules.length, ...sorted);
}

export function restoreGroupRulesOrder(group: Group, ruleIds: string[]) {
  const ruleMap = new Map(group.rules.map((rule) => [rule.id, rule]));
  const orderedRules = ruleIds
    .map((id) => ruleMap.get(id))
    .filter((rule): rule is Rule => Boolean(rule));

  if (!orderedRules.length) return false;

  const orderedRuleIds = new Set(orderedRules.map((rule) => rule.id));
  const remainingRules = group.rules.filter((rule) => !orderedRuleIds.has(rule.id));

  group.rules.splice(0, group.rules.length, ...orderedRules, ...remainingRules);
  return true;
}

export function stripEmptyRules(groups: Group[]): Group[] {
  return groups.map((group) => ({
    ...group,
    rules: group.rules.filter((rule) => !isEmptyRule(rule)),
  }));
}

function sameRule(a: Rule, b: Rule): boolean {
  return (
    a.id === b.id &&
    a.name === b.name &&
    a.rule === b.rule &&
    a.type === b.type &&
    a.enable === b.enable
  );
}

/** True when saving (which strips empty rules) would change the last loaded/saved groups. */
export function hasEffectiveGroupChanges(current: Group[], saved: Group[]): boolean {
  if (current.length !== saved.length) return true;

  for (let i = 0; i < current.length; i++) {
    const a = current[i];
    const b = saved[i];
    if (
      a.id !== b.id ||
      a.name !== b.name ||
      a.color !== b.color ||
      a.interface !== b.interface ||
      a.enable !== b.enable
    ) {
      return true;
    }

    let ai = 0;
    for (let bi = 0; bi < b.rules.length; bi++) {
      while (ai < a.rules.length && isEmptyRule(a.rules[ai])) ai++;
      if (ai === a.rules.length || !sameRule(a.rules[ai], b.rules[bi])) return true;
      ai++;
    }
    while (ai < a.rules.length && isEmptyRule(a.rules[ai])) ai++;
    if (ai !== a.rules.length) return true;
  }

  return false;
}

export function toConfigPayload(groups: Group[]) {
  return { groups: stripEmptyRules(structuredClone(groups)) };
}
