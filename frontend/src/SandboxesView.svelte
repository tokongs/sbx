<script lang="ts">
  import { onMount } from "svelte";
  import { Clipboard } from "@wailsio/runtime";
  import { SandboxService } from "../bindings/github.com/tokongs/sbx/";
  import {
    ImageKind,
    type Image,
    type Sandbox,
    type Storage,
  } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import {
    cleanError,
    describeNetwork,
    describeResources,
    errorMessage,
    formatDuration,
    formatSize,
    formatTime,
    sandboxRef,
    splitList,
  } from "./lib/format";
  import Icon from "./lib/Icon.svelte";
  import ConsolePanel from "./ConsolePanel.svelte";

  let {
    images,
    sandboxes,
    storage,
    onchange,
    onbrowseimages,
  }: {
    images: Image[];
    sandboxes: Sandbox[];
    storage: Storage | null;
    onchange: () => Promise<void>;
    onbrowseimages: () => void;
  } = $props();

  const lastKernelKey = "sbx.lastKernel";
  const lastRootfsKey = "sbx.lastRootfs";

  // sbxd's defaults, shown as placeholders; empty fields send zero so sbxd picks them.
  const defaultCPUs = 2;
  const defaultMemoryGiB = 2;
  const defaultDiskGiB = 16;

  let kernels = $derived(images.filter((i) => i.kind === ImageKind.ImageKindKernel));
  let rootfses = $derived(images.filter((i) => i.kind === ImageKind.ImageKindRootfs));
  let running = $derived(sandboxes.filter((s) => s.state === "running"));
  let stopped = $derived(sandboxes.filter((s) => s.state !== "running"));

  let kernelID = $state(localStorage.getItem(lastKernelKey) ?? "");
  let rootfsID = $state(localStorage.getItem(lastRootfsKey) ?? "");
  let name = $state("");
  let cpus: number | null = $state(null);
  let memoryGiB: number | null = $state(null);
  let diskGiB: number | null = $state(null);
  let launching = $state(false);
  let error = $state("");
  // What each sandbox is busy with, such as "Stopping…", while an action on it runs.
  let busy: Record<string, string> = $state({});
  // The sandbox whose Destroy button was clicked once and now asks for confirmation.
  let confirmDestroy = $state("");
  let confirmTimer: ReturnType<typeof setTimeout> | undefined;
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

  // A new sandbox takes a copy of its image at once and can grow to its disk size; warn if the host can't hold that.
  let diskBytes = $derived(Math.max((diskGiB || defaultDiskGiB) * 1024 ** 3, rootfs?.size ?? 0));
  let diskTooBig = $derived(!!storage && diskBytes > storage.free);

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

    return () => {
      clearInterval(timer);
      clearTimeout(confirmTimer);
    };
  });

  function imageName(id: string): string {
    return images.find((i) => i.id === id)?.name ?? "deleted image";
  }

  // Sandboxes created before sbxd kept their own boot files can't be started again, only destroyed.
  function canStart(sb: Sandbox): boolean {
    return !!sb.boot?.disk;
  }

  async function launch(): Promise<void> {
    launching = true;
    error = "";

    try {
      await SandboxService.LaunchSandbox(kernelID, rootfsID, name.trim(), { allow: splitList(allowText) }, {
        cpus: cpus || 0,
        memoryMiB: Math.round((memoryGiB || 0) * 1024),
        diskGiB: diskGiB || 0,
      });
      localStorage.setItem(lastKernelKey, kernelID);
      localStorage.setItem(lastRootfsKey, rootfsID);
      name = "";
      await onchange();
    } catch (err) {
      error = errorMessage(err);
    } finally {
      launching = false;
    }
  }

  // act runs an action on a sandbox, showing label on it meanwhile.
  async function act(sb: Sandbox, label: string, action: () => Promise<unknown>): Promise<void> {
    busy[sb.id] = label;
    error = "";

    try {
      await action();
      await onchange();
    } catch (err) {
      error = `${sandboxRef(sb)}: ${errorMessage(err)}`;
    } finally {
      delete busy[sb.id];
    }
  }

  function stop(sb: Sandbox): Promise<void> {
    return act(sb, "Stopping…", () => SandboxService.StopSandbox(sb.id));
  }

  function start(sb: Sandbox): Promise<void> {
    return act(sb, "Starting…", () => SandboxService.StartSandbox(sb.id));
  }

  // destroy asks for a second click before deleting a sandbox and its disk.
  function destroy(sb: Sandbox): void {
    clearTimeout(confirmTimer);

    if (confirmDestroy !== sb.id) {
      confirmDestroy = sb.id;
      confirmTimer = setTimeout(() => (confirmDestroy = ""), 4000);

      return;
    }

    confirmDestroy = "";
    if (consoleID === sb.id) consoleID = "";

    act(sb, "Destroying…", () => SandboxService.DestroySandbox(sb.id));
  }

  async function copyShellCommand(sb: Sandbox): Promise<void> {
    await Clipboard.SetText(`sbxctl shell ${sandboxRef(sb)}`);
    copied = sb.id;
    setTimeout(() => {
      if (copied === sb.id) copied = "";
    }, 1500);
  }
</script>

