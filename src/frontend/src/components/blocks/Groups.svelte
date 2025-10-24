<script lang="ts">
  import { scale } from "svelte/transition";
  import { onDestroy, onMount, untrack, tick } from "svelte";
  import { loaderState } from "svelte-infinite";

  import { parseConfig, type Group, type Rule } from "../../types";
  import { defaultGroup, defaultRule } from "../../utils/defaults";
  import { fetcher } from "../../utils/fetcher";
  import { overlay, toast } from "../../utils/events";
  import { persistedState } from "../../utils/persisted-state.svelte";
  import { Add, Upload, Download, Save } from "../common/icons";
  import Tooltip from "../common/Tooltip.svelte";
  import Button from "../common/Button.svelte";
  import GroupComponent from "../features/Group.svelte";
  import ImportRulesDialog from "./ImportRulesDialog.svelte";
  import { t } from "../../data/locale.svelte";

  function handleSaveShortcut(event: KeyboardEvent) {
    if ((event.ctrlKey || event.metaKey) && event.key.toLowerCase() === "s") {
      if (counter > 0 && valid_rules) {
        event.preventDefault();
        saveChanges();
      }
    }
  }

  const INITIAL_RULES_LIMIT = 30 as const;
  const INCREMENT_RULES_LIMIT = 40 as const;

  let data: Group[] = $state([]);
  let showed_limit: number[] = $state([]);
  let counter = $state(-2); // skip first update on init
  let valid_rules = $state(true);
  let open_state = persistedState<Record<string, boolean>>("group_open_state", {});

  let importRulesModal = $state<{ open: boolean; groupIndex: number | null }>({
    open: false,
    groupIndex: null,
  });

  type VisibleGroup = {
    group_index: number;
    ruleIndices: number[] | null;
  };

  let searchQuery = $state("");
  let normalizedSearch = $derived(searchQuery.trim().toLowerCase());
  let searchActive = $derived(Boolean(normalizedSearch));
  let visibleGroups: VisibleGroup[] = $state([]);

  $effect(() => {
    if (!normalizedSearch) {
      visibleGroups = data.map(
        (_, index): VisibleGroup => ({ group_index: index, ruleIndices: null }),
      );
      return;
    }

    visibleGroups = data
      .map<VisibleGroup | null>((group, index) => {
        if (!group) return null;
        const query = normalizedSearch;
        const groupMatch =
          (group.name?.toLowerCase() ?? "").includes(query) ||
          (group.interface?.toLowerCase() ?? "").includes(query);

        const matchedRuleIndices = group.rules
          .map((rule, ruleIndex) => {
            const ruleName = rule.name?.toLowerCase() ?? "";
            const rulePattern = rule.rule?.toLowerCase() ?? "";
            const ruleType = rule.type?.toLowerCase() ?? "";
            const match =
              ruleName.includes(query) || rulePattern.includes(query) || ruleType.includes(query);
            return match ? ruleIndex : -1;
          })
          .filter((idx) => idx !== -1);

        if (groupMatch || matchedRuleIndices.length > 0) {
          return {
            group_index: index,
            ruleIndices: groupMatch && matchedRuleIndices.length === 0 ? null : matchedRuleIndices,
          };
        }

        return null;
      })
      .filter(Boolean) as VisibleGroup[];
  });

  let noVisibleGroups = $derived(searchActive && visibleGroups.length === 0);

  function onRuleDrop(ev: Event) {
    const { from_group_index, from_rule_index, to_group_index, to_rule_index } =
      (ev as CustomEvent).detail;
    changeRuleIndex(from_group_index, from_rule_index, to_group_index, to_rule_index);
  }

  function onGroupDrop(ev: Event) {
    const { from_index, to_index, insert } = (ev as CustomEvent).detail as {
      from_index: number; to_index: number; insert?: "before" | "after";
    };
    changeGroupIndex(from_index, to_index, insert ?? "before");
  }

  function unsavedChanges(event: BeforeUnloadEvent) {
    if (counter < 1) return;
    event.preventDefault();
  }

  function saveChanges() {
    if (counter === 0) return;
    overlay.show(t("saving changes..."));

    fetcher
      .put("/groups?save=true", { groups: data })
      .then(() => {
        counter = 0;
        overlay.hide();
        toast.success(t("Saved"));
      })
      .catch(() => {
        overlay.hide();
      });
  }

  function checkRulesValidityState() {
    valid_rules = !document.querySelector(".rule input.invalid");
  }

  function initOpenState() {
    for (const group of data) {
      if (!open_state.current[group.id]) {
        open_state.current[group.id] = false;
      }
    }
  }

  function cleanOrphanedOpenState() {
    for (const key of Object.keys(open_state.current)) {
      if (!data.some((group) => group.id === key)) {
        delete open_state.current[key];
      }
    }
  }

  onMount(async () => {
    data = (await fetcher.get<{ groups: Group[] }>("/groups?with_rules=true"))?.groups ?? [];
    showed_limit = data.map((group) =>
      group.rules.length > INITIAL_RULES_LIMIT ? INITIAL_RULES_LIMIT : group.rules.length,
    );
    initOpenState();
    setTimeout(cleanOrphanedOpenState, 5000);
    window.addEventListener("rule_drop", onRuleDrop);
    window.addEventListener("group_drop", onGroupDrop);
    window.addEventListener("keydown", handleSaveShortcut);
  });

  onDestroy(() => {
    window.removeEventListener("rule_drop", onRuleDrop);
    window.removeEventListener("group_drop", onGroupDrop);
    window.removeEventListener("keydown", handleSaveShortcut);
  });

  $effect(() => {
    const value = $state.snapshot(data);
    const new_count = untrack(() => counter) + 1;
    counter = new_count;
    if (new_count == 0) return;
    console.debug("config state", value, new_count);
    setTimeout(checkRulesValidityState, 10);
  });

  async function addRuleToGroup(group_index: number, rule: Rule, focus = false) {
    data[group_index].rules.unshift(rule);
    showed_limit[group_index]++;
    if (!focus) return;
    await tick();
    const el = document.querySelector(`.rule[data-group-index="${group_index}"][data-index="0"]`);
    if (el) {
      requestAnimationFrame(() => {
        el.querySelector<HTMLInputElement>("div.name input")?.focus();
        el.querySelector<HTMLInputElement>("div.pattern input")?.classList.add("invalid");
      });
    }
  }

  function deleteRuleFromGroup(group_index: number, rule_index: number) {
    data[group_index].rules.splice(rule_index, 1);
  }

  function changeRuleIndex(
    from_group_index: number,
    from_rule_index: number,
    to_group_index: number,
    to_rule_index: number,
  ) {
    if (from_group_index !== to_group_index) return;

    const rules = data[from_group_index]?.rules;
    if (!rules?.length) return;

    const maxIndex = rules.length - 1;
    const from = Math.min(Math.max(from_rule_index, 0), maxIndex);
    const to = Math.min(Math.max(to_rule_index, 0), maxIndex);

    if (from === to) return;

    const [rule] = rules.splice(from, 1);
    if (!rule) return;

    const insertAt = from < to ? to - 1 : to;
    rules.splice(insertAt, 0, rule);
  }

  function changeGroupIndex(
    from_index: number,
    to_index: number,
    insert: "before" | "after" = "before",
  ) {
    if (from_index === to_index && insert !== "after") return;

    if (from_index < 0 || from_index >= data.length) return;

    const g = data[from_index];
    const lim = showed_limit[from_index];
    if (!g) return;

    data.splice(from_index, 1);
    showed_limit.splice(from_index, 1);

    let target = insert === "after" ? to_index + 1 : to_index;

    if (from_index < target) target -= 1;

    if (target < 0) target = 0;
    if (target > data.length) target = data.length;

    data.splice(target, 0, g);
    showed_limit.splice(target, 0, lim);
  }

  async function addGroup() {
    data.unshift(defaultGroup());
    showed_limit.unshift(INITIAL_RULES_LIMIT);
    open_state.current[data[0].id] = true;
    await addRuleToGroup(0, defaultRule(), false);
    await tick();
    const el = document.querySelector(`.group-header[data-group-index="0"]`);
    el?.querySelector<HTMLInputElement>("input.group-name")?.focus();
  }

  function deleteGroup(index: number) {
    if (!confirm(t("Delete this group?"))) return;
    data.splice(index, 1);
    showed_limit.splice(index, 1);
  }

  function exportConfig() {
    const blob = new Blob([JSON.stringify({ groups: data })], { type: "application/json" });
    const link = document.createElement("a");
    link.href = URL.createObjectURL(blob);
    link.download = "config.mtrickle";
    document.body.appendChild(link);
    link.click();
    document.body.removeChild(link);
  }

  function importConfig() {
    const input = document.getElementById("import-config") as HTMLInputElement;
    const file = input.files?.[0];
    if (file) {
      const reader = new FileReader();
      reader.onload = function (event) {
        try {
          let { groups } = parseConfig(event.target?.result as string);
          data = groups;
          showed_limit = data.map((group) =>
            group.rules.length > INITIAL_RULES_LIMIT ? INITIAL_RULES_LIMIT : group.rules.length,
          );
          initOpenState();
          toast.success(t("Config imported"));
        } catch (error) {
          console.error("Error parsing CONFIG:", error);
          toast.error(t("Invalid config file"));
        }
      };
      reader.onerror = function (event) {
        console.error("Error reading file:", event.target?.error);
        toast.error(t("Invalid config file"));
      };
      reader.readAsText(file);
      input.value = "";
    } else {
      alert(t("Please select a CONFIG file to load."));
    }
  }

  async function loadMore(group_index: number): Promise<void> {
    if (showed_limit[group_index] >= data[group_index].rules.length) return;
    showed_limit[group_index] += INCREMENT_RULES_LIMIT;
    if (showed_limit[group_index] > data[group_index].rules.length) {
      showed_limit[group_index] = data[group_index].rules.length;
      return;
    }
    loaderState.loaded();
  }

  function openImportRulesModal(groupIndex: number) {
    importRulesModal = { open: true, groupIndex };
  }

  function closeImportRulesModal() {
    importRulesModal = { open: false, groupIndex: null };
  }
