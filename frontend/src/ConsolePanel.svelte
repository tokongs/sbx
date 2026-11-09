<script lang="ts">
  import { onMount, tick } from "svelte";
  import { SandboxService } from "../bindings/github.com/tokongs/sbx/";
  import type { Sandbox } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { describeNetwork, errorMessage, sandboxRef, stripAnsi } from "./lib/format";
  import Icon from "./lib/Icon.svelte";

  let { sandbox, onclose }: { sandbox: Sandbox; onclose: () => void } = $props();

  let text = $state("");
  let error = $state("");
  let loading = $state(true);
  let follow = $state(true);
  let logEl: HTMLPreElement | undefined = $state();
  let tab: "console" | "network" = $state("console");

  async function load(): Promise<void> {
    const which = tab;

    try {
      const raw = which === "console" ? await SandboxService.Console(sandbox.id) : await SandboxService.NetworkLog(sandbox.id);
      if (which !== tab) return;

      const out = stripAnsi(raw);
      error = "";

      if (out !== text) {
        text = out;

        if (follow) {
          await tick();
          logEl?.scrollTo({ top: logEl.scrollHeight });
        }
      }
    } catch (err) {
      error = errorMessage(err);

      // sbxd answers unknown routes with a bare 404.
      if (error === "404 Not Found") {
        error = "This sbxd doesn't serve these logs yet. Update it with: wails3 task install:daemon";
      }
    } finally {
      loading = false;
    }
  }

  // Stop following when the user scrolls up, and resume when they scroll back to the end.
  function onscroll(): void {
    if (logEl) follow = logEl.scrollHeight - logEl.scrollTop - logEl.clientHeight < 24;
  }

  function show(t: typeof tab): void {
    tab = t;
    text = "";
    error = "";
    loading = true;
    follow = true;
    load();
  }

  function onkeydown(e: KeyboardEvent): void {
    if (e.key === "Escape") onclose();
  }

  onMount(() => {
    load();

    // A running VM keeps writing to its console.
    const timer = setInterval(() => {
      if (sandbox.state === "running") load();
    }, 1500);

    return () => clearInterval(timer);
  });
</script>

<svelte:window {onkeydown} />

<div class="backdrop" onclick={onclose} role="presentation"></div>

<aside class="panel" aria-label={`Console of ${sandboxRef(sandbox)}`}>
  <header>
    <div>
      <h2>Logs{#if sandbox.name}<span class="muted"> · {sandbox.name}</span>{/if}</h2>
      <p class="muted small mono selectable">
        {sandbox.id} · {sandbox.state} · {describeNetwork(sandbox.network?.allow)}
        {#if sandbox.interface}· {sandbox.interface.guestIp}{/if}
      </p>
    </div>
    <div class="tabs" role="tablist">
      <button class="btn btn-sm" class:active={tab === "console"} role="tab" onclick={() => show("console")}>
        Console
      </button>
      <button class="btn btn-sm" class:active={tab === "network"} role="tab" onclick={() => show("network")}>
        Network
      </button>
    </div>
    <button class="btn btn-ghost" onclick={onclose} aria-label="Close"><Icon name="x" size={18} /></button>
  </header>

  {#if error}
    <div class="alert">{error}</div>
  {/if}

  <pre class="log" bind:this={logEl} {onscroll}>{#if loading}Loading…{:else if text}{text}{:else if error}{:else if tab === "console"}The console is empty.{:else if sandbox.interface}No DNS lookups yet.{:else}This sandbox has no network.{/if}</pre>

  {#if !follow}
    <button
      class="btn btn-sm follow"
      onclick={() => {
        follow = true;
        logEl?.scrollTo({ top: logEl.scrollHeight });
      }}>Jump to end</button
    >
  {/if}
</aside>

<style>
  .backdrop {
    position: fixed;
    inset: 0;
    background: rgb(0 0 0 / 30%);
  }

  .panel {
    position: fixed;
    top: 0;
    right: 0;
    bottom: 0;
    width: min(860px, 85vw);
    display: flex;
    flex-direction: column;
    background: var(--surface);
    border-left: 1px solid var(--border);
    box-shadow: -8px 0 24px rgb(0 0 0 / 18%);
  }

  .tabs {
    display: flex;
    gap: 4px;
    margin-left: auto;
    margin-right: 8px;
  }

  .tabs .active {
    color: var(--accent-text);
    background: var(--accent);
    border-color: var(--accent);
  }

  header {
    display: flex;
    align-items: center;
    justify-content: space-between;
    padding: 12px 16px;
    border-bottom: 1px solid var(--border);
  }

  .alert {
    margin: 12px 16px 0;
  }

  .log {
    flex: 1;
  }

  .follow {
    position: absolute;
    right: 24px;
    bottom: 20px;
  }
</style>
