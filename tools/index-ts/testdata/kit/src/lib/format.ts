export type Tone = "info" | "warn";

/** Formats a count for display. */
export function formatCount(value: number, unit = "item"): string {
  return `${value} ${unit}${value === 1 ? "" : "s"}`;
}

export function clamp(value: number, max: number): number {
  return value > max ? max : value;
}
