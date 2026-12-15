export enum Color {
  Red,
  Green,
  Blue,
}

/** Something with an area. */
export interface Shape {
  readonly name: string;
  area(): number;
}

export abstract class Base {
  protected scale = 1;

  abstract describe(): string;

  grow(factor: number): void {
    this.scale *= factor;
  }
}

export class Circle extends Base implements Shape {
  readonly name = "circle";
  color: Color = Color.Red;

  constructor(private radius: number) {
    super();
  }

  area(): number {
    return Math.PI * this.radius * this.radius * this.scale;
  }

  describe(): string {
    return `${this.name} of ${this.area()}`;
  }

  override grow(factor: number): void {
    super.grow(factor);
    this.radius += factor;
  }
}

export function colorName(color: Color): string {
  switch (color) {
    case Color.Red:
      return "red";
    case Color.Green:
      return "green";
    default:
      return "blue";
  }
}
