<script lang="ts">
  import { onMount, tick } from "svelte";
  import { Events, type CancellablePromise } from "@wailsio/runtime";
  import { ImageService } from "../bindings/github.com/tokongs/sbx/";
  import { ImagesBuildLog } from "../bindings/events";
  import type { Image } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { errorMessage } from "./lib/format";
  import Icon from "./lib/Icon.svelte";

  let { onbuilt }: { onbuilt: (img: Image) => Promise<void> } = $props();

  const maxLines = 3000;

  let name = $state("");
  let dir = $state("");
  let build: CancellablePromise<Image> | null = $state(null);
  let status: "idle" | "building" | "done" | "failed" | "cancelled" = $state("idle");
  let error = $state("");
  let lines: string[] = $state([]);
  let logEl: HTMLPreElement | undefined = $state();
  let cancelled = false;

  onMount(() =>
    Events.On(ImagesBuildLog, async (ev) => {
      if (status !== "building" || ev.data.name !== name) return;

      lines.push(ev.data.line);
      if (lines.length > maxLines) lines.splice(0, lines.length - maxLines);

      await tick();
      logEl?.scrollTo({ top: logEl.scrollHeight });
    }),
  );

  async function browse(): Promise<void> {
    const path = await ImageService.PickDirectory("Select the directory with the Dockerfile");
    if (!path) return;

    dir = path;
    if (!name) name = path.split("/").filter(Boolean).pop() ?? "";
  }

  async function start(e: SubmitEvent): Promise<void> {
    e.preventDefault();

    status = "building";
    error = "";
    lines = [];
    cancelled = false;

    build = ImageService.BuildEnvironment(name.trim(), dir.trim());

    try {
      const img = await build;
      status = "done";
      await onbuilt(img);
    } catch (err) {
      if (cancelled) {
        status = "cancelled";
        return;
      }

      status = "failed";
      error = errorMessage(err);
    } finally {
      build = null;
    }
  }

  function cancel(): void {
    cancelled = true;
    build?.cancel();
  }
</script>

<form class="build" onsubmit={start}>
  <p class="muted small">
    Builds the Dockerfile with your Docker and turns the image into an environment. Shells start as the image's
    <code>USER</code> in its <code>WORKDIR</code>. Sandboxes have no network, so install everything you need in the
    Dockerfile. See <code>examples/go</code> for a Go development environment.
  </p>

  <div class="fields">
    <label class="field">
      <span>Directory with a Dockerfile</span>
      <div class="pick">
        <input type="text" bind:value={dir} placeholder="/path/to/project" required disabled={!!build} />
        <button type="button" class="btn" onclick={browse} disabled={!!build}><Icon name="folder" /> Browse…</button>
      </div>
    </label>
    <label class="field">
      <span>Name</span>
      <input type="text" bind:value={name} placeholder="go-dev" required disabled={!!build} />
    </label>
    {#if build}
      <button type="button" class="btn" onclick={cancel}>Cancel</button>
    {:else}
      <button type="submit" class="btn btn-primary"><Icon name="hammer" /> Build</button>
    {/if}
  </div>

  {#if status !== "idle"}
    <div class="result">
      {#if status === "building"}
        <span class="badge badge-accent">Building {name}…</span>
      {:else if status === "done"}
        <span class="badge badge-ok">Built {name}</span>
      {:else if status === "cancelled"}
        <span class="badge">Cancelled</span>
      {/if}
      {#if error}
        <div class="alert">{error}</div>
      {/if}
    </div>
  {/if}

  {#if lines.length}
    <pre class="log" bind:this={logEl}>{lines.join("\n")}</pre>
  {/if}
</form>

<style>
  .build {
    display: flex;
    flex-direction: column;
    gap: 12px;
  }

  .fields {
    display: grid;
    grid-template-columns: 2fr 1fr auto;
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

  .result {
    display: flex;
    flex-direction: column;
    align-items: flex-start;
    gap: 8px;
  }

  .result .alert {
    align-self: stretch;
  }

  .log {
    max-height: 320px;
    border-radius: var(--radius-sm);
  }
</style>
