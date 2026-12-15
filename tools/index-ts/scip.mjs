import { spawnSync } from "node:child_process";
import fs from "node:fs";
import path from "node:path";
import { fileURLToPath } from "node:url";
import { fromBinary } from "@bufbuild/protobuf";
import { IndexSchema } from "@scip-code/scip";
import { toPosix } from "./tree.mjs";

const runnerPath = fileURLToPath(new URL("./scip-runner.mjs", import.meta.url));
const definitionRole = 1;

function startOf(occurrence) {
  const typed = occurrence.typedRange?.value;
  if (typed) {
    return typed.line !== undefined
      ? { line: typed.line, character: typed.startCharacter }
      : { line: typed.startLine, character: typed.startCharacter };
  }
  const range = occurrence.range;
  if (!range || range.length < 3) {
    return undefined;
  }
  return { line: range[0], character: range[1] };
}

function runUnit(root, unit, outputPath, usagePath) {
  const result = spawnSync(
    process.execPath,
    [
      "--max-old-space-size=4096",
      runnerPath,
      "index",
      "--cwd",
      root,
      "--output",
      outputPath,
      "--no-progress-bar",
      "--max-file-byte-size",
      "500kb",
      unit.configPath,
    ],
    {
      cwd: root,
      env: { ...process.env, INDEX_TS_USAGE_FILE: usagePath },
      stdio: ["ignore", "ignore", "pipe"],
      maxBuffer: 64 * 1024 * 1024,
      encoding: "utf8",
    },
  );
  let peakKilobytes = 0;
  if (fs.existsSync(usagePath)) {
    peakKilobytes = Number(fs.readFileSync(usagePath, "utf8")) || 0;
    fs.rmSync(usagePath, { force: true });
  }
  let index;
  let error;
  if (fs.existsSync(outputPath)) {
    try {
      index = fromBinary(IndexSchema, fs.readFileSync(outputPath));
    } catch (decodeError) {
      error = `cannot read scip output: ${decodeError.message}`;
    }
    fs.rmSync(outputPath, { force: true });
  }
  if (!index && !error) {
    const lastLine = (result.stderr ?? "").trim().split("\n").filter(Boolean).at(-1) ?? "";
    error = `scip-typescript failed (exit ${result.status ?? result.signal})${lastLine ? `: ${lastLine.slice(0, 200)}` : ""}`;
  }
  return { index, error, peakKilobytes };
}

function compactDocument(document) {
  const occurrences = [];
  for (const occurrence of document.occurrences) {
    const start = startOf(occurrence);
    if (!start) {
      continue;
    }
    occurrences.push({
      line: start.line,
      character: start.character,
      symbol: occurrence.symbol,
      definition: (occurrence.symbolRoles & definitionRole) !== 0,
    });
  }
  const relationships = [];
  for (const information of document.symbols) {
    for (const relationship of information.relationships) {
      if (relationship.isImplementation) {
        relationships.push({ symbol: information.symbol, target: relationship.symbol });
      }
    }
  }
  return { occurrences, relationships };
}

export function runScip(root, plan, temporaryDirectory) {
  const documents = new Map();
  const failures = new Map();
  let peakKilobytes = 0;
  plan.units.forEach((unit, unitIndex) => {
    if (!unit.ownsFiles) {
      return;
    }
    const outputPath = path.join(temporaryDirectory, `unit-${unitIndex}.scip`);
    const usagePath = path.join(temporaryDirectory, `unit-${unitIndex}.usage`);
    const { index, error, peakKilobytes: unitPeak } = runUnit(root, unit, outputPath, usagePath);
    peakKilobytes = Math.max(peakKilobytes, unitPeak);
    if (error) {
      failures.set(unitIndex, error);
    }
    if (!index) {
      return;
    }
    for (const document of index.documents) {
      const relativePath = toPosix(document.relativePath);
      if (relativePath.startsWith("../")) {
        continue;
      }
      const owner = plan.owners.get(relativePath);
      const ownedHere = owner?.unit === unitIndex;
      const existing = documents.get(relativePath);
      if (existing && (existing.owned || !ownedHere)) {
        continue;
      }
      documents.set(relativePath, { ...compactDocument(document), owned: ownedHere });
    }
  });
  return { documents, failures, peakKilobytes };
}
