import { tick, untrack } from "svelte";

import { interfaces } from "../../data/interfaces.svelte";
import { t } from "../../data/locale.svelte";
import { ChangeTracker } from "../../utils/change-tracker.svelte";

import { type Subscription, type SubscriptionRule } from "../../types";
import { randomId } from "../../utils/defaults";
import { overlay, toast } from "../../utils/events";
import { fetcher, HttpError } from "../../utils/fetcher";
import { isEmptyRule, isValidRule } from "../../utils/rule-validators";

export const SUBSCRIPTIONS_STORE_CONTEXT = Symbol("subscriptions-store");

const SEARCH_DEBOUNCE_MS = 150 as const;

const clamp = (value: number, min: number, max: number) => Math.max(min, Math.min(max, value));

export function normalizeSubscriptionUrl(value: string) {
  return value.trim();
}

export function validateSubscriptionUrl(value: string) {
  const normalized = normalizeSubscriptionUrl(value);
  if (!normalized) return false;

  try {
    new URL(normalized);
    return true;
  } catch {
    return false;
  }
}

// "/" cannot appear in a Linux interface name, so this never collides with a real one.
const DIRECT_FETCH = "/direct";

export function fetchInterfaceOptions() {
  return [
    { value: DIRECT_FETCH, label: t("Direct") },
    ...interfaces.list
      .filter((item) => item.id !== "blackhole")
      .map((item) => ({ value: item.id, label: item.id, description: item.name })),
  ];
}

export const toFetchSelect = (fetchInterface: string | undefined) => fetchInterface || DIRECT_FETCH;
export const fromFetchSelect = (value: string) => (value === DIRECT_FETCH ? "" : value);

export type VisibleSubscription = {
  group_index: number;
  ruleIndices: number[] | null;
};

export type SubscriptionDragData = {
  group_id: string;
  group_index: number;
  name: string;
  count: number;
};

export type SubscriptionDropSlotData = {
  group_index: number;
  insert: "before" | "after";
};

type AddSubscriptionPayload = {
  url: string;
  name: string;
  rules: SubscriptionRule[];
  interface: string;
  fetchInterface: string;
  interval: number;
};

type SubscriptionsStoreOptions = {
  onRenderComplete?: () => void;
};

export class SubscriptionsStore {
  onRenderComplete?: () => void;

  tracker = $state(new ChangeTracker<Subscription[]>([]));
  data = $derived.by(() => this.tracker.data);
  dataRevision = $state(0);
  #rulesValidCache = new WeakMap<SubscriptionRule[], boolean>();

  get valid_rules() {
    this.dataRevision;
    const raw = this.tracker.rawData;
    return untrack(() =>
      raw.every((subscription) => {
        let valid = this.#rulesValidCache.get(subscription.rules);
        if (valid === undefined) {
          valid = subscription.rules.every(isValidRule);
          this.#rulesValidCache.set(subscription.rules, valid);
        }
        return valid;
      }),
    );
  }
  subscriptionUrlErrors = $derived.by(() => {
    const errors = new Map<string, string>();
    const idsByUrl = new Map<string, string[]>();

    for (const subscription of this.data) {
      const normalizedUrl = normalizeSubscriptionUrl(subscription.url ?? "");

      if (!validateSubscriptionUrl(normalizedUrl)) {
        errors.set(subscription.id, "Invalid URL");
        continue;
      }

      const ids = idsByUrl.get(normalizedUrl) ?? [];
      ids.push(subscription.id);
      idsByUrl.set(normalizedUrl, ids);
    }

    for (const ids of idsByUrl.values()) {
      if (ids.length <= 1) continue;
      for (const id of ids) {
        errors.set(id, "Subscription already exists");
      }
    }

    return errors;
  });
  valid_subscription_urls = $derived(this.subscriptionUrlErrors.size === 0);

  open_state = $state<Record<string, boolean>>({});

  searchValue = $state("");
  visibleSubscriptions = $state<VisibleSubscription[]>([]);
  searchPending = $state(false);

  normalizedSearch = $derived(this.searchValue.trim().toLowerCase());
  searchActive = $derived(Boolean(this.normalizedSearch));

  visibilityMap = $derived(
    new Map(this.visibleSubscriptions.map((entry) => [entry.group_index, entry.ruleIndices])),
  );

  firstVisibleSubscriptionIndex = $derived(
    this.searchActive
      ? this.visibleSubscriptions.length
        ? this.visibleSubscriptions[0].group_index
        : -1
      : 0,
  );