</script>

<div class="group-controls">
  <div class="group-controls-search">
    <input
      type="search"
      placeholder={t("Search groups and rules...")}
      class="group-search-input"
      bind:value={searchQuery}
    />
  </div>
  <div class="group-controls-actions">
    {#if counter > 0 && valid_rules}
      <div transition:scale>
        <Tooltip value={t("Save Changes")}>
          <Button onclick={saveChanges} id="save-changes">
            <Save size={22} />
          </Button>
        </Tooltip>
      </div>
    {/if}
    <Tooltip value={t("Export Config")}>
      <Button onclick={exportConfig}>
        <Upload size={22} />
      </Button>
    </Tooltip>
    <Tooltip value={t("Import Config")}>
      <input type="file" id="import-config" hidden accept=".mtrickle" onchange={importConfig} />
      <Button onclick={() => document.getElementById("import-config")!.click()}>
        <Download size={22} />
      </Button>
    </Tooltip>
    <Tooltip value={t("Add Group")}>
      <Button onclick={addGroup}><Add size={22} /></Button>
    </Tooltip>
  </div>
</div>

{#if noVisibleGroups}
  <div class="no-groups">{t("No matches found")}</div>
{/if}

{#each visibleGroups as visible (data[visible.group_index]?.id)}
  {#if data[visible.group_index]}
    <GroupComponent
      bind:group={data[visible.group_index]}
      group_index={visible.group_index}
      bind:total_groups={data.length}
      bind:showed_limit={showed_limit[visible.group_index]}
      bind:open={open_state.current[data[visible.group_index].id]}
      {deleteGroup}
      {addRuleToGroup}
      {deleteRuleFromGroup}
      {changeRuleIndex}
      {loadMore}
      searchActive={searchActive}
      visibleRuleIndices={visible.ruleIndices}
      on:importRules={() => openImportRulesModal(visible.group_index)}
    />
  {/if}
{/each}

<ImportRulesDialog
  open={importRulesModal.open}
  group_index={importRulesModal.groupIndex}
  on:close={closeImportRulesModal}
  on:import={(e) => {
    const { group_index, rules } = e.detail;
    data[group_index].rules.unshift(...rules);
    if (rules.length > 500) {
      showed_limit[group_index] = Math.max(showed_limit[group_index], 30);
    } else {
      showed_limit[group_index] = Math.min(
        showed_limit[group_index] + rules.length,
        data[group_index].rules.length,
      );
    }
  }}
/>

<style>
  .group-controls {
    display: flex;
    align-items: center;
    justify-content: space-between;
    flex-wrap: wrap;
    gap: 0.75rem;
    padding: 0.5rem 0;
    margin-bottom: 0.5rem;
  }

  .group-controls-search {
    flex: 1 1 220px;
  }

  .group-search-input {
    width: 100%;
    padding: 0.7rem 0.85rem;
    border-radius: 0.5rem;
    border: 1px solid var(--bg-light-extra);
    background-color: var(--bg-light);
    color: var(--text);
    font: inherit;
    font-size: 1rem;
    line-height: 1.3;
    min-height: 2.7rem;
    transition: border-color 0.12s ease, box-shadow 0.18s ease, background-color 0.12s ease,
      color 0.12s ease;
  }

  .group-search-input:hover {
    background-color: color-mix(in oklab, var(--bg-light) 92%, var(--bg-light-extra) 8%);
    border-color: color-mix(in oklab, var(--bg-light-extra) 90%, transparent);
    color: var(--text);
  }

  .group-search-input:focus-visible {
    outline: none;
    border-color: var(--accent);
    box-shadow:
      0 0 0 1px color-mix(in oklab, var(--accent) 45%, transparent),
      0 6px 18px -14px color-mix(in oklab, var(--accent) 35%, transparent);
    background-color: var(--bg-light);
    color: var(--text);
  }

  .group-controls-actions {
    display: flex;
    align-items: center;
    gap: 0.5rem;
  }

  .no-groups {
    width: 100%;
    text-align: center;
    padding: 2rem 0;
    color: color-mix(in oklab, var(--text) 75%, transparent);
  }
</style>
