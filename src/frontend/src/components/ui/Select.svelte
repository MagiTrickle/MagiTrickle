<script lang="ts">
  import { Select } from "bits-ui";

  import { Check, SelectOpen } from "./icons";

  type Option = { value: string; label: string; description?: string };
  type Variant = "default" | "stacked";
  type Props = {
    options?: Option[];
    selected?: string;
    onValueChange?: (v: string) => void;
    ariaLabel?: string;
    variant?: Variant;
    [key: string]: any;
  };

  let {
    options = [],
    selected = $bindable<string>(),
    onValueChange,
    ariaLabel = "Select",
    variant = "default",
    ...rest
  }: Props = $props();

  const selected_option = $derived(options.find((o) => o.value === selected));
  const selected_label = $derived(selected_option?.label ?? selected ?? "");
  const selected_description = $derived(selected_option?.description ?? "");
  const stacked = $derived(variant === "stacked");
  const detailed = $derived(stacked && Boolean(selected_description));
  const missing_selection = $derived(
    Boolean(selected) && !options.some((o) => o.value === selected),
  );
</script>

<div class="select-wrap" class:missing={missing_selection} class:stacked {...rest}>
  <Select.Root type="single" {onValueChange} items={options} bind:value={selected}>
    <Select.Trigger aria-label={ariaLabel}>
      <div class="selected" class:stacked>
        <div class="selected-copy" class:stacked class:detailed>
          <div class="selected-value">{selected_label}</div>
          {#if detailed}
            <div class="selected-description">{selected_description}</div>
          {/if}
        </div>
        <div class="selected-open" aria-hidden="true">
          <SelectOpen size={16} />
        </div>
      </div>
    </Select.Trigger>

    <Select.Content align="start" sideOffset={4}>
      {#each options as option}
        <Select.Item value={option.value} label={option.label}>
          {#snippet children({ selected })}
            <div class="option">
              <div class="option-copy">
                <div class="option-label">{option.label}</div>
                {#if option.description}
                  <div class="option-description">{option.description}</div>
                {/if}
              </div>
              <div class="option-check">
                {#if selected}<Check size={16} />{/if}
              </div>
            </div>
          {/snippet}
        </Select.Item>
      {/each}
    </Select.Content>
  </Select.Root>
</div>

<style>
  .select-wrap {
    display: inline-block;
    width: max-content;
    max-width: 90vw;
  }
  .select-wrap.stacked {
    width: max-content;
  }

  :global([data-select-root]) {
    width: max-content;
  }
  .select-wrap.stacked :global([data-select-root]) {
    width: 100%;
  }

  :global([data-select-trigger]) {
    display: inline-flex;
    align-items: center;
    justify-content: flex-start;
    text-align: left;
    background: transparent;
    border: none;
    border-radius: 0.5rem;
    padding: 0.2rem 0.3rem;
    font: 400 1rem var(--font);
    color: var(--text);
    width: max-content;
    height: fit-content;
    cursor: pointer;
  }
  .select-wrap.stacked :global([data-select-trigger]) {
    width: 100%;
    min-width: max-content;
    height: 2.4rem;
  }
  :global([data-select-trigger]:hover) {
    background-color: var(--bg-dark);
    outline: 1px solid var(--bg-light-extra);
  }
  :global([data-select-trigger]:focus) {
    outline: none;
    background-color: var(--bg-light-extra);
  }

  :global([data-select-content]) {
    display: flex;
    flex-direction: column;
    gap: 0.1rem;
    padding: 0.2rem;
    background-color: var(--bg-dark-extra);
    border-radius: 0.5rem;
    border: 1px solid var(--bg-light-extra);
    box-shadow: var(--shadow-popover);
    max-height: 12rem;
    overflow-y: auto;
    width: max-content;
    min-width: 100%;
    z-index: 10;
  }

  :global([data-select-item]) {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.1rem;
    padding: 0 0.2rem;
    border-radius: 0.2rem;
    cursor: default;
    white-space: nowrap;
  }
  :global([data-select-item]:hover) {
    background-color: var(--bg-light-extra);
  }

  .selected {
    display: inline-flex;
    align-items: center;
    gap: 0.35rem;
    width: max-content;
  }
  .selected.stacked {
    width: 100%;
    justify-content: space-between;
    gap: 0.5rem;
  }
  .selected-copy {
    min-width: 0;
  }
  .selected-copy.stacked {
    flex: 1 1 auto;
    display: flex;
    justify-content: center;
  }
  .selected-copy.detailed {
    display: grid;
    justify-items: center;
    align-content: center;
    gap: 0.1rem;
    text-align: center;
  }
  .selected-value {
    flex: 0 1 auto;
    min-width: 0;
    padding-left: 0.3rem;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .selected-copy.stacked .selected-value {
    padding-left: 0;
  }
  .selected-copy.detailed .selected-value {
    width: 100%;
    font-size: 0.95rem;
    font-weight: 600;
    line-height: 1;
  }
  .selected-description {
    width: 100%;
    color: var(--text-2);
    font-size: 0.68rem;
    line-height: 1;
    font-style: italic;
    white-space: nowrap;
    overflow: hidden;
    text-overflow: ellipsis;
  }
  .selected-open {
    width: 16px;
    height: 16px;
    display: flex;
    align-items: center;
    justify-content: center;
    color: var(--text-2);
    transition: transform 0.16s ease;
  }
  .selected.stacked .selected-open {
    flex: 0 0 16px;
  }

  .select-wrap.missing :global([data-select-trigger]) {
    color: var(--text-2);
  }

  :global([data-select-trigger][aria-expanded="true"]) .selected-open,
  :global([data-select-trigger][data-state="open"]) .selected-open {
    transform: rotate(180deg);
  }

  .option {
    display: inline-flex;
    align-items: center;
    justify-content: space-between;
    gap: 0.5rem;
    padding: 0.1rem;
    width: max-content;
    white-space: nowrap;
  }
  .option-copy {
    display: inline-flex;
    align-items: baseline;
    gap: 0.4rem;
    min-width: 0;
  }
  .option-label {
    white-space: nowrap;
  }
  .option-description {
    color: var(--text-2);
    font-size: 0.78rem;
    font-style: italic;
    white-space: nowrap;
  }
  .option-check {
    color: var(--text-2);
    width: 16px;
    height: 16px;
    display: flex;
    align-items: center;
    justify-content: center;
  }
</style>
