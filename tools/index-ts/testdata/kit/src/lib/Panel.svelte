<script context="module" lang="ts">
  // shared counter for all panels
  let instances = 0;
  instances += 1;
  export { instances as panelCount };
</script>

<script lang="ts">
  import { formatCount } from "$lib/format";

  interface Props {
    heading: string;
    count?: number;
    onclose?: () => void;
  }

  let {
    heading,
    // how many items to show
    count = 3,
    onclose = () => {},
    ...rest
  }: Props = $props();

  /* derived labels */
  const {
    short,
    long,
  } = labels(heading);

  // builds both labels
  function labels(text: string) {
    return { short: text.slice(0, 3), long: formatCount(count, text) };
  }

  let klass = $state("");

  // free-standing note

  $effect(() => {
    console.log(short, long, rest, klass);
  });
</script>

<section>
  <h2>{heading}</h2>
  <button onclick={onclose}>{count}</button>
</section>
