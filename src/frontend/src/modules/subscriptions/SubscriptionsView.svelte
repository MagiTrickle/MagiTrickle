<script lang="ts">
  import { onDestroy, onMount, setContext, tick } from "svelte";

  import Button from "../../components/ui/Button.svelte";
  import Placeholder from "../../components/ui/Placeholder.svelte";
  import Tooltip from "../../components/ui/Tooltip.svelte";
  import { t } from "../../data/locale.svelte";
  import ImportConfigDialog from "../groups/dialogs/ImportConfigDialog.svelte";
  import SubscriptionPanel from "./components/SubscriptionPanel.svelte";
  import SubscriptionSearch from "./components/SubscriptionSearch.svelte";
  import AddSubscriptionDialog from "./dialogs/AddSubscriptionDialog.svelte";
  import {
    SUBSCRIPTIONS_STORE_CONTEXT,
    SubscriptionsStore,
    type SubscriptionDragData,
    type SubscriptionDropSlotData,
  } from "./subscriptions.svelte";

  import { Add, Export, Import, Save } from "../../components/ui/icons";
  import { droppable } from "../../lib/dnd";
  import { parseConfig, type Group, type Subscription, type SubscriptionRule } from "../../types";
  import { toast } from "../../utils/events";
  import { fetcher } from "../../utils/fetcher";

  type GroupsViewHandle = {
    getGroupsSnapshot: () => Promise<Group[]>;
    importExternalGroups: (groups: Group[], replace: boolean) => Promise<boolean>;
  };

  type Props = {
    groupsView?: GroupsViewHandle | null;
    onRenderComplete?: () => void;
  };

  type AddSubscriptionEvent = {
    url: string;
    name: string;
    rules: SubscriptionRule[];
    interface: string;
    interval: number;
  };

  type ImportConfigPayload =
    | { type: "groups"; groups: Group[]; replace: boolean }
    | { type: "subscriptions"; subscriptions: Subscription[]; replace: boolean };

  let {
    groupsView = null,
    onRenderComplete,
  }: Props = $props();

  const store = new SubscriptionsStore({ onRenderComplete: () => onRenderComplete?.() });
  setContext(SUBSCRIPTIONS_STORE_CONTEXT, store);

  let addSubscriptionModal = $state(false);
  let importConfigModal = $state<{
    open: boolean;
    fileName: string;
    initialType: "groups" | "subscriptions";
  }>({
    open: false,
    fileName: "",
    initialType: "subscriptions",
  });
  let importedGroups = $state<Group[]>([]);
  let importedSubscriptions = $state<Subscription[]>([]);
  let isImportingConfig = $state(false);
  let pendingToast = $state<string | null>(null);
  let mountPromise: Promise<void> | null = null;

  function ensureMounted() {
    mountPromise ??= store.mount();
    return mountPromise;
  }

  async function handleAdd(event: CustomEvent<AddSubscriptionEvent>) {
    await store.addSubscription(event.detail);
  }

  function resetImportConfigModal() {
    importConfigModal = {
      open: false,
      fileName: "",
      initialType: "subscriptions",
    };
    importedGroups = [];
    importedSubscriptions = [];
  }

  export async function getSubscriptionsSnapshot(): Promise<Subscription[]> {
    await ensureMounted();
    if (store.dataLoaded && !store.fetchError) {
      return store.toConfigPayload().subscriptions;
    }

    try {
      return (await fetcher.get<{ subscriptions: Subscription[] }>("/subscriptions"))
        ?.subscriptions ?? [];
    } catch (error) {
      console.error("Failed to load subscriptions for export:", error);
      return [];
    }
  }

  async function applyImportedSubscriptions(subscriptions: Subscription[], replace: boolean) {
    if (!subscriptions.length) return false;

    isImportingConfig = true;
    await ensureMounted();
    await tick();
    try {
      const cloned = await store.cloneSubscriptionsWithNewIds(subscriptions);
      if (replace) {
        await store.overwriteSubscriptions(cloned);
      } else {
        await store.addSubscriptions(cloned);
      }
      pendingToast = `${t("Config imported")}: ${cloned.length}`;
      return true;
    } catch (error) {
      console.error("Failed to import config:", error);
      toast.error(t("Failed to import config"));
      return false;
    } finally {
      isImportingConfig = false;
    }
  }

  export async function importExternalSubscriptions(
    subscriptions: Subscription[],
    replace: boolean,
  ) {
    return applyImportedSubscriptions(subscriptions, replace);
  }

  async function exportConfig() {
    await ensureMounted();
    let groups = await groupsView?.getGroupsSnapshot();
    if (!groups) {
      try {
        groups = (await fetcher.get<{ groups: Group[] }>("/groups?with_rules=true"))?.groups ?? [];
      } catch (error) {
        console.error("Failed to load groups for export:", error);
        groups = [];
      }
    }

    const subscriptions = store.toConfigPayload().subscriptions;
    if (!groups.length && !subscriptions.length) {
      toast.warning(t("Empty config exported"));
    }
    const payload = { groups, subscriptions };

    const blob = new Blob([JSON.stringify(payload)], { type: "application/json" });
    const link = document.createElement("a");
    link.href = URL.createObjectURL(blob);
    link.download = "config.mtrickle";
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
  }

  function importConfig() {
    const input = document.getElementById("import-subscriptions-config") as HTMLInputElement;
    const file = input?.files?.[0];
    if (!file) {
      alert(t("Please select a CONFIG file to load."));
      return;
    }

    const reader = new FileReader();
    reader.onload = (event) => {
      try {
        const parsed = parseConfig(event.target?.result as string);
        const groups = parsed.groups ?? [];
        const subscriptions = parsed.subscriptions ?? [];
        if (!groups.length && !subscriptions.length) {
          toast.error(t("Invalid config file"));
          return;
        }

        importedGroups = groups;
        importedSubscriptions = subscriptions;
        importConfigModal = {
          open: true,
          fileName: file.name,
          initialType: subscriptions.length ? "subscriptions" : "groups",
        };
      } catch (error) {
        console.error("Error parsing CONFIG:", error);
        toast.error(t("Invalid config file"));
      }
    };
    reader.onerror = (event) => {
      console.error("Error reading file:", event.target?.error);
      toast.error(t("Invalid config file"));
    };

    reader.readAsText(file);
    input.value = "";
  }

  async function handleImportConfig(payload: ImportConfigPayload) {
    if (payload.type === "groups") {
      if (!payload.groups.length) return;
      const imported = await groupsView?.importExternalGroups(payload.groups, payload.replace);
      if (!imported) {
        toast.error(t("Failed to import config"));
        return;
      }
      resetImportConfigModal();
      return;
    }

    const imported = await applyImportedSubscriptions(payload.subscriptions, payload.replace);
    if (imported) {
      resetImportConfigModal();
    }
  }

  $effect(() => {
    const message = pendingToast;
    if (!message) return;
    if (isImportingConfig) return;
    if (!store.isAllRendered) return;

    let cancelled = false;
    const fire = () => {
      if (cancelled) return;
      if (pendingToast !== message) return;
      toast.success(message);
      pendingToast = null;
    };

    if (typeof requestAnimationFrame === "function") {
      requestAnimationFrame(fire);
    } else {
      setTimeout(fire, 0);
    }

    return () => {
      cancelled = true;
    };
  });

  onMount(() => {
    void ensureMounted();
  });

  onDestroy(() => {
    store.destroy();
  });
