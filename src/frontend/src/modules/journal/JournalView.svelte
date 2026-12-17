<script lang="ts">
  import { onDestroy } from "svelte";

  import Button from "../../components/ui/Button.svelte";
  import Placeholder from "../../components/ui/Placeholder.svelte";
  import Select from "../../components/ui/Select.svelte";
  import Tooltip from "../../components/ui/Tooltip.svelte";
  import { t } from "../../data/locale.svelte";
  import { navigation } from "../../data/navigation.svelte";
  import JournalRow from "./components/JournalRow.svelte";
  import AddRuleDialog from "./dialogs/AddRuleDialog.svelte";
  import { JournalStore, type MatchFilter } from "./journal.svelte";

  import { Clear, Pause, Play, Save, Search } from "../../components/ui/icons";
  import type { JournalEntry } from "./types";

  const store = new JournalStore();

  let pageVisible = $state(
    typeof document === "undefined" || document.visibilityState === "visible",
  );
  let active = $derived(navigation.activeTab === "journal");
  let listRef = $state<HTMLElement>();
  let topSentinel = $state<HTMLDivElement>();
  let addFor = $state<JournalEntry | null>(null);

  const filterOptions = $derived([
    { value: "all", label: t("All queries") },
    { value: "matched", label: t("Routed to a group") },
    { value: "unmatched", label: t("Without a group") },
  ]);

  $effect(() => {
    store.setWanted(active && pageVisible);
  });

  // Hidden tabs keep their scroll position meaningless for this list.
  $effect(() => {
    if (!active || !topSentinel) {
      store.setScrolledAway(false);
      return;
    }
    const observer = new IntersectionObserver(
      (entries) => {
        const entry = entries.at(-1);
        if (!entry) return;
        store.setScrolledAway(!entry.isIntersecting && entry.boundingClientRect.top < 0);
      },
      { rootMargin: "40px 0px 0px 0px" },
    );
    observer.observe(topSentinel);
    return () => observer.disconnect();
  });

  onDestroy(() => store.destroy());

  function showNew() {
    if (store.paused) {
      store.togglePaused();
    } else {
      store.releasePending();
      listRef?.scrollIntoView({ behavior: "smooth", block: "start" });
    }
  }

  let groupsUnsaved = $derived(navigation.groups?.canSave ?? false);
  let statusLabel = $derived(
    store.paused
      ? t("Paused")
      : store.status === "live"
        ? t("Live")
        : store.status === "reconnecting"
          ? t("Reconnecting...")
          : store.status === "connecting"
            ? t("Connecting...")
            : "",
  );
</script>

<svelte:document
  onvisibilitychange={() => (pageVisible = document.visibilityState === "visible")}
/>

