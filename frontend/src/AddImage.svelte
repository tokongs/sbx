<script lang="ts">
  import { ImageService } from "../bindings/github.com/tokongs/sbx/";
  import { ImageKind, type DownloadProgress } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { errorMessage } from "./lib/format";
  import Icon from "./lib/Icon.svelte";
  import Progress from "./Progress.svelte";

  let {
    progress,
    onchange,
  }: {
    progress: Record<string, DownloadProgress>;
    onchange: () => Promise<void>;
  } = $props();

  let kind: ImageKind = $state(ImageKind.ImageKindKernel);
  let source: "file" | "url" = $state("file");
  let name = $state("");
  let location = $state("");
  let busy = $state(false);
  let error = $state("");

  async function browse(): Promise<void> {
    const path = await ImageService.PickFile(
      kind === ImageKind.ImageKindKernel ? "Select a vmlinux kernel" : "Select an ext4 or squashfs image",
    );
    if (!path) return;

    location = path;
    if (!name) name = path.split("/").pop() ?? "";
  }

  async function add(e: SubmitEvent): Promise<void> {
    e.preventDefault();
    busy = true;
    error = "";

    try {
      if (source === "file") {
        await ImageService.ImportImage(kind, name.trim(), location.trim());
      } else {
        await ImageService.DownloadImage(kind, name.trim(), location.trim());
      }

      name = "";
      location = "";
      await onchange();
    } catch (err) {
      error = errorMessage(err);
    } finally {
      busy = false;
    }
  }
</script>

<form class="add" onsubmit={add}>
  <p class="muted small">
    Kernels must be uncompressed <code>vmlinux</code> files. Environments can be ext4 or squashfs images; squashfs
    ones are read-only.
  </p>

  <div class="fields">
    <label class="field">
      <span>Type</span>
      <select bind:value={kind} disabled={busy}>
        <option value={ImageKind.ImageKindKernel}>Kernel</option>
        <option value={ImageKind.ImageKindRootfs}>Environment</option>
      </select>
    </label>
    <label class="field">
      <span>From</span>
      <select bind:value={source} disabled={busy}>
        <option value="file">Local file</option>
        <option value="url">URL</option>
      </select>
    </label>
    <label class="field location">
      <span>{source === "file" ? "File" : "URL"}</span>
      <div class="pick">
        <input
          type="text"
          bind:value={location}
          placeholder={source === "url" ? "https://…" : "/path/to/image"}
          required
          disabled={busy}
        />
        {#if source === "file"}
          <button type="button" class="btn" onclick={browse} disabled={busy}><Icon name="file" /> Browse…</button>
        {/if}
      </div>
    </label>
    <label class="field">
      <span>Name</span>
      <input type="text" bind:value={name} required disabled={busy} />
    </label>
    <button type="submit" class="btn btn-primary" disabled={busy}>
      <Icon name={source === "url" ? "download" : "file"} />
      {busy ? (source === "url" ? "Downloading…" : "Importing…") : "Add"}
    </button>
  </div>

  {#if busy}
    <Progress progress={progress[location.trim()]} />
  {/if}

  {#if error}
    <div class="alert">{error}</div>
  {/if}
</form>

<style>
  .add {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .fields {
    display: grid;
    grid-template-columns: auto auto 3fr 1fr auto;
    align-items: end;
    gap: 12px;
  }

  .pick {
    display: flex;
    gap: 6px;
  }

  .pick input {
    flex: 1;
  }

  @media (max-width: 860px) {
    .fields {
      grid-template-columns: 1fr 1fr;
    }

    .location {
      grid-column: 1 / -1;
    }
  }
</style>
