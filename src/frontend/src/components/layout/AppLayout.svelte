<script lang="ts">
  import { Tabs } from "bits-ui";
  import { tick } from "svelte";

  import { t } from "../../data/locale.svelte";
  import { navigation } from "../../data/navigation.svelte";
  import ImportConfigDialog from "../../modules/groups/dialogs/ImportConfigDialog.svelte";
  import GroupsView from "../../modules/groups/GroupsView.svelte";
  import JournalView from "../../modules/journal/JournalView.svelte";
  import SubscriptionsView from "../../modules/subscriptions/SubscriptionsView.svelte";
  // import LogsPanel from "../../modules/logs/LogsPanel.svelte";
  import Overlay from "../feedback/Overlay.svelte";
  import ScrollToTop from "../feedback/ScrollToTop.svelte";
  import SnowField from "../feedback/SnowField.svelte";
  import HeaderSettings from "./HeaderSettings.svelte";

  import { name as APP_TITLE } from "../../../static/manifest.json";
  import { parseConfig, type Group, type Subscription } from "../../types";
  import { overlay, toast } from "../../utils/events";
  import { Journal, LayoutList, Menu, RSS } from "../ui/icons";

  let isMenuOpen = $state(false);
  let isRenderCompleteGroups = $state(false);
  let isRenderCompleteSubscriptions = $state(false);
  let isRenderComplete = $derived(isRenderCompleteGroups && isRenderCompleteSubscriptions);

  let importConfigModal = $state<{ open: boolean; fileName: string }>({
    open: false,
    fileName: "",
  });
  let importedGroups = $state<Group[]>([]);
  let importedSubscriptions = $state<Subscription[]>([]);
  let isImportingConfig = $state(false);

  const TAB_TITLES: Record<string, string> = {
    groups: "Groups",
    subscriptions: "Subscriptions",
    journal: "Journal",
  };

  $effect(() => {
    const label = TAB_TITLES[navigation.activeTab];
    document.title = label ? `${t(label)} — ${APP_TITLE}` : APP_TITLE;
    return () => {
      document.title = APP_TITLE;
    };
  });

  $effect(() => {
    if (typeof window === "undefined" || !navigation.hasUnsavedChanges) return;
    const handleBeforeUnload = (event: BeforeUnloadEvent) => {
      event.preventDefault();
    };
    window.addEventListener("beforeunload", handleBeforeUnload);
    return () => window.removeEventListener("beforeunload", handleBeforeUnload);
  });

  const toggleMenu = () => (isMenuOpen = !isMenuOpen);
  const closeMenu = () => (isMenuOpen = false);

  function resetImportConfigModal() {
    importConfigModal = { open: false, fileName: "" };
    importedGroups = [];
    importedSubscriptions = [];
  }

  function exportConfig() {
    const payload = {
      ...(navigation.groups?.toConfigPayload() ?? { groups: [] }),
      subscriptions: navigation.subscriptions?.toConfigPayload() ?? [],
    };
    if (!payload.groups.length && !payload.subscriptions.length) {
      toast.warning(t("Empty config exported"));
    }
    const blob = new Blob([JSON.stringify(payload)], { type: "application/json" });
    const url = URL.createObjectURL(blob);
    const link = document.createElement("a");
    link.href = url;
    link.download = "config.mtrickle";
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
    setTimeout(() => URL.revokeObjectURL(url), 0);
  }

  function importConfig(event: Event) {
    const input = event?.currentTarget as HTMLInputElement;
    const file = input?.files?.[0];
    if (!file) {
      alert(t("Please select a CONFIG file to load."));
      return;
    }

    const reader = new FileReader();
    reader.onload = (loadEvent) => {
      try {
        const { groups, subscriptions } = parseConfig(loadEvent.target?.result as string);
        if (!groups.length && !subscriptions.length) {
          toast.error(t("Invalid config file"));
          return;
        }
        importedGroups = groups;
        importedSubscriptions = subscriptions;
        importConfigModal = { open: true, fileName: file.name };
      } catch (error) {
        console.error("Error parsing CONFIG:", error);
        toast.error(t("Invalid config file"));
      }
    };
    reader.onerror = (loadEvent) => {
      console.error("Error reading file:", loadEvent.target?.error);
      toast.error(t("Invalid config file"));
    };

    reader.readAsText(file);
    input.value = "";
  }

  async function handleImportConfig(payload: {
    groups: Group[];
    subscriptions: Subscription[];
    replace: boolean;
  }) {
    if (!payload.groups.length && !payload.subscriptions.length) return;

    if (payload.groups.length) {
      isImportingConfig = true;
      await tick();
    }
    try {
      if (payload.groups.length) {
        const groupsStore = navigation.groups;
        if (!groupsStore) throw new Error("Groups store is not ready");
        const cloned = await groupsStore.cloneGroupsWithNewIds(payload.groups);
        if (payload.replace) {
          await groupsStore.overwriteGroups(cloned);
        } else {
          await groupsStore.addGroups(cloned);
        }
      }

      if (payload.subscriptions.length) {
        const subscriptionsStore = navigation.subscriptions;
        if (!subscriptionsStore) throw new Error("Subscriptions store is not ready");
        overlay.show(t("fetching subscriptions..."));
        try {
          const failed = await subscriptionsStore.importSubscriptions(
            payload.subscriptions,
            payload.replace,
          );
          if (failed > 0) {
            toast.warning(`${t("Failed to fetch some subscriptions")}: ${failed}`);
          }
        } finally {
          overlay.hide();
        }
      }

      toast.success(
        `${t("Config imported")}: ${payload.groups.length + payload.subscriptions.length}`,
      );
      if (!payload.groups.length && payload.subscriptions.length) {
        navigation.activeTab = "subscriptions";
      } else if (payload.groups.length && !payload.subscriptions.length) {
        navigation.activeTab = "groups";
      }
    } catch (error) {
      console.error("Failed to import config:", error);
      if (!(error instanceof Error && error.message === "Unauthorized")) {
        toast.error(t("Failed to import config"));
      }
    } finally {
      isImportingConfig = false;
      resetImportConfigModal();
    }
  }

  function handleWindowKeydown(event: KeyboardEvent) {
    if (event.isComposing || event.altKey || event.shiftKey || !(event.ctrlKey || event.metaKey)) {
      return;
    }
    if (document.querySelector('[data-dialog-content][data-state="open"]')) return;

    if (
      event.code === "KeyS" &&
      (navigation.activeTab === "groups" || navigation.activeTab === "subscriptions")
    ) {
      event.preventDefault();
      if (navigation.canSave) void navigation.saveAll();
      return;
    }

    if (event.code !== "KeyF") return;

    const searchInput = document.querySelector<HTMLInputElement>(
      '[data-tabs-content][data-state="active"] [data-page-search]',
    );
    if (!searchInput) return;

    event.preventDefault();
    searchInput.focus();
    searchInput.select();
  }
