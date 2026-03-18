<script lang="ts">
  import Button from "../../../components/ui/Button.svelte";
  import Checkbox from "../../../components/ui/Checkbox.svelte";
  import GenericDialog from "../../../components/ui/GenericDialog.svelte";
  import Switch from "../../../components/ui/Switch.svelte";
  import { t } from "../../../data/locale.svelte";

  import { Check, Scan } from "../../../components/ui/icons";
  import type { Group, Subscription } from "../../../types";

  type ImportType = "groups" | "subscriptions";

  let {
    open = false,
    groups = [],
    subscriptions = [],
    fileName = "",
    showTabs = false,
    initialType = "groups",
    onclose,
    onimport,
  }: {
    open?: boolean;
    groups?: Group[];
    subscriptions?: Subscription[];
    fileName?: string;
    showTabs?: boolean;
    initialType?: ImportType;
    onclose?: () => void;
    onimport?: (
      data:
        | { type: "groups"; groups: Group[]; replace: boolean }
        | { type: "subscriptions"; subscriptions: Subscription[]; replace: boolean },
    ) => void;
  } = $props();

  let triedSubmit = $state(false);
  let groupSelection = $state(new Set<number>());
  let subscriptionSelection = $state(new Set<number>());
  let replaceMode = $state(false);
  let activeType = $state<ImportType>("groups");

  let hasGroups = $derived(groups.length > 0);
  let hasSubscriptions = $derived(subscriptions.length > 0);
  let tabsVisible = $derived(showTabs || (hasGroups && hasSubscriptions));
  let selectedCount = $derived(
    activeType === "groups" ? groupSelection.size : subscriptionSelection.size,
  );
  let totalCount = $derived(activeType === "groups" ? groups.length : subscriptions.length);
  let titleText = $derived(
    activeType === "groups" ? t("Select groups to import") : t("Select subscriptions to import"),
  );
  let validationText = $derived(
    activeType === "groups"
      ? t("Select at least one group")
      : t("Select at least one subscription"),
  );

  function resolveInitialType(): ImportType {
    if (initialType === "subscriptions" && hasSubscriptions) {
      return "subscriptions";
    }

    if (initialType === "groups" && hasGroups) {
      return "groups";
    }

    if (hasSubscriptions && !hasGroups) {
      return "subscriptions";
    }

    return "groups";
  }

  $effect(() => {
    if (!open) return;

    groupSelection = new Set(groups.map((_, index) => index));
    subscriptionSelection = new Set(subscriptions.map((_, index) => index));
    triedSubmit = false;
    replaceMode = false;
    activeType = resolveInitialType();
  });

  function setActiveType(type: ImportType) {
    if (type === "groups" && !hasGroups) return;
    if (type === "subscriptions" && !hasSubscriptions) return;

    activeType = type;
    triedSubmit = false;
  }

  function toggleItem(index: number, checked: boolean) {
    if (activeType === "groups") {
      const next = new Set(groupSelection);
      if (checked) {
        next.add(index);
      } else {
        next.delete(index);
      }
      groupSelection = next;
      return;
    }

    const next = new Set(subscriptionSelection);
    if (checked) {
      next.add(index);
    } else {
      next.delete(index);
    }
    subscriptionSelection = next;
  }

  function selectAll(value: boolean) {
    if (activeType === "groups") {
      groupSelection = value ? new Set(groups.map((_, index) => index)) : new Set();
      return;
    }

    subscriptionSelection = value ? new Set(subscriptions.map((_, index) => index)) : new Set();
  }

  function submit() {
    if (activeType === "groups") {
      const selectedGroups = groups.filter((_, index) => groupSelection.has(index));

      if (!selectedGroups.length) {
        triedSubmit = true;
        return;
      }

      onimport?.({ type: "groups", groups: selectedGroups, replace: replaceMode });
      close();
      return;
    }

    const selectedSubscriptions = subscriptions.filter((_, index) =>
      subscriptionSelection.has(index),
    );

    if (!selectedSubscriptions.length) {
      triedSubmit = true;
      return;
    }

    onimport?.({
      type: "subscriptions",
      subscriptions: selectedSubscriptions,
      replace: replaceMode,
    });
    close();
  }

  function close() {
    onclose?.();
  }
</script>

<GenericDialog
  {open}
  title={t("Import Config")}
  textareaValue=""
  textareaPlaceholder=""
  {triedSubmit}
  maxWidth={420}
  on:close={close}
  on:submit={submit}
