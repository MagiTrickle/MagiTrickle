<script lang="ts">
  import { slide } from "svelte/transition";

  import Button from "../../../components/ui/Button.svelte";
  import Tooltip from "../../../components/ui/Tooltip.svelte";
  import { locale, t } from "../../../data/locale.svelte";
  import { navigation } from "../../../data/navigation.svelte";

  import { Add, LayoutList, MoveDown, RSS } from "../../../components/ui/icons";
  import { toast } from "../../../utils/events";
  import { clientHost, formatTime } from "../format";
  import type { JournalEntry, JournalMatch } from "../types";

  type Props = {
    entry: JournalEntry;
    expanded: boolean;
    ontoggle: () => void;
    onadd: () => void;
  };

  let { entry, expanded, ontoggle, onadd }: Props = $props();

  let winner = $derived(entry.matches.at(-1));
  let overridden = $derived(entry.matches.slice(0, -1).reverse());
  let failed = $derived(entry.rcode !== "NOERROR");

  function colorOf(match: JournalMatch) {
    if (match.kind !== "group") return undefined;
    return navigation.groups?.data.find((group) => group.id === match.id)?.color;
  }

  async function jump(match: JournalMatch) {
    if (match.kind === "group") {
      if (!navigation.focusGroupRule(match.id, match.ruleId)) {
        toast.warning(t("The rule is no longer there: it was changed or deleted"));
      }
      return;
    }
    const result = await navigation.focusSubscriptionRule(match.id, match.ruleId);
    if (result === "unsaved") {
      toast.warning(
        t(
          "The rule is not in the subscriptions shown here: save their changes or reload the page and try again",
        ),
      );
    } else if (result === "missing") {
      toast.warning(t("The rule is no longer there: it was changed or deleted"));
    }
  }
</script>

