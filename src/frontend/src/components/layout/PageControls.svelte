<script lang="ts">
  import type { Snippet } from "svelte";

  import Button from "../ui/Button.svelte";
  import Tooltip from "../ui/Tooltip.svelte";
  import PageToolbar from "./PageToolbar.svelte";

  import { Add, Export, Import, Save } from "../ui/icons";

  type Props = {
    search: Snippet;
    addLabel: string;
    canSave: boolean;
    controlsClass?: string;
    actionsClass?: string;
    onAdd: () => void;
    onSave: () => void;
    saveButtonId?: string;
    saveLabel: string;
    exportLabel?: string;
    importAccept?: string;
    importLabel?: string;
    onExport?: () => void;
    onImport?: (event: Event) => void;
  };

  let {
    search,
    addLabel,
    actionsClass = "",
    canSave,
    controlsClass = "",
    exportLabel,
    importAccept = ".mtrickle",
    importLabel,
    onAdd,
    onExport,
    onImport,
    onSave,
    saveButtonId,
    saveLabel,
  }: Props = $props();

  let importInputRef = $state<HTMLInputElement>();
  let actionsCount = $derived(2 + (onImport ? 1 : 0) + (onExport ? 1 : 0));
  let actionsReserve = $derived(`${actionsCount * 48 + Math.max(0, actionsCount - 1) * 8 + 4}px`);
</script>

<PageToolbar
  class={`page-controls ${controlsClass}`}
  actionsClass={`page-controls-actions ${actionsClass}`}
  {actionsReserve}
  {search}
>
  {#snippet actions()}
    <Tooltip value={saveLabel}>
      <Button onclick={onSave} id={saveButtonId} class="accent" inactive={!canSave}>
        <Save size={22} />
      </Button>
    </Tooltip>

    {#if onImport && importLabel}
      <Tooltip value={importLabel}>
        <input
          bind:this={importInputRef}
          type="file"
          hidden
          accept={importAccept}
          onchange={onImport}
        />
        <Button onclick={() => importInputRef?.click()}>
          <Import size={22} />
        </Button>
      </Tooltip>
    {/if}

    {#if onExport && exportLabel}
      <Tooltip value={exportLabel}>
        <Button onclick={onExport}>
          <Export size={22} />
        </Button>
      </Tooltip>
    {/if}

    <Tooltip value={addLabel}>
      <Button onclick={onAdd}><Add size={22} /></Button>
    </Tooltip>
  {/snippet}
</PageToolbar>
