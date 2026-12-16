<script lang="ts">
  import { type Snippet } from "svelte";

  import { hide, show } from "../../lib/tooltip/tooltip.svelte";

  let { value, children }: { value: string; children: Snippet } = $props();
  let triggerEl: HTMLElement;
</script>

<!-- svelte-ignore a11y_no_static_element_interactions -->
<div
  data-value={value}
  bind:this={triggerEl}
  style:display="inline-flex"
  onpointerenter={() => show(triggerEl, value)}
  onpointerleave={hide}
  onfocusin={() => show(triggerEl, value)}
  onfocusout={hide}
>
  {@render children()}
</div>
