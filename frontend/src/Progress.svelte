<script lang="ts">
  import type { DownloadProgress } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { formatSize } from "./lib/format";

  let { progress }: { progress: DownloadProgress | undefined } = $props();

  let pct = $derived(
    progress && progress.phase === "downloading" && progress.total > 0
      ? Math.min(100, (progress.received / progress.total) * 100)
      : null,
  );
</script>

<div>
  <div class="progress">
    {#if pct !== null}
      <div style:width={`${pct}%`}></div>
    {:else}
      <div class="indeterminate"></div>
    {/if}
  </div>
  <span class="muted small">
    {#if !progress}
      Starting…
    {:else if progress.phase === "converting"}
      Converting to ext4…
    {:else if pct !== null}
      {formatSize(progress.received)} of {formatSize(progress.total)} · {pct.toFixed(0)}%
    {:else}
      {formatSize(progress.received)} downloaded
    {/if}
  </span>
</div>
