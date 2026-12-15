<script context="module" lang="ts">
  export const badgeTones = ["info", "warn"];
</script>

<script lang="ts">
  import type { Tone } from "$lib/format";

  export let label: string;
  export let tone: Tone = "info";
</script>

<span class="badge {tone}">{label}</span>

<style>
  .badge {
    padding: 2px;
  }
</style>
