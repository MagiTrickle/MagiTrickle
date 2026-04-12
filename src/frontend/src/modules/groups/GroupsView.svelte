<script lang="ts">
  import { onDestroy, onMount, setContext, tick } from "svelte";

  import Button from "../../components/ui/Button.svelte";
  import Placeholder from "../../components/ui/Placeholder.svelte";
  import Tooltip from "../../components/ui/Tooltip.svelte";
  import { t } from "../../data/locale.svelte";
  import GroupPanel from "./components/GroupPanel.svelte";
  import Search from "./components/Search.svelte";
  import ImportConfigDialog from "./dialogs/ImportConfigDialog.svelte";
  import ImportGroupDialog from "./dialogs/ImportGroupDialog.svelte";
  import ImportRulesDialog from "./dialogs/ImportRulesDialog.svelte";
  import {
    GROUPS_STORE_CONTEXT,
    GroupsStore,
    type GroupDragData,
    type GroupDropSlotData,
  } from "./groups.svelte";

  import { Add, ClipboardPaste, Export, Import, Save } from "../../components/ui/icons";
  import { droppable } from "../../lib/dnd";
  import { parseConfig, type Group, type Rule, type Subscription } from "../../types";
  import { toast } from "../../utils/events";
  import { fetcher } from "../../utils/fetcher";
  import { encodeGroupShare } from "../../utils/group-share";

  type SubscriptionsViewHandle = {
    getSubscriptionsSnapshot: () => Promise<Subscription[]>;
    importExternalSubscriptions: (
      subscriptions: Subscription[],
      replace: boolean,
    ) => Promise<boolean>;
  };

  type Props = {
    subscriptionsView?: SubscriptionsViewHandle | null;
    onRenderComplete?: () => void;
  };

  type ImportConfigPayload =
    | { type: "groups"; groups: Group[]; replace: boolean }
    | { type: "subscriptions"; subscriptions: Subscription[]; replace: boolean };

  let {
    subscriptionsView = null,
    onRenderComplete,
  }: Props = $props();

  const store = new GroupsStore({ onRenderComplete: () => onRenderComplete?.() });
  setContext(GROUPS_STORE_CONTEXT, store);

  let importRulesModal = $state<{ open: boolean; groupIndex: number | null }>({
    open: false,
    groupIndex: null,
  });

  let importConfigModal = $state<{
    open: boolean;
    fileName: string;
    initialType: "groups" | "subscriptions";
  }>({
    open: false,
    fileName: "",
    initialType: "groups",
  });

  let importedGroups = $state<Group[]>([]);
  let importedSubscriptions = $state<Subscription[]>([]);
  let isImportingConfig = $state(false);
  let isImportingRules = $state(false);
  let pendingToast = $state<string | null>(null);
  let mountPromise: Promise<void> | null = null;

  function ensureMounted() {
    mountPromise ??= store.mount();
    return mountPromise;
  }

  function resetImportConfigModal() {
    importConfigModal = { open: false, fileName: "", initialType: "groups" };
    importedGroups = [];
    importedSubscriptions = [];
  }

  let importGroupModal = $state(false);

  function openImportGroupModal() {
    importGroupModal = true;
  }

  function closeImportGroupModal() {
    importGroupModal = false;
  }

  function openImportRulesModal(groupIndex: number) {
    importRulesModal = { open: true, groupIndex };
  }

  function closeImportRulesModal() {
    importRulesModal = { open: false, groupIndex: null };
  }

  export async function getGroupsSnapshot(): Promise<Group[]> {
    await ensureMounted();
    if (store.dataLoaded && !store.fetchError) {
      return store.toConfigPayload().groups;
    }

    try {
      return (await fetcher.get<{ groups: Group[] }>("/groups?with_rules=true"))?.groups ?? [];
    } catch (error) {
      console.error("Failed to load groups for export:", error);
      return [];
    }
  }

  async function applyImportedGroups(groups: Group[], replace: boolean) {
    if (!groups.length) return false;

    isImportingConfig = true;
    await ensureMounted();
    await tick();
    try {
      const cloned = await store.cloneGroupsWithNewIds(groups);
      if (replace) {
        await store.overwriteGroups(cloned);
      } else {
        await store.addGroups(cloned);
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

  export async function importExternalGroups(groups: Group[], replace: boolean) {
    return applyImportedGroups(groups, replace);
  }

  async function exportConfig() {
    await ensureMounted();
    const groups = store.toConfigPayload().groups;
    let subscriptions = await subscriptionsView?.getSubscriptionsSnapshot();
    if (!subscriptions) {
      try {
        subscriptions =
          (await fetcher.get<{ subscriptions: Subscription[] }>("/subscriptions"))?.subscriptions ??
          [];
      } catch (error) {
        console.error("Failed to load subscriptions for export:", error);
        subscriptions = [];
      }
    }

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
    const input = document.getElementById("import-config") as HTMLInputElement;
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
          initialType: groups.length ? "groups" : "subscriptions",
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

  async function copyToClipboard(text: string) {
    if (typeof navigator !== "undefined" && navigator.clipboard?.writeText) {
      await navigator.clipboard.writeText(text);
      return;
    }

    const textarea = document.createElement("textarea");
    textarea.value = text;
    textarea.setAttribute("readonly", "true");
    textarea.style.position = "fixed";
    textarea.style.top = "-1000px";
    textarea.style.opacity = "0";
    document.body.appendChild(textarea);
    textarea.focus();
    textarea.select();
    const ok = document.execCommand("copy");
    document.body.removeChild(textarea);
    if (!ok) throw new Error("Clipboard copy failed");
  }

  async function exportGroup(groupIndex: number) {
    await ensureMounted();
    const group = store.data[groupIndex];
    if (!group) return;

    try {
      const payload = encodeGroupShare(group);
      await copyToClipboard(payload);
      toast.success(t("Group copied to clipboard"));
    } catch (error) {
      console.error("Error exporting group", error);
      toast.error(t("Failed to copy group to clipboard"));
    }
  }

  async function handleImportRules(event: CustomEvent<{ group_index: number; rules: Rule[] }>) {
    const { group_index, rules } = event.detail;
    if (!rules.length) return;

    isImportingRules = true;
    await tick();
    try {
      await store.addRulesToGroup(group_index, rules);
      pendingToast = t("Imported rules: " + rules.length);
    } catch (error) {
      console.error("Failed to import rules:", error);
      toast.error(t("Failed to import rules"));
    } finally {
      isImportingRules = false;
    }
  }

  async function handleImportGroup(event: CustomEvent<{ group: Group }>) {
    try {
      await ensureMounted();
      const group = store.cloneGroupWithNewIds(event.detail.group);
      await store.addGroups([group]);
      pendingToast = t("Group imported");
      closeImportGroupModal();
    } catch (error) {
      console.error("Failed to import group:", error);
      toast.error(t("Request failed"));
    }
  }

  async function handleImportConfig(payload: ImportConfigPayload) {
    if (payload.type === "subscriptions") {
      if (!payload.subscriptions.length) return;
      const imported = await subscriptionsView?.importExternalSubscriptions(
        payload.subscriptions,
        payload.replace,
      );
      if (!imported) {
        toast.error(t("Failed to import config"));
        return;
      }
      resetImportConfigModal();
      return;
    }

    const imported = await applyImportedGroups(payload.groups, payload.replace);
    if (imported) {
      resetImportConfigModal();
    }
  }

  $effect(() => {
    const message = pendingToast;
    if (!message) return;
    if (isImportingConfig || isImportingRules) return;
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

<div class="groups-page">
  <div class="group-controls">
    <Search />

    <div class="group-controls-actions">
      <Tooltip value={t("Save Changes")}>
        <Button
          onclick={() => store.saveChanges()}
          id="save-changes"
          class="accent"
          inactive={!store.canSave}
        >
          <Save size={22} />
        </Button>
      </Tooltip>
      <Tooltip value={t("Import Config")}>
        <input type="file" id="import-config" hidden accept=".mtrickle" onchange={importConfig} />
        <Button onclick={() => document.getElementById("import-config")!.click()}>
          <Import size={22} />
        </Button>
      </Tooltip>
      <Tooltip value={t("Export Config")}>
        <Button onclick={exportConfig}>
          <Export size={22} />
        </Button>
      </Tooltip>
      <Tooltip value={t("Import Group")}>
        <Button onclick={openImportGroupModal}>
          <ClipboardPaste size={22} />
        </Button>
      </Tooltip>
      <Tooltip value={t("Add Group")}>
        <Button onclick={() => store.addGroup()}><Add size={22} /></Button>
      </Tooltip>
    </div>
  </div>

  {#if store.fetchError}
    <Placeholder variant="error" minHeight="auto" subtitle={t("Check connection or try again")}>
      {t("Failed to load groups")}
    </Placeholder>
  {:else if isImportingConfig || isImportingRules || !store.isAllRendered}
    <Placeholder variant="loading" minHeight="auto">
      {t("Loading groups...")}
    </Placeholder>
  {:else if store.noVisibleGroups}
    <Placeholder variant="empty" minHeight="auto">
      {t("No matches found")}
    </Placeholder>
  {:else if store.isEmptyData}
    <Placeholder variant="empty" minHeight="auto" subtitle={t("Create a new group to get started")}>
      {t("No groups yet")}
    </Placeholder>
  {/if}

  <div
    class="group-list"
    class:visible={store.isAllRendered && !isImportingConfig && !isImportingRules}
    style={store.isAllRendered && !isImportingConfig && !isImportingRules ? "" : "display: none;"}
    oninput={store.markDataRevision}
    onchange={store.markDataRevision}
  >
    {#each store.data.slice(0, store.renderGroupsLimit) as group, group_index (group.id)}
      {@const isVisible = !store.searchActive || store.visibilityMap.has(group_index)}

      <div class="group-wrapper" class:is-hidden={!isVisible}>
        <div class="group-wrapper-inner">
          {#if group_index === store.firstVisibleGroupIndex}
            <div
              class="group-drop-slot group-drop-slot--top"
              aria-hidden="true"
              use:droppable={{
                data: { group_index, insert: "before" } as GroupDropSlotData,
                scope: "group",
                canDrop: (source: GroupDragData, target: GroupDropSlotData) =>
                  source.group_index !== target.group_index,
                dropEffect: "move",
                onDrop: store.handleGroupSlotDrop,
              }}
            ></div>
          {/if}

          <GroupPanel
            {group_index}
            on:importRules={() => openImportRulesModal(group_index)}
            on:exportGroup={() => exportGroup(group_index)}
          />

          <div
            class="group-drop-slot group-drop-slot--bottom"
            aria-hidden="true"
            use:droppable={{
              data: { group_index, insert: "after" } as GroupDropSlotData,
              scope: "group",
              canDrop: () => true,
              dropEffect: "move",
              onDrop: store.handleGroupSlotDrop,
            }}
          ></div>
        </div>
      </div>
    {/each}
  </div>
</div>

<ImportRulesDialog
  open={importRulesModal.open}
  group_index={importRulesModal.groupIndex}
  on:close={closeImportRulesModal}
  on:import={handleImportRules}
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

<ImportGroupDialog open={importGroupModal} on:close={closeImportGroupModal} on:import={handleImportGroup} />

<style>
  .group-list {
    min-height: 1px;
    opacity: 0;
  }

  .group-list.visible {
    opacity: 1;
  }

  .group-wrapper {
    position: relative;
    margin: 1rem 0;
    display: grid;
    grid-template-rows: 1fr;
    opacity: 1;
    transition: none;
  }

  .group-wrapper-inner {
    min-height: 0;
    overflow: hidden;
  }

  .group-wrapper.is-hidden {
    display: none;
  }

  .group-drop-slot {
    position: absolute;
    left: 0;
    right: 0;
    height: 1rem;
    pointer-events: none;
    background: color-mix(in oklab, var(--accent) 28%, transparent);
    box-shadow: inset 0 0 0 2px color-mix(in oklab, var(--accent) 54%, transparent);
    opacity: 0;
  }

  .group-drop-slot--top {
    top: -1rem;
  }

  .group-drop-slot--bottom {
    bottom: -1rem;
  }

  :global(html[data-dnd-scope="group"]) .group-drop-slot {
    pointer-events: auto;
  }

  :global(html[data-dnd-scope="group"]) .group-drop-slot:global(.dragover) {
    opacity: 1;
  }

  .group-controls {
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
    .group-controls {
      display: block;
      padding: 0.3rem 0;
      padding-bottom: 0;
      transition: padding-bottom 220ms cubic-bezier(0.2, 0, 0.2, 1);
      --row-h: 43px;
      --gap: 10px;
      --actions-top: 0.3rem;
    }

    .group-controls :global(.group-controls-search) {
      width: max-content;
      transition: width 220ms cubic-bezier(0.2, 0, 0.2, 1);
    }

    .group-controls-actions {
      position: absolute;
      right: 0;
      top: var(--actions-top);
      height: var(--row-h);
      transition: top 220ms cubic-bezier(0.2, 0, 0.2, 1);
    }

    .group-controls:has(:global(.search-container:focus-within)),
    .group-controls:has(:global(.search-input:not(:placeholder-shown))) {
      padding-bottom: calc(var(--row-h) + var(--gap));
      --actions-top: calc(0.3rem + var(--row-h) + var(--gap));
    }

    .group-controls:has(:global(.search-container:focus-within)) :global(.group-controls-search),
    .group-controls:has(:global(.search-input:not(:placeholder-shown)))
      :global(.group-controls-search) {
      width: 100%;
    }

    .group-controls:has(:global(.search-container:focus-within)) :global(.search-container),
    .group-controls:has(:global(.search-input:not(:placeholder-shown))) :global(.search-container) {
      width: 100%;
    }

    .group-controls:has(:global(.search-container:focus-within))
      :global(.search-container .input-wrapper),
    .group-controls:has(:global(.search-input:not(:placeholder-shown)))
      :global(.search-container .input-wrapper) {
      width: 100%;
    }
  }

  @media (max-width: 700px) {
    .group-controls {
      margin-bottom: 1rem;
    }
  }

  .group-controls-actions {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }
</style>