{#snippet title(sb: Sandbox)}
  <span class="row-title">
    {#if sb.name}
      <span class="selectable">{sb.name}</span>
      <span class="mono muted small selectable">{sb.id}</span>
    {:else}
      <span class="mono selectable">{sb.id}</span>
    {/if}
  </span>
{/snippet}

{#snippet destroyButton(sb: Sandbox)}
  <button
    class="btn btn-sm btn-danger"
    class:confirm={confirmDestroy === sb.id}
    onclick={() => destroy(sb)}
    disabled={!!busy[sb.id]}
    title={`Delete this sandbox and its disk${sb.diskUsage ? `, freeing ${formatSize(sb.diskUsage)}` : ""}`}
  >
    <Icon name="trash" />
    {confirmDestroy === sb.id ? "Delete disk?" : "Destroy"}
  </button>
{/snippet}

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

        <div class="details">
          <label class="field">
            <span>Name</span>
            <input type="text" bind:value={name} placeholder="Optional, e.g. myproject" spellcheck="false" />
          </label>
          <label class="field">
            <span>CPUs</span>
            <input type="number" min="1" max="32" bind:value={cpus} placeholder={String(defaultCPUs)} />
          </label>
          <label class="field">
            <span>Memory (GiB)</span>
            <input type="number" min="0.25" step="0.25" bind:value={memoryGiB} placeholder={String(defaultMemoryGiB)} />
          </label>
          <label class="field">
            <span>Disk (GiB)</span>
            <input type="number" min="1" bind:value={diskGiB} placeholder={String(defaultDiskGiB)} />
          </label>
        </div>
        <p class="muted small hint">
          A name lets commands use it instead of the ID: <code>sbxctl shell {name.trim() || "myproject"}</code>. Memory is
          only used as the guest needs it. The disk starts as a full copy of the environment ({formatSize(
            rootfs?.size ?? 0,
          )}) and can grow to its size; deleting files inside the sandbox doesn't give space back to the host.
        </p>
        {#if diskTooBig && storage}
          <div class="alert warn">
            This sandbox can grow to {formatSize(diskBytes)}, but the host only has {formatSize(storage.free)} free. If it
            fills its disk, the host runs out of space. Pick a smaller disk or free space first.
          </div>
        {/if}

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
              {@render title(sb)}
              <span class="row-meta">
                {imageName(sb.rootfsId)} · up {formatDuration(now - new Date(sb.startedAt).getTime())}
                {#if describeResources(sb.resources, sb.diskUsage)}· {describeResources(sb.resources, sb.diskUsage)}{/if}
              </span>
              <span class="row-meta">
                <span title={sb.network?.allow?.join("\n") ?? ""}>{describeNetwork(sb.network?.allow)}</span>
                {#if sb.interface}· <span class="mono selectable">{sb.interface.guestIp}</span>{/if}
              </span>
            </div>
            <div class="row-actions">
              <button
                class="btn btn-sm"
                onclick={() => copyShellCommand(sb)}
                title={`Copy "sbxctl shell ${sandboxRef(sb)}" to paste into a terminal`}
              >
                <Icon name={copied === sb.id ? "check" : "terminal"} />
                {copied === sb.id ? "Copied" : "Shell"}
              </button>
              <button class="btn btn-sm" onclick={() => (consoleID = sb.id)}><Icon name="log" /> Logs</button>
              <button
                class="btn btn-sm"
                onclick={() => stop(sb)}
                disabled={!!busy[sb.id]}
                title="Shut down cleanly, keeping the disk"
              >
                <Icon name="stop" />
                {busy[sb.id] ?? "Stop"}
              </button>
              {@render destroyButton(sb)}
            </div>
          </li>
        {/each}
      </ul>
    {/if}
  </section>

  {#if stopped.length}
    <details class="card stopped" open>
      <summary class="card-header">
        <h3>Stopped <span class="muted">{stopped.length}</span></h3>
        <span class="muted small">Disks are kept until a sandbox is destroyed</span>
      </summary>
      <ul class="rows">
        {#each stopped as sb (sb.id)}
          <li>
            <span class="state" title="Stopped"></span>
            <div class="row-main">
              {@render title(sb)}
              <span class="row-meta">
                {imageName(sb.rootfsId)} · last started {formatTime(sb.startedAt)}
                {#if describeResources(sb.resources, sb.diskUsage)}· {describeResources(sb.resources, sb.diskUsage)}{/if}
              </span>
              {#if sb.error}
                <span class="row-meta exit selectable" title={sb.error}>{cleanError(sb.error)}</span>
              {/if}
            </div>
            <div class="row-actions">
              <button class="btn btn-sm" onclick={() => (consoleID = sb.id)}><Icon name="log" /> Logs</button>
              <button
                class="btn btn-sm btn-primary"
                onclick={() => start(sb)}
                disabled={!!busy[sb.id] || !canStart(sb)}
                title={canStart(sb)
                  ? "Boot again from its disk"
                  : "Created by an older sbxd, so it can't be started again; destroy it"}
              >
                <Icon name="play" />
                {busy[sb.id] ?? "Start"}
              </button>
              {@render destroyButton(sb)}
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

  .details {
    display: grid;
    grid-template-columns: 2fr repeat(3, 1fr);
    gap: 12px;
    margin-top: 12px;
  }

  @media (max-width: 640px) {
    .launch,
    .details {
      grid-template-columns: 1fr;
    }
  }

  .network {
    margin-top: 12px;
  }

  .setup {
    display: flex;
    align-items: center;
    justify-content: space-between;
    gap: 12px;
  }

  .error,
  .warn {
    margin-top: 12px;
  }

  .alert.warn {
    color: var(--warn);
    border-color: var(--warn);
    background: transparent;
  }

  .row-title {
    display: flex;
    align-items: baseline;
    gap: 8px;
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

  .btn-danger.confirm {
    color: #fff;
    background: var(--danger);
    border-color: var(--danger);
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
