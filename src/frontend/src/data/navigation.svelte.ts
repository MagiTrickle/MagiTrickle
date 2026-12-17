import type { GroupsStore } from "../modules/groups/groups.svelte";
import type { SubscriptionsStore } from "../modules/subscriptions/subscriptions.svelte";

export type AppTab = "groups" | "subscriptions" | "journal";

/** App-wide navigation: lets one tab send the user to a rule on another one. */
class Navigation {
  activeTab = $state<string>("groups");
  groups = $state.raw<GroupsStore | null>(null);
  subscriptions = $state.raw<SubscriptionsStore | null>(null);

  /** Switches to the groups tab and highlights the rule; false if it is not there (anymore). */
  focusGroupRule(groupId: string, ruleId: string) {
    if (!this.groups?.hasRule(groupId, ruleId)) return false;
    this.activeTab = "groups";
    return this.groups.focusRule(groupId, ruleId);
  }

  /**
   * Like focusGroupRule, but a rule missing here may have come with a background auto-update after the page
   * loaded: then the subscriptions are reloaded (unless they have unsaved edits) and looked up again.
   */
  async focusSubscriptionRule(
    subscriptionId: string,
    ruleId: string,
  ): Promise<"ok" | "missing" | "unsaved"> {
    const store = this.subscriptions;
    if (!store) return "missing";
    if (!store.hasRule(subscriptionId, ruleId)) {
      const refreshed = await store.refresh().catch(() => false);
      if (!refreshed && store.tracker.isDirty) return "unsaved";
      if (!store.hasRule(subscriptionId, ruleId)) return "missing";
    }
    this.activeTab = "subscriptions";
    return store.focusRule(subscriptionId, ruleId) ? "ok" : "missing";
  }
}

export const navigation = new Navigation();
