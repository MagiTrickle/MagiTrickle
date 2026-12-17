<script lang="ts">
  import { untrack } from "svelte";

  import Button from "../../../components/ui/Button.svelte";
  import GenericDialog from "../../../components/ui/GenericDialog.svelte";
  import Select from "../../../components/ui/Select.svelte";
  import { t } from "../../../data/locale.svelte";
  import { navigation } from "../../../data/navigation.svelte";
  import { persistedState } from "../../../utils/persisted-state.svelte";

  import { defaultRule } from "../../../utils/defaults";
  import { toast } from "../../../utils/events";
  import { VALIDATOR_MAP } from "../../../utils/rule-validators";
  import { domainOf, domainSuggestions, patternFor } from "../suggestions";
  import type { JournalEntry } from "../types";

  type Props = {
    entry: JournalEntry | null;
    onclose: () => void;
  };

  let { entry, onclose }: Props = $props();

  const RULE_TYPES = [
    { value: "namespace", label: "Namespace", hint: "Domain and all its subdomains" },
    { value: "domain", label: "Domain", hint: "Exactly this name" },
    { value: "wildcard", label: "Wildcard", hint: "* matches any characters" },
  ];

  const lastGroup = persistedState<string>("journal_last_group", "");

  let groupId = $state("");
  let ruleType = $state("namespace");
  let pattern = $state("");
  let triedSubmit = $state(false);

  let groups = $derived(navigation.groups?.data ?? []);
  let groupOptions = $derived(
    groups.map((group) => ({
      value: group.id,
      label: group.name || group.id,
      description: group.interface,
    })),
  );
  let suggestions = $derived(
    entry
      ? domainSuggestions([
          entry.name,
          ...entry.answers.filter((a) => a.type === "CNAME").map((a) => a.value),
        ])
      : [],
  );
  let selectedDomain = $derived(domainOf(ruleType, pattern));
  let patternValid = $derived(
    pattern.length > 0 && (!VALIDATOR_MAP[ruleType] || VALIDATOR_MAP[ruleType](pattern)),
  );

  let selectedGroup = $derived(groups.find((group) => group.id === groupId));
  let winner = $derived(entry?.matches.at(-1));
  // Groups apply in order and the last match wins: a rule added above the current winner stays overridden.
  let overriddenBy = $derived.by(() => {
    if (!winner || winner.kind !== "group" || !selectedGroup || winner.id === groupId) return null;
    const selectedIndex = groups.findIndex((group) => group.id === groupId);
    const winnerIndex = groups.findIndex((group) => group.id === winner.id);
    return winnerIndex > selectedIndex ? groups[winnerIndex] : null;
  });

  $effect(() => {
    if (!entry) return;
    triedSubmit = false;
    ruleType = "namespace";
    pattern = entry.name;
    // Edits on the groups tab while the dialog is open must not reset the form.
    untrack(() => {
      groupId = groups.some((group) => group.id === lastGroup.current)
        ? lastGroup.current
        : (groups[0]?.id ?? "");
    });
  });

  function selectType(type: string) {
    pattern = patternFor(type, domainOf(ruleType, pattern));
    ruleType = type;
  }

  async function submit() {
    triedSubmit = true;
    const store = navigation.groups;
    if (!store || !selectedGroup || !patternValid) return;

    const groupIndex = store.data.findIndex((group) => group.id === groupId);
    const rule = { ...defaultRule(), type: ruleType, rule: pattern };
    await store.addRuleToGroup(groupIndex, rule);
    lastGroup.current = groupId;
    toast.success(
      `${t("Rule added to group")} «${selectedGroup.name || selectedGroup.id}». ${t("Don't forget to save changes")}`,
    );
    onclose();
  }
</script>

<GenericDialog
  open={entry !== null}
  title={t("Add rule to group")}
  maxWidth={520}
  on:close={onclose}
  on:submit={submit}