>
  <div slot="body" class="import-config">
    {#if tabsVisible}
      <div class="import-tabs" role="tablist" aria-label={t("Import Config")}>
        <button
          type="button"
          role="tab"
          class="import-tab"
          class:active={activeType === "groups"}
          aria-selected={activeType === "groups"}
          disabled={!hasGroups}
          onclick={() => setActiveType("groups")}
        >
          {t("Groups")}
        </button>
        <button
          type="button"
          role="tab"
          class="import-tab"
          class:active={activeType === "subscriptions"}
          aria-selected={activeType === "subscriptions"}
          disabled={!hasSubscriptions}
          onclick={() => setActiveType("subscriptions")}
        >
          {t("Subscriptions")}
        </button>
      </div>
    {/if}

    <p class="file-name">
      {#if fileName}
        {titleText} - <i>{fileName}</i>
      {:else}
        {titleText}
      {/if}
    </p>

    <div class="controls-row">
      <div class="controls">
        <Button type="button" onclick={() => selectAll(true)}>
          <Check size={16} />
          <span class="with-icon">{t("All")}</span>
        </Button>
        <Button type="button" onclick={() => selectAll(false)}>
          <Scan size={16} />
          <span class="with-icon">{t("Reset")}</span>
        </Button>
      </div>

      <div class="selected-count">
        {selectedCount} / {totalCount}
      </div>
    </div>

    <div class="group-list">
      {#if activeType === "groups"}
        {#each groups as group, index (`${group.id}-${index}`)}
          <label class="group-option">
            <Checkbox
              checked={groupSelection.has(index)}
              on:change={(event) => toggleItem(index, event.detail.checked)}
            />
            <div class="group-info">
              <span class="group-name">{group.name || `${t("Group")} ${index + 1}`}</span>
              <span class="group-meta">#{group.rules.length}</span>
            </div>
          </label>
        {/each}
      {:else}
        {#each subscriptions as subscription, index (`${subscription.id}-${index}`)}
          <label class="group-option">
            <Checkbox
              checked={subscriptionSelection.has(index)}
              on:change={(event) => toggleItem(index, event.detail.checked)}
            />
            <div class="group-info">
              <div class="group-main">
                <span class="group-name">
                  {subscription.name || `${t("Subscription")} ${index + 1}`}
                </span>
                {#if subscription.url}
                  <span class="group-subtitle">{subscription.url}</span>
                {/if}
              </div>
              <span class="group-meta">#{subscription.rules.length}</span>
            </div>
          </label>
        {/each}
      {/if}
    </div>

    {#if triedSubmit && !selectedCount}
      <div class="validation">{validationText}</div>
    {/if}
  </div>

  <div slot="actions" class="dialog-actions">
    <div class="mode-toggle">
      <span class:active={!replaceMode}>{t("Append")}</span>
      <Switch bind:checked={replaceMode} />
      <span class:active={replaceMode}>{t("Replace")}</span>
    </div>
    <div class="buttons">
      <Button type="button" onclick={close}>{t("Cancel")}</Button>
      <Button type="submit" onclick={submit}>{t("Import")}</Button>
    </div>
  </div>
</GenericDialog>

<style>
  .import-config {
    display: flex;
    flex-direction: column;
    gap: 1rem;
    padding-top: 0.25rem;
  }

  .import-tabs {
    display: inline-flex;
    gap: 0.25rem;
    padding: 0.25rem;
    background: var(--bg-light);
    border: 1px solid var(--bg-light-extra);
    border-radius: 0.65rem;
    width: fit-content;
  }

  .import-tab {
    appearance: none;
    border: 0;
    background: transparent;
    color: var(--text-2);
    font: 500 0.95rem var(--font);
    padding: 0.5rem 0.85rem;
    border-radius: 0.5rem;
    cursor: pointer;
    transition:
      background-color 0.15s ease,
      color 0.15s ease,
      opacity 0.15s ease;
  }

  .import-tab.active {
    background: var(--bg-light-extra);
    color: var(--text);
  }

  .import-tab:disabled {
    cursor: default;
    opacity: 0.45;
  }

  .file-name {
    font-size: 0.95rem;
    color: var(--text-2);
    margin: 0;
    line-height: 1.4;
  }

  .controls-row {
    display: flex;
    justify-content: space-between;
    align-items: center;
    gap: 0.5rem;
    flex-wrap: wrap;
  }

  .controls {
    display: inline-flex;
    gap: 0.5rem;
  }

  .with-icon {
    margin-left: 0.25rem;
  }

  .mode-toggle {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    font-size: 0.85rem;
    color: var(--text-2);
  }

  .mode-toggle span {
    transition: color 0.2s ease;
  }

  .mode-toggle span.active {
    color: var(--text);
    font-weight: 500;
  }

  .group-list {
    max-height: 260px;
    overflow: auto;
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    margin: 0 -1rem;
    padding: 0.5rem 1rem;
    scrollbar-gutter: stable;
  }

  .group-option {
    display: flex;
    gap: 0.75rem;
    align-items: center;
    padding: 0.75rem 1rem;
    border-radius: 0.55rem;
    border: 1px solid var(--bg-light-extra);
    background-color: var(--bg-light);
    position: relative;
  }

  .group-info {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.75rem;
    width: 100%;
    min-width: 0;
  }

  .group-main {
    min-width: 0;
    display: flex;
    flex-direction: column;
    gap: 0.2rem;
    flex: 1;
  }

  .group-name {
    font-weight: 600;
    color: var(--text);
    word-break: break-word;
    flex: 1;
  }

  .group-subtitle {
    font-size: 0.8rem;
    color: var(--text-2);
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }

  .group-meta {
    font-size: 0.8rem;
    color: var(--text-2);
    white-space: nowrap;
    font-variant-numeric: tabular-nums;
  }

  .validation {
    color: var(--danger);
    font-size: 0.85rem;
  }

  .dialog-actions {
    display: flex;
    justify-content: space-between;
    align-items: center;
    margin-top: 0.75rem;
  }

  .buttons {
    display: flex;
    gap: 0.5rem;
  }

  .selected-count {
    font-size: 0.85rem;
    color: var(--text-2);
  }

  @media (max-width: 500px) {
    .dialog-actions {
      flex-direction: column;
      align-items: stretch;
      gap: 1rem;
    }

    .mode-toggle {
      justify-content: center;
    }

    .buttons {
      width: 100%;
      justify-content: space-between;
    }

    .import-tabs {
      width: 100%;
    }

    .import-tab {
      flex: 1;
    }
  }
</style>
