<script lang="ts">
  import { onMount } from "svelte";
  import { Clipboard } from "@wailsio/runtime";
  import { SandboxService } from "../bindings/github.com/tokongs/sbx/";
  import { ImageKind, type Image, type Sandbox } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import {
    cleanError,
    describeNetwork,
    errorMessage,
    formatDuration,
    formatTime,
    splitList,
  } from "./lib/format";
  import Icon from "./lib/Icon.svelte";
  import ConsolePanel from "./ConsolePanel.svelte";

  let {
    images,
    sandboxes,
    onchange,
    onbrowseimages,
  }: {
    images: Image[];
    sandboxes: Sandbox[];
    onchange: () => Promise<void>;
    onbrowseimages: () => void;
  } = $props();

  const lastKernelKey = "sbx.lastKernel";
  const lastRootfsKey = "sbx.lastRootfs";

  let kernels = $derived(images.filter((i) => i.kind === ImageKind.ImageKindKernel));
  let rootfses = $derived(images.filter((i) => i.kind === ImageKind.ImageKindRootfs));
  let running = $derived(sandboxes.filter((s) => s.state === "running"));
  let stopped = $derived(sandboxes.filter((s) => s.state !== "running"));

  let kernelID = $state(localStorage.getItem(lastKernelKey) ?? "");
  let rootfsID = $state(localStorage.getItem(lastRootfsKey) ?? "");
  let launching = $state(false);
  let error = $state("");
  let stopping: Record<string, boolean> = $state({});
  let copied = $state("");
  // The sandbox whose console is open, looked up in the list so its state stays current.
  let consoleID = $state("");
  let consoleFor = $derived(sandboxes.find((s) => s.id === consoleID));
  let now = $state(Date.now());

  // The network allowlist to launch with, filled from the chosen environment's default.
  let allowText = $state("");
  let allowFilledFor = "";
  let rootfs = $derived(rootfses.find((r) => r.id === rootfsID));
  let defaultAllow = $derived((rootfs?.networkAllow ?? []).join(", "));

  $effect(() => {
    if (rootfsID !== allowFilledFor) {
      allowFilledFor = rootfsID;
      allowText = defaultAllow;
    }
  });

  // Keep the selection valid as images come and go, preferring the last one used.
  $effect(() => {
    if (!kernels.some((k) => k.id === kernelID)) kernelID = kernels[0]?.id ?? "";
    if (!rootfses.some((r) => r.id === rootfsID)) rootfsID = rootfses[0]?.id ?? "";
  });

  onMount(() => {
    const timer = setInterval(() => (now = Date.now()), 1000);

    return () => clearInterval(timer);
  });

  function imageName(id: string): string {
    return images.find((i) => i.id === id)?.name ?? "deleted image";
  }

  async function launch(): Promise<void> {
    launching = true;
    error = "";

    try {
      await SandboxService.LaunchSandbox(kernelID, rootfsID, { allow: splitList(allowText) });
      localStorage.setItem(lastKernelKey, kernelID);
      localStorage.setItem(lastRootfsKey, rootfsID);
      await onchange();
    } catch (err) {
      error = errorMessage(err);
    } finally {
      launching = false;
    }
  }

  async function stop(sb: Sandbox): Promise<void> {
    stopping[sb.id] = true;
    error = "";

    try {
      await SandboxService.StopSandbox(sb.id);
      await onchange();
    } catch (err) {
      error = errorMessage(err);
    } finally {
      delete stopping[sb.id];
    }
  }

  async function copyShellCommand(sb: Sandbox): Promise<void> {
    await Clipboard.SetText(`sbxctl shell ${sb.id}`);
    copied = sb.id;
    setTimeout(() => {
      if (copied === sb.id) copied = "";
    }, 1500);
  }
</script>

