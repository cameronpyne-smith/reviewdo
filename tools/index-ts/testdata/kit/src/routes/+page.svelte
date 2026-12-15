<script lang="ts">
  import Counter from "$lib/Counter.svelte";
  import { formatCount } from "$lib/format";

  interface Props {
    title: string;
    start?: number;
    onreset?: () => void;
  }

  let { title, start = 0, onreset }: Props = $props();
  let total = $state(start);
  let summary = $derived(formatCount(total));

  function reset() {
    total = 0;
    onreset?.();
  }

  $effect(() => {
    console.log(summary);
  });
</script>

<h1>{title}</h1>
<button onclick={reset}>{summary}</button>
<Counter max={5} on:change={(event) => (total = event.detail)} />
