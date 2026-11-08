<script lang="ts">
  import { ImageService } from "../bindings/github.com/tokongs/sbx/";
  import type {
    Catalog,
    CatalogEntry,
    DownloadProgress,
    Image,
  } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { errorMessage, formatSize } from "./lib/format";
  import Icon from "./lib/Icon.svelte";
  import Progress from "./Progress.svelte";

  let {
    images,
    progress,
    onchange,
  }: {
    images: Image[];
    progress: Record<string, DownloadProgress>;
    onchange: () => Promise<void>;
  } = $props();

  let catalog: Catalog | null = $state(null);
  let loadError = $state("");
  let error = $state("");
  let installing: Record<string, boolean> = $state({});

  let installed = $derived(new Set(images.map((i) => i.source)));

  // The catalog comes from the Firecracker CI bucket, so it's only fetched once someone opens this section.
  export async function load(): Promise<void> {
    if (catalog) return;

    try {
      catalog = await ImageService.ListCatalog();
      loadError = "";
    } catch (err) {
      loadError = errorMessage(err);
    }
  }

  async function install(entry: CatalogEntry): Promise<void> {
    installing[entry.url] = true;
    error = "";

    try {
      await ImageService.InstallFromCatalog(entry);
      await onchange();
    } catch (err) {
      error = errorMessage(err);
    } finally {
      delete installing[entry.url];
    }
  }
</script>

{#if loadError}
  <div class="alert msg">Couldn't load the Firecracker CI catalog: {loadError}</div>
{:else if !catalog}
  <p class="empty">Loading…</p>
{:else}
  <p class="muted small intro">
    Prebuilt images from Firecracker CI {catalog.ciVersion} for {catalog.arch}. Squashfs root filesystems are converted
    to ext4 so sandboxes can write to them.
  </p>

  {#if error}
    <div class="alert msg">{error}</div>
  {/if}

  <ul class="rows">
    {#each catalog.entries ?? [] as entry (entry.url)}
      <li>
        <span class="badge kind" class:rootfs={entry.kind === "rootfs"}>
          {entry.kind === "kernel" ? "Kernel" : "Environment"}
        </span>
        <div class="row-main">
          <span class="row-title">{entry.name}</span>
          <span class="row-meta">{formatSize(entry.size)}</span>
          {#if installing[entry.url]}
            <Progress progress={progress[entry.url]} />
          {/if}
        </div>
        <div class="row-actions">
          {#if installed.has(entry.url)}
            <span class="badge badge-ok">Installed</span>
          {:else}
            <button class="btn btn-sm" onclick={() => install(entry)} disabled={installing[entry.url]}>
              <Icon name="download" />
              {installing[entry.url] ? "Installing…" : "Install"}
            </button>
          {/if}
        </div>
      </li>
    {/each}
  </ul>
{/if}

<style>
  .intro {
    padding: 12px 16px 0;
  }

  .msg {
    margin: 12px 16px;
  }

  .rows {
    margin-top: 8px;
    border-top: 1px solid var(--border);
  }

  .kind {
    width: 86px;
    justify-content: center;
    color: var(--kernel);
  }

  .kind.rootfs {
    color: var(--rootfs);
  }
</style>
