<script lang="ts">
  import { t } from "../../../data/locale.svelte";

  type Props = {
    count: number;
  };

  let { count }: Props = $props();
</script>

<div class="group-rules-header">
  <div class="group-rules-header-column total">
    #{count}
  </div>
  <div class="group-rules-header-column">{t("Name")}</div>
  <div class="group-rules-header-column">{t("Type")}</div>
  <div class="group-rules-header-column">{t("Pattern")}</div>
  <div class="group-rules-header-column">{t("Enabled")}</div>
</div>

<style>
  .group-rules-header {
    display: grid;
    grid-template-columns: 4rem 2.1fr 1fr 3fr 1fr;
    justify-content: center;
    align-items: center;

    font-size: 0.9rem;
    color: var(--text-2);
    padding-top: 0.6rem;
    padding-bottom: 0.2rem;
    border-left: 1px solid var(--bg-light-extra);
    border-right: 1px solid var(--bg-light-extra);
    border-bottom: 1px solid var(--bg-light-extra);
    background-color: var(--bg-medium);
  }

  .group-rules-header-column {
    & {
      display: flex;
      align-items: center;
      justify-content: center;
    }

    &.total {
      justify-content: start;
      margin-left: 0.5rem;
    }
  }

  @media (max-width: 700px) {
    .group-rules-header {
      height: 1px;
      padding: 0;
      overflow: hidden;
      border-bottom: none;
    }
  }
</style>
