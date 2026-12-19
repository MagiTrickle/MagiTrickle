<script lang="ts">
  import { t } from "../../data/locale.svelte";

  import type { SortDirection } from "../../utils/rule-sorter";
  import { SortAsc, SortDesc, SortNeutral } from "../ui/icons";

  type Props = {
    total: number;
    hasGrip?: boolean;
    sortDirection?: SortDirection | null;
    onSortPattern?: () => void;
    class?: string;
    columnClass?: string;
  };

  let {
    total,
    hasGrip = false,
    sortDirection = null,
    onSortPattern,
    class: className = "",
    columnClass = "",
  }: Props = $props();
</script>

<div class={["rules-header", className]} class:with-grip={hasGrip}>
  <div class={["rules-header-column total", columnClass]}>
    #{total}
  </div>
  {#if onSortPattern}
    <button
      type="button"
      class={["rules-header-column pattern clickable", columnClass]}
      onclick={onSortPattern}
    >
      {t("Pattern")}
      <span class="sort-icon" aria-hidden="true">
        {#if sortDirection === "desc"}
          <SortAsc size={16} />
        {:else if sortDirection === "asc"}
          <SortDesc size={16} />
        {:else}
          <SortNeutral size={16} />
        {/if}
      </span>
    </button>
  {:else}
    <div class={["rules-header-column pattern", columnClass]}>
      {t("Pattern")}
    </div>
  {/if}
  <div class={["rules-header-column", columnClass]}>{t("Type")}</div>
  <div class={["rules-header-column", columnClass]}>{t("Enabled")}</div>
</div>

<style>
  .rules-header {
    display: grid;
    grid-template-columns: var(--rules-grid-columns);
    gap: 0.5rem;
    align-items: center;
    font-size: 0.9rem;
    color: var(--text-2);
    padding: 0.6rem 0 0.2rem 0;
    border-bottom: 1px solid var(--bg-light-extra);
  }

  .rules-header.with-grip {
    grid-template-columns: var(--rules-grid-columns-with-grip);
  }

  .rules-header-column {
    display: flex;
    align-items: center;
    justify-content: center;
    min-width: 0;
  }

  .rules-header-column.total {
    padding-inline: 0.2rem;
    font-variant-numeric: tabular-nums;
  }

  .rules-header.with-grip .rules-header-column.total {
    padding-left: 1.1rem;
    padding-right: 0;
  }

  .clickable {
    background: transparent;
    border: none;
    border-radius: 0.35rem;
    color: inherit;
    font: inherit;
    min-height: 24px;
    padding: 0.1rem 0.4rem;
    justify-self: center;
    cursor: pointer;
    user-select: none;
    transition: color 0.12s ease;
  }

  .clickable:hover {
    color: var(--text);
  }

  .clickable:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }

  .sort-icon {
    margin-left: 0.4rem;
    display: inline-flex;
    align-items: center;
    color: var(--text-2);
  }

  @media (max-width: 700px) {
    .rules-header {
      height: 1px;
      padding: 0;
      border: none;
    }

    .rules-header-column {
      display: none;
    }
  }
</style>
