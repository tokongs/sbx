<script lang="ts">
  import { onMount } from "svelte";
  import { ImageService, SandboxService } from "../bindings/github.com/tokongs/sbx/";
  import { ImageKind, type Image, type Sandbox } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { errorMessage } from "./lib/format";
  import Icon from "./lib/Icon.svelte";
  import SandboxesView from "./SandboxesView.svelte";
  import ImagesView from "./ImagesView.svelte";

  type View = "sandboxes" | "images";

  let view: View = $state("sandboxes");
  let images: Image[] = $state([]);
  let sandboxes: Sandbox[] = $state([]);
  // Empty while sbxd answers; otherwise why it can't be reached.
  let daemonError = $state("");
  let loaded = $state(false);

  let running = $derived(sandboxes.filter((s) => s.state === "running").length);

  async function refreshImages(): Promise<void> {
    images = (await ImageService.ListImages(ImageKind.$zero)) ?? [];
  }

  async function refreshSandboxes(): Promise<void> {
    try {
      sandboxes = (await SandboxService.ListSandboxes()) ?? [];

      // Reload images when sbxd comes back, as they may have changed meanwhile.
      if (daemonError || !loaded) {
        await refreshImages();
      }

      daemonError = "";
    } catch (err) {
      daemonError = errorMessage(err);
    } finally {
      loaded = true;
    }
  }

  onMount(() => {
    refreshSandboxes();

    // VMs can exit on their own, so poll rather than only refreshing after our own actions.
    const timer = setInterval(refreshSandboxes, 2000);

    return () => clearInterval(timer);
  });
</script>

<div class="shell">
  <header class="topbar">
    <div class="brand">
      <span class="logo" aria-hidden="true"><Icon name="layers" size={16} /></span>
      <span>sbx</span>
    </div>

    <nav class="tabs" aria-label="Sections">
      <button class="tab" class:active={view === "sandboxes"} onclick={() => (view = "sandboxes")}>
        Sandboxes
        {#if running}<span class="count">{running}</span>{/if}
      </button>
      <button class="tab" class:active={view === "images"} onclick={() => (view = "images")}>
        Images
        {#if images.length}<span class="count">{images.length}</span>{/if}
      </button>
    </nav>

    <div class="status" class:down={!!daemonError} title={daemonError || "Connected to sbxd"}>
      <span class="dot"></span>
      {#if !loaded}
        Connecting…
      {:else if daemonError}
        sbxd unreachable
      {:else}
        sbxd connected
      {/if}
    </div>
  </header>

  <main>
    {#if loaded && daemonError}
      <div class="alert daemon">
        <strong>Can't reach sbxd.</strong>
        {daemonError}
        <div class="hint">
          Start it with <code>sudo systemctl start sbxd</code>, or install it with
          <code>wails3 task install:daemon</code>. Retrying every 2 seconds.
        </div>
      </div>
    {/if}

    {#if view === "sandboxes"}
      <SandboxesView {images} {sandboxes} onchange={refreshSandboxes} onbrowseimages={() => (view = "images")} />
    {:else}
      <ImagesView {images} onchange={refreshImages} />
    {/if}
  </main>
</div>

<style>
  :global(body) {
    user-select: none;
  }

  .shell {
    display: flex;
    flex-direction: column;
    height: 100%;
  }

  .topbar {
    display: flex;
    align-items: center;
    gap: 24px;
    height: 52px;
    padding: 0 20px;
    flex: none;
    background: var(--surface);
    border-bottom: 1px solid var(--border);
  }

  .brand {
    display: flex;
    align-items: center;
    gap: 8px;
    font-weight: 700;
    font-size: 1.05rem;
  }

  .logo {
    display: grid;
    place-items: center;
    width: 26px;
    height: 26px;
    color: #fff;
    background: var(--accent);
    border-radius: 7px;
  }

  .tabs {
    display: flex;
    gap: 4px;
    height: 100%;
  }

  .tab {
    display: flex;
    align-items: center;
    gap: 6px;
    padding: 0 12px;
    font: inherit;
    font-weight: 500;
    color: var(--muted);
    background: none;
    border: none;
    border-bottom: 2px solid transparent;
    cursor: pointer;
  }

  .tab:hover {
    color: var(--text);
  }

  .tab.active {
    color: var(--text);
    border-bottom-color: var(--accent);
  }

  .count {
    min-width: 18px;
    padding: 0 5px;
    font-size: 0.75rem;
    line-height: 18px;
    text-align: center;
    color: var(--muted);
    background: var(--surface-2);
    border-radius: 9px;
  }

  .status {
    display: flex;
    align-items: center;
    gap: 7px;
    margin-left: auto;
    font-size: 0.85rem;
    color: var(--muted);
  }

  .status .dot {
    width: 8px;
    height: 8px;
    border-radius: 50%;
    background: var(--ok);
  }

  .status.down .dot {
    background: var(--danger);
  }

  main {
    flex: 1;
    overflow: auto;
    padding: 20px;
  }

  main > :global(*) {
    max-width: 1080px;
    margin-left: auto;
    margin-right: auto;
  }

  .daemon {
    margin-bottom: 16px;
  }

  .hint {
    margin-top: 4px;
    color: var(--text);
  }
</style>
