<script lang="ts">
  import { onMount } from "svelte";
  import { fly } from "svelte/transition";

  import { t } from "../../data/locale.svelte";

  import { ToTop } from "../ui/icons";

  let sentinelEl = $state<HTMLDivElement | null>(null);
  let scrolled = $state(false);
  let isDesktop = $state(false);
  let visible = $derived(scrolled && isDesktop);

  onMount(() => {
    const media = window.matchMedia("(min-width: 669px)");
    const updateMedia = () => (isDesktop = media.matches);
    updateMedia();
    media.addEventListener("change", updateMedia);

    const observer = new IntersectionObserver((entries) => {
      const entry = entries.at(-1);
      if (entry) scrolled = !entry.isIntersecting;
    });
    if (sentinelEl) observer.observe(sentinelEl);

    return () => {
      media.removeEventListener("change", updateMedia);
      observer.disconnect();
    };
  });

  function prefersReducedMotion() {
    return (
      typeof window !== "undefined" && window.matchMedia("(prefers-reduced-motion: reduce)").matches
    );
  }

  function scrollToTop() {
    window.scrollTo({ top: 0, behavior: prefersReducedMotion() ? "auto" : "smooth" });
  }
</script>

<div class="scroll-sentinel" bind:this={sentinelEl} aria-hidden="true"></div>

{#if visible}
  <button
    type="button"
    aria-label={t("Scroll to top")}
    transition:fly={{ duration: prefersReducedMotion() ? 0 : 400 }}
    onclick={scrollToTop}
  >
    <ToTop size={20} />
  </button>
{/if}

<style>
  .scroll-sentinel {
    position: absolute;
    top: 0;
    left: 0;
    width: 1px;
    height: 1px;
    pointer-events: none;
  }

  button {
    display: flex;
    align-items: center;
    justify-content: center;
    position: fixed;
    bottom: 20px;
    right: 20px;
    background: var(--bg-light);
    border: 1px solid var(--bg-light-extra);
    border-radius: 50%;
    color: var(--text-2);
    padding: 15px;
    z-index: 1;
    cursor: pointer;
    box-shadow: 0 0 10px 2px var(--bg-dark-extra);
  }

  button:hover {
    background: var(--bg-light-extra);
  }

  button:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }
</style>
