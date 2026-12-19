<script lang="ts">
  import type { Snippet } from "svelte";

  type Props = {
    search: Snippet;
    actions: Snippet;
    class?: string;
    actionsClass?: string;
    sticky?: boolean;
    actionsReserve?: string;
  };

  let {
    search,
    actions,
    class: className = "",
    actionsClass = "",
    sticky = true,
    actionsReserve = "0px",
  }: Props = $props();
</script>

<div class={`page-toolbar ${className}`} class:sticky style:--actions-reserve-size={actionsReserve}>
  <div class="page-toolbar-search">
    {@render search()}
  </div>

  <div class={`page-toolbar-actions ${actionsClass}`}>
    {@render actions()}
  </div>
</div>

<style>
  .page-toolbar {
    position: relative;
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: nowrap;
    gap: 0.75rem;
    padding: 0.4rem 0;
    margin-bottom: 1rem;
  }

  .page-toolbar.sticky {
    position: sticky;
    top: 0;
    z-index: 5;
    background: color-mix(in oklab, var(--bg-dark) 92%, var(--bg-dark-extra) 8%);
  }

  .page-toolbar-search {
    flex: 0 1 auto;
    min-width: 0;
  }

  .page-toolbar-actions {
    display: flex;
    align-items: center;
    flex-shrink: 0;
    gap: 0.5rem;
  }

  @media (max-width: 570px) {
    .page-toolbar {
      display: block;
      --pad-y: 0.4rem;
      --row-h: 44px;
      --gap: 10px;
      --actions-top: var(--pad-y);
      --actions-reserve: var(--actions-reserve-size);
      padding: var(--pad-y) 0;
      transition: padding-bottom 220ms cubic-bezier(0.2, 0, 0.2, 1);
    }

    .page-toolbar-search {
      padding-right: var(--actions-reserve);
      transition: padding-right 220ms cubic-bezier(0.2, 0, 0.2, 1);
    }

    .page-toolbar-actions {
      position: absolute;
      right: 0;
      top: var(--actions-top);
      height: var(--row-h);
      max-width: calc(100% - 52px);
      transition: top 220ms cubic-bezier(0.2, 0, 0.2, 1);
    }

    .page-toolbar:has(:global(.search-container:focus-within)),
    .page-toolbar:has(:global(.search-input:not(:placeholder-shown))) {
      padding-bottom: calc(var(--row-h) + var(--gap) + var(--pad-y));
      --actions-top: calc(var(--pad-y) + var(--row-h) + var(--gap));
      --actions-reserve: 0px;
    }

    .page-toolbar:has(:global(.search-container:focus-within)) .page-toolbar-actions,
    .page-toolbar:has(:global(.search-input:not(:placeholder-shown))) .page-toolbar-actions {
      max-width: 100%;
    }

    .page-toolbar:has(:global(.search-container:focus-within)) :global(.search-container),
    .page-toolbar:has(:global(.search-input:not(:placeholder-shown))) :global(.search-container) {
      width: 100%;
    }

    .page-toolbar:has(:global(.search-container:focus-within))
      :global(.search-container .input-wrapper),
    .page-toolbar:has(:global(.search-input:not(:placeholder-shown)))
      :global(.search-container .input-wrapper) {
      width: 100%;
    }
  }
</style>
