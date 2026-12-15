<script lang="ts">
  import { selected, select } from "$lib/selection";
</script>

<main class="about">
  <section id="part-0">
    <h2>History</h2>
    <p>Paragraph 0 of history.</p>
    <p>Paragraph 1 of history.</p>
    <p>Paragraph 2 of history.</p>
    <p>Paragraph 3 of history.</p>
    <p>Paragraph 4 of history.</p>
    <p>Paragraph 5 of history.</p>
    <p>Paragraph 6 of history.</p>
    <p>Paragraph 7 of history.</p>
    <p>Paragraph 8 of history.</p>
    <p>Paragraph 9 of history.</p>
    <p>Paragraph 10 of history.</p>
    <p>Paragraph 11 of history.</p>
    <p>Paragraph 12 of history.</p>
    <p>Paragraph 13 of history.</p>
    <p>Paragraph 14 of history.</p>
    <p>Paragraph 15 of history.</p>
    <p>Paragraph 16 of history.</p>
    <p>Paragraph 17 of history.</p>
    <p>Paragraph 18 of history.</p>
    <p>Paragraph 19 of history.</p>
    <button on:click={() => select(0)}>Pick History</button>
  </section>
  <section id="part-1">
    <h2>Team</h2>
    <p>Paragraph 0 of team.</p>
    <p>Paragraph 1 of team.</p>
    <p>Paragraph 2 of team.</p>
    <p>Paragraph 3 of team.</p>
    <p>Paragraph 4 of team.</p>
    <p>Paragraph 5 of team.</p>
    <p>Paragraph 6 of team.</p>
    <p>Paragraph 7 of team.</p>
    <p>Paragraph 8 of team.</p>
    <p>Paragraph 9 of team.</p>
    <p>Paragraph 10 of team.</p>
    <p>Paragraph 11 of team.</p>
    <p>Paragraph 12 of team.</p>
    <p>Paragraph 13 of team.</p>
    <p>Paragraph 14 of team.</p>
    <p>Paragraph 15 of team.</p>
    <p>Paragraph 16 of team.</p>
    <p>Paragraph 17 of team.</p>
    <p>Paragraph 18 of team.</p>
    <p>Paragraph 19 of team.</p>
    <button on:click={() => select(1)}>Pick Team</button>
  </section>
  <section id="part-2">
    <h2>Contact</h2>
    <p>Paragraph 0 of contact.</p>
    <p>Paragraph 1 of contact.</p>
    <p>Paragraph 2 of contact.</p>
    <p>Paragraph 3 of contact.</p>
    <p>Paragraph 4 of contact.</p>
    <p>Paragraph 5 of contact.</p>
    <p>Paragraph 6 of contact.</p>
    <p>Paragraph 7 of contact.</p>
    <p>Paragraph 8 of contact.</p>
    <p>Paragraph 9 of contact.</p>
    <p>Paragraph 10 of contact.</p>
    <p>Paragraph 11 of contact.</p>
    <p>Paragraph 12 of contact.</p>
    <p>Paragraph 13 of contact.</p>
    <p>Paragraph 14 of contact.</p>
    <p>Paragraph 15 of contact.</p>
    <p>Paragraph 16 of contact.</p>
    <p>Paragraph 17 of contact.</p>
    <p>Paragraph 18 of contact.</p>
    <p>Paragraph 19 of contact.</p>
    <button on:click={() => select(2)}>Pick Contact</button>
  </section>
  <footer>Selected: {$selected}</footer>
</main>