{#snippet matchBadge(match: JournalMatch, struck: boolean)}
  <button
    type="button"
    class="match"
    class:struck
    style:--match-color={colorOf(match) ?? "var(--text-2)"}
    onclick={(event) => {
      event.stopPropagation();
      jump(match);
    }}
    title={`${t("Go to rule")}: ${match.ruleType} ${match.rule}`}
  >
    {#if match.kind === "group"}
      <span class="dot"></span>
    {:else}
      <RSS size={14} strokeWidth={3} />
    {/if}
    <span class="match-name">{match.name || match.id}</span>
  </button>
{/snippet}

<div class="entry" class:expanded data-entry-id={entry.id}>
  <!-- svelte-ignore a11y_click_events_have_key_events -->
  <!-- svelte-ignore a11y_no_static_element_interactions -->
  <div
    class="row"
    onclick={(event) => {
      if ((event.target as Element).closest("button, a")) return;
      if (window.getSelection()?.toString()) return;
      ontoggle();
    }}
  >
    <span class="meta">
      <span class="time">{formatTime(entry.time, locale.current)}</span>
      <span class="client" title={entry.client}>{clientHost(entry.client)}</span>
      <span class="type">{entry.type}</span>
    </span>
    <span class="name" title={entry.name}>
      {entry.name}
      {#if failed}
        <span class="rcode">{entry.rcode}</span>
      {/if}
    </span>
    <span class="result">
      {#if winner}
        {@render matchBadge(winner, false)}
        {#if overridden.length}
          <span class="more" title={t("Also matched, but overridden")}>+{overridden.length}</span>
        {/if}
      {:else}
        <button
          type="button"
          class="add"
          onclick={(event) => {
            event.stopPropagation();
            onadd();
          }}
        >
          <Add size={16} />
          <span>{t("To group")}</span>
        </button>
      {/if}
    </span>
    <button
      type="button"
      class="row-toggle"
      aria-expanded={expanded}
      aria-label={entry.name}
      onclick={ontoggle}
    >
      <span class="chevron" class:open={expanded} aria-hidden="true"><MoveDown size={16} /></span>
    </button>
  </div>

  {#if expanded}
    <div class="details" transition:slide={{ duration: 150 }}>
      <dl>
        <dt>{t("Client")}</dt>
        <dd>{entry.client || "—"} · {entry.network.toUpperCase()}</dd>

        <dt>{t("Response")}</dt>
        <dd>
          {entry.rcode}
          {#if entry.droppedAAAA}
            · <span class="muted">{t("AAAA records were dropped")}</span>
          {/if}
        </dd>

        {#if entry.answers.length}
          <dt>{t("Answers")}</dt>
          <dd>
            <ul class="answers">
              {#each entry.answers as answer}
                <li>
                  <span class="answer-name">{answer.name}</span>
                  <span class="answer-type">{answer.type}</span>
                  <span class="answer-value">{answer.value}</span>
                  <span class="muted">TTL {answer.ttl}</span>
                </li>
              {/each}
            </ul>
          </dd>
        {/if}

        <dt>{t("Rules")}</dt>
        <dd>
          {#if !entry.matches.length}
            <span class="muted">{t("No group matched: the traffic goes the default route")}</span>
          {:else}
            <ul class="matches">
              {#each entry.matches.toReversed() as match, index}
                <li class:overridden={index > 0}>
                  <span class="match-kind">
                    {#if match.kind === "group"}
                      <LayoutList size={14} />
                    {:else}
                      <RSS size={14} strokeWidth={3} />
                    {/if}
                  </span>
                  {@render matchBadge(match, index > 0)}
                  <span class="rule"><span class="muted">{match.ruleType}</span> {match.rule}</span>
                  {#if match.domain !== entry.name}
                    <span class="muted">{t("via")} {match.domain}</span>
                  {/if}
                  <span class="verdict">{index === 0 ? t("applied") : t("overridden")}</span>
                </li>
              {/each}
            </ul>
          {/if}
        </dd>
      </dl>
      <div class="detail-actions">
        <Tooltip value={t("Add a rule for this domain to a group")}>
          <Button small onclick={onadd}>
            <Add size={16} />
            <span>{t("Add rule to group")}</span>
          </Button>
        </Tooltip>
      </div>
    </div>
  {/if}
</div>

<style>
  .entry {
    border-bottom: 1px solid var(--border-light);
    content-visibility: auto;
    contain-intrinsic-size: auto none auto 2.7rem;
  }

  @supports not (content-visibility: auto) {
    .entry {
      contain: layout style paint;
    }
  }

  .entry.expanded {
    background: var(--bg-medium);
  }

  .row {
    display: grid;
    grid-template-columns: 5.2rem 8.5rem 3.4rem minmax(0, 1fr) minmax(0, 12rem) 1.2rem;
    align-items: center;
    gap: 0.6rem;
    min-height: 2.4rem;
    padding: 0.15rem 0.6rem;
    cursor: pointer;
  }

  .row:hover,
  .row:has(.row-toggle:focus-visible) {
    background: var(--bg-light);
  }

  .row-toggle {
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 0;
    border: 0;
    background: transparent;
    color: var(--text-2);
    cursor: pointer;
    border-radius: 0.25rem;
  }

  .row-toggle:focus-visible {
    outline: 2px solid var(--accent);
    outline-offset: 2px;
  }

  .time,
  .client,
  .muted {
    color: var(--text-2);
  }

  .time,
  .client,
  .type {
    font-size: 0.9rem;
    font-variant-numeric: tabular-nums;
  }

  .client,
  .name,
  .match-name {
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
  }

  .type {
    color: var(--violet-light);
  }

  .rcode {
    margin-left: 0.4rem;
    padding: 0 0.35rem;
    border-radius: 0.3rem;
    font-size: 0.75rem;
    color: var(--red);
    border: 1px solid color-mix(in oklab, var(--red) 50%, transparent);
  }

  .result {
    display: flex;
    align-items: center;
    justify-content: flex-end;
    gap: 0.3rem;
    min-width: 0;
  }

  .meta {
    display: contents;
  }

  .add {
    display: inline-flex;
    align-items: center;
    gap: 0.3rem;
    padding: 0.15rem 0.55rem;
    border-radius: 999px;
    border: 1px dashed var(--bg-light-extra);
    background: transparent;
    color: var(--text-2);
    font: 0.85rem var(--font);
    white-space: nowrap;
    cursor: pointer;
  }

  .add:hover {
    color: var(--accent);
    border-color: var(--accent);
  }

  .match {
    display: inline-flex;
    align-items: center;
    gap: 0.4rem;
    min-width: 0;
    max-width: 100%;
    padding: 0.15rem 0.55rem;
    border-radius: 999px;
    border: 1px solid color-mix(in oklab, var(--match-color) 55%, transparent);
    background: color-mix(in oklab, var(--match-color) 12%, transparent);
    color: var(--text);
    font: 0.85rem var(--font);
    cursor: pointer;
  }

  .match:hover {
    background: color-mix(in oklab, var(--match-color) 25%, transparent);
  }

  .match.struck {
    opacity: 0.6;
  }

  .match.struck .match-name {
    text-decoration: line-through;
  }

  .dot {
    flex-shrink: 0;
    width: 0.55rem;
    height: 0.55rem;
    border-radius: 50%;
    background: var(--match-color);
  }

  .more {
    font-size: 0.8rem;
    color: var(--text-2);
  }

  .chevron {
    display: flex;
    color: var(--text-2);
    transition: transform 0.15s;
  }

  .chevron.open {
    transform: rotate(180deg);
  }

  .details {
    padding: 0.4rem 0.9rem 0.8rem;
    font-size: 0.9rem;
  }

  dl {
    display: grid;
    grid-template-columns: 6.5rem minmax(0, 1fr);
    gap: 0.35rem 0.8rem;
    margin: 0;
  }

  dt {
    color: var(--text-2);
  }

  dd {
    margin: 0;
    min-width: 0;
    overflow-wrap: anywhere;
  }

  ul {
    list-style: none;
    margin: 0;
    padding: 0;
    display: flex;
    flex-direction: column;
    gap: 0.25rem;
  }

  .answers li {
    display: flex;
    flex-wrap: wrap;
    gap: 0 0.6rem;
  }

  .answer-type {
    color: var(--violet-light);
  }

  .matches li {
    display: flex;
    flex-wrap: wrap;
    align-items: center;
    gap: 0.25rem 0.6rem;
  }

  .match-kind {
    display: flex;
    color: var(--text-2);
  }

  .matches li.overridden .rule {
    color: var(--text-2);
  }

  .verdict {
    font-size: 0.75rem;
    color: var(--green);
  }

  .matches li.overridden .verdict {
    color: var(--text-2);
  }

  .detail-actions {
    display: flex;
    justify-content: flex-end;
    margin-top: 0.5rem;
  }

  .detail-actions :global(button) {
    gap: 0.35rem;
    font-size: 0.85rem;
  }

  @media (max-width: 700px) {
    .row {
      grid-template-columns: minmax(0, 1fr) auto 1rem;
      grid-template-areas:
        "name name chevron"
        "meta result chevron";
      row-gap: 0.15rem;
      padding: 0.35rem 0.5rem;
    }

    .meta {
      grid-area: meta;
      display: flex;
      gap: 0.6rem;
      min-width: 0;
    }
    .name {
      grid-area: name;
    }
    .result {
      grid-area: result;
    }
    .row-toggle {
      grid-area: chevron;
    }

    dl {
      grid-template-columns: minmax(0, 1fr);
    }

    dt {
      margin-top: 0.3rem;
    }
  }
</style>