  noVisibleSubscriptions = $derived(
    this.searchActive && !this.searchPending && this.visibleSubscriptions.length === 0,
  );

  fetchError = $state(false);
  dataLoaded = $state(false);
  finishedSubscriptionsCount = $state(0);

  isAllRendered = $derived(
    this.dataLoaded &&
      (this.data.length === 0 ||
        this.finishedSubscriptionsCount >= this.data.length ||
        this.searchActive),
  );

  isEmptyData = $derived(
    this.dataLoaded &&
      !this.fetchError &&
      !this.searchActive &&
      !this.searchPending &&
      this.data.length === 0,
  );

  renderSubscriptionsLimit = $state(1);
  focusRequest = $state<{ subscriptionId: string; ruleId: string; nonce: number } | null>(null);
  focusedRuleId = $state<string | null>(null);
  #focusedRuleTimer: number | null = null;
  renderSubscriptionsTimeout: number | null = null;

  #forcedSubscriptionIds = new Set<string>();
  #forcedRuleIdsBySubscription = new Map<string, Set<string>>();
  #forcedSearchKey = "";
  #debounceTimer: number | null = null;
  #dispose: (() => void) | null = null;

  constructor(options: SubscriptionsStoreOptions = {}) {
    this.onRenderComplete = options.onRenderComplete;
    this.#setupEffects();
  }

  #setupEffects() {
    this.#dispose = $effect.root(() => {
      $effect(() => {
        const query = this.normalizedSearch;
        this.dataRevision;
        this.data.length;

        if (this.#debounceTimer) {
          clearTimeout(this.#debounceTimer);
          this.#debounceTimer = null;
        }

        if (!query) {
          this.visibleSubscriptions = this.data.map((_, index) => ({
            group_index: index,
            ruleIndices: null,
          }));
          this.searchPending = false;
          return;
        }

        this.searchPending = true;

        if (typeof window === "undefined") {
          this.performSearch();
          return;
        }

        this.#debounceTimer = window.setTimeout(() => this.performSearch(), SEARCH_DEBOUNCE_MS);
      });

      $effect(() => {
        if (this.searchActive) {
          this.renderSubscriptionsLimit = this.data.length;
          if (this.renderSubscriptionsTimeout) {
            clearTimeout(this.renderSubscriptionsTimeout);
            this.renderSubscriptionsTimeout = null;
          }
        } else {
          this.scheduleSubscriptionsNext();
        }
      });

      $effect(() => {
        this.data.length;
        this.scheduleSubscriptionsNext();
      });

      $effect(() => {
        if (this.isAllRendered) {
          this.onRenderComplete?.();
        }
      });

      return () => {
        if (this.#debounceTimer) {
          clearTimeout(this.#debounceTimer);
          this.#debounceTimer = null;
        }

        if (this.renderSubscriptionsTimeout) {
          clearTimeout(this.renderSubscriptionsTimeout);
          this.renderSubscriptionsTimeout = null;
        }

        if (this.#focusedRuleTimer) {
          clearTimeout(this.#focusedRuleTimer);
          this.#focusedRuleTimer = null;
        }
      };
    });
  }

  destroy() {
    if (this.#dispose) {
      this.#dispose();
      this.#dispose = null;
    }
  }

  mount = async () => {
    this.finishedSubscriptionsCount = 0;
    this.fetchError = false;
    try {
      const fetched =
        (await fetcher.get<{ subscriptions: Subscription[] }>("/subscriptions"))?.subscriptions ??
        [];
      this.tracker = new ChangeTracker(fetched);
      this.dataRevision = 0;
    } catch (error) {
      this.fetchError = true;
      console.error("Failed to load subscriptions:", error);
    } finally {
      this.dataLoaded = true;
    }
  };

  /**
   * Reloads subscriptions from the server, e.g. after a background auto-update brought new rules. Unsaved
   * edits are never thrown away: returns false and keeps the data as is when there are any.
   */
  refresh = async () => {
    if (this.tracker.isDirty) return false;
    const fetched =
      (await fetcher.get<{ subscriptions: Subscription[] }>("/subscriptions"))?.subscriptions ?? [];
    // The user may have started editing while the request was in flight.
    if (this.tracker.isDirty) return false;
    this.tracker = new ChangeTracker(fetched);
    this.dataRevision += 1;
    return true;
  };

  #resetForcedVisibility(searchKey: string) {
    if (!this.#forcedSearchKey) return;
    if (this.#forcedSearchKey !== searchKey) {
      this.#forcedSubscriptionIds.clear();
      this.#forcedRuleIdsBySubscription.clear();
      this.#forcedSearchKey = "";
    }
  }

