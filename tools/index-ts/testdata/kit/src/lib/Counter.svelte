<script lang="ts">
  import { createEventDispatcher } from "svelte";
  import Badge from "./Badge.svelte";
  import { clamp, formatCount } from "$lib/format";

  /** Upper bound for the counter. */
  export let max = 10;
  export let items: string[] = [];

  const dispatch = createEventDispatcher<{ change: number }>();
  let count = 0;

  $: label = formatCount(count);

  function increment() {
    count = clamp(count + 1, max);
    dispatch("change", count);
  }
</script>

<div class="counter">
  <button on:click={increment}>Add</button>
  <Badge label={label} tone="warn" />
</div>

{#if count > 0}
  <p>{label}</p>
{/if}

{#each items as item}
  <span>{item}</span>
{/each}

<style>
  .counter {
    display: flex;
  }
</style>