<div class="page">
  <section class="card">
    <div class="card-header">
      <div>
        <h2>New sandbox</h2>
        <p class="muted small">Boots a Firecracker microVM from a kernel and an environment.</p>
      </div>
    </div>

    <div class="card-body">
      {#if kernels.length === 0 || rootfses.length === 0}
        <div class="setup">
          <p>
            You need at least one kernel and one environment.
            {#if kernels.length === 0}Missing a kernel.{/if}
            {#if rootfses.length === 0}Missing an environment.{/if}
          </p>
          <button class="btn" onclick={onbrowseimages}><Icon name="box" /> Go to images</button>
        </div>
      {:else}
        <div class="launch">
          <label class="field env">
            <span>Environment</span>
            <select bind:value={rootfsID}>
              {#each rootfses as r (r.id)}
                <option value={r.id}>{r.name}</option>
              {/each}
            </select>
          </label>
          <label class="field">
            <span>Kernel</span>
            <select bind:value={kernelID}>
              {#each kernels as k (k.id)}
                <option value={k.id}>{k.name}</option>
              {/each}
            </select>
          </label>
          <button class="btn btn-primary" onclick={launch} disabled={launching || !kernelID || !rootfsID}>
            <Icon name="play" />
            {launching ? "Launching…" : "Launch"}
          </button>
        </div>

        <label class="field network">
          <span>
            Network access
            {#if allowText.trim() !== defaultAllow}
              <button type="button" class="link" onclick={() => (allowText = defaultAllow)}>
                Reset to {rootfs?.name}'s default
              </button>
            {/if}
          </span>
          <input type="text" bind:value={allowText} placeholder="No network" spellcheck="false" />
        </label>
        <p class="muted small hint">
          Hosts the sandbox may reach, such as <code>github.com</code>, <code>*.golang.org</code>,
          <code>github.com:22</code> or <code>203.0.113.0/24</code>. Without a port, 80 and 443 are allowed. Use
          <code>*</code> for every public address, or leave empty for no network device at all.
        </p>
      {/if}

      {#if error}
        <div class="alert error">{error}</div>
      {/if}
    </div>
  </section>

  <section class="card">
    <div class="card-header">
      <h2>Running <span class="muted">{running.length}</span></h2>
    </div>

    {#if running.length === 0}
      <p class="empty">No sandboxes are running.</p>
    {:else}
      <ul class="rows">
        {#each running as sb (sb.id)}
          <li>
            <span class="state running" title="Running"></span>
            <div class="row-main">
              <span class="row-title"><span class="mono selectable">{sb.id}</span></span>
              <span class="row-meta">
                {imageName(sb.rootfsId)} · {imageName(sb.kernelId)} · up {formatDuration(
                  now - new Date(sb.startedAt).getTime(),
                )}
                · <span title={sb.network?.allow?.join("\n") ?? ""}>{describeNetwork(sb.network?.allow)}</span>
                {#if sb.interface}· <span class="mono selectable">{sb.interface.guestIp}</span>{/if}
              </span>
            </div>
            <div class="row-actions">
              <button
                class="btn btn-sm"
                onclick={() => copyShellCommand(sb)}
                title={`Copy "sbxctl shell ${sb.id}" to paste into a terminal`}
              >
                <Icon name={copied === sb.id ? "check" : "terminal"} />
                {copied === sb.id ? "Copied" : "Shell"}
              </button>
              <button class="btn btn-sm" onclick={() => (consoleID = sb.id)}><Icon name="log" /> Logs</button>
              <button class="btn btn-sm btn-danger" onclick={() => stop(sb)} disabled={stopping[sb.id]}>
                <Icon name="stop" />
                {stopping[sb.id] ? "Stopping…" : "Stop"}
              </button>
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  {#if stopped.length}
    <details class="card stopped">
      <summary class="card-header">
        <h3>Stopped <span class="muted">{stopped.length}</span></h3>
      </summary>
      <ul class="rows">
        {#each stopped as sb (sb.id)}
          <li>
            <span class="state" title="Stopped"></span>
            <div class="row-main">
              <span class="row-title"><span class="mono selectable">{sb.id}</span></span>
              <span class="row-meta">
                {imageName(sb.rootfsId)} · {imageName(sb.kernelId)} · started {formatTime(sb.startedAt)}
              </span>
              {#if sb.error}
                <span class="row-meta exit selectable" title={sb.error}>{cleanError(sb.error)}</span>
              {/if}
            </div>
            <div class="row-actions">
              <button class="btn btn-sm" onclick={() => (consoleID = sb.id)}><Icon name="log" /> Logs</button>
            </div>
          </li>
        {/each}
      </ul>
    </details>
  {/if}
</div>

{#if consoleFor}
  <ConsolePanel sandbox={consoleFor} onclose={() => (consoleID = "")} />
{/if}

<style>
  .page {
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .launch {
    display: grid;
    grid-template-columns: 2fr 1fr auto;
    align-items: end;
    gap: 12px;
  }

  .setup {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }

  .error {
    margin-top: 12px;
  }

  .state {
    width: 9px;
    height: 9px;
    flex: none;
    border-radius: 50%;
    background: var(--muted);
    opacity: 0.6;
  }

  .state.running {
    background: var(--ok);
    opacity: 1;
    box-shadow: 0 0 0 3px var(--ok-soft);
  }

  .exit {
    color: var(--danger);
  }

  .stopped summary {
    cursor: pointer;
    list-style: none;
    border-bottom: none;
  }

  .stopped summary::before {
    content: "▸";
    color: var(--muted);
    margin-right: -4px;
  }

  .stopped[open] summary::before {
    content: "▾";
  }

  .stopped summary h3 {
    margin-right: auto;
  }

  .stopped[open] summary {
    border-bottom: 1px solid var(--border);
  }
</style>