</script>

<svelte:window onkeydown={handleWindowKeydown} />

<Overlay />
<ScrollToTop />
{#if [11, 0, 1].includes(new Date().getMonth())}
  <SnowField visible={isRenderComplete} />
{/if}

<main>
  <Tabs.Root bind:value={navigation.activeTab}>
    <nav>
      <div class="nav-left">
        <button
          type="button"
          class="mobile-dropdown-btn"
          aria-label={isMenuOpen ? "Close menu" : "Open menu"}
          aria-expanded={isMenuOpen}
          onclick={toggleMenu}
        >
          <span class="menu-morph" class:open={isMenuOpen} aria-hidden="true">
            <Menu size={24} />
          </span>
        </button>

        <!-- Tabs container -->
        <div class="tabs-panel" class:open={isMenuOpen}>
          <Tabs.List>
            <Tabs.Trigger value="groups" onclick={closeMenu}>
              <span class="tab-icon"><LayoutList size={24} /></span>
              {t("Groups")}
            </Tabs.Trigger>

            <Tabs.Trigger value="subscriptions" onclick={closeMenu}>
              <span class="tab-icon"><RSS size={24} strokeWidth={3} /></span>
              {t("Subscriptions")}
            </Tabs.Trigger>

            <Tabs.Trigger value="journal" onclick={closeMenu}>
              <span class="tab-icon"><Journal size={24} /></span>
              {t("Journal")}
            </Tabs.Trigger>

            <!--
            <Tabs.Trigger value="settings" onclick={closeMenu}>Settings</Tabs.Trigger>
            <Tabs.Trigger value="logs" onclick={closeMenu}>Logs</Tabs.Trigger>
            -->
          </Tabs.List>
        </div>
      </div>

      <div class="header-settings">
        <HeaderSettings />
      </div>
    </nav>

    <article>
      <Tabs.Content value="groups">
        <GroupsView
          {isImportingConfig}
          onExport={exportConfig}
          onImport={importConfig}
          onRenderComplete={() => (isRenderCompleteGroups = true)}
        />
      </Tabs.Content>
      <Tabs.Content value="subscriptions">
        <SubscriptionsView
          onExport={exportConfig}
          onImport={importConfig}
          onRenderComplete={() => (isRenderCompleteSubscriptions = true)}
        />
      </Tabs.Content>
      <Tabs.Content value="journal">
        <JournalView />
      </Tabs.Content>
      <!-- <Tabs.Content value="settings">...</Tabs.Content> -->
    </article>
  </Tabs.Root>
</main>

<ImportConfigDialog
  open={importConfigModal.open}
  groups={importedGroups}
  subscriptions={importedSubscriptions}
  fileName={importConfigModal.fileName}
  onclose={resetImportConfigModal}
  onimport={handleImportConfig}
/>

<style>
  main {
    display: flex;
    flex-direction: column;
    align-items: center;
    margin-bottom: 2rem;
    padding: 0.3rem;
  }

  :global([data-tabs-root]) {
    width: 100%;
    max-width: 1000px;
    display: flex;
    flex-direction: column;
  }

  article {
    width: 100%;
  }

  nav {
    display: flex;
    align-items: center;
    justify-content: space-between;
    width: 100%;
    max-width: 1000px;
    position: relative;
  }

  .nav-left {
    display: flex;
    align-items: center;
  }

  .mobile-dropdown-btn {
    display: none;
  }

  .tabs-panel {
    display: block;
    z-index: 10;
  }

  :global([data-tabs-list]) {
    display: flex;
    flex-direction: row;
    gap: 1rem;
    background: transparent;
  }

  :global([data-tabs-trigger]) {
    padding: 0.5rem 0.5rem;
    border: none;
    border-bottom: 2px solid transparent;
    font-size: 1.5rem;
    font-family: var(--font);
    background-color: transparent;
    color: var(--text-2);
    display: flex;
    align-items: center;
    gap: 0.5rem;
    cursor: pointer;
    white-space: nowrap;
    transition:
      color 0.2s,
      border-color 0.2s;
  }

  .tab-icon {
    display: flex;
  }

  :global([data-tabs-trigger][data-state="active"]) {
    color: var(--blue-light-extra);
    border-color: var(--blue-light-extra);
  }

  :global([data-tabs-trigger]:hover) {
    color: var(--text);
  }

  :global([data-tabs-content]) {
    padding-top: 1rem;
    outline: none;
  }

  @media (max-width: 700px) {
    .mobile-dropdown-btn {
      display: inline-flex;
      align-items: center;
      justify-content: center;
      padding: 0.5rem;
      border: 0;
      background: transparent;
      color: var(--text);
      cursor: pointer;
      user-select: none;
      -webkit-tap-highlight-color: transparent;
    }

    .tabs-panel {
      position: absolute;
      top: 100%;
      left: 0;
      right: 0;
      background: var(--bg-dark);
      border-top: 1px solid var(--border-light);
      border-bottom: 1px solid var(--border-light);
      padding: 1rem 0.7rem;
      display: flex;
      flex-direction: column;
      opacity: 0;
      visibility: hidden;
      pointer-events: none;
      transition: none;
    }

    .tabs-panel.open {
      opacity: 1;
      visibility: visible;
      pointer-events: auto;
      transform: translateY(0);
      transition:
        opacity 160ms ease,
        transform 160ms ease,
        visibility 0s linear 0s;
    }

    @supports selector(:has(*)) {
      @starting-style {
        .tabs-panel.open {
          transform: translateY(-10px);
        }
      }
    }

    :global([data-tabs-list]) {
      flex-direction: column;
      gap: 1.2rem;
      align-items: flex-start;
    }

    :global([data-tabs-trigger]) {
      font-size: 1.5rem;
      font-weight: 500;
      border-bottom: none;
      padding: 0;
      width: 100%;
      justify-content: flex-start;
      gap: 0.8rem;
      line-height: 1;
    }
  }

  .menu-morph {
    --icon: 24px;
    --dur-move: 170ms;
    --dur-fade: 110ms;
    --ease: cubic-bezier(0.2, 0.8, 0.2, 1);
    --offset: calc(var(--icon) * 7 / 24);
    --xscale: 1.08;

    width: var(--icon);
    height: var(--icon);
    display: inline-block;
  }

  .menu-morph :global(svg) {
    width: var(--icon);
    height: var(--icon);
    display: block;
  }

  .menu-morph :global(path) {
    vector-effect: non-scaling-stroke;
    transform-box: fill-box;
    transform-origin: center;
    will-change: transform, opacity;

    transition-property: transform, opacity;
    transition-duration: var(--dur-move), var(--dur-fade);
    transition-timing-function: var(--ease), ease-out;
  }

  .menu-morph:not(.open) :global(path:nth-child(2)) {
    transition-delay: 60ms, 0ms;
  }

  .menu-morph.open :global(path:nth-child(1)) {
    transform: translateY(var(--offset)) rotate(45deg) scale(var(--xscale));
  }

  .menu-morph.open :global(path:nth-child(3)) {
    transform: translateY(calc(var(--offset) * -1)) rotate(-45deg) scale(var(--xscale));
  }

  .menu-morph.open :global(path:nth-child(2)) {
    opacity: 0;
    transform: scaleX(0);
    transition-delay: 0ms, 0ms;
  }

  @media (prefers-reduced-motion: reduce) {
    .menu-morph :global(path),
    .tabs-panel.open {
      transition: none !important;
    }
  }
</style>
