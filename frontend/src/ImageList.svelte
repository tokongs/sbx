<script lang="ts">
  import { ImageService } from "../bindings/github.com/tokongs/sbx/";
  import type { Image } from "../bindings/github.com/tokongs/sbx/internal/api/models";
  import { describeNetwork, describeSource, errorMessage, formatSize, formatTime } from "./lib/format";
  import Icon from "./lib/Icon.svelte";

  let {
    images,
    empty,
    onchange,
  }: {
    images: Image[];
    empty: string;
    onchange: () => Promise<void>;
  } = $props();

  let confirming = $state("");
  let error = $state("");

  async function remove(img: Image): Promise<void> {
    // The first click arms the button, the second removes.
    if (confirming !== img.id) {
      confirming = img.id;
      setTimeout(() => {
        if (confirming === img.id) confirming = "";
      }, 3000);

      return;
    }

    confirming = "";
    error = "";

    try {
      await ImageService.RemoveImage(img.id);
      await onchange();
    } catch (err) {
      error = errorMessage(err);
    }
  }
</script>

{#if error}
  <div class="alert error">{error}</div>
{/if}

{#if images.length === 0}
  <p class="empty">{empty}</p>
{:else}
  <ul class="rows">
    {#each images as img (img.id)}
      <li>
        <div class="row-main">
          <span class="row-title">
            {img.name}
            {#if img.init}<span class="badge" title={`Boots ${img.init}`}>sbx-init</span>{/if}
          </span>
          <span class="row-meta" title={img.source}>
            {formatSize(img.size)} · {img.format} · {describeSource(img.source)} · added {formatTime(img.addedAt)}
            {#if img.kind === "rootfs"}· {describeNetwork(img.networkAllow)} by default{/if}
          </span>
        </div>
        <div class="row-actions">
          <button
            class="btn btn-sm"
            class:btn-danger={confirming === img.id}
            onclick={() => remove(img)}
            title="Remove"
          >
            <Icon name="trash" />
            {confirming === img.id ? "Click to confirm" : ""}
          </button>
        </div>
      </li>
    {/each}
  </ul>
{/if}

<style>
  .error {
    margin: 12px 16px 0;
  }

  .row-title .badge {
    margin-left: 6px;
    vertical-align: 1px;
  }
</style>
