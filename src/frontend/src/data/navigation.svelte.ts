import type { GroupsStore } from "../modules/groups/groups.svelte";
import type { SubscriptionsStore } from "../modules/subscriptions/subscriptions.svelte";
import { t } from "./locale.svelte";

import { overlay, toast } from "../utils/events";

export type AppTab = "groups" | "subscriptions" | "journal";

/** App-wide navigation and shared save state across tabs. */
class Navigation {
  activeTab = $state<string>("groups");
  groups = $state.raw<GroupsStore | null>(null);
  subscriptions = $state.raw<SubscriptionsStore | null>(null);
  isSaving = $state(false);

  get groupsDirty() {
    return this.groups?.tracker.isDirty ?? false;
  }

  get subscriptionsDirty() {
    return this.subscriptions?.tracker.isDirty ?? false;
  }

  get groupsInvalid() {
    return this.groupsDirty && !(this.groups?.valid_rules ?? true);
  }

  get subscriptionsInvalid() {
    return (
      this.subscriptionsDirty &&
      !(
        (this.subscriptions?.valid_rules ?? true) &&
        (this.subscriptions?.valid_subscription_urls ?? true)
      )
    );
  }

  get hasUnsavedChanges() {
    return this.groupsDirty || this.subscriptionsDirty;
  }

  get canSave() {
    return (
      this.hasUnsavedChanges && !this.groupsInvalid && !this.subscriptionsInvalid && !this.isSaving
    );
  }

  get saveLabel() {
    const reasons = new Set<string>();
    if (
      this.groupsInvalid ||
      (this.subscriptionsDirty && !(this.subscriptions?.valid_rules ?? true))
    ) {
      reasons.add(t("Invalid rules"));
    }
    if (this.subscriptionsDirty) {
      for (const err of this.subscriptions?.subscriptionUrlErrors.values() ?? []) {
        reasons.add(t(err));
      }
    }
    return reasons.size ? Array.from(reasons).join(" · ") : t("Save Changes");
  }

  async saveAll() {
    if (!this.canSave || this.isSaving) return;
    const saveGroups = this.groupsDirty ? this.groups : null;
    const saveSubscriptions = this.subscriptionsDirty ? this.subscriptions : null;
    if (!saveGroups && !saveSubscriptions) return;

    this.isSaving = true;
    overlay.show(t("saving changes..."));
    try {
      let ok = true;
      if (saveGroups) ok = (await saveGroups.persistChanges()) && ok;
      if (saveSubscriptions) ok = (await saveSubscriptions.persistChanges()) && ok;
      if (ok) toast.success(t("Saved"));
    } finally {
      this.isSaving = false;
      overlay.hide();
    }
  }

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
