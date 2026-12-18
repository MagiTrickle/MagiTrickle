<script lang="ts">
  import { Dialog } from "bits-ui";
  import { createEventDispatcher } from "svelte";

  import { t } from "../../data/locale.svelte";

  import { Add } from "./icons";

  export let open = false;
  export let title = "";
  export let maxWidth = 300;

  let modalEl: HTMLDivElement | null = null;

  const dispatch = createEventDispatcher();

  function handleOpenChange(v: boolean) {
    if (!v) dispatch("close");
  }

  function handleOpenAutoFocus(e: Event) {
    const target =
      modalEl?.querySelector<HTMLElement>("[autofocus]:not([disabled])") ??
      modalEl?.querySelector<HTMLElement>(
        "form input:not([type='hidden']):not([disabled]), form textarea:not([disabled]), form select:not([disabled]), form [data-select-trigger]:not([disabled])",
      );
    if (!target) return;
    e.preventDefault();
    target.focus();
  }
</script>

<Dialog.Root {open} onOpenChange={handleOpenChange}>
  <Dialog.Overlay />
  <Dialog.Content
    class="dialog"
    escapeKeydownBehavior="close"
    onOpenAutoFocus={handleOpenAutoFocus}
    style={`--generic-dialog-max-width: ${maxWidth}px`}
  >
    {#snippet child({ props })}
      <div {...props} bind:this={modalEl} class="modal">
        <Dialog.Title class="title">{title}</Dialog.Title>
        <Dialog.Close class="close" aria-label={t("Close")}>
          <Add size={22} style="transform:rotate(45deg)" />
        </Dialog.Close>
        <form on:submit|preventDefault={() => dispatch("submit")}>
          <div class="body">
            <slot name="body" />
          </div>

          <div class="actions">
            <slot name="actions" />
          </div>
        </form>
      </div>
    {/snippet}
  </Dialog.Content>
</Dialog.Root>

<style>
  .actions {
    display: flex;
    flex-direction: column;
    gap: 0.75rem;
    margin-top: 0.5rem;
  }

  .body {
    width: 100%;
    margin-top: 1rem;
  }

  :global([data-dialog-overlay]) {
    position: fixed;
    inset: 0;
    display: flex;
    justify-content: center;
    align-items: center;
    background-color: rgba(0, 0, 0, 0.7);
    opacity: 0;
    transition: opacity 120ms ease;
    z-index: 15;
  }

  :global([data-dialog-overlay][data-state="open"]) {
    opacity: 1;
  }

  :global([data-dialog-content]) {
    position: fixed;
    left: 50%;
    top: 50%;
    transform: translate(-50%, -50%) scale(0.985);
    opacity: 0;
    width: 100%;
    max-width: min(var(--generic-dialog-max-width, 300px), calc(100vw - 5rem));
    background-color: var(--bg-dark);
    border-radius: 0.5rem;
    border: 1px solid var(--bg-light-extra);
    padding: 1rem;
    transition:
      opacity 120ms ease,
      transform 120ms ease;
    z-index: 16;
  }

  :global([data-dialog-content][data-state="open"]) {
    opacity: 1;
    transform: translate(-50%, -50%) scale(1);
  }

  :global([data-dialog-content][data-state="closed"]) {
    pointer-events: none;
  }

  :global([data-dialog-title]) {
    font-size: 1.3rem;
    font-weight: 600;
    font-family: var(--font);
    text-align: left;
    border-bottom: 1px solid var(--bg-light-extra);
    padding-bottom: 0.5rem;
    padding-right: 32px;
  }

  :global(button[data-dialog-close].close) {
    position: absolute;
    right: 0.5rem;
    top: 0.5rem;
    color: var(--text-2);
    display: inline-flex;
    align-items: center;
    justify-content: center;
    padding: 0.4rem;
    border-radius: 0.5rem;
    border: 1px solid transparent;
    background-color: transparent;
    cursor: pointer;
  }
  :global(button[data-dialog-close].close:hover) {
    box-shadow: 0 4px 16px rgba(0, 0, 0, 0.18);
    background: var(--bg-light-extra);
    opacity: 1;
  }
  :global(button[data-dialog-close].close:focus-visible) {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }
</style>
