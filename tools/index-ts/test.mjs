import assert from "node:assert/strict";
import { spawnSync } from "node:child_process";
import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { fileURLToPath } from "node:url";

const here = path.dirname(fileURLToPath(import.meta.url));
const fixtures = path.join(here, "testdata");
const indexer = path.join(here, "index.mjs");

function runIndexer(workDirectory, name) {
  const root = path.join(workDirectory, name);
  fs.cpSync(fixtures, root, { recursive: true });
  const output = path.join(workDirectory, `${name}.json`);
  const result = spawnSync(process.execPath, [indexer, root, output], { encoding: "utf8" });
  assert.equal(result.status, 0, `indexer failed: ${result.stderr}`);
  assert.match(result.stderr, /^index-ts: projects=\d+ files=\d+ svelte=\d+ /);
  return fs.readFileSync(output);
}

const failures = [];
function check(description, body) {
  try {
    body();
  } catch (error) {
    failures.push(`${description}: ${error.message}`);
  }
}

const workDirectory = fs.mkdtempSync(path.join(os.tmpdir(), "index-ts-test-"));
try {
  const firstBytes = runIndexer(workDirectory, "first");
  const secondBytes = runIndexer(workDirectory, "second");
  const index = JSON.parse(firstBytes.toString("utf8"));
  const { symbols, edges } = index;

  const symbol = (filePath, name) => {
    const found = symbols.filter((item) => item.path === filePath && item.name === name);
    assert.equal(found.length, 1, `expected one symbol ${name} in ${filePath}, found ${found.length}`);
    return found[0];
  };
  const idOf = (filePath, name) => symbols.indexOf(symbol(filePath, name));
  const expectSymbol = (filePath, name, kind, start, end) => {
    const item = symbol(filePath, name);
    assert.equal(item.kind, kind, `${name} kind`);
    assert.equal(item.start, start, `${name} start`);
    assert.equal(item.end, end, `${name} end`);
    return item;
  };
  const hasEdge = (fromPath, fromName, kind, toPath, toName) =>
    edges.some(
      (edge) => edge.from === idOf(fromPath, fromName) && edge.to === idOf(toPath, toName) && edge.kind === kind,
    );
  const expectEdge = (fromPath, fromName, kind, toPath, toName) =>
    assert.ok(hasEdge(fromPath, fromName, kind, toPath, toName), `missing edge ${fromName} -${kind}-> ${toName}`);
  const ownerOfLine = (filePath, line) => {
    let owner;
    for (const item of symbols) {
      if (item.path === filePath && item.start <= line && line <= item.end) {
        owner = item;
      }
    }
    return owner;
  };

  const shapes = "plain/src/shapes.ts";
  const geometry = "plain/src/geometry.ts";
  const main = "plain/src/main.ts";
  const counter = "kit/src/lib/Counter.svelte";
  const badge = "kit/src/lib/Badge.svelte";
  const format = "kit/src/lib/format.ts";
  const page = "kit/src/routes/+page.svelte";
  const about = "kit/src/routes/about/+page.svelte";
  const selection = "kit/src/lib/selection.ts";
  const panel = "kit/src/lib/Panel.svelte";
  const notes = "plain/src/notes.ts";

  check("format header", () => {
    assert.equal(index.version, 1);
    assert.equal(index.language, "typescript");
  });

  check("files and skipped", () => {
    assert.deepEqual(index.files, [
      badge,
      counter,
      panel,
      format,
      selection,
      page,
      about,
      "plain/scripts/report.ts",
      geometry,
      "plain/src/legacy.ts",
      main,
      notes,
      shapes,
    ]);
    assert.deepEqual(index.skipped, [
      { path: "kit/src/lib/Broken.svelte", reason: "parse error: Block was left open" },
      { path: "kit/svelte.config.js", reason: "not in any project" },
    ]);
  });

  check("structure invariants", () => {
    symbols.forEach((item, id) => {
      assert.ok(item.end >= item.start, `${item.name} end before start`);
      if (item.parent !== undefined) {
        assert.ok(item.parent < id, `${item.name} parent after child`);
        const parent = symbols[item.parent];
        assert.ok(parent.path === item.path && parent.start <= item.start && item.end <= parent.end, `${item.name} outside parent`);
      }
      if (id > 0) {
        const previous = symbols[id - 1];
        const ordered =
          previous.path < item.path ||
          (previous.path === item.path &&
            (previous.start < item.start || (previous.start === item.start && previous.end >= item.end)));
        assert.ok(ordered, `symbols out of order at ${id}`);
      }
    });
    edges.forEach((edge, position) => {
      assert.ok(edge.from >= 0 && edge.from < symbols.length && edge.to >= 0 && edge.to < symbols.length);
      if (position > 0) {
        const previous = edges[position - 1];
        const ordered =
          previous.from < edge.from ||
          (previous.from === edge.from &&
            (previous.to < edge.to || (previous.to === edge.to && previous.kind < edge.kind)));
        assert.ok(ordered, `edges out of order at ${position}`);
      }
    });
  });

  check("typescript symbols", () => {
    const color = expectSymbol(shapes, "Color", "enum", 1, 5);
    assert.equal(color.contract, "export enum Color {\n  Red,\n  Green,\n  Blue,\n}");
    const shape = expectSymbol(shapes, "Shape", "type", 7, 11);
    assert.equal(
      shape.contract,
      "/** Something with an area. */\nexport interface Shape {\n  readonly name: string;\n  area(): number;\n}",
    );
    const area = expectSymbol(shapes, "Shape.area", "function", 10, 10);
    assert.equal(area.abstract, true);
    assert.equal(area.parent, idOf(shapes, "Shape"));
    assert.equal(expectSymbol(shapes, "Base.describe", "function", 16, 16).abstract, true);
    assert.equal(expectSymbol(shapes, "Base.grow", "function", 18, 20).abstract, false);
    expectSymbol(shapes, "Circle", "type", 23, 43);
    expectSymbol(shapes, "Circle.constructor", "function", 27, 29);
    expectSymbol(shapes, "Circle.color", "field", 25, 25);
    const total = expectSymbol(geometry, "totalArea", "function", 10, 20);
    assert.equal(total.contract, "/**\n * Adds up the area of every shape.\n */\nexport function totalArea(shapes: Shape[]): Totals");
    const make = expectSymbol(geometry, "makeCircles", "function", 22, 23);
    assert.equal(make.contract, "export const makeCircles = (count: number): Circle[] =>");
    assert.equal(expectSymbol(geometry, "DEFAULT_RADIUS", "field", 3, 3).contract, "export const DEFAULT_RADIUS = 2;");
    assert.equal(expectSymbol(geometry, "Totals.sum", "field", 7, 7).abstract, true);
    expectSymbol(main, "block@5", "block", 5, 5);
    assert.equal(ownerOfLine(main, 1), undefined);
  });

  check("typescript edges", () => {
    expectEdge(geometry, "totalArea", "calls", shapes, "Shape.area");
    expectEdge(geometry, "totalArea", "writes", geometry, "Totals.sum");
    expectEdge(geometry, "totalArea", "uses", shapes, "Shape");
    expectEdge(main, "circles", "calls", geometry, "makeCircles");
    expectEdge(main, "block@5", "calls", geometry, "paint");
    expectEdge(main, "block@5", "reads", main, "totals");
    expectEdge(geometry, "makeCircles", "constructs", shapes, "Circle.constructor");
    expectEdge(geometry, "makeCircles", "reads", geometry, "DEFAULT_RADIUS");
    expectEdge(geometry, "paint", "writes", shapes, "Circle.color");
    expectEdge(geometry, "paint", "reads", shapes, "Color");
    expectEdge(shapes, "Circle", "uses", shapes, "Base");
    expectEdge(shapes, "Circle", "uses", shapes, "Shape");
    expectEdge(shapes, "Circle.area", "implements", shapes, "Shape.area");
    expectEdge(shapes, "Circle.name", "implements", shapes, "Shape.name");
    expectEdge(shapes, "Circle.describe", "implements", shapes, "Base.describe");
    expectEdge(shapes, "Circle.grow", "overrides", shapes, "Base.grow");
    expectEdge(shapes, "Circle.grow", "calls", shapes, "Base.grow");
    expectEdge(shapes, "Base.grow", "writes", shapes, "Base.scale");
    expectEdge(shapes, "colorName", "switches", shapes, "Color");
    assert.ok(!hasEdge(shapes, "Circle.area", "uses", shapes, "Circle"), "edge to container");
    expectEdge("plain/scripts/report.ts", "block@4", "calls", geometry, "totalArea");
  });

  check("refs and unresolved", () => {
    const helper = symbol("plain/src/legacy.ts", "useHelper");
    assert.equal(helper.unresolved, 1);
    assert.equal(helper.refs, 2);
    assert.equal(symbol(geometry, "paint").unresolved, 0);
    assert.ok(symbol(geometry, "paint").refs >= 5);
  });

  check("svelte 4 component", () => {
    const component = expectSymbol(counter, "Counter.svelte", "component", 1, 38);
    assert.equal(component.parent, undefined);
    assert.equal(component.contract, "export let max = 10;\nexport let items: string[] = [];\nevents: change");
    const max = expectSymbol(counter, "Counter.svelte#max", "field", 6, 7);
    assert.equal(max.contract, "/** Upper bound for the counter. */\nexport let max = 10;");
    assert.equal(max.parent, idOf(counter, "Counter.svelte"));
    expectSymbol(counter, "Counter.svelte#count", "field", 11, 11);
    expectSymbol(counter, "Counter.svelte#$:label@13", "block", 13, 13);
    assert.equal(expectSymbol(counter, "Counter.svelte#increment", "function", 15, 18).contract, "function increment()");
    expectSymbol(counter, "Counter.svelte#div@21", "block", 21, 24);
    expectSymbol(counter, "Counter.svelte#if@26", "block", 26, 28);
    expectSymbol(counter, "Counter.svelte#each@30", "block", 30, 32);
    expectSymbol(counter, "Counter.svelte#style", "style", 34, 38);
    for (let line = 34; line <= 38; line++) {
      assert.equal(ownerOfLine(counter, line).name, "Counter.svelte#style", `line ${line}`);
    }
    assert.equal(ownerOfLine(counter, 2).name, "Counter.svelte");
    assert.equal(ownerOfLine(counter, 25).name, "Counter.svelte");
  });

  check("svelte 4 edges", () => {
    expectEdge(counter, "Counter.svelte#div@21", "calls", counter, "Counter.svelte#increment");
    expectEdge(counter, "Counter.svelte#div@21", "constructs", badge, "Badge.svelte");
    expectEdge(counter, "Counter.svelte#div@21", "writes", badge, "Badge.svelte#label");
    expectEdge(counter, "Counter.svelte#div@21", "writes", badge, "Badge.svelte#tone");
    expectEdge(counter, "Counter.svelte#div@21", "reads", counter, "Counter.svelte#$:label@13");
    expectEdge(counter, "Counter.svelte#$:label@13", "calls", format, "formatCount");
    expectEdge(counter, "Counter.svelte#$:label@13", "reads", counter, "Counter.svelte#count");
    expectEdge(counter, "Counter.svelte#increment", "calls", format, "clamp");
    expectEdge(counter, "Counter.svelte#increment", "writes", counter, "Counter.svelte#count");
    expectEdge(counter, "Counter.svelte#increment", "reads", counter, "Counter.svelte#max");
    expectEdge(counter, "Counter.svelte#increment", "calls", counter, "Counter.svelte#dispatch");
    expectEdge(counter, "Counter.svelte#each@30", "reads", counter, "Counter.svelte#items");
    expectEdge(badge, "Badge.svelte#tone", "uses", format, "Tone");
    assert.equal(symbol(badge, "Badge.svelte#badgeTones").parent, idOf(badge, "Badge.svelte"));
    assert.ok(!hasEdge(counter, "Counter.svelte", "uses", badge, "Badge.svelte"), "import of a component is not an edge");
  });

  check("svelte 5 runes component", () => {
    const component = expectSymbol(page, "+page.svelte", "component", 1, 27);
    assert.match(component.contract, /^interface Props \{\n  title: string;/);
    assert.match(component.contract, /let \{ title, start = 0, onreset \}: Props = \$props\(\);\nevents: onreset$/);
    expectSymbol(page, "+page.svelte#Props", "type", 5, 9);
    expectSymbol(page, "+page.svelte#Props.title", "field", 6, 6);
    expectSymbol(page, "+page.svelte#total", "field", 12, 12);
    expectSymbol(page, "+page.svelte#reset", "function", 15, 18);
    expectSymbol(page, "+page.svelte#$effect@20", "block", 20, 22);
    expectSymbol(page, "+page.svelte#button@26", "block", 26, 26);
    expectEdge(page, "+page.svelte#button@26", "calls", page, "+page.svelte#reset");
    expectEdge(page, "+page.svelte#button@26", "reads", page, "+page.svelte#summary");
    const props = expectSymbol(page, "+page.svelte#title, start, onreset", "field", 11, 11);
    assert.equal(props.parent, idOf(page, "+page.svelte"));
    expectEdge(page, "+page.svelte#h1@25", "reads", page, "+page.svelte#title, start, onreset");
    expectEdge(page, "+page.svelte#total", "reads", page, "+page.svelte#title, start, onreset");
    expectEdge(page, "+page.svelte#Counter@27", "constructs", counter, "Counter.svelte");
    expectEdge(page, "+page.svelte#Counter@27", "writes", counter, "Counter.svelte#max");
    expectEdge(page, "+page.svelte#Counter@27", "writes", page, "+page.svelte#total");
    expectEdge(page, "+page.svelte#reset", "writes", page, "+page.svelte#total");
    expectEdge(page, "+page.svelte#reset", "calls", page, "+page.svelte#title, start, onreset");
    expectEdge(page, "+page.svelte#summary", "calls", format, "formatCount");
    expectEdge(page, "+page.svelte#$effect@20", "reads", page, "+page.svelte#summary");
  });

  check("large wrapper element is split and stores resolve", () => {
    expectSymbol(about, "+page.svelte#section@6", "block", 6, 29);
    expectSymbol(about, "+page.svelte#section@30", "block", 30, 53);
    expectSymbol(about, "+page.svelte#section@54", "block", 54, 77);
    expectSymbol(about, "+page.svelte#footer@78", "block", 78, 78);
    assert.equal(ownerOfLine(about, 5).name, "+page.svelte");
    assert.equal(ownerOfLine(about, 79).name, "+page.svelte");
    expectEdge(about, "+page.svelte#section@30", "calls", selection, "select");
    expectEdge(about, "+page.svelte#footer@78", "reads", selection, "selected");
  });

  check("multi-line props and destructuring own every line", () => {
    expectSymbol(panel, "Panel.svelte#instances", "field", 2, 3);
    expectSymbol(panel, "Panel.svelte#block@4", "block", 4, 5);
    expectSymbol(panel, "Panel.svelte#Props", "type", 11, 15);
    expectSymbol(panel, "Panel.svelte#heading", "field", 17, 18);
    expectSymbol(panel, "Panel.svelte#count", "field", 19, 20);
    expectSymbol(panel, "Panel.svelte#onclose", "field", 21, 21);
    expectSymbol(panel, "Panel.svelte#rest", "field", 22, 23);
    expectSymbol(panel, "Panel.svelte#short", "field", 25, 27);
    expectSymbol(panel, "Panel.svelte#long", "field", 28, 29);
    assert.equal(symbol(panel, "Panel.svelte#count").contract, "count = 3");
    const labels = expectSymbol(panel, "Panel.svelte#labels", "function", 31, 34);
    assert.equal(labels.contract, "function labels(text: string)");
    expectSymbol(panel, "Panel.svelte#klass", "field", 36, 36);
    expectSymbol(panel, "Panel.svelte#$effect@40", "block", 40, 42);
    for (const field of ["heading", "count", "onclose", "rest"]) {
      assert.equal(symbol(panel, `Panel.svelte#${field}`).parent, idOf(panel, "Panel.svelte"));
    }
    const text = fs.readFileSync(path.join(fixtures, "kit/src/lib/Panel.svelte"), "utf8").split("\n");
    const componentLines = [];
    text.forEach((content, position) => {
      const line = position + 1;
      if (line < 44 && content.trim() && ownerOfLine(panel, line).kind === "component") {
        componentLines.push(line);
      }
    });
    assert.deepEqual(componentLines, [1, 6, 8, 9, 38, 43]);
    expectEdge(panel, "Panel.svelte#section@45", "reads", panel, "Panel.svelte#heading");
    expectEdge(panel, "Panel.svelte#section@45", "calls", panel, "Panel.svelte#onclose");
    expectEdge(panel, "Panel.svelte#labels", "reads", panel, "Panel.svelte#count");
    expectEdge(panel, "Panel.svelte#$effect@40", "reads", panel, "Panel.svelte#rest");
    expectEdge(panel, "Panel.svelte#long", "calls", panel, "Panel.svelte#labels");
  });

  check("leading comments extend typescript symbols", () => {
    const prefix = expectSymbol(notes, "PREFIX", "field", 3, 5);
    assert.equal(prefix.contract, 'export const PREFIX = "note";');
    const note = expectSymbol(notes, "note", "function", 7, 11);
    assert.equal(note.contract, "export function note(color: Color): string");
    expectSymbol(notes, "block@15", "block", 15, 15);
    assert.equal(ownerOfLine(notes, 13), undefined);
    expectEdge(notes, "block@15", "calls", notes, "note");
  });

  check("determinism", () => {
    assert.ok(firstBytes.equals(secondBytes), "two runs differ");
  });
} finally {
  fs.rmSync(workDirectory, { recursive: true, force: true });
}

if (failures.length > 0) {
  for (const failure of failures) {
    process.stderr.write(`FAIL ${failure}\n`);
  }
  process.exit(1);
}
process.stdout.write("ok\n");