>
  <div slot="body" class="body">
    {#if !groups.length}
      <p class="note">{t("There are no groups yet. Create one on the Groups tab.")}</p>
    {:else}
      <div class="field">
        <div class="label">{t("Group")}</div>
        <Select options={groupOptions} bind:selected={groupId} ariaLabel={t("Group")} />
        {#if selectedGroup && !selectedGroup.enable}
          <p class="note warning">
            {t("This group is disabled: the rule will not route anything.")}
          </p>
        {/if}
        {#if overriddenBy}
          <p class="note warning">
            {t("The query also matches group")} «{overriddenBy.name || overriddenBy.id}», {t(
              "which is applied later and will still win.",
            )}
          </p>
        {/if}
      </div>

      <div class="field">
        <div class="label">{t("Type")}</div>
        <div class="segmented" role="radiogroup" aria-label={t("Type")}>
          {#each RULE_TYPES as type}
            <button
              type="button"
              role="radio"
              aria-checked={ruleType === type.value}
              class:active={ruleType === type.value}
              title={t(type.hint)}
              onclick={() => selectType(type.value)}
            >
              {type.label}
            </button>
          {/each}
        </div>
      </div>

      <div class="field">
        <label class="label" for="journal-rule-pattern">{t("Pattern")}</label>
        <input
          id="journal-rule-pattern"
          class="pattern"
          class:invalid={triedSubmit && !patternValid}
          aria-invalid={triedSubmit && !patternValid}
          bind:value={pattern}
          autocomplete="off"
          spellcheck="false"
        />
        {#if suggestions.length > 1}
          <div class="suggestions">
            {#each suggestions as domain}
              <button
                type="button"
                class="chip"
                class:active={selectedDomain === domain}
                onclick={() => (pattern = patternFor(ruleType, domain))}
              >
                {patternFor(ruleType, domain)}
              </button>
            {/each}
          </div>
        {/if}
      </div>
    {/if}
  </div>

  <div slot="actions" class="actions">
    <Button type="button" onclick={onclose}>{t("Cancel")}</Button>
    <Button
      type="submit"
      class="submit-button"
      inactive={!groups.length}
      style="color: var(--text); font-size: 1rem;"
    >
      {t("Add")}
    </Button>
  </div>
</GenericDialog>

<style>
  .body {
    display: flex;
    flex-direction: column;
    gap: 1rem;
  }

  .field {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
    min-width: 0;
  }

  .label {
    font-size: 0.85rem;
    color: var(--text-2);
  }

  .note {
    margin: 0;
    font-size: 0.85rem;
    color: var(--text-2);
  }

  .note.warning {
    color: var(--yellow-bright);
  }

  .segmented {
    display: flex;
    gap: 0.25rem;
    padding: 0.2rem;
    border-radius: 0.5rem;
    background: var(--bg-light);
    border: 1px solid var(--bg-light-extra);
  }

  .segmented button {
    flex: 1;
    padding: 0.4rem 0.5rem;
    border: 0;
    border-radius: 0.35rem;
    background: transparent;
    color: var(--text-2);
    font: inherit;
    cursor: pointer;
  }

  .segmented button:hover {
    color: var(--text);
  }

  .segmented button.active {
    background: var(--bg-light-extra);
    color: var(--accent);
  }

  .pattern {
    font: inherit;
    padding: 0.5rem 0.75rem;
    border-radius: 0.5rem;
    border: 1.5px solid var(--bg-light-extra);
    background: var(--bg-light);
    color: var(--text);
    min-width: 0;
  }

  .pattern:focus {
    outline: none;
    border-color: var(--accent);
  }

  .pattern.invalid {
    border-color: var(--red);
  }

  .suggestions {
    display: flex;
    flex-wrap: wrap;
    gap: 0.35rem;
  }

  .chip {
    max-width: 100%;
    overflow: hidden;
    text-overflow: ellipsis;
    white-space: nowrap;
    padding: 0.2rem 0.6rem;
    border-radius: 999px;
    border: 1px solid var(--bg-light-extra);
    background: transparent;
    color: var(--text-2);
    font: 0.85rem var(--font);
    cursor: pointer;
  }

  .chip:hover {
    color: var(--text);
    border-color: var(--text-2);
  }

  .chip.active {
    color: var(--accent);
    border-color: var(--accent);
  }

  .actions {
    display: flex;
    justify-content: flex-end;
    gap: 0.5rem;
  }
</style>
