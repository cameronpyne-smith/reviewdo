import path from "node:path";
import { compareStrings } from "./tree.mjs";
import { lineIndexOf } from "./text.mjs";
import { shortName } from "./ts-symbols.mjs";

const codeExtensions = new Set([".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs", ".svelte", ".json"]);

function isLocalSymbol(symbol) {
  return symbol.startsWith("local ");
}

function normalizeChildren(symbols, lineOf) {
  for (const symbol of symbols) {
    symbol.startLine = lineOf(symbol.start);
    symbol.endLine = Math.max(symbol.startLine, lineOf(Math.max(symbol.start, symbol.end - 1)));
  }
  symbols.sort((left, right) => left.start - right.start || right.end - left.end);
  const merged = [];
  for (const symbol of symbols) {
    const previous = merged[merged.length - 1];
    if (previous && symbol.startLine <= previous.endLine) {
      previous.end = Math.max(previous.end, symbol.end);
      previous.endLine = Math.max(previous.endLine, symbol.endLine);
      previous.names.push(...symbol.names);
      previous.propKeys.push(...symbol.propKeys);
      previous.name = `${previous.name}, ${shortName(symbol.name)}`;
      previous.children.push(...symbol.children);
      previous.prop = previous.prop || symbol.prop;
      previous.reactive = previous.reactive || symbol.reactive;
      continue;
    }
    merged.push(symbol);
  }
  for (const symbol of merged) {
    symbol.children = normalizeChildren(symbol.children, lineOf);
  }
  return merged;
}

function flatten(symbols, file, parent, depth, into) {
  for (const symbol of symbols) {
    symbol.path = file.path;
    symbol.parentSymbol = parent;
    symbol.depth = depth;
    symbol.file = file;
    into.push(symbol);
    flatten(symbol.children, file, symbol, depth + 1, into);
  }
  return into;
}

function compareSymbols(left, right) {
  return (
    compareStrings(left.path, right.path) ||
    left.startLine - right.startLine ||
    right.endLine - left.endLine ||
    left.depth - right.depth ||
    left.start - right.start ||
    compareStrings(left.name, right.name)
  );
}

function isAncestor(candidate, symbol) {
  for (let current = symbol.parentSymbol; current; current = current.parentSymbol) {
    if (current === candidate) {
      return true;
    }
  }
  return false;
}

function isFieldLike(symbol) {
  return symbol.kind === "field" || symbol.kind === "enum" || (symbol.kind === "block" && symbol.reactive);
}

function edgeKind(role, source, target) {
  switch (role) {
    case "none":
      return undefined;
    case "call":
      if (target.kind === "component") {
        return "constructs";
      }
      return target.kind === "type" || target.kind === "enum" ? "uses" : "calls";
    case "new":
      return "constructs";
    case "construct":
      return target.kind === "component" || target.kind === "type" || target.kind === "function" ? "constructs" : "uses";
    case "prop":
      return target.kind === "field" ? "writes" : undefined;
    case "prop|read":
    case "prop|write":
    case "prop|call":
      if (target.prop && target.path !== source.path) {
        return "writes";
      }
      return edgeKind(role.slice(5), source, target);
    case "write":
      return isFieldLike(target) ? "writes" : "uses";
    case "type":
      return "uses";
    default:
      return isFieldLike(target) ? "reads" : "uses";
  }
}

function isLocalSpecifier(specifier, aliases) {
  if (/(^|\/)\$types$/.test(specifier)) {
    return false;
  }
  const extension = path.posix.extname(specifier.split("?")[0]).toLowerCase();
  if (extension && !codeExtensions.has(extension)) {
    return false;
  }
  if (specifier.startsWith("./") || specifier.startsWith("../") || specifier === "." || specifier === "..") {
    return true;
  }
  return aliases.some((matches) => matches(specifier));
}

