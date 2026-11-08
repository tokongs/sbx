<script lang="ts">
  import { onMount, tick } from "svelte";
  import { SandboxService } from "../bindings/github.com/tokongs/sbx/";
  import type { Sandbox } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { errorMessage, stripAnsi } from "./lib/format";
  import Icon from "./lib/Icon.svelte";

  let { sandbox, onclose }: { sandbox: Sandbox; onclose: () => void } = $props();

  let text = $state("");
  let error = $state("");
  let loading = $state(true);
  let follow = $state(true);
  let logEl: HTMLPreElement | undefined = $state();

  async function load(): Promise<void> {
    try {
      const out = stripAnsi(await SandboxService.Console(sandbox.id));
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
        error = "This sbxd doesn't serve console logs yet. Update it with: wails3 task install:daemon";
      }
    } finally {
      loading = false;
    }
  }

  // Stop following when the user scrolls up, and resume when they scroll back to the end.
  function onscroll(): void {
    if (logEl) follow = logEl.scrollHeight - logEl.scrollTop - logEl.clientHeight < 24;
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

<aside class="panel" aria-label={`Console of ${sandbox.id}`}>
  <header>
    <div>
      <h2>Console</h2>
      <p class="muted small mono selectable">{sandbox.id} · {sandbox.state}</p>
    </div>
    <button class="btn btn-ghost" onclick={onclose} aria-label="Close"><Icon name="x" size={18} /></button>
  </header>

  {#if error}
    <div class="alert">{error}</div>
  {/if}

  <pre class="log" bind:this={logEl} {onscroll}>{#if loading}Loading…{:else if text}{text}{:else if !error}The console is empty.{/if}</pre>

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
