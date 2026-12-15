import fs from "node:fs";
import os from "node:os";
import path from "node:path";
import { prepareProjects } from "./configs.mjs";
import { buildIndex } from "./graph.mjs";
import { runScip } from "./scip.mjs";
import { analyzeSvelte } from "./svelte-symbols.mjs";
import { lineStarts } from "./text.mjs";
import { compareStrings, walkTree } from "./tree.mjs";
import { analyzeScript, scriptKindFor } from "./ts-symbols.mjs";

function analyzeFile(root, relativePath) {
  const text = fs.readFileSync(path.join(root, relativePath), "utf8");
  const analysis = relativePath.endsWith(".svelte")
    ? analyzeSvelte(text, relativePath)
    : analyzeScript({ text, fileName: relativePath, scriptKind: scriptKindFor(relativePath) });
  return { text, analysis };
}

function skipReason(relativePath, plan, failures) {
  const owner = plan.owners.get(relativePath);
  if (!owner) {
    return plan.configErrors.get(relativePath) ?? "not in any project";
  }
  return failures.get(owner.unit) ?? "not indexed by scip-typescript";
}

function outputSymbol(symbol) {
  const result = {
    path: symbol.path,
    name: symbol.name,
    kind: symbol.kind,
    start: symbol.startLine,
    end: symbol.endLine,
  };
  if (symbol.parentSymbol) {
    result.parent = symbol.parentSymbol.id;
  }
  result.abstract = symbol.abstract;
  result.contract = symbol.contract;
  result.refs = symbol.refs;
  result.unresolved = symbol.unresolved;
  return result;
}

function main() {
  const [rootArgument, outputArgument] = process.argv.slice(2);
  if (!rootArgument || !outputArgument) {
    process.stderr.write("usage: node index.mjs <root> <out.json>\n");
    process.exit(2);
  }
  const startedAt = performance.now();
  const root = path.resolve(rootArgument);
  const outputPath = path.resolve(outputArgument);

  const walk = walkTree(root);
  const plan = prepareProjects(root, walk);

  const temporaryDirectory = fs.mkdtempSync(path.join(os.tmpdir(), "index-ts-"));
  let scipResult;
  try {
    scipResult = runScip(root, plan, temporaryDirectory);
  } finally {
    fs.rmSync(temporaryDirectory, { recursive: true, force: true });
  }

  const files = [];
  const skipped = [];
  for (const relativePath of walk.sourceFiles) {
    if (!scipResult.documents.has(relativePath)) {
      skipped.push({ path: relativePath, reason: skipReason(relativePath, plan, scipResult.failures) });
      continue;
    }
    try {
      const { text, analysis } = analyzeFile(root, relativePath);
      files.push({
        path: relativePath,
        starts: lineStarts(text),
        analysis,
        aliases: plan.owners.get(relativePath)?.aliases ?? [],
      });
    } catch (error) {
      const message = String(error?.message ?? error).split("\n")[0].slice(0, 200);
      skipped.push({ path: relativePath, reason: `parse error: ${message}` });
    }
  }
  for (const relativePath of walk.tooLarge) {
    skipped.push({ path: relativePath, reason: "minified or generated (over 500 KB or .min.js)" });
  }
  skipped.sort((left, right) => compareStrings(left.path, right.path));

  const { symbols, edges } = buildIndex(files, scipResult.documents);

  const index = {
    version: 1,
    language: "typescript",
    files: files.map((file) => file.path).sort(compareStrings),
    skipped,
    symbols: symbols.map(outputSymbol),
    edges,
  };
  fs.writeFileSync(outputPath, JSON.stringify(index));

  const seconds = ((performance.now() - startedAt) / 1000).toFixed(1);
  const peakMegabytes = Math.round(Math.max(process.resourceUsage().maxRSS, scipResult.peakKilobytes) / 1024);
  const refs = symbols.reduce((total, symbol) => total + symbol.refs, 0);
  const unresolved = symbols.reduce((total, symbol) => total + symbol.unresolved, 0);
  const svelteFiles = files.filter((file) => file.path.endsWith(".svelte")).length;
  const projects = plan.units.filter((unit) => unit.ownsFiles).length;
  process.stderr.write(
    `index-ts: projects=${projects} files=${files.length} svelte=${svelteFiles} skipped=${skipped.length} ` +
      `symbols=${symbols.length} edges=${edges.length} refs=${refs} unresolved=${unresolved} ` +
      `seconds=${seconds} peakMB=${peakMegabytes}\n`,
  );
}

main();
