import { colorName, Color } from "./shapes";

// Shared prefix for every note.
// Kept short on purpose.
export const PREFIX = "note";

/* Builds a note
   for a color. */
export function note(color: Color): string {
  return `${PREFIX}: ${colorName(color)}`;
}

// free-standing comment

console.log(note(Color.Red));