  forceVisibleGroup(groupId: string) {
    if (!this.normalizedSearch) return;
    this.#forcedSubscriptionIds.add(groupId);
    this.#forcedSearchKey = this.normalizedSearch;
  }

  forceVisibleRule(groupId: string, ruleId: string) {
    if (!this.normalizedSearch) return;
    let forced = this.#forcedRuleIdsBySubscription.get(groupId);
    if (!forced) {
      forced = new Set<string>();
      this.#forcedRuleIdsBySubscription.set(groupId, forced);
    }
    forced.add(ruleId);
    this.#forcedSearchKey = this.normalizedSearch;
  }

  hasRule = (subscriptionId: string, ruleId: string) =>
    this.tracker.rawData.some(
      (subscription) =>
        subscription.id === subscriptionId && subscription.rules.some((rule) => rule.id === ruleId),
    );

  /** Opens the subscription, turns to the rule's page, scrolls to it and highlights it for a moment. */
  focusRule = (subscriptionId: string, ruleId: string, durationMs = 2200) => {
    const index = this.data.findIndex((subscription) => subscription.id === subscriptionId);
    if (index < 0) return false;

    if (this.searchActive) {
      this.forceVisibleRule(subscriptionId, ruleId);
      this.performSearch();
    }
    this.renderSubscriptionsLimit = Math.max(this.renderSubscriptionsLimit, index + 1);
    this.open_state[subscriptionId] = true;
    this.focusRequest = { subscriptionId, ruleId, nonce: (this.focusRequest?.nonce ?? 0) + 1 };

    if (this.#focusedRuleTimer) {
      clearTimeout(this.#focusedRuleTimer);
      this.#focusedRuleTimer = null;
    }
    this.focusedRuleId = null;
    if (typeof window === "undefined") {
      this.focusedRuleId = ruleId;
      return true;
    }
    requestAnimationFrame(() => {
      this.focusedRuleId = ruleId;
      this.#focusedRuleTimer = window.setTimeout(() => {
        this.#focusedRuleTimer = null;
        if (this.focusedRuleId === ruleId) this.focusedRuleId = null;
      }, durationMs);
    });
    return true;
  };

  consumeFocusRequest = (nonce: number) => {
    if (this.focusRequest?.nonce === nonce) this.focusRequest = null;
  };

  removeForcedGroup(groupId: string) {
    this.#forcedSubscriptionIds.delete(groupId);
    this.#forcedRuleIdsBySubscription.delete(groupId);
  }

  removeForcedRule(groupId: string, ruleId: string) {
    const forced = this.#forcedRuleIdsBySubscription.get(groupId);
    if (!forced) return;
    forced.delete(ruleId);
    if (!forced.size) this.#forcedRuleIdsBySubscription.delete(groupId);
  }

  moveForcedRule(sourceGroupId: string, targetGroupId: string, ruleId: string) {
    if (sourceGroupId === targetGroupId) return;
    const forced = this.#forcedRuleIdsBySubscription.get(sourceGroupId);
    if (!forced?.has(ruleId)) return;
    forced.delete(ruleId);
    if (!forced.size) this.#forcedRuleIdsBySubscription.delete(sourceGroupId);
    let targetForced = this.#forcedRuleIdsBySubscription.get(targetGroupId);
    if (!targetForced) {
      targetForced = new Set<string>();
      this.#forcedRuleIdsBySubscription.set(targetGroupId, targetForced);
    }
    targetForced.add(ruleId);
  }

  performSearch() {
    const query = this.normalizedSearch;
    this.#resetForcedVisibility(query);

    if (!query) {
      this.visibleSubscriptions = this.data.map((_, index) => ({
        group_index: index,
        ruleIndices: null,
      }));
      this.searchPending = false;
      return;
    }

    const subscriptions = this.tracker.rawData;
    const nextVisible: VisibleSubscription[] = [];

    for (let i = 0; i < subscriptions.length; i++) {
      const subscription = subscriptions[i];
      const isForcedSubscription = this.#forcedSubscriptionIds.has(subscription.id);

      const nameMatches = (subscription.name || "").toLowerCase().includes(query);
      const urlMatches = (subscription.url || "").toLowerCase().includes(query);

      if (isForcedSubscription || nameMatches || urlMatches) {
        nextVisible.push({ group_index: i, ruleIndices: null });
        continue;
      }

      const matchedRuleIndices: number[] = [];
      const forcedRules = this.#forcedRuleIdsBySubscription.get(subscription.id);
      const rules = subscription.rules;

      for (let ruleIndex = 0; ruleIndex < rules.length; ruleIndex++) {
        const rule = rules[ruleIndex];
        const isForcedRule = forcedRules?.has(rule.id);
        const patternMatches = (rule.rule || "").toLowerCase().includes(query);
        if (isForcedRule || patternMatches) {
          matchedRuleIndices.push(ruleIndex);
        }
      }

      if (matchedRuleIndices.length > 0) {
        nextVisible.push({ group_index: i, ruleIndices: matchedRuleIndices });
      }
    }

    this.visibleSubscriptions = nextVisible;
    this.searchPending = false;
  }

  async persistChanges() {
    const rawData = $state.snapshot(this.data).map((subscription) => ({
      ...subscription,
      url: normalizeSubscriptionUrl(subscription.url),
      rules: subscription.rules.filter((rule) => !isEmptyRule(rule)),
    }));
    try {
      await fetcher.put("/subscriptions", { subscriptions: rawData });
      this.tracker.reset(rawData);
      this.markDataRevision();
      return true;
    } catch {
      return false;
    }
  }

  markDataRevision = () => {
    this.dataRevision += 1;
  };

  invalidateRulesValidity(index: number) {
    const subscription = this.tracker.rawData[index];
    if (subscription) this.#rulesValidCache.delete(subscription.rules);
    this.markDataRevision();
  }

  toConfigPayload() {
    return $state
      .snapshot(this.data)
      .map(({ rules: _rules, lastUpdate: _lastUpdate, ...subscription }) => ({
        ...subscription,
        url: normalizeSubscriptionUrl(subscription.url),
      }));
  }

  async importSubscriptions(subscriptions: Subscription[], replace: boolean) {
    if (!subscriptions.length) return 0;

    let failed = 0;
    const imported = await Promise.all(
      subscriptions.map(async (subscription): Promise<Subscription> => {
        const url = normalizeSubscriptionUrl(subscription.url);
        let rules: SubscriptionRule[] = [];
        let lastUpdate = 0;

        if (!validateSubscriptionUrl(url)) {
          failed += 1;
        } else {
          try {
            const query = new URLSearchParams({ url });
            if (subscription.fetchInterface) {
              query.set("fetchInterface", subscription.fetchInterface);
            }
            const res = await fetcher.get<{ rules?: SubscriptionRule[] }>(
              `/subscriptions/rules?${query}`,
              { silent: true },
            );
            rules = (res?.rules ?? []).map((rule) => ({ ...rule, id: randomId() }));
            lastUpdate = Math.floor(Date.now() / 1000);
          } catch (error) {
            if (error instanceof Error && error.message === "Unauthorized") throw error;
            console.error("Failed to fetch subscription rules during import:", url, error);
            failed += 1;
          }
        }

        return { ...subscription, id: randomId(), url, rules, lastUpdate };
      }),
    );

    if (replace) {
      this.finishedSubscriptionsCount = 0;
      this.renderSubscriptionsLimit = 1;
      this.data.splice(0, this.data.length);
      this.open_state = {};
    }

    this.data.unshift(...imported);
    this.fetchError = false;
    if (this.searchActive) {
      for (const subscription of imported) {
        this.forceVisibleGroup(subscription.id);
      }
    }
    this.markDataRevision();
    return failed;
  }

  normalizeSubscriptionUrl(index: number) {
    const subscription = this.data[index];
    if (!subscription) return;

    const normalizedUrl = normalizeSubscriptionUrl(subscription.url);
    if (subscription.url === normalizedUrl) return;

    subscription.url = normalizedUrl;
    this.markDataRevision();
  }

  async syncSubscription(index: number) {
    const subscription = this.data[index];
    if (!subscription) return;

    this.normalizeSubscriptionUrl(index);
    const normalizedUrl = normalizeSubscriptionUrl(subscription.url);
    const urlError = this.subscriptionUrlErrors.get(subscription.id);
    if (urlError) {
      toast.error(t(urlError));
      return;
    }

    overlay.show(t("syncing..."));
    try {
      const updated = await fetcher.post<{
        rules: SubscriptionRule[];
        lastUpdate: number;
        url?: string;
      }>(
        `/subscriptions/${subscription.id}/sync`,
        {
          url: normalizedUrl,
          fetchInterface: subscription.fetchInterface ?? "",
        },
        { silent: true },
      );

      this.tracker.acknowledgeUpdate(subscription, {
        url: updated.url ?? normalizedUrl,
        rules: updated.rules,
        lastUpdate: updated.lastUpdate,
      });

      this.markDataRevision();
      toast.success(t("Synced"));
    } catch (error) {
      console.error(error);
      if (error instanceof HttpError && error.status === 409) {
        // Подписку изменили, пока сервер её скачивал; результат отброшен.
        toast.error(t("Subscription was changed during sync, try again"));
      } else if (!(error instanceof Error && error.message === "Unauthorized")) {
        toast.error(t("Failed to sync"));
      }
    } finally {
      overlay.hide();
    }
  }

  deleteSubscription = (index: number, confirmed = false) => {
    if (!confirmed && !confirm(t("Delete this subscription?"))) return;
    const removed = this.data[index];
    if (!removed) return;

    this.data.splice(index, 1);
    delete this.open_state[removed.id];
    this.removeForcedGroup(removed.id);
    this.markDataRevision();
  };

  async addSubscription(payload: AddSubscriptionPayload) {
    const nextSubscription: Subscription = {
      id: randomId(),
      name: payload.name,
      url: payload.url,
      rules: payload.rules,
      enable: true,
      interface: payload.interface || "",
      fetchInterface: payload.fetchInterface,
      lastUpdate: Math.floor(Date.now() / 1000),
      interval: payload.interval,
    };

    overlay.show(t("adding subscription..."));
    try {
      await fetcher.post("/subscriptions", nextSubscription, { silent: true });
      this.data.push(nextSubscription);
      this.tracker.acknowledgeNewItem(this.data, nextSubscription, "end");
      this.renderSubscriptionsLimit = Math.max(this.renderSubscriptionsLimit, this.data.length);
      this.open_state[nextSubscription.id] = true;
      if (this.searchActive) {
        this.forceVisibleGroup(nextSubscription.id);
        this.performSearch();
      }
      this.markDataRevision();
      toast.success(t("Added"));
      if (typeof window !== "undefined") {
        await tick();
        requestAnimationFrame(() => {
          const target = document.querySelector<HTMLElement>(
            `.subscription-panel[data-uuid="${nextSubscription.id}"]`,
          );
          if (!target) return;
          const header = target.querySelector<HTMLElement>(".subscription-header") ?? target;
          const rect = header.getBoundingClientRect();
          if (rect.top < 0 || rect.bottom > window.innerHeight) {
            const reduced = window.matchMedia?.("(prefers-reduced-motion: reduce)")?.matches;
            target.scrollIntoView({ behavior: reduced ? "auto" : "smooth", block: "start" });
          }
        });
      }
    } catch (error) {
      console.error(error);
      if (!(error instanceof Error && error.message === "Unauthorized")) {
        toast.error(t("Failed to add subscription"));
      }
    } finally {
      overlay.hide();
    }
  }

  changeSubscriptionIndex(
    from_index: number,
    to_index: number,
    insert: "before" | "after" = "before",
  ) {
    if (from_index === to_index && insert !== "after") return;
    if (from_index < 0 || from_index >= this.data.length) return;

    const subscription = this.data[from_index];
    if (!subscription) return;

    this.data.splice(from_index, 1);

    let target = insert === "after" ? to_index + 1 : to_index;
    if (from_index < target) target -= 1;

    target = clamp(target, 0, this.data.length);
    this.data.splice(target, 0, subscription);

    this.markDataRevision();
  }

  handleSubscriptionSlotDrop = (source: SubscriptionDragData, target: SubscriptionDropSlotData) => {
    const { group_index: from_index } = source;
    const { group_index: to_index, insert } = target;
    this.changeSubscriptionIndex(from_index, to_index, insert);
  };

  handleSubscriptionFinished = () => {
    this.finishedSubscriptionsCount += 1;
  };

  scheduleSubscriptionsNext() {
    if (typeof window === "undefined") return;
    if (this.renderSubscriptionsTimeout) return;
    if (this.renderSubscriptionsLimit >= this.data.length) return;

    this.renderSubscriptionsTimeout = window.setTimeout(() => {
      this.renderSubscriptionsTimeout = null;
      if (this.searchActive) {
        this.renderSubscriptionsLimit = this.data.length;
        return;
      }
      this.renderSubscriptionsLimit = Math.min(this.renderSubscriptionsLimit + 2, this.data.length);
      this.scheduleSubscriptionsNext();
    }, 15);
  }
}
