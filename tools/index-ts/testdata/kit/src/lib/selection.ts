import { writable } from "svelte/store";

export const selected = writable(0);

export function select(index: number): void {
  selected.set(index);
}
