<script lang="ts">
  import { onMount } from "svelte";
  import { Events } from "@wailsio/runtime";
  import { ImagesProgress } from "../bindings/events";
  import { ImageKind, type DownloadProgress, type Image } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import Icon from "./lib/Icon.svelte";
  import BuildForm from "./BuildForm.svelte";
  import ImageList from "./ImageList.svelte";
  import AddImage from "./AddImage.svelte";
  import Catalog from "./Catalog.svelte";

  let { images, onchange }: { images: Image[]; onchange: () => Promise<void> } = $props();

  let environments = $derived(images.filter((i) => i.kind === ImageKind.ImageKindRootfs));
  let kernels = $derived(images.filter((i) => i.kind === ImageKind.ImageKindKernel));

  let progress: Record<string, DownloadProgress> = $state({});
  let showBuild = $state(false);
  let catalog: ReturnType<typeof Catalog> | undefined = $state();

  onMount(() =>
    Events.On(ImagesProgress, (ev) => {
      progress[ev.data.url] = ev.data;
    }),
  );
</script>

<div class="page">
  <section class="card">
    <div class="card-header">
      <div>
        <h2>Environments</h2>
        <p class="muted small">Root filesystems sandboxes boot into. Each sandbox gets its own copy.</p>
      </div>
      <button class="btn" class:btn-primary={!showBuild} onclick={() => (showBuild = !showBuild)}>
        <Icon name={showBuild ? "x" : "hammer"} />
        {showBuild ? "Close" : "Build from Dockerfile"}
      </button>
    </div>

    {#if showBuild}
      <div class="card-body build">
        <BuildForm onbuilt={onchange} />
      </div>
    {/if}

    <ImageList
      images={environments}
      empty="No environments yet. Build one from a Dockerfile, or install one from Firecracker CI below."
      {onchange}
    />
  </section>

  <section class="card">
    <div class="card-header">
      <div>
        <h2>Kernels</h2>
        <p class="muted small">
          Uncompressed <code>vmlinux</code> kernels. Build one with <code>wails3 task image:kernel</code>.
        </p>
      </div>
    </div>

    <ImageList images={kernels} empty="No kernels yet. Install one from Firecracker CI below, or add your own." {onchange} />
  </section>

  <details class="card collapsible">
    <summary class="card-header"><h2>Add an image file</h2></summary>
    <div class="card-body">
      <AddImage {progress} {onchange} />
    </div>
  </details>

  <details class="card collapsible" ontoggle={(e) => e.currentTarget.open && catalog?.load()}>
    <summary class="card-header"><h2>Firecracker CI images</h2></summary>
    <Catalog bind:this={catalog} {images} {progress} {onchange} />
  </details>
</div>

<style>
  .page {
    display: flex;
    flex-direction: column;
    gap: 16px;
  }

  .build {
    border-bottom: 1px solid var(--border);
    background: var(--surface-2);
  }

  .collapsible summary {
    cursor: pointer;
    list-style: none;
    justify-content: flex-start;
    border-bottom: none;
  }

  .collapsible summary::before {
    content: "▸";
    color: var(--muted);
  }

  .collapsible[open] summary::before {
    content: "▾";
  }

  .collapsible[open] summary {
    border-bottom: 1px solid var(--border);
  }
</style>