function resolveComponentPath(fromPath, specifier, knownPaths) {
  if (specifier.startsWith("./") || specifier.startsWith("../")) {
    const candidate = path.posix.normalize(path.posix.join(path.posix.dirname(fromPath), specifier));
    return knownPaths.has(candidate) ? candidate : undefined;
  }
  if (specifier.startsWith("$lib/")) {
    let directory = path.posix.dirname(fromPath);
    while (true) {
      const prefix = directory === "." ? "" : `${directory}/`;
      const candidate = `${prefix}src/lib/${specifier.slice("$lib/".length)}`;
      if (knownPaths.has(candidate)) {
        return candidate;
      }
      if (directory === "." || directory === "") {
        return undefined;
      }
      directory = path.posix.dirname(directory);
    }
  }
  return undefined;
}

export function buildIndex(files, documents) {
  const allSymbols = [];
  for (const file of files) {
    const lineOf = (offset) => lineIndexOf(file.starts, offset) + 1;
    file.roots = normalizeChildren(file.analysis.symbols, lineOf);
    flatten(file.roots, file, undefined, 0, allSymbols);
  }
  allSymbols.sort(compareSymbols);
  allSymbols.forEach((symbol, id) => {
    symbol.id = id;
  });

  const nameKeys = new Map();
  const componentsByPath = new Map();
  const propsByPath = new Map();
  for (const symbol of allSymbols) {
    if (symbol.prop) {
      if (!propsByPath.has(symbol.path)) {
        propsByPath.set(symbol.path, []);
      }
      propsByPath.get(symbol.path).push(symbol);
    }
    for (const offset of symbol.names) {
      const key = `${symbol.path}\u0000${offset}`;
      if (!nameKeys.has(key)) {
        nameKeys.set(key, symbol);
      }
    }
    if (symbol.kind === "component") {
      componentsByPath.set(symbol.path, symbol);
    }
    const lineOwner = symbol.file.lineOwner ?? (symbol.file.lineOwner = new Map());
    for (let line = symbol.startLine; line <= symbol.endLine; line++) {
      lineOwner.set(line, symbol);
    }
  }

  const fileByPath = new Map(files.map((file) => [file.path, file]));
  const documentPaths = [...documents.keys()].sort(compareStrings);
  const targets = new Map();
  for (const documentPath of documentPaths) {
    const file = fileByPath.get(documentPath);
    if (!file) {
      continue;
    }
    for (const occurrence of documents.get(documentPath).occurrences) {
      if (!occurrence.definition) {
        continue;
      }
      const offset = (file.starts[occurrence.line] ?? Number.NaN) + occurrence.character;
      const symbol = nameKeys.get(`${documentPath}\u0000${offset}`);
      if (!symbol) {
        continue;
      }
      const key = isLocalSymbol(occurrence.symbol) ? `${documentPath}\u0000${occurrence.symbol}` : occurrence.symbol;
      if (!targets.has(key)) {
        targets.set(key, symbol);
      }
    }
  }
  const resolve = (scipSymbol, documentPath) =>
    targets.get(isLocalSymbol(scipSymbol) ? `${documentPath}\u0000${scipSymbol}` : scipSymbol);

  const edges = new Map();
  const addEdge = (from, to, kind, line) => {
    if (!from || !to || from === to || isAncestor(to, from)) {
      return;
    }
    const key = `${from.id}\u0000${to.id}\u0000${kind}`;
    const existing = edges.get(key);
    if (!existing || line < existing.line) {
      edges.set(key, { from: from.id, to: to.id, kind, line });
    }
  };

  for (const symbol of allSymbols) {
    symbol.refs = 0;
    symbol.unresolved = 0;
  }

  const knownPaths = new Set(files.map((file) => file.path));
  for (const file of files) {
    const document = documents.get(file.path);
    const analysis = file.analysis;
    const ownerAt = (offset) => file.lineOwner?.get(lineIndexOf(file.starts, offset) + 1);
    const occurrencesAt = new Map();
    const countedOffsets = new Set();
    for (const occurrence of document?.occurrences ?? []) {
      const offset = (file.starts[occurrence.line] ?? Number.NaN) + occurrence.character;
      if (Number.isNaN(offset)) {
        continue;
      }
      if (!occurrencesAt.has(offset)) {
        occurrencesAt.set(offset, []);
      }
      const target = resolve(occurrence.symbol, file.path);
      occurrencesAt.get(offset).push({ occurrence, target });
      if (occurrence.definition) {
        continue;
      }
      const source = ownerAt(offset);
      if (!source) {
        continue;
      }
      const role = analysis.roles.get(offset) ?? "read";
      if ((target || !isLocalSymbol(occurrence.symbol)) && role !== "none" && !countedOffsets.has(offset)) {
        countedOffsets.add(offset);
        source.refs++;
      }
      if (!target) {
        continue;
      }
      const kind = edgeKind(role, source, target);
      if (kind) {
        addEdge(source, target, kind, occurrence.line + 1);
      }
    }

    for (const entry of analysis.switches ?? []) {
      const source = ownerAt(entry.offset);
      for (const caseOffset of entry.caseOffsets) {
        for (const { occurrence, target } of occurrencesAt.get(caseOffset) ?? []) {
          if (target && target.kind === "enum" && !occurrence.definition) {
            addEdge(source, target, "switches", lineIndexOf(file.starts, entry.offset) + 1);
          }
        }
      }
    }

    for (const usage of analysis.usages ?? []) {
      const line = lineIndexOf(file.starts, usage.offset) + 1;
      const source = ownerAt(usage.offset);
      let child = (occurrencesAt.get(usage.offset) ?? []).map((item) => item.target).find((target) => target?.kind === "component");
      if (!child) {
        const binding = analysis.imports.find((item) => item.name === usage.name.split(".")[0] && item.specifier.endsWith(".svelte"));
        const childPath = binding && resolveComponentPath(file.path, binding.specifier, knownPaths);
        child = childPath ? componentsByPath.get(childPath) : undefined;
        if (child) {
          addEdge(source, child, "constructs", line);
        }
      }
      if (!child) {
        continue;
      }
      for (const attribute of usage.attributes) {
        const resolved = (occurrencesAt.get(attribute.offset) ?? []).some(
          (item) => item.target && item.target.prop && item.target.path === child.path,
        );
        if (resolved) {
          continue;
        }
        const prop = (propsByPath.get(child.path) ?? []).find((symbol) => symbol.propKeys.includes(attribute.name));
        if (prop) {
          addEdge(ownerAt(attribute.offset), prop, "writes", lineIndexOf(file.starts, attribute.offset) + 1);
        }
      }
    }

    const unresolvedNames = new Set();
    for (const binding of analysis.imports) {
      if (!isLocalSpecifier(binding.specifier, file.aliases)) {
        continue;
      }
      const resolved = (occurrencesAt.get(binding.offset) ?? []).some(
        (item) => !isLocalSymbol(item.occurrence.symbol),
      );
      if (!resolved) {
        unresolvedNames.add(binding.name);
      }
    }
    if (unresolvedNames.size > 0) {
      for (const identifier of analysis.identifiers) {
        if (!unresolvedNames.has(identifier.name) || countedOffsets.has(identifier.offset)) {
          continue;
        }
        const nonLocal = (occurrencesAt.get(identifier.offset) ?? []).some((item) => !isLocalSymbol(item.occurrence.symbol));
        if (nonLocal) {
          continue;
        }
        const source = ownerAt(identifier.offset);
        if (source) {
          countedOffsets.add(identifier.offset);
          source.refs++;
          source.unresolved++;
        }
      }
    }
  }

  for (const file of files) {
    const document = documents.get(file.path);
    for (const relationship of document?.relationships ?? []) {
      const source = targets.get(relationship.symbol);
      const target = targets.get(relationship.target);
      if (!source || !target || source === target || source.kind === "type" || target.kind === "type") {
        continue;
      }
      const nameOffset = source.names[0] ?? source.start;
      addEdge(
        source,
        target,
        target.abstract ? "implements" : "overrides",
        lineIndexOf(source.file.starts, nameOffset) + 1,
      );
    }
  }

  const sortedEdges = [...edges.values()].sort(
    (left, right) =>
      left.from - right.from ||
      left.to - right.to ||
      compareStrings(left.kind, right.kind),
  );
  return { symbols: allSymbols, edges: sortedEdges };
}
