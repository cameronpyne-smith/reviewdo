import { helper } from "./missing-module";
import { DEFAULT_RADIUS } from "./geometry";

export function useHelper(): number {
  return helper(DEFAULT_RADIUS);
}
