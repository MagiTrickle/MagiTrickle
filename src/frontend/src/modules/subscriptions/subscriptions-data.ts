import { type Subscription, type SubscriptionRule } from "../../types";

export type YieldToMain = () => Promise<void>;

function randomId(length = 8) {
  const characters = "0123456789abcdef";
  let result = "";
  for (let i = 0; i < length; i++) {
    const randomIndex = Math.floor(Math.random() * characters.length);
    result += characters[randomIndex];
  }
  return result;
}

export async function cloneSubscriptionsWithNewIds(
  subscriptions: Subscription[],
  yieldToMain?: YieldToMain,
  chunkSize = 20,
) {
  const cloned: Subscription[] = [];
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

  for (let i = 0; i < subscriptions.length; i += chunkSize) {
    const end = Math.min(i + chunkSize, subscriptions.length);
    for (let index = i; index < end; index++) {
      const source = subscriptions[index];
      const clonedRules: SubscriptionRule[] = [];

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

      if (index < subscriptions.length - 1) {
        await maybeYield();
      }
    }
    if (end < subscriptions.length) {
      await maybeYield(true);
    }
  }

  return cloned;
}

export async function prependSubscriptions(
  target: Subscription[],
  openState: Record<string, boolean>,
  subscriptions: Subscription[],
  yieldToMain?: YieldToMain,
  chunkSize = 25,
) {
  for (let end = subscriptions.length; end > 0; end -= chunkSize) {
    const start = Math.max(0, end - chunkSize);
    const chunk = subscriptions.slice(start, end);

    target.unshift(...chunk);
    for (let i = 0; i < chunk.length; i++) {
      openState[chunk[i].id] = true;
    }

    if (yieldToMain && start > 0) {
      await yieldToMain();
    }
  }
}

export function toConfigPayload(subscriptions: Subscription[]) {
  return { subscriptions: structuredClone(subscriptions) };
}
