import { Circle, Color, colorName, type Shape } from "./shapes";

export const DEFAULT_RADIUS = 2;

export type Totals = {
  count: number;
  sum: number;
};

/**
 * Adds up the area of every shape.
 */
export function totalArea(shapes: Shape[]): Totals {
  const totals: Totals = { count: 0, sum: 0 };
  for (const shape of shapes) {
    totals.sum += shape.area();
    totals.count++;
  }
  return totals;
}

export const makeCircles = (count: number): Circle[] =>
  Array.from({ length: count }, () => new Circle(DEFAULT_RADIUS));

export function paint(circle: Circle): string {
  circle.color = Color.Blue;
  return colorName(circle.color);
}