</script>

<div class="subscriptions-page">
  <div class="subscription-controls">
    <SubscriptionSearch />

    <div class="subscription-controls-actions">
      <Tooltip value={t("Save Changes")}>
        <Button
          onclick={() => store.saveChanges()}
          id="save-subscriptions"
          class="accent"
          inactive={!store.canSave}
        >
          <Save size={22} />
        </Button>
      </Tooltip>
      <Tooltip value={t("Import Config")}>
        <input
          type="file"
          id="import-subscriptions-config"
          hidden
          accept=".mtrickle"
          onchange={importConfig}
        />
        <Button onclick={() => document.getElementById("import-subscriptions-config")!.click()}>
          <Import size={22} />
        </Button>
      </Tooltip>
      <Tooltip value={t("Export Config")}>
        <Button onclick={exportConfig}>
          <Export size={22} />
        </Button>
      </Tooltip>
      <Tooltip value={t("Add Subscription")}>
        <Button onclick={() => (addSubscriptionModal = true)}><Add size={22} /></Button>
      </Tooltip>
    </div>
  </div>

  {#if store.fetchError}
    <Placeholder variant="error" minHeight="auto" subtitle={t("Check connection or try again")}>
      {t("Failed to load subscriptions")}
    </Placeholder>
  {:else if isImportingConfig || !store.isAllRendered}
    <Placeholder variant="loading" minHeight="auto">
      {t("Loading subscriptions...")}
    </Placeholder>
  {:else if store.noVisibleSubscriptions}
    <Placeholder variant="empty" minHeight="auto">
      {t("No matches found")}
    </Placeholder>
  {:else if store.isEmptyData}
    <Placeholder
      variant="empty"
      minHeight="auto"
      subtitle={t("Add a new subscription to get started")}
    >
      {t("No subscriptions yet")}
    </Placeholder>
  {/if}

  <div
    class="subscription-list"
    class:visible={store.isAllRendered && !isImportingConfig}
    style={store.isAllRendered && !isImportingConfig ? "" : "display: none;"}
    oninput={store.markDataRevision}
    onchange={store.markDataRevision}
  >
    {#each store.data.slice(0, store.renderSubscriptionsLimit) as sub, sub_index (sub.id)}
      {@const isVisible = !store.searchActive || store.visibilityMap.has(sub_index)}

      <div class="subscription-wrapper" class:is-hidden={!isVisible}>
        <div class="subscription-wrapper-inner">
          {#if sub_index === store.firstVisibleSubscriptionIndex}
            <div
              class="subscription-drop-slot subscription-drop-slot--top"
              aria-hidden="true"
              use:droppable={{
                data: { group_index: sub_index, insert: "before" } as SubscriptionDropSlotData,
                scope: "subscription",
                canDrop: (source: SubscriptionDragData, target: SubscriptionDropSlotData) =>
                  source.group_index !== target.group_index,
                dropEffect: "move",
                onDrop: store.handleSubscriptionSlotDrop,
              }}
            ></div>
          {/if}

          <SubscriptionPanel subscription_index={sub_index} />

          <div
            class="subscription-drop-slot subscription-drop-slot--bottom"
            aria-hidden="true"
            use:droppable={{
              data: { group_index: sub_index, insert: "after" } as SubscriptionDropSlotData,
              scope: "subscription",
              canDrop: () => true,
              dropEffect: "move",
              onDrop: store.handleSubscriptionSlotDrop,
            }}
          ></div>
        </div>
      </div>
    {/each}
  </div>
</div>

<AddSubscriptionDialog
  open={addSubscriptionModal}
  existingUrls={store.data.map((subscription) => subscription.url)}
  on:close={() => (addSubscriptionModal = false)}
  on:add={handleAdd}
/>

<ImportConfigDialog
  open={importConfigModal.open}
  groups={importedGroups}
  subscriptions={importedSubscriptions}
  fileName={importConfigModal.fileName}
  showTabs={true}
  initialType={importConfigModal.initialType}
  onclose={resetImportConfigModal}
  onimport={handleImportConfig}
/>

<style>
  .subscription-list {
    min-height: 1px;
    opacity: 0;
  }

  .subscription-list.visible {
    opacity: 1;
  }

  .subscription-wrapper {
    position: relative;
    margin: 1rem 0;
    display: grid;
    grid-template-rows: 1fr;
    opacity: 1;
    transition: none;
  }

  .subscription-wrapper-inner {
    min-height: 0;
    overflow: hidden;
  }

  .subscription-wrapper.is-hidden {
    grid-template-rows: 0fr;
    opacity: 0;
    margin-top: 0;
    margin-bottom: 0;
    pointer-events: none;
  }

  .subscription-wrapper:has(:global([data-select-trigger][data-state="open"])),
  .subscription-wrapper:has(:global([data-dropdown-menu-trigger][data-state="open"])) {
    z-index: 1;
  }

  .subscription-wrapper:first-of-type {
    margin-top: 1rem;
  }

  .subscription-wrapper:last-of-type {
    margin-bottom: 1rem;
  }

  .subscription-drop-slot {
    position: absolute;
    left: 0;
    right: 0;
    height: 1rem;
    pointer-events: none;
    background: color-mix(in oklab, var(--accent) 28%, transparent);
    box-shadow: inset 0 0 0 2px color-mix(in oklab, var(--accent) 54%, transparent);
    opacity: 0;
  }

  .subscription-drop-slot--top {
    top: -1rem;
  }

  .subscription-drop-slot--bottom {
    bottom: -1rem;
  }

  :global(html[data-dnd-scope="subscription"]) .subscription-drop-slot {
    pointer-events: auto;
  }

  :global(html[data-dnd-scope="subscription"]) .subscription-drop-slot:global(.dragover) {
    opacity: 1;
  }

  .subscription-controls {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: nowrap;
    gap: 0.75rem;
    padding: 0.3rem 0rem;
    margin-bottom: 1rem;
    position: sticky;
    top: 0;
    z-index: 5;
    background: color-mix(in oklab, var(--bg-dark) 92%, var(--bg-dark-extra) 8%);
  }

  @media (max-width: 570px) {
    .subscription-controls {
      display: block;
      padding: 0.3rem 0;
      padding-bottom: 0;
      transition: padding-bottom 220ms cubic-bezier(0.2, 0, 0.2, 1);
      --row-h: 48px;
      --gap: 10px;
      --actions-top: 0px;
      --actions-reserve: 220px;
    }

    .subscription-controls :global(.subscription-controls-search) {
      padding-right: var(--actions-reserve);
      transition: padding-right 220ms cubic-bezier(0.2, 0, 0.2, 1);
    }

    .subscription-controls-actions {
      position: absolute;
      right: 0;
      top: var(--actions-top);
      height: var(--row-h);
      transition: top 220ms cubic-bezier(0.2, 0, 0.2, 1);
    }

    .subscription-controls:has(:global(.search-container:focus-within)),
    .subscription-controls:has(:global(.search-input:not(:placeholder-shown))) {
      padding-bottom: calc(var(--row-h) + var(--gap));
      --actions-top: calc(var(--row-h) + var(--gap));
      --actions-reserve: 0px;
    }

    .subscription-controls:has(:global(.search-container:focus-within)) :global(.search-container),
    .subscription-controls:has(:global(.search-input:not(:placeholder-shown)))
      :global(.search-container) {
      width: 100%;
    }

    .subscription-controls:has(:global(.search-container:focus-within))
      :global(.search-container .input-wrapper),
    .subscription-controls:has(:global(.search-input:not(:placeholder-shown)))
      :global(.search-container .input-wrapper) {
      width: 100%;
    }
  }

  @media (max-width: 700px) {
    .subscription-controls {
      margin-bottom: 1rem;
    }
  }

  .subscription-controls-actions {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
</style>