<div class="journal-page">
  <div class="controls">
    <search class="search-landmark">
      <label class="search">
        <Search size={20} />
        <input
          type="search"
          data-page-search
          aria-label={t("Search")}
          placeholder={t("Domain, client, IP or group...")}
          bind:value={store.search}
          onkeydown={(event) => {
            if (event.key === "Escape") store.search = "";
          }}
        />
      </label>
    </search>

    <div class="filter">
      <Select
        options={filterOptions}
        selected={store.matchFilter}
        onValueChange={(value) => (store.matchFilter = value as MatchFilter)}
        ariaLabel={t("Filter")}
      />
    </div>

    <div class="actions">
      {#if statusLabel}
        <span class="status" data-status={store.paused ? "paused" : store.status}>
          <span class="status-dot"></span>
          {statusLabel}
        </span>
      {/if}
      <Tooltip value={store.paused ? t("Resume") : t("Pause")}>
        <Button
          type="button"
          onclick={() => store.togglePaused()}
          aria-label={t("Pause")}
          aria-pressed={store.paused}
        >
          {#if store.paused}
            <Play size={22} />
          {:else}
            <Pause size={22} />
          {/if}
        </Button>
      </Tooltip>
      <Tooltip value={t("Clear (only in this tab)")}>
        <Button
          type="button"
          onclick={() => store.clear()}
          aria-label={t("Clear (only in this tab)")}
        >
          <Clear size={22} />
        </Button>
      </Tooltip>
    </div>
  </div>

  {#if groupsUnsaved}
    <div class="unsaved">
      <span>{t("Groups have unsaved changes")}</span>
      <Button small onclick={() => navigation.groups?.saveChanges()}>
        <Save size={16} />
        <span>{t("Save")}</span>
      </Button>
    </div>
  {/if}

  {#if store.status === "disabled"}
    <Placeholder
      variant="neutral"
      minHeight="auto"
      subtitle={t("Set app.dnsJournal.size in the config")}
    >
      {t("DNS journal is disabled")}
    </Placeholder>
  {:else if store.status === "busy"}
    <Placeholder variant="error" minHeight="auto" subtitle={t("Close the journal in other tabs")}>
      {t("Too many open journals")}
    </Placeholder>
  {:else if !store.entries.length && !store.pending.length && (store.status === "connecting" || store.status === "idle")}
    <Placeholder variant="loading" minHeight="auto">{t("Connecting...")}</Placeholder>
  {:else if !store.entries.length && !store.pending.length}
    <Placeholder variant="neutral" minHeight="auto" subtitle={t("New queries will appear here")}>
      {t("No DNS queries yet")}
    </Placeholder>
  {/if}

  {#if store.entries.length || store.pending.length}
    <div class="list" bind:this={listRef}>
      <div class="top-sentinel" bind:this={topSentinel} aria-hidden="true"></div>
      {#if store.pending.length}
        <button type="button" class="pending" onclick={showNew}>
          {store.paused ? t("Resume") : t("Show new")} · +{store.pending.length}
        </button>
      {/if}

      {#if store.entries.length && !store.filtered.length}
        <Placeholder variant="empty" minHeight="auto">{t("No matches found")}</Placeholder>
      {/if}

      {#each store.visible as entry (entry.id)}
        <JournalRow
          {entry}
          expanded={store.expanded[entry.id] ?? false}
          ontoggle={() => store.toggleExpanded(entry.id)}
          onadd={() => (addFor = entry)}
        />
      {/each}

      {#if store.filtered.length > store.visible.length}
        <button type="button" class="show-more" onclick={() => store.showMore()}>
          {t("Show more")} ({store.filtered.length - store.visible.length})
        </button>
      {/if}
    </div>
  {/if}
</div>

<AddRuleDialog entry={addFor} onclose={() => (addFor = null)} />

<style>
  .controls {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    margin-bottom: 0.75rem;
  }

  .search-landmark {
    flex: 1 1 auto;
    min-width: 0;
    display: flex;
  }

  .search {
    flex: 1 1 auto;
    min-width: 0;
    display: flex;
    align-items: center;
    gap: 0.4rem;
    padding: 0.55rem 0.7rem;
    border-radius: 0.5rem;
    border: 1px solid var(--bg-light-extra);
    background: var(--bg-light);
    color: var(--text-2);
    cursor: text;
  }

  .search:focus-within {
    border-color: var(--accent);
    color: var(--text);
  }

  .search input {
    flex: 1;
    min-width: 0;
    border: 0;
    outline: 0;
    padding: 0;
    background: transparent;
    color: var(--text);
    font: 1rem var(--font);
  }

  .filter {
    flex: 0 0 13rem;
    min-width: 0;
  }

  .actions {
    display: flex;
    align-items: center;
    gap: 0.25rem;
  }

  .status {
    display: inline-flex;
    align-items: center;
    justify-content: flex-end;
    gap: 0.35rem;
    min-width: 5rem;
    margin-right: 0.35rem;
    font-size: 0.85rem;
    color: var(--text-2);
    white-space: nowrap;
  }

  .status-dot {
    width: 0.5rem;
    height: 0.5rem;
    border-radius: 50%;
    background: var(--text-2);
  }

  .status[data-status="live"] .status-dot {
    background: var(--green);
    box-shadow: 0 0 0 3px color-mix(in oklab, var(--green) 25%, transparent);
  }

  .status[data-status="reconnecting"] .status-dot,
  .status[data-status="connecting"] .status-dot {
    background: var(--yellow);
  }

  .unsaved {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    margin-bottom: 0.75rem;
    padding: 0.4rem 0.5rem 0.4rem 0.8rem;
    border-radius: 0.5rem;
    border: 1px solid color-mix(in oklab, var(--yellow) 45%, transparent);
    background: color-mix(in oklab, var(--yellow) 8%, transparent);
    font-size: 0.9rem;
  }

  .unsaved :global(button) {
    gap: 0.35rem;
    color: var(--text);
  }

  .list {
    position: relative;
    border: 1px solid var(--bg-light-extra);
    border-radius: 0.5rem;
    background: var(--bg-dark);
    overflow: clip;
    scroll-margin-top: 1rem;
  }

  .top-sentinel {
    position: absolute;
    top: 0;
    left: 0;
    width: 1px;
    height: 1px;
    pointer-events: none;
  }

  .pending {
    position: sticky;
    top: 0.5rem;
    z-index: 2;
    display: block;
    margin: 0.5rem auto;
    padding: 0.3rem 0.9rem;
    border-radius: 999px;
    border: 1px solid var(--accent);
    background: var(--bg-dark);
    color: var(--accent);
    font: 0.9rem var(--font);
    cursor: pointer;
    box-shadow: var(--shadow-popover);
  }

  .show-more {
    display: block;
    width: 100%;
    padding: 0.6rem;
    border: 0;
    background: transparent;
    color: var(--text-2);
    font: 0.9rem var(--font);
    cursor: pointer;
  }

  .show-more:hover {
    color: var(--text);
    background: var(--bg-light);
  }

  @media (max-width: 700px) {
    .controls {
      flex-wrap: wrap;
    }

    .search-landmark {
      flex-basis: 100%;
    }

    .filter {
      flex: 1 1 auto;
    }

    .status {
      display: none;
    }
  }
</style>
