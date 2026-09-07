<script lang="ts">
  import { onMount } from "svelte";

  import Button from "../../components/ui/Button.svelte";
  import Select from "../../components/ui/Select.svelte";
  import { interfaces } from "../../data/interfaces.svelte";
  import { t } from "../../data/locale.svelte";

  import { Add, Delete, MoveDown, MoveUp } from "../../components/ui/icons";
  import { toast } from "../../utils/events";
  import { fetcher } from "../../utils/fetcher";

  type Settings = { interfacePriorities: string[] };
  let priorities = $state<string[]>([]);
  let saved = $state<string[]>([]);
  let loading = $state(true);
  let failed = $state(false);
  let saving = $state(false);
  let selected = $state("");
  const dirty = $derived(JSON.stringify(priorities) !== JSON.stringify(saved));
  const options = $derived(
    interfaces.list
      .filter((i) => i.id !== "blackhole" && !priorities.includes(i.id))
      .map((i) => ({ value: i.id, label: i.id, description: i.name })),
  );

  async function load() {
    loading = true;
    failed = false;
    try {
      const data = await fetcher.get<Settings>("/settings");
      priorities = [...data.interfacePriorities];
      saved = [...data.interfacePriorities];
    } catch {
      failed = true;
    } finally {
      loading = false;
    }
  }
  onMount(load);

  function move(index: number, offset: number) {
    const next = [...priorities];
    [next[index], next[index + offset]] = [next[index + offset], next[index]];
    priorities = next;
  }
  function add() {
    if (!selected || priorities.includes(selected)) return;
    priorities = [...priorities, selected];
    selected = "";
  }
  async function save() {
    saving = true;
    try {
      const data = await fetcher.put<Settings>("/settings", { interfacePriorities: priorities });
      priorities = [...data.interfacePriorities];
      saved = [...data.interfacePriorities];
      toast.success(t("Settings saved"));
    } catch {
      /* fetcher displays the error; preserve the draft for retry */
    } finally {
      saving = false;
    }
  }
</script>

<section aria-label={t("Interface priorities")}>
  <h2>{t("Interface priorities")}</h2>
  <p>
    {t(
      "A group starts with its selected interface, then tries the interfaces below it in this list. When it recovers, traffic returns automatically. Blackhole is always the last resort.",
    )}
  </p>
  <p>
    {t(
      "Interfaces outside this list go directly to blackhole when down. Availability follows the system interface state, not VPN peer reachability.",
    )}
  </p>
  {#if loading}
    <p role="status">{t("Loading...")}</p>
  {:else if failed}
    <p role="alert">{t("Failed to load settings")}</p>
    <Button onclick={load}>{t("Retry")}</Button>
  {:else}
    <fieldset disabled={saving}>
      <ol>
        {#each priorities as name, index (name)}
          <li>
            <span class="interface-name"
              >{name}
              {#if !interfaces.list.some((i) => i.id === name)}<small
                  >{t("Currently unavailable")}</small
                >{/if}
            </span>
            <Button
              small
              disabled={index === 0}
              aria-label={`${t("Move up")} ${name}`}
              onclick={() => move(index, -1)}><MoveUp size={20} /></Button
            >
            <Button
              small
              disabled={index === priorities.length - 1}
              aria-label={`${t("Move down")} ${name}`}
              onclick={() => move(index, 1)}><MoveDown size={20} /></Button
            >
            <Button
              small
              aria-label={`${t("Remove")} ${name}`}
              onclick={() => (priorities = priorities.filter((n) => n !== name))}
              ><Delete size={20} /></Button
            >
          </li>
        {/each}
        <li class="blackhole"><span>blackhole</span><small>{t("Always last")}</small></li>
      </ol>
      {#if options.length}
        <div class="add-row">
          <Select {options} bind:selected ariaLabel={t("Interface to add")} />
          <Button disabled={!selected} onclick={add}><Add size={18} />{t("Add interface")}</Button>
        </div>
      {/if}
      <div class="actions">
        <Button general disabled={!dirty || saving} onclick={save}
          >{saving ? t("Saving...") : t("Save settings")}</Button
        >
        <Button disabled={!dirty || saving} onclick={() => (priorities = [...saved])}
          >{t("Reset changes")}</Button
        >
      </div>
    </fieldset>
  {/if}
</section>

<style>
  section {
    padding: 1.25rem;
    background: var(--bg);
    border: 1px solid var(--border-light);
    border-radius: 1rem;
  }
  h2 {
    margin: 0 0 1rem;
  }
  p {
    color: var(--text-2);
    line-height: 1.5;
  }
  fieldset {
    border: 0;
    padding: 0;
    margin: 0;
    min-width: 0;
  }
  ol {
    list-style-position: inside;
    padding: 0;
    margin: 1.5rem 0;
    counter-reset: priority;
  }
  li {
    display: flex;
    align-items: center;
    gap: 0.5rem;
    padding: 0.65rem;
    border-bottom: 1px solid var(--border-light);
    counter-increment: priority;
  }
  li::before {
    content: counter(priority) ".";
    color: var(--text-2);
    width: 1.5rem;
  }
  .interface-name {
    flex: 1;
    overflow-wrap: anywhere;
  }
  small {
    display: block;
    color: var(--text-2);
  }
  .blackhole span {
    flex: 1;
  }
  .add-row,
  .actions {
    display: flex;
    align-items: center;
    flex-wrap: wrap;
    gap: 0.75rem;
    margin-top: 1rem;
  }
  :global(fieldset button:disabled) {
    opacity: 0.4;
    cursor: default;
  }
</style>
