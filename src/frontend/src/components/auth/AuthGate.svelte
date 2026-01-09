<script lang="ts">
  import { onMount } from "svelte";
  import { t } from "../../data/locale.svelte";
  import { authCredentials, authState, checkAuth } from "../../utils/auth.svelte";
  import Button from "../ui/Button.svelte";

  let username = $state(authCredentials.current.username);
  let password = $state(authCredentials.current.password);
  let canSubmit = $derived(username.trim().length > 0 && password.length > 0);

  let errorMessage = $derived(
    authState.error === "invalid"
      ? t("Invalid login or password")
      : authState.error === "error"
        ? t("Authentication failed")
        : "",
  );

  async function submit() {
    if (!canSubmit || authState.checking) return;
    const ok = await checkAuth({ username: username.trim(), password });
    if (ok) {
      password = "";
      window.location.reload();
    }
  }

  function clearError() {
    if (authState.error) {
      authState.error = "";
    }
  }

  onMount(() => {
    if (authCredentials.current.username && authCredentials.current.password) {
      checkAuth();
    } else {
      authState.status = "unauthorized";
    }
  });

  $effect(() => {
    if (authState.status === "authorized") return;
    username = authCredentials.current.username;
    password = authCredentials.current.password;
  });
</script>

{#if authState.status !== "authorized"}
  <div class="auth-gate">
    <div class="auth-card">
      <div class="auth-title">{t("Authorization required")}</div>
      <div class="auth-subtitle">{t("Enter system login and password")}</div>
      <form class="auth-form" on:submit|preventDefault={submit}>
        <label class="auth-field">
          <span>{t("Login")}</span>
          <input
            class="auth-input"
            type="text"
            autocomplete="username"
            bind:value={username}
            disabled={authState.checking}
            on:input={clearError}
          />
        </label>
        <label class="auth-field">
          <span>{t("Password")}</span>
          <input
            class="auth-input"
            type="password"
            autocomplete="current-password"
            bind:value={password}
            disabled={authState.checking}
            on:input={clearError}
          />
        </label>
        {#if errorMessage}
          <div class="auth-error">{errorMessage}</div>
        {/if}
        <div class="auth-actions">
          <Button
            type="submit"
            disabled={!canSubmit || authState.checking}
            inactive={!canSubmit || authState.checking}
            onclick={submit}
          >
            {authState.checking ? t("Checking...") : t("Sign In")}
          </Button>
        </div>
      </form>
    </div>
  </div>
{/if}

<style>
  .auth-gate {
    position: fixed;
    inset: 0;
    display: flex;
    align-items: center;
    justify-content: center;
    padding: 1.5rem;
    background:
      radial-gradient(circle at top, color-mix(in oklab, var(--accent) 20%, transparent), transparent 60%),
      color-mix(in oklab, var(--bg-dark) 88%, var(--bg-dark-extra) 12%);
    z-index: 10001;
  }

  .auth-card {
    width: min(420px, 94vw);
    background: var(--bg-light);
    border-radius: 0.75rem;
    border: 1px solid var(--bg-light-extra);
    padding: 1.5rem;
    box-shadow: var(--shadow-popover);
  }

  .auth-title {
    font-size: 1.4rem;
    font-weight: 600;
    color: var(--text);
  }

  .auth-subtitle {
    margin-top: 0.35rem;
    color: var(--text-2);
    font-size: 0.95rem;
  }

  .auth-form {
    display: flex;
    flex-direction: column;
    gap: 0.9rem;
    margin-top: 1.2rem;
  }

  .auth-field {
    display: flex;
    flex-direction: column;
    gap: 0.4rem;
    color: var(--text-2);
    font-size: 0.9rem;
  }

  .auth-input {
    width: 100%;
    padding: 0.7rem 0.85rem;
    border-radius: 0.5rem;
    border: 1px solid var(--bg-light-extra);
    background-color: var(--bg-light);
    color: var(--text);
    font: inherit;
    font-size: 1rem;
    line-height: 1.3;
    min-height: 2.6rem;
    transition: border-color 0.12s ease, box-shadow 0.18s ease, background-color 0.12s ease;
  }

  .auth-input:hover {
    background-color: color-mix(in oklab, var(--bg-light) 92%, var(--bg-light-extra) 8%);
    border-color: color-mix(in oklab, var(--bg-light-extra) 90%, transparent);
  }

  .auth-input:focus-visible {
    outline: none;
    border-color: var(--accent);
    box-shadow:
      0 0 0 1px color-mix(in oklab, var(--accent) 45%, transparent),
      0 6px 18px -14px color-mix(in oklab, var(--accent) 35%, transparent);
  }

  .auth-error {
    color: var(--red);
    font-size: 0.9rem;
  }

  .auth-actions {
    display: flex;
    justify-content: flex-end;
    margin-top: 0.2rem;
  }

  @media (max-width: 700px) {
    .auth-card {
      padding: 1.2rem;
    }
  }
</style>
